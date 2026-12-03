package main

// Server-side fuzzy name resolution for agent_id / device_id / client_id
// (and report_id, v1.53.0).
//
// Slide IDs are opaque (`a_xxxxxxxxxxxx`, `d_...`, `c_...`); operators
// never know them. v5 lets every tool accept `name_hint` as an
// alternative: pass a hostname, display name, client name, or any
// substring, and the server resolves it server-side before dispatching.
//
// Match precedence (deterministic, no fuzzy distance metric for v5.0):
//   1. Case-insensitive exact match against display_name OR hostname
//      (or client.name). If any matches, stop at this tier.
//   2. Case-insensitive prefix match. Stop at this tier if any matches.
//   3. Case-insensitive substring match. Stop at this tier if any matches.
//   4. No match.
//
// Candidate lists are fetched across every page (capped at
// nameResolverMaxCandidates per kind) and ranked as a whole, so an exact
// match on a later page beats a substring match on page 1.
//
// On exactly one match the resolved ID is written into args[idKey] so
// per-operation handlers continue to work unchanged, and the dispatcher
// adds a `_resolved` block to the response naming what was used.
//
// Operations that change state (not isReadOperation) only act on an exact
// case-insensitive match; a lone prefix/substring match returns a
// `name_hint_error: "confirmation_required"` payload with the candidate
// so the model confirms with the user and re-calls with the explicit ID.
//
// On zero or multiple matches the resolver returns a JSON body
// describing the failure (a "name_hint_error" payload) that
// HandleToolWithOperations surfaces as the tool's response with
// isError=false - the LLM gets structured candidates it can paraphrase
// back to the user, then re-call with an explicit *_id.

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"
)

const nameResolverTTL = 15 * time.Minute

// Slide IDs look like `<prefix>_<base32-ish-suffix>`. We accept the
// well-known prefixes for the kinds we resolve; anything else is treated
// as a candidate name_hint instead of an ID.
var slideIDPattern = regexp.MustCompile(`^[a-z]_[A-Za-z0-9]+$`)

// reportIDPattern matches report IDs (`rep_` prefix, v1.53.0).
var reportIDPattern = regexp.MustCompile(`^rep_[a-z0-9]+$`)

// hypervisorIDPattern matches hypervisor IDs (`hv_` prefix, v1.53.0).
var hypervisorIDPattern = regexp.MustCompile(`^hv_[a-z0-9]{12}$`)

// looksLikeSlideID is a cheap guard so an exact ID short-circuits
// before we hit any cache or fuzzy logic.
func looksLikeSlideID(s string) bool {
	return slideIDPattern.MatchString(s) || saasIDPattern.MatchString(s) || hypervisorIDPattern.MatchString(s)
}

// nameCandidate is one entry in the cache.
type nameCandidate struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Kind   string `json:"kind"`
	Detail string `json:"detail,omitempty"`
}

type nameCacheEntry struct {
	candidates []nameCandidate
	// truncated is set when the account holds more entities of this kind
	// than nameResolverMaxCandidates, so a miss (or a fuzzy hit) may be an
	// artefact of the cap rather than the account.
	truncated bool
	fetchedAt time.Time
}

// nameResolverMaxCandidates caps how many entities of one kind the resolver
// pulls into its cache (40 pages of 50). Matching ranks across the whole
// fetched set, so an exact match on page 40 still beats a substring match
// on page 1.
const nameResolverMaxCandidates = 2000

var (
	nameCacheMu sync.RWMutex
	nameCache   = map[string]nameCacheEntry{}
)

// nameCacheGet returns a non-empty, non-stale cache entry for kind, or
// the zero value if the cache should be refreshed.
func nameCacheGet(kind string) (nameCacheEntry, bool) {
	nameCacheMu.RLock()
	defer nameCacheMu.RUnlock()
	e, ok := nameCache[kind]
	if !ok {
		return nameCacheEntry{}, false
	}
	if time.Since(e.fetchedAt) > nameResolverTTL {
		return nameCacheEntry{}, false
	}
	return e, true
}

