package main

// Central validation for model-supplied IDs. Handlers interpolate *_id
// arguments into URL paths and query strings (~70 Sprintf sites), so the
// dispatcher rejects anything that is not a plain ID before any handler
// runs, and the request layer refuses endpoints that could traverse to a
// different route. This keeps a single choke point instead of escaping at
// every call site.

import (
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
)

// idValuePattern is the allowlist for any model-supplied value placed in a
// URL path segment or an ID query filter. It is the union of the ID shapes
// in docs/openapi.json (Slide API v1.53.0):
//
//   - every *ID schema is `<prefix>_<[a-z0-9]>`: a_0123456789ab, act_..., net_012345
//     (6 chars), ipsec_..., SaaS tnt_/res_/app_/av_/snp_/job_, rst_ + 24 chars,
//     rep_, hv_, wgp_, pfw_, ape_, ...;
//   - billing document IDs are mixed case (in_AbCdEfGhIjKlMn, cn_..., qt_...);
//   - the hypervisor VM ID (VMID) is a UUID: 564d7dc3-0dda-1234-5678-9abcdef01234;
//   - RoleID is r_account_owner, ReportTemplateID is slide_bcdr, VLAN IDs are
//     vlan_012345, and alert types match ^[a-z0-9_]+$ (max 64).
//
// Nothing in that union needs '/', '?', '#', '&', '%', '.', whitespace or
// control characters, so all of them are rejected.
var idValuePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)

// pathParamArgKeys lists arguments that end up in a URL path but whose key
// does not end in `_id`.
var pathParamArgKeys = map[string]bool{
	"alert_type": true,
}

// emptyAllowedIDKeys are ID arguments for which "" is meaningful:
// ClientIDOrEmpty in the spec, where an empty client_id unassigns the
// agent/device/network from its client.
var emptyAllowedIDKeys = map[string]bool{
	"client_id": true,
}

func isIDArgKey(key string) bool {
	return strings.HasSuffix(key, "_id") || pathParamArgKeys[key]
}

// validateIDArgs checks every top-level string argument that is an ID or a
// path parameter. Non-string values are left to the handler's own type
// checks. allowEmpty skips the empty-value check (used before name_hint
// resolution, which treats an empty *_id as absent and fills it in).
func validateIDArgs(args map[string]interface{}, allowEmpty bool) error {
	keys := make([]string, 0, len(args))
	for k := range args {
		if isIDArgKey(k) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		s, ok := args[k].(string)
		if !ok || (allowEmpty && s == "") {
			continue
		}
		if err := validateIDValue(k, s); err != nil {
			return err
		}
	}
	return nil
}

// validateIDValue checks one ID-like value.
func validateIDValue(key, value string) error {
	if value == "" {
		if emptyAllowedIDKeys[key] {
			return nil
		}
		return fmt.Errorf("%s must not be empty: omit it, or pass the ID exactly as a list/get call returned it (or use name_hint where supported)", key)
	}
	if !idValuePattern.MatchString(value) {
		shown := value
		if len(shown) > 64 {
			shown = shown[:64] + "..."
		}
		return fmt.Errorf("%s %q is not a valid Slide ID: IDs contain only letters, digits, '_' and '-' (for example a_0123456789ab); pass the ID exactly as a list/get call returned it, or use name_hint where supported", key, shown)
	}
	return nil
}

// validateEndpointPath is the request-layer backstop: the path part of an
// endpoint (before '?') must be absolute and free of dot-segments, empty
// segments ("//"), backslashes, fragments and control characters, raw or
// percent-encoded, so no argument can redirect a request to another route.
func validateEndpointPath(endpoint string) error {
	path := endpoint
	if i := strings.IndexByte(path, '?'); i >= 0 {
		path = path[:i]
	}
	if !strings.HasPrefix(path, "/") {
		return fmt.Errorf("refusing Slide API request: endpoint %q must start with '/'", endpoint)
	}
	decoded, err := url.PathUnescape(path)
	if err != nil {
		return fmt.Errorf("refusing Slide API request: endpoint %q has invalid percent-encoding", endpoint)
	}
	for _, p := range []string{path, decoded} {
		for _, r := range p {
			if r < 0x20 || r == 0x7f {
				return fmt.Errorf("refusing Slide API request: endpoint %q contains a control character", endpoint)
			}
		}
		if strings.ContainsAny(p, `\#`) {
			return fmt.Errorf("refusing Slide API request: endpoint %q contains '\\' or '#'", endpoint)
		}
		if strings.Contains(p, "//") {
			return fmt.Errorf("refusing Slide API request: endpoint %q contains an empty path segment", endpoint)
		}
		for _, seg := range strings.Split(p, "/") {
			if seg == "." || seg == ".." {
				return fmt.Errorf("refusing Slide API request: endpoint %q contains a dot-segment", endpoint)
			}
		}
	}
	return nil
}