func nameCachePut(kind string, entry nameCacheEntry) {
	nameCacheMu.Lock()
	defer nameCacheMu.Unlock()
	entry.fetchedAt = time.Now()
	nameCache[kind] = entry
}

// nameCacheInvalidate drops one kind so the next lookup refetches it.
func nameCacheInvalidate(kind string) {
	nameCacheMu.Lock()
	defer nameCacheMu.Unlock()
	delete(nameCache, kind)
}

// resetNameCache is used by tests to force a refresh between scenarios.
func resetNameCache() {
	nameCacheMu.Lock()
	defer nameCacheMu.Unlock()
	nameCache = map[string]nameCacheEntry{}
}

// fetchCandidates pulls the live list of agents / devices / clients /
// hypervisors (every page, up to nameResolverMaxCandidates) and maps each
// one into one or more nameCandidate rows. Agents and devices publish both
// display_name and hostname; we emit both as candidates so either lookup
// style works.
func fetchCandidates(ctx context.Context, kind string) (nameCacheEntry, error) {
	if strings.HasPrefix(kind, "saas_") {
		// SaaS tenants/resources (optionally "@<tenant_id>"-scoped); see
		// api_saas.go, which applies its own page cap.
		candidates, err := fetchSaasCandidates(kind)
		return nameCacheEntry{candidates: candidates}, err
	}
	switch kind {
	case "agent":
		agents, truncated, err := fetchPaginatedUpTo[Agent](ctx, "/v1/agent", nameResolverMaxCandidates)
		if err != nil {
			return nameCacheEntry{}, err
		}
		out := make([]nameCandidate, 0, len(agents)*2)
		for _, a := range agents {
			detail := strings.TrimSpace(a.OS + " " + a.OSVersion)
			if a.DisplayName != "" {
				out = append(out, nameCandidate{ID: a.AgentID, Name: a.DisplayName, Kind: "agent", Detail: detail})
			}
			if a.Hostname != "" && !strings.EqualFold(a.Hostname, a.DisplayName) {
				out = append(out, nameCandidate{ID: a.AgentID, Name: a.Hostname, Kind: "agent", Detail: detail})
			}
		}
		return nameCacheEntry{candidates: out, truncated: truncated}, nil
	case "device":
		devices, truncated, err := fetchPaginatedUpTo[Device](ctx, "/v1/device", nameResolverMaxCandidates)
		if err != nil {
			return nameCacheEntry{}, err
		}
		out := make([]nameCandidate, 0, len(devices)*2)
		for _, d := range devices {
			detail := d.ServiceStatus
			if d.DisplayName != "" {
				out = append(out, nameCandidate{ID: d.DeviceID, Name: d.DisplayName, Kind: "device", Detail: detail})
			}
			if d.Hostname != "" && !strings.EqualFold(d.Hostname, d.DisplayName) {
				out = append(out, nameCandidate{ID: d.DeviceID, Name: d.Hostname, Kind: "device", Detail: detail})
			}
		}
		return nameCacheEntry{candidates: out, truncated: truncated}, nil
	case "client":
		clients, truncated, err := fetchPaginatedUpTo[Client](ctx, "/v1/client", nameResolverMaxCandidates)
		if err != nil {
			return nameCacheEntry{}, err
		}
		out := make([]nameCandidate, 0, len(clients))
		for _, c := range clients {
			out = append(out, nameCandidate{ID: c.ClientID, Name: c.Name, Kind: "client"})
		}
		return nameCacheEntry{candidates: out, truncated: truncated}, nil
	case "report":
		// Accounts can hold up to 500 reports, so walk every page. Each
		// report matches by its own name or by its client's name.
		reports, err := fetchAllPaginatedContext[Report](ctx, "/v1/report?sort_by=name")
		if err != nil {
			return nameCacheEntry{}, err
		}
		out := make([]nameCandidate, 0, len(reports)*2)
		for _, r := range reports {
			out = append(out, nameCandidate{ID: r.ReportID, Name: r.Name, Kind: "report", Detail: "client: " + r.ClientName})
			if r.ClientName != "" && !strings.EqualFold(r.ClientName, r.Name) {
				out = append(out, nameCandidate{ID: r.ReportID, Name: r.ClientName, Kind: "report", Detail: "report: " + r.Name})
			}
		}
		return nameCacheEntry{candidates: out}, nil
	case "hypervisor":
		hypervisors, truncated, err := fetchPaginatedUpTo[Hypervisor](ctx, "/v1/hypervisor", nameResolverMaxCandidates)
		if err != nil {
			return nameCacheEntry{}, err
		}
		out := make([]nameCandidate, 0, len(hypervisors))
		for _, h := range hypervisors {
			out = append(out, nameCandidate{ID: h.HypervisorID, Name: h.DisplayName, Kind: "hypervisor", Detail: h.State})
		}
		return nameCacheEntry{candidates: out, truncated: truncated}, nil
	}
	return nameCacheEntry{}, fmt.Errorf("unknown resolution kind: %s", kind)
}

// ensureCandidates returns the cached list for kind, fetching if stale.
// fromCache reports whether the entry was served from cache (and may
// therefore be up to nameResolverTTL old).
func ensureCandidates(ctx context.Context, kind string) (entry nameCacheEntry, fromCache bool, err error) {
	if e, ok := nameCacheGet(kind); ok {
		return e, true, nil
	}
	entry, err = fetchCandidates(ctx, kind)
	if err != nil {
		return nameCacheEntry{}, false, err
	}
	nameCachePut(kind, entry)
	return entry, false, nil
}

// Match tiers, best first.
const (
	nameMatchExact     = "exact"
	nameMatchPrefix    = "prefix"
	nameMatchSubstring = "substring"
	nameMatchID        = "id"
)

// matchByName applies the deterministic 3-tier matching: exact > prefix
// > substring, returning the highest-quality non-empty tier.
func matchByName(candidates []nameCandidate, hint string) []nameCandidate {
	matches, _ := matchByNameTier(candidates, hint)
	return matches
}

// matchByNameTier is matchByName plus the tier the matches came from.
// Every candidate is scanned before a tier is chosen, so ranking is over
// the full candidate set rather than first-come.
func matchByNameTier(candidates []nameCandidate, hint string) ([]nameCandidate, string) {
	needle := strings.ToLower(strings.TrimSpace(hint))
	if needle == "" {
		return nil, ""
	}

	exact := []nameCandidate{}
	prefix := []nameCandidate{}
	substr := []nameCandidate{}
	seen := map[string]map[string]bool{nameMatchExact: {}, nameMatchPrefix: {}, nameMatchSubstring: {}}
	addOnce := func(slice []nameCandidate, tier string, c nameCandidate) []nameCandidate {
		if seen[tier][c.ID] {
			return slice
		}
		seen[tier][c.ID] = true
		return append(slice, c)
	}

	for _, c := range candidates {
		name := strings.ToLower(c.Name)
		switch {
		case name == needle:
			exact = addOnce(exact, nameMatchExact, c)
		case strings.HasPrefix(name, needle):
			prefix = addOnce(prefix, nameMatchPrefix, c)
		case strings.Contains(name, needle):
			substr = addOnce(substr, nameMatchSubstring, c)
		}
	}

	if len(exact) > 0 {
		return exact, nameMatchExact
	}
	if len(prefix) > 0 {
		return prefix, nameMatchPrefix
	}
	if len(substr) > 0 {
		return substr, nameMatchSubstring
	}
	return nil, ""
}

// ResolutionSpec is attached to a meta-tool's BaseToolConfig (one per
// operation that should auto-resolve a *_id from name_hint). The
// dispatcher consumes it in HandleToolWithOperations.
type ResolutionSpec struct {
	IDKey string // e.g. "agent_id", "device_id", "client_id"
	Kind  string // "agent" | "device" | "client" | "report" | "hypervisor" | SaaS kinds
}

// nameHintPolicy says how strict a resolution must be. Operations that
// change state (anything isReadOperation rejects) only act on an exact
// case-insensitive name match: a prefix/substring hit is returned as a
// confirmation_required payload instead, so "reboot bob" can never reboot
// "bob-old" because it happened to be the only partial match.
type nameHintPolicy struct {
	Operation string
	ExactOnly bool
}

// nameHintPolicyFor derives the policy for (tool, operation).
func nameHintPolicyFor(toolName, operation string) nameHintPolicy {
	return nameHintPolicy{Operation: operation, ExactOnly: !isReadOperation(toolName, operation)}
}

// resolveNameHint resolves with the fuzzy (read) policy. Kept for callers
// and tests that resolve outside the dispatcher.
func resolveNameHint(args map[string]interface{}, spec ResolutionSpec) (hintResp string, err error) {
	return resolveNameHintWithPolicy(args, spec, nameHintPolicy{})
}

// resolveNameHintWithPolicy is the dispatcher-level helper. Behaviour:
//
//   - If args[idKey] is already a non-empty string, return ("", nil)
//     (no resolution attempted - the existing requireString-in-handler
//     path will use that value).
//   - Else if args["name_hint"] is a non-empty string, match it and:
//   - 0 matches  -> hintResp is a JSON payload describing the miss.
//   - 1 match    -> args[idKey] gets the resolved ID written into it and
//     args["_resolution"] records what it resolved to; return ("", nil)
//     so the handler proceeds. Under an ExactOnly policy a single
//     prefix/substring match returns a confirmation_required payload
//     instead.
//   - 2+ matches -> hintResp is a JSON payload describing the candidates.
//   - Else: return ("", nil) - the handler's own missing-id error fires
//     when it does its requireString check.
func resolveNameHintWithPolicy(args map[string]interface{}, spec ResolutionSpec, policy nameHintPolicy) (hintResp string, err error) {
	if cur, ok := args[spec.IDKey].(string); ok && strings.TrimSpace(cur) != "" {
		return "", nil
	}
	hint, _ := args["name_hint"].(string)
	hint = strings.TrimSpace(hint)
	if hint == "" {
		return "", nil
	}

	// If someone passes a literal Slide ID through name_hint (e.g. they
	// copy/paste from the inventory output), accept it.
	if looksLikeSlideID(hint) || (spec.Kind == "report" && reportIDPattern.MatchString(hint)) {
		args[spec.IDKey] = hint
		args["_resolution"] = map[string]interface{}{
			"name_hint": hint,
			"match":     nameMatchID,
			"resolved":  map[string]interface{}{"id": hint, "kind": nameKindBase(spec.Kind)},
		}
		return "", nil
	}

	ctx := requestContextFor(args)
	entry, fromCache, ferr := ensureCandidates(ctx, spec.Kind)
	if ferr != nil {
		return "", fmt.Errorf("name_hint resolution: %w", ferr)
	}
	matches, tier := matchByNameTier(entry.candidates, hint)

	// A cached list can be up to nameResolverTTL old - new agents, devices
	// and clients show up frequently in MSP usage - so refetch once before
	// reporting a miss, or before refusing a state-changing call that only
	// matched partially.
	if fromCache && (len(matches) == 0 || (policy.ExactOnly && tier != nameMatchExact)) {
		nameCacheInvalidate(spec.Kind)
		if fresh, _, refreshErr := ensureCandidates(ctx, spec.Kind); refreshErr == nil {
			entry = fresh
			matches, tier = matchByNameTier(entry.candidates, hint)
		}
	}

	kindLabel := nameKindLabel(spec.Kind)
	payload := func(code string, fields map[string]interface{}) string {
		out := map[string]interface{}{
			"name_hint_error": code,
			"name_hint":       hint,
			"kind":            kindLabel,
		}
		for k, v := range fields {
			out[k] = v
		}
		if entry.truncated {
			out["candidates_truncated"] = true
			out["candidates_note"] = fmt.Sprintf(
				"Only the first %d %ss were searched; pass the explicit %s if the one you want is not listed.",
				nameResolverMaxCandidates, kindLabel, spec.IDKey)
		}
		b, _ := json.MarshalIndent(out, "", "  ")
		return string(b)
	}

	switch {
	case len(matches) == 0:
		return payload("no_match", map[string]interface{}{
			"suggestion": fmt.Sprintf(
				"No %s matched %q. Call %s to see the full list, then re-call with the explicit %s.",
				kindLabel, hint, nameKindListCall(spec.Kind), spec.IDKey),
		}), nil
	case len(matches) == 1 && policy.ExactOnly && tier != nameMatchExact:
		m := matches[0]
		return payload("confirmation_required", map[string]interface{}{
			"operation":  policy.Operation,
			"match":      tier,
			"candidates": matches,
			"suggestion": fmt.Sprintf(
				"`%s` changes Slide state, so name_hint must match a %s name exactly (case-insensitive) before the server acts on it. "+
					"%q only partially matched %q. Confirm with the user that this is the intended %s, then re-call with %s=%s.",
				policy.Operation, kindLabel, hint, m.Name, kindLabel, spec.IDKey, m.ID),
		}), nil
	case len(matches) == 1:
		m := matches[0]
		args[spec.IDKey] = m.ID
		// Stash the resolution; the dispatcher surfaces it as `_resolved`
		// on the response so the model can tell the user what was used.
		resolution := map[string]interface{}{
			"name_hint": hint,
			"match":     tier,
			"resolved": map[string]interface{}{
				"id":     m.ID,
				"name":   m.Name,
				"kind":   m.Kind,
				"detail": m.Detail,
			},
		}
		if entry.truncated && tier != nameMatchExact {
			resolution["warning"] = fmt.Sprintf(
				"Only the first %d %ss were searched; an exact match beyond that cap would not have been seen.",
				nameResolverMaxCandidates, kindLabel)
		}
		args["_resolution"] = resolution
		return "", nil
	default:
		// Trim ambiguous candidate list to 10 to avoid context blowups.
		shown := matches
		if len(shown) > 10 {
			shown = shown[:10]
		}
		return payload("ambiguous", map[string]interface{}{
			"match":      tier,
			"candidates": shown,
			"hint": fmt.Sprintf(
				"%d %ss matched %q (showing up to 10). Ask the user to pick one, then re-call with %s=<id from candidates>.",
				len(matches), kindLabel, hint, spec.IDKey),
		}), nil
	}
}

// nameKindBase strips the "@<tenant_id>" cache scope from a SaaS kind.
func nameKindBase(kind string) string {
	base, _, _ := strings.Cut(kind, "@")
	return base
}

// nameKindLabel is the user-facing name of a resolution kind. Appliance
// kinds are unchanged; SaaS kinds drop their "@<tenant_id>" cache scope.
func nameKindLabel(kind string) string {
	switch {
	case kind == saasKindTenant:
		return "SaaS tenant"
	case strings.HasPrefix(kind, saasKindResource):
		return "SaaS resource"
	}
	return kind
}

// nameKindListCall is the tool call that lists every candidate of a kind.
func nameKindListCall(kind string) string {
	switch {
	case kind == saasKindTenant:
		return "slide_saas operation=list_tenants"
	case strings.HasPrefix(kind, saasKindResource):
		return fmt.Sprintf("slide_saas operation=list_resources (name matching scans at most %d resources; pass tenant_id to narrow)", saasResolverMaxPages*50)
	case kind == "report":
		return "slide_clients operation=list_reports"
	case kind == "hypervisor":
		return "slide_agents operation=list_hypervisors"
	}
	return "slide_overview operation=inventory"
}
