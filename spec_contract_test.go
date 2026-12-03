package main

// Spec contract test: every tool operation is driven end-to-end through the
// real MCP server (input-schema validation, dispatcher, handler, output-schema
// validation) against an httptest fake of the Slide API that answers with
// responses synthesised from docs/openapi.json. Every HTTP request the server
// makes is checked against the spec:
//
//   (a) method + path match a spec route (path params match the spec's ID
//       patterns, so an ID of the wrong kind in a path is caught too);
//   (c) every query parameter is declared for that route, with enum/maximum
//       respected; JSON body fields are declared, with enums respected;
//   (d) every successful response of a tool that declares an outputSchema is
//       a JSON object (structuredContent present).
//
// (b) - tool input-schema enums are subsets of the spec enums they feed - is
// TestSpecContractInputEnums. LLM-facing text (descriptions, instructions,
// hints, prompts, response metadata) may only reference real tools,
// operations, parameters and spec ID prefixes: TestSpecContractTextReferences.
//
// specContractTable must have an entry for every operation in every tool's
// `operation` enum; adding an operation without one fails the test.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// ---------------------------------------------------------------------------
// OpenAPI model
// ---------------------------------------------------------------------------

type specRoute struct {
	Method   string
	Template string
	re       *regexp.Regexp
	names    []string // path param names in order
	literals int
	op       map[string]interface{}
	path     map[string]map[string]interface{} // path param -> resolved schema
	query    map[string]map[string]interface{} // query param -> resolved schema
	body     map[string]interface{}            // resolved JSON request body schema (nil when none)
}

func (r *specRoute) key() string { return r.Method + " " + r.Template }

type specDoc struct {
	root   map[string]interface{}
	routes []*specRoute
	byKey  map[string]*specRoute
}

var (
	specOnce   sync.Once
	specLoaded *specDoc
	specErr    error
)

func loadSpec(t *testing.T) *specDoc {
	t.Helper()
	specOnce.Do(func() {
		raw, err := os.ReadFile("docs/openapi.json")
		if err != nil {
			specErr = err
			return
		}
		var root map[string]interface{}
		if err := json.Unmarshal(raw, &root); err != nil {
			specErr = err
			return
		}
		doc := &specDoc{root: root, byKey: map[string]*specRoute{}}
		paths, _ := root["paths"].(map[string]interface{})
		for tmpl, rawItem := range paths {
			item, _ := rawItem.(map[string]interface{})
			shared, _ := item["parameters"].([]interface{})
			for method, rawOp := range item {
				m := strings.ToUpper(method)
				switch m {
				case "GET", "POST", "PUT", "PATCH", "DELETE":
				default:
					continue
				}
				op, _ := rawOp.(map[string]interface{})
				r := &specRoute{Method: m, Template: tmpl, op: op,
					path: map[string]map[string]interface{}{}, query: map[string]map[string]interface{}{}}
				pattern := "^"
				for _, seg := range strings.Split(strings.TrimPrefix(tmpl, "/"), "/") {
					if strings.HasPrefix(seg, "{") && strings.HasSuffix(seg, "}") {
						pattern += "/([^/]+)"
						r.names = append(r.names, strings.Trim(seg, "{}"))
					} else {
						pattern += "/" + regexp.QuoteMeta(seg)
						r.literals++
					}
				}
				r.re = regexp.MustCompile(pattern + "$")
				params, _ := op["parameters"].([]interface{})
				for _, p := range append(append([]interface{}{}, shared...), params...) {
					pm, _ := doc.resolve(p).(map[string]interface{})
					name, _ := pm["name"].(string)
					schema, _ := doc.resolve(pm["schema"]).(map[string]interface{})
					switch pm["in"] {
					case "path":
						r.path[name] = schema
					case "query":
						r.query[name] = schema
					}
				}
				if rb, ok := doc.resolve(op["requestBody"]).(map[string]interface{}); ok {
					if content, ok := rb["content"].(map[string]interface{}); ok {
						if js, ok := content["application/json"].(map[string]interface{}); ok {
							r.body, _ = doc.resolve(js["schema"]).(map[string]interface{})
						}
					}
				}
				doc.routes = append(doc.routes, r)
				doc.byKey[r.key()] = r
			}
		}
		specLoaded = doc
	})
	if specErr != nil {
		t.Fatalf("load docs/openapi.json: %v", specErr)
	}
	return specLoaded
}

// resolve follows a local "$ref" chain.
func (d *specDoc) resolve(v interface{}) interface{} {
	for i := 0; i < 16; i++ {
		m, ok := v.(map[string]interface{})
		if !ok {
			return v
		}
		ref, ok := m["$ref"].(string)
		if !ok {
			return v
		}
		var cur interface{} = d.root
		for _, part := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
			cm, _ := cur.(map[string]interface{})
			cur = cm[part]
		}
		v = cur
	}
	return v
}

// flatten merges allOf members (and the first oneOf/anyOf member) into one
// schema view: properties, required, enum, items, pattern.
func (d *specDoc) flatten(v interface{}) map[string]interface{} {
	s, _ := d.resolve(v).(map[string]interface{})
	if s == nil {
		return map[string]interface{}{}
	}
	out := map[string]interface{}{}
	for k, val := range s {
		if k != "allOf" {
			out[k] = val
		}
	}
	props := map[string]interface{}{}
	if p, ok := s["properties"].(map[string]interface{}); ok {
		for k, val := range p {
			props[k] = val
		}
	}
	if all, ok := s["allOf"].([]interface{}); ok {
		for _, member := range all {
			fm := d.flatten(member)
			for k, val := range fm {
				if k == "properties" {
					for pk, pv := range val.(map[string]interface{}) {
						props[pk] = pv
					}
					continue
				}
				if _, exists := out[k]; !exists {
					out[k] = val
				}
			}
		}
	}
	if len(props) > 0 {
		out["properties"] = props
	}
	return out
}

// match finds the route for a concrete request path, preferring the route
// with the most literal segments (/v1/hypervisor/capable-agents beats
// /v1/hypervisor/{hypervisor_id}).
func (d *specDoc) match(method, path string) (*specRoute, []string) {
	var best *specRoute
	var bestVals []string
	for _, r := range d.routes {
		if r.Method != method {
			continue
		}
		m := r.re.FindStringSubmatch(path)
		if m == nil {
			continue
		}
		if best == nil || r.literals > best.literals {
			best, bestVals = r, m[1:]
		}
	}
	return best, bestVals
}

func specEnumStrings(schema map[string]interface{}) []string {
	if schema == nil {
		return nil
	}
	raw, ok := schema["enum"].([]interface{})
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, v := range raw {
		out = append(out, fmt.Sprint(v))
	}
	return out
}

// ---------------------------------------------------------------------------
// Response synthesis
// ---------------------------------------------------------------------------

// example builds a plausible value for schema, preferring spec examples.
// Pagination cursors are dropped so paginating handlers terminate.
func (d *specDoc) example(v interface{}, depth int) interface{} {
	s := d.flatten(v)
	if depth > 10 {
		return nil
	}
	if one, ok := s["oneOf"].([]interface{}); ok && len(one) > 0 {
		return d.example(one[0], depth+1)
	}
	if one, ok := s["anyOf"].([]interface{}); ok && len(one) > 0 {
		return d.example(one[0], depth+1)
	}
	typ, _ := s["type"].(string)
	if props, ok := s["properties"].(map[string]interface{}); ok || typ == "object" {
		out := map[string]interface{}{}
		for name, ps := range props {
			if name == "next_offset" || name == "next_cursor" {
				continue
			}
			out[name] = d.example(ps, depth+1)
		}
		return out
	}
	if typ == "array" {
		item := d.example(s["items"], depth+1)
		if item == nil {
			return []interface{}{}
		}
		return []interface{}{item}
	}
	if ex, ok := s["example"]; ok && specExampleMatchesType(ex, typ) {
		return ex
	}
	if e, ok := s["enum"].([]interface{}); ok && len(e) > 0 {
		return e[0]
	}
	switch typ {
	case "string":
		if s["format"] == "date-time" {
			return "2026-01-02T03:04:05Z"
		}
		return "example"
	case "integer", "number":
		if m, ok := s["minimum"].(float64); ok {
			return m
		}
		return 1
	case "boolean":
		return true
	}
	return nil
}

// specExampleMatchesType guards against spec examples whose JSON type
// disagrees with the declared type (e.g. an object of named examples).
func specExampleMatchesType(ex interface{}, typ string) bool {
	switch ex.(type) {
	case string:
		return typ == "" || typ == "string"
	case float64:
		return typ == "" || typ == "integer" || typ == "number"
	case bool:
		return typ == "" || typ == "boolean"
	case nil:
		return false
	}
	return typ == ""
}

// ---------------------------------------------------------------------------
// Fake Slide API
// ---------------------------------------------------------------------------

type specRecorded struct {
	Method string
	Path   string
	Query  url.Values
	Route  string // "METHOD /template" or "" when unmatched
}

type specFakeAPI struct {
	t          *testing.T
	doc        *specDoc
	mu         sync.Mutex
	reqs       []specRecorded
	violations []string
	egress     []string
}

func (f *specFakeAPI) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqs, f.violations, f.egress = nil, nil, nil
}

func (f *specFakeAPI) snapshot() ([]specRecorded, []string, []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]specRecorded(nil), f.reqs...), append([]string(nil), f.violations...), append([]string(nil), f.egress...)
}

// specKnownViolations are spec violations owned by a parallel fix branch.
// A matching violation is logged instead of failing; when the fix merges the
// entry stops matching and TestSpecContractOperations reports it as stale,
// so delete it then.
var specKnownViolations = map[string]string{}

func (f *specFakeAPI) violate(format string, args ...interface{}) {
	msg := fmt.Sprintf(format, args...)
	for known, owner := range specKnownViolations {
		if strings.Contains(msg, known) {
			specKnownHit.Store(known, true)
			f.t.Logf("known spec violation (%s): %s", owner, msg)
			return
		}
	}
	f.violations = append(f.violations, msg)
}

var specKnownHit sync.Map

func (f *specFakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()
	rec := specRecorded{Method: r.Method, Path: r.URL.Path, Query: r.URL.Query()}
	desc := r.Method + " " + r.URL.RequestURI()

	// debug's reachability probe hits the API root; it is not an API call.
	if r.Method == http.MethodGet && r.URL.Path == "/" {
		rec.Route = "GET /"
		f.reqs = append(f.reqs, rec)
		w.WriteHeader(http.StatusOK)
		return
	}

	route, vals := f.doc.match(r.Method, r.URL.Path)
	if route == nil {
		f.violate("%s: no route in docs/openapi.json", desc)
		f.reqs = append(f.reqs, rec)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"codes":["err_endpoint_not_found"],"message":"not found"}`)
		return
	}
	rec.Route = route.key()
	f.reqs = append(f.reqs, rec)

	for i, name := range route.names {
		schema := f.doc.flatten(route.path[name])
		if p, ok := schema["pattern"].(string); ok {
			val, _ := url.PathUnescape(vals[i])
			if !regexp.MustCompile(p).MatchString(val) {
				f.violate("%s: path param %s=%q does not match spec pattern %s", desc, name, val, p)
			}
		}
	}
	for key, values := range r.URL.Query() {
		schema, ok := route.query[key]
		if !ok {
			f.violate("%s: query param %q is not declared for %s", desc, key, route.key())
			continue
		}
		fs := f.doc.flatten(schema)
		allowed := specEnumStrings(fs)
		if allowed == nil && fs["type"] == "array" {
			allowed = specEnumStrings(f.doc.flatten(fs["items"]))
		}
		for _, v := range values {
			if allowed != nil && !contains(allowed, v) {
				f.violate("%s: query %s=%q not in spec enum %v", desc, key, v, allowed)
			}
			if max, ok := fs["maximum"].(float64); ok {
				if n, err := strconv.ParseFloat(v, 64); err == nil && n > max {
					f.violate("%s: query %s=%s exceeds spec maximum %v", desc, key, v, max)
				}
			}
		}
	}
	if len(bytes.TrimSpace(raw)) > 0 {
		if route.body == nil {
			f.violate("%s: sends a request body but the spec declares none", desc)
		} else {
			var body interface{}
			if err := json.Unmarshal(raw, &body); err != nil {
				f.violate("%s: request body is not JSON: %v", desc, err)
			} else {
				for _, problem := range f.doc.checkValue("body", route.body, body, 0) {
					f.violate("%s: %s", desc, problem)
				}
			}
		}
	}

	f.respond(w, route)
}

// checkValue reports undeclared object keys and out-of-enum values.
func (d *specDoc) checkValue(path string, schema interface{}, value interface{}, depth int) []string {
	s := d.flatten(schema)
	if depth > 8 || value == nil {
		return nil
	}
	for _, key := range []string{"oneOf", "anyOf"} {
		if branches, ok := s[key].([]interface{}); ok && len(branches) > 0 {
			var first []string
			for i, b := range branches {
				problems := d.checkValue(path, b, value, depth+1)
				if len(problems) == 0 {
					return nil
				}
				if i == 0 {
					first = problems
				}
			}
			return first
		}
	}
	var problems []string
	if allowed := specEnumStrings(s); allowed != nil {
		switch value.(type) {
		case string, float64, bool:
			if !contains(allowed, fmt.Sprint(value)) {
				problems = append(problems, fmt.Sprintf("%s=%v not in spec enum %v", path, value, allowed))
			}
		}
	}
	switch v := value.(type) {
	case map[string]interface{}:
		props, _ := s["properties"].(map[string]interface{})
		_, open := s["additionalProperties"]
		for k, child := range v {
			ps, ok := props[k]
			if !ok {
				if props != nil && !open {
					problems = append(problems, fmt.Sprintf("%s.%s is not declared in the spec request schema", path, k))
				}
				continue
			}
			problems = append(problems, d.checkValue(path+"."+k, ps, child, depth+1)...)
		}
	case []interface{}:
		for _, child := range v {
			problems = append(problems, d.checkValue(path+"[]", s["items"], child, depth+1)...)
		}
	}
	return problems
}

func (f *specFakeAPI) respond(w http.ResponseWriter, route *specRoute) {
	responses, _ := route.op["responses"].(map[string]interface{})
	codes := make([]string, 0, len(responses))
	for code := range responses {
		if strings.HasPrefix(code, "2") {
			codes = append(codes, code)
		}
	}
	sort.Strings(codes)
	if len(codes) == 0 {
		w.WriteHeader(http.StatusOK)
		return
	}
	status, _ := strconv.Atoi(codes[0])
	resp, _ := f.doc.resolve(responses[codes[0]]).(map[string]interface{})
	content, _ := resp["content"].(map[string]interface{})
	if js, ok := content["application/json"].(map[string]interface{}); ok {
		body, _ := json.Marshal(f.doc.example(js["schema"], 0))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write(body)
		return
	}
	for ct := range content {
		w.Header().Set("Content-Type", ct)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, "%PDF-1.4\n%%EOF\n")
		return
	}
	w.WriteHeader(status)
}

// specEgressTransport sends requests for the fake API host to the fake and
// refuses (and records) everything else, so no test traffic leaves the box.
type specEgressTransport struct {
	host  string
	inner http.RoundTripper
	fake  *specFakeAPI
}

func (e *specEgressTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host == e.host {
		return e.inner.RoundTrip(r)
	}
	e.fake.mu.Lock()
	e.fake.egress = append(e.fake.egress, r.Method+" "+r.URL.Scheme+"://"+r.URL.Host+r.URL.Path)
	e.fake.mu.Unlock()
	return nil, fmt.Errorf("spec contract test: blocked egress to %s", r.URL.Host)
}

func newSpecFakeAPI(t *testing.T, mode string) *specFakeAPI {
	t.Helper()
	doc := loadSpec(t)
	fake := &specFakeAPI{t: t, doc: doc}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	setupTestEnv(t, mode)
	useTestHTTPServer(t, srv)
	u, _ := url.Parse(srv.URL)
	httpClient = &http.Client{Transport: &specEgressTransport{host: u.Host, inner: srv.Client().Transport, fake: fake}}
	t.Setenv(downloadDirEnv, t.TempDir())
	resetSpecCaches()
	t.Cleanup(resetSpecCaches)
	return fake
}

func resetSpecCaches() {
	resetNameCache()
	clientCache.Lock()
	clientCache.clients = make(map[string]Client)
	clientCache.lastUpdate = clientCache.lastUpdate.AddDate(-100, 0, 0)
	clientCache.Unlock()
}

// ---------------------------------------------------------------------------
// Synthetic arguments
// ---------------------------------------------------------------------------

// specIDExamples maps an *_id argument to a valid-looking ID of its kind,
// derived from the spec's path/query parameter schemas. SaaS routes reuse
// names (backup_id, snapshot_id) with a different ID space, so they are
// collected separately.
func (d *specDoc) idExamples() (generic, saas map[string]string) {
	generic, saas = map[string]string{}, map[string]string{}
	for _, r := range d.routes {
		target := generic
		if strings.HasPrefix(r.Template, "/v1/saas/") {
			target = saas
		}
		collect := func(name string, schema map[string]interface{}) {
			if !strings.HasSuffix(name, "_id") {
				return
			}
			fs := d.flatten(schema)
			if ex, ok := fs["example"].(string); ok && ex != "" {
				if _, exists := target[name]; !exists {
					target[name] = ex
				}
			}
		}
		for name, s := range r.path {
			collect(name, s)
		}
		for name, s := range r.query {
			collect(name, s)
		}
	}
	return generic, saas
}

// specArgOverrides supplies semantically valid values where a generic
// placeholder would be rejected by a handler's own validation. Keys are
// "tool.property" or bare "property".
var specArgOverrides = map[string]interface{}{
	"name_hint":            "zz-spec-contract-no-match",
	"paused_until":         "2030-01-01T00:00:00Z",
	"expires_at":           "2030-01-01T00:00:00Z",
	"created_after":        "2026-01-01T00:00:00Z",
	"created_before":       "2026-02-01T00:00:00Z",
	"paired_before":        "2026-02-01T00:00:00Z",
	"paired_after":         "2026-01-01T00:00:00Z",
	"audit_time_before":    "2026-02-01T00:00:00Z",
	"audit_time_after":     "2026-01-01T00:00:00Z",
	"snapshot_after":       "2026-01-01T00:00:00Z",
	"snapshot_before":      "2026-02-01T00:00:00Z",
	"timezone":             "America/New_York",
	"time_zone":            "America/New_York",
	"router_prefix":        "192.168.1.1/24",
	"wg_prefix":            "192.168.178.1/24",
	"dhcp_range_start":     "192.168.1.100",
	"dhcp_range_end":       "192.168.1.200",
	"nameservers":          []interface{}{"1.1.1.1"},
	"remote_addrs":         []interface{}{"203.0.113.10"},
	"remote_networks":      []interface{}{"10.10.0.0/24"},
	"nfs_clients":          []interface{}{"10.0.0.0/24"},
	"alert_emails":         []interface{}{"ops@example.com"},
	"recipients":           []interface{}{"ops@example.com"},
	"dest":                 "10.0.0.5:3389",
	"network_address":      "192.168.1.10/24",
	"network_gateway":      "192.168.1.1",
	"ip_address":           "192.168.20.10/24",
	"gateway":              "192.168.20.1",
	"dns_server_primary":   "1.1.1.1",
	"dns_server_secondary": "8.8.8.8",
	"path":                 `C:\Users\bob\Documents\Q4-budget.xlsx`,
	"browse_path":          "/C:/Users",
	"source_file_path":     "C/Users/bob/Documents/Q4-budget.xlsx",
	"destination_folder":   `C:\SlideRestore`,
	"nas_unc_path":         `\\nas01\finance`,
	"send_time":            "09:00",
	"backup_schedule":      "0 9,12,15,18 * * 1,2,3,4,5",
	"slide_agents.days":    []interface{}{1, 2, 3},
	"vm_id":                "564d7dc3-0dda-1234-5678-9abcdef01234",
	"vlan_id":              "vlan_0123456789ab",
	"invoice_id":           "inv_0001",
	"credit_memo_id":       "cm_0001",
	"quote_id":             "qt_0001",
	"alert_type":           "agent_backup_failed",
	"network_source":       "net_012345",
	"bridge_device_id":     "d_0123456789ab",
	"fields":               nil, // projection would hide what we check
	"format":               nil,
	"slide_files.state":    "canceled",
	"memory_in_mb":         8192,
	"memory_mb":            8192,
}

// specContractOp is one row of the coverage table.
type specContractOp struct {
	// Routes the minimal call must hit ("METHOD /template").
	Routes []string
	// NoHTTP explains why the operation makes no Slide API call.
	NoHTTP string
	// Args are merged over the generated minimal arguments (nil deletes).
	Args map[string]interface{}
	// MaxArgs are merged over the generated maximal arguments.
	MaxArgs map[string]interface{}
	// Egress lists the only external hosts this op may try (blocked by
	// the test transport). Remove once the op stops contacting them.
	Egress []string
}

// specSchemaRequirements collects the fields an operation requires
// (required lists plus the first non-name_hint member of each anyOf).
func specSchemaRequirements(schema map[string]interface{}, op string, current map[string]interface{}) (required []string, anyOf [][]string) {
	conds, _ := schema["allOf"].([]interface{})
	for _, raw := range conds {
		c, _ := raw.(map[string]interface{})
		ifc, _ := c["if"].(map[string]interface{})
		ifProps, _ := ifc["properties"].(map[string]interface{})
		opConst, _ := ifProps["operation"].(map[string]interface{})
		if opConst["const"] != op && !contains(specStrings(opConst["enum"]), op) {
			continue
		}
		applies := true
		for k, v := range ifProps {
			if k == "operation" {
				continue
			}
			want, _ := v.(map[string]interface{})
			if got, ok := current[k]; ok && got != want["const"] {
				applies = false
			}
		}
		if !applies {
			continue
		}
		var walk func(interface{})
		walk = func(node interface{}) {
			m, _ := node.(map[string]interface{})
			if r, ok := m["required"].([]interface{}); ok {
				for _, f := range r {
					required = append(required, f.(string))
				}
			}
			if alts, ok := m["anyOf"].([]interface{}); ok {
				var group []string
				for _, alt := range alts {
					am, _ := alt.(map[string]interface{})
					for _, f := range am["required"].([]interface{}) {
						group = append(group, f.(string))
					}
				}
				anyOf = append(anyOf, group)
			}
			if all, ok := m["allOf"].([]interface{}); ok {
				for _, sub := range all {
					walk(sub)
				}
			}
		}
		walk(c["then"])
	}
	return required, anyOf
}

type specArgGen struct {
	tool    string
	props   map[string]interface{}
	generic map[string]string
	saas    map[string]string
}

func (g *specArgGen) value(prop string) (interface{}, bool) {
	if v, ok := specArgOverrides[g.tool+"."+prop]; ok {
		return v, v != nil
	}
	if v, ok := specArgOverrides[prop]; ok {
		return v, v != nil
	}
	ps, _ := g.props[prop].(map[string]interface{})
	return g.fromSchema(prop, ps), true
}

func (g *specArgGen) id(prop string) string {
	key := strings.TrimSuffix(prop, "s") // application_ids -> application_id
	switch key {
	case "target_resource_id":
		key = "resource_id"
	case "anchor_asset_version_id", "parent_asset_version_id":
		key = "asset_version_id"
	}
	if g.tool == "slide_saas" {
		if v, ok := g.saas[key]; ok {
			return v
		}
	}
	if v, ok := g.generic[key]; ok {
		return v
	}
	return "x_0123456789ab"
}

func (g *specArgGen) fromSchema(prop string, ps map[string]interface{}) interface{} {
	if e, ok := ps["enum"]; ok {
		rv := specFirst(e)
		if rv != nil {
			return rv
		}
	}
	switch ps["type"] {
	case "string":
		if strings.HasSuffix(prop, "_id") {
			return g.id(prop)
		}
		return "spec-" + strings.ReplaceAll(prop, "_", "-")
	case "number", "integer":
		if m, ok := ps["minimum"]; ok {
			n, _ := specToFloat(m)
			if n > 0 {
				return n
			}
		}
		if m, ok := ps["maximum"]; ok {
			n, _ := specToFloat(m)
			if n < 1 {
				return n
			}
		}
		return 1
	case "boolean":
		return true
	case "array":
		items, _ := ps["items"].(map[string]interface{})
		if strings.HasSuffix(prop, "_ids") {
			return []interface{}{g.id(prop)}
		}
		if items["type"] == "object" {
			obj := map[string]interface{}{}
			iprops, _ := items["properties"].(map[string]interface{})
			for _, r := range specStrings(items["required"]) {
				sub := &specArgGen{tool: g.tool, props: iprops, generic: g.generic, saas: g.saas}
				v, ok := sub.value(r)
				if ok {
					obj[r] = v
				}
			}
			return []interface{}{obj}
		}
		return []interface{}{g.fromSchema(strings.TrimSuffix(prop, "s"), items)}
	}
	return "spec-value"
}

func specFirst(v interface{}) interface{} {
	switch e := v.(type) {
	case []string:
		if len(e) > 0 {
			return e[0]
		}
	case []int:
		if len(e) > 0 {
			return e[0]
		}
	case []interface{}:
		if len(e) > 0 {
			return e[0]
		}
	}
	return nil
}

func specToFloat(v interface{}) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	}
	return 0, false
}

func specStrings(v interface{}) []string {
	switch s := v.(type) {
	case []string:
		return s
	case []interface{}:
		out := make([]string, 0, len(s))
		for _, x := range s {
			out = append(out, fmt.Sprint(x))
		}
		return out
	}
	return nil
}

// toolSchemaJSON returns the tool's input schema round-tripped through JSON
// (so []string enums become []interface{}).
func toolSchemaJSON(t *testing.T, info ToolInfo) map[string]interface{} {
	t.Helper()
	raw, err := json.Marshal(info.InputSchema)
	if err != nil {
		t.Fatalf("%s schema: %v", info.Name, err)
	}
	var out map[string]interface{}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("%s schema: %v", info.Name, err)
	}
	return out
}

// specOpArgs builds minimal (required-only) or maximal (every declared
// property) arguments for tool/op. useHint resolves IDs through name_hint.
func specOpArgs(t *testing.T, doc *specDoc, info ToolInfo, op string, maximal, useHint bool) (map[string]interface{}, bool) {
	schema := toolSchemaJSON(t, info)
	props, _ := schema["properties"].(map[string]interface{})
	generic, saas := doc.idExamples()
	gen := &specArgGen{tool: info.Name, props: props, generic: generic, saas: saas}
	args := map[string]interface{}{}
	if op != "" {
		args["operation"] = op
	}
	usedHint := false
	if maximal {
		for prop := range props {
			if prop == "operation" || prop == "name_hint" {
				continue
			}
			if v, ok := gen.value(prop); ok {
				args[prop] = v
			}
		}
	}
	required, anyOf := specSchemaRequirements(schema, op, args)
	for _, group := range anyOf {
		pick := ""
		for _, f := range group {
			if f == "name_hint" {
				if useHint {
					pick = f
					break
				}
				continue
			}
			if pick == "" {
				pick = f
			}
		}
		if pick == "" {
			pick = group[0]
		}
		if pick == "name_hint" {
			usedHint = true
			for _, f := range group {
				delete(args, f)
			}
		}
		required = append(required, pick)
	}
	for _, prop := range required {
		if _, ok := args[prop]; ok {
			continue
		}
		if v, ok := gen.value(prop); ok {
			args[prop] = v
		}
	}
	// A conditional requirement can depend on a value set above.
	required, _ = specSchemaRequirements(schema, op, args)
	for _, prop := range required {
		if _, ok := args[prop]; !ok {
			if v, ok := gen.value(prop); ok {
				args[prop] = v
			}
		}
	}
	return args, usedHint
}

// ---------------------------------------------------------------------------
// The driver
// ---------------------------------------------------------------------------

func specCallTool(t *testing.T, name string, args map[string]interface{}) (text string, isError bool, structured interface{}) {
	t.Helper()
	srv, err := buildMCPServer()
	if err != nil {
		t.Fatalf("buildMCPServer: %v", err)
	}
	req, _ := json.Marshal(map[string]interface{}{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]interface{}{"name": name, "arguments": args},
	})
	resp := marshalRPCResponse(t, srv.HandleMessage(context.Background(), req))
	if e, ok := resp["error"]; ok && e != nil {
		return fmt.Sprintf("JSON-RPC error: %v", e), true, nil
	}
	result := requireObject(t, resp["result"], name+" result")
	content, _ := result["content"].([]interface{})
	for _, c := range content {
		cm, _ := c.(map[string]interface{})
		if s, ok := cm["text"].(string); ok {
			text += s
		}
	}
	isError, _ = result["isError"].(bool)
	return text, isError, result["structuredContent"]
}

func TestSpecContractOperations(t *testing.T) {
	fake := newSpecFakeAPI(t, ToolsFull)
	doc := fake.doc
	dump := os.Getenv("SPEC_CONTRACT_DUMP") != ""

	covered := 0
	var exempt []string
	for _, info := range allToolInfos() {
		ops := operationsFromInfo(t, info)
		if len(ops) == 0 {
			ops = []string{""}
		}
		table := specContractTable[info.Name]
		for _, op := range ops {
			label := info.Name
			if op != "" {
				label += "/" + op
			}
			entry, ok := table[op]
			if !ok {
				t.Errorf("%s has no specContractTable entry: add its expected spec routes (or NoHTTP reason)", label)
			}
			if entry.NoHTTP != "" {
				exempt = append(exempt, label)
			} else {
				covered++
			}

			// Minimal call: required arguments only. Must succeed.
			args, _ := specOpArgs(t, doc, info, op, false, false)
			for k, v := range entry.Args {
				if v == nil {
					delete(args, k)
				} else {
					args[k] = v
				}
			}
			fake.reset()
			text, isErr, structured := specCallTool(t, info.Name, args)
			reqs, violations, egress := fake.snapshot()
			for _, v := range violations {
				t.Errorf("%s: %s", label, v)
			}
			specCheckEgress(t, label, entry, egress)
			if dump {
				routes := make([]string, 0, len(reqs))
				for _, r := range reqs {
					routes = append(routes, r.Route)
				}
				t.Logf("DUMP %s args=%v routes=%v err=%v", label, args, routes, isErr)
			}
			if isErr {
				t.Errorf("%s minimal call failed: %s\nargs=%v", label, specTrim(text), args)
				continue
			}
			if outputSchemaForTool(info.Name) != nil {
				if _, ok := structured.(map[string]interface{}); !ok {
					t.Errorf("%s declares an outputSchema but returned non-JSON-object text (no structuredContent): %s", label, specTrim(text))
				}
			}
			hit := map[string]bool{}
			for _, r := range reqs {
				hit[r.Route] = true
			}
			if entry.NoHTTP != "" {
				for _, r := range reqs {
					if r.Route != "GET /" {
						t.Errorf("%s is marked NoHTTP (%s) but requested %s", label, entry.NoHTTP, r.Route)
					}
				}
			} else if len(reqs) == 0 {
				t.Errorf("%s made no Slide API request; mark it NoHTTP or fix the handler", label)
			}
			for _, want := range entry.Routes {
				if doc.byKey[want] == nil {
					t.Errorf("%s: table route %q is not in docs/openapi.json", label, want)
				}
				if !hit[want] {
					t.Errorf("%s did not call %s (called %v)", label, want, specKeys(hit))
				}
			}

			// Maximal call: every declared property. Handlers may reject
			// combinations, but whatever they send must match the spec.
			if op == "" {
				continue
			}
			margs, _ := specOpArgs(t, doc, info, op, true, false)
			for k, v := range entry.MaxArgs {
				if v == nil {
					delete(margs, k)
				} else {
					margs[k] = v
				}
			}
			fake.reset()
			mtext, mErr, _ := specCallTool(t, info.Name, margs)
			_, violations, egress = fake.snapshot()
			for _, v := range violations {
				t.Errorf("%s (all params): %s", label, v)
			}
			specCheckEgress(t, label, entry, egress)
			if mErr && strings.HasPrefix(mtext, "JSON-RPC error") {
				t.Errorf("%s (all params) rejected by the input schema: %s", label, specTrim(mtext))
			}
			if dump && mErr {
				t.Logf("DUMP %s all-params error: %s", label, specTrim(mtext))
			}

			// name_hint call: the resolver's lookups must match the spec too.
			hargs, usedHint := specOpArgs(t, doc, info, op, false, true)
			if !usedHint {
				continue
			}
			for k, v := range entry.Args {
				if _, isID := args[k]; isID && strings.HasSuffix(k, "_id") {
					continue
				}
				if v == nil {
					delete(hargs, k)
				} else {
					hargs[k] = v
				}
			}
			fake.reset()
			htext, hErr, hStructured := specCallTool(t, info.Name, hargs)
			_, violations, _ = fake.snapshot()
			for _, v := range violations {
				t.Errorf("%s (name_hint): %s", label, v)
			}
			if !hErr && outputSchemaForTool(info.Name) != nil {
				if _, ok := hStructured.(map[string]interface{}); !ok {
					t.Errorf("%s (name_hint) returned non-JSON text: %s", label, specTrim(htext))
				}
			}
		}
	}
	for tool, ops := range specContractTable {
		info, ok := specToolInfo(tool)
		if !ok {
			t.Errorf("specContractTable lists unknown tool %s", tool)
			continue
		}
		known := operationsFromInfo(t, info)
		for op := range ops {
			if op != "" && !contains(known, op) {
				t.Errorf("specContractTable lists %s/%s, which is not in the tool's operation enum", tool, op)
			}
		}
	}
	for known, owner := range specKnownViolations {
		if _, hit := specKnownHit.Load(known); !hit {
			t.Errorf("specKnownViolations entry %q (%s) no longer occurs: delete it", known, owner)
		}
	}
	sort.Strings(exempt)
	t.Logf("spec contract: %d operations checked against docs/openapi.json; %d exempt (no Slide API call): %s",
		covered, len(exempt), strings.Join(exempt, ", "))
}

func specCheckEgress(t *testing.T, label string, entry specContractOp, egress []string) {
	t.Helper()
	for _, e := range egress {
		allowed := false
		for _, host := range entry.Egress {
			if strings.Contains(e, "://"+host+"/") {
				allowed = true
			}
		}
		if !allowed {
			t.Errorf("%s tried to contact a non-Slide host: %s", label, e)
		}
	}
}

func specToolInfo(name string) (ToolInfo, bool) {
	for _, info := range allToolInfos() {
		if info.Name == name {
			return info, true
		}
	}
	return ToolInfo{}, false
}

func specKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func specTrim(s string) string {
	if len(s) > 600 {
		return s[:600] + "..."
	}
	return s
}

// ---------------------------------------------------------------------------
// Coverage table: one row per tool operation.
// ---------------------------------------------------------------------------

func specRoutes(routes ...string) specContractOp { return specContractOp{Routes: routes} }

func specRoutesArgs(args map[string]interface{}, routes ...string) specContractOp {
	return specContractOp{Routes: routes, Args: args}
}

var specContractTable = map[string]map[string]specContractOp{
	"slide_help": {
		"getting_started": {NoHTTP: "embedded markdown"},
		"examples":        {NoHTTP: "embedded markdown"},
		"glossary":        {NoHTTP: "embedded markdown"},
		"troubleshoot":    {NoHTTP: "embedded markdown"},
		"list_prompts":    {NoHTTP: "static prompt list"},
		"list_resources":  {NoHTTP: "static resource list"},
		"what_can_you_do": {NoHTTP: "static capability list"},
		"debug":           specRoutes("GET /v1/account", "GET /v1/client", "GET /v1/device", "GET /v1/agent"),
	},
	"slide_overview": {
		"inventory":  specRoutes("GET /v1/client", "GET /v1/device", "GET /v1/agent"),
		"health":     specRoutes("GET /v1/device", "GET /v1/agent"),
		"for_client": specRoutes("GET /v1/client/{client_id}"),
		"for_device": specRoutes("GET /v1/device/{device_id}", "GET /v1/agent"),
	},
	"slide_files": {
		"search":          specRoutes("GET /v1/agent/{agent_id}/file-search"),
		"versions":        specRoutes("GET /v1/agent/{agent_id}/file-search/version"),
		"list_restores":   specRoutes("GET /v1/restore/file"),
		"get_restore":     specRoutes("GET /v1/restore/file/{file_restore_id}"),
		"create_restore":  specRoutes("POST /v1/restore/file"),
		"delete_restore":  specRoutes("DELETE /v1/restore/file/{file_restore_id}"),
		"browse":          specRoutes("GET /v1/restore/file/{file_restore_id}/browse"),
		"list_pushes":     specRoutes("GET /v1/restore/file/{file_restore_id}/push"),
		"create_push":     specRoutes("POST /v1/restore/file/{file_restore_id}/push"),
		"update_push":     specRoutes("PATCH /v1/restore/file/{file_restore_id}/push/{file_restore_push_id}"),
		"get_push_status": specRoutes("GET /v1/restore/file/{file_restore_id}/push/{file_restore_push_id}"),
	},
	"slide_recovery": {
		"list_vms":  specRoutes("GET /v1/restore/virt"),
		"get_vm":    specRoutes("GET /v1/restore/virt/{virt_id}"),
		"boot_vm":   specRoutes("POST /v1/restore/virt"),
		"update_vm": specRoutesArgs(map[string]interface{}{"state": "stopped"}, "PATCH /v1/restore/virt/{virt_id}"),
		"delete_vm": specRoutes("DELETE /v1/restore/virt/{virt_id}"),
		// The RDP cache upload is opt-in after fix-security (#4); until
		// that lands the test transport blocks it.
		"get_rdp_bookmark": {Routes: []string{"GET /v1/restore/virt/{virt_id}"}, Egress: []string{"www.slide.recipes"}},
		"list_images":      specRoutes("GET /v1/restore/image"),
		"get_image":        specRoutes("GET /v1/restore/image/{image_export_id}"),
		"export_image":     specRoutes("POST /v1/restore/image"),
		"update_image":     specRoutesArgs(map[string]interface{}{"nfs": true}, "PATCH /v1/restore/image/{image_export_id}"),
		"delete_image":     specRoutes("DELETE /v1/restore/image/{image_export_id}"),
		"browse_image":     specRoutes("GET /v1/restore/image/{image_export_id}/browse"),
		"list_networks":    specRoutes("GET /v1/network"),
		"get_network":      specRoutes("GET /v1/network/{network_id}"),
		"create_network":   specRoutes("POST /v1/network"),
		"update_network": {Routes: []string{"PATCH /v1/network/{network_id}"}, Args: map[string]interface{}{"comments": "spec"},
			MaxArgs: map[string]interface{}{"bridge_device_id": nil}},
		"delete_network":      specRoutes("DELETE /v1/network/{network_id}"),
		"create_ipsec":        specRoutes("POST /v1/network/{network_id}/ipsec"),
		"update_ipsec":        specRoutesArgs(map[string]interface{}{"name": "spec"}, "PATCH /v1/network/{network_id}/ipsec/{ipsec_id}"),
		"delete_ipsec":        specRoutes("DELETE /v1/network/{network_id}/ipsec/{ipsec_id}"),
		"create_port_forward": specRoutes("POST /v1/network/{network_id}/port-forward"),
		"update_port_forward": specRoutesArgs(map[string]interface{}{"dest": "10.0.0.6:3389"}, "PATCH /v1/network/{network_id}/port-forward/{port_forward_id}"),
		"delete_port_forward": specRoutes("DELETE /v1/network/{network_id}/port-forward/{port_forward_id}"),
		"create_wg_peer":      specRoutes("POST /v1/network/{network_id}/wg-peer", "GET /v1/network/{network_id}"),
		"update_wg_peer":      specRoutesArgs(map[string]interface{}{"peer_name": "spec"}, "PATCH /v1/network/{network_id}/wg-peer/{wg_peer_id}"),
		"delete_wg_peer":      specRoutes("DELETE /v1/network/{network_id}/wg-peer/{wg_peer_id}"),
	},
	"slide_audit": {
		"list":      specRoutes("GET /v1/audit"),
		"get":       specRoutes("GET /v1/audit/{audit_id}"),
		"actions":   specRoutes("GET /v1/audit/action"),
		"resources": specRoutes("GET /v1/audit/resource"),
		"recent":    specRoutes("GET /v1/audit"),
	},
	"slide_clients": {
		"list":                specRoutes("GET /v1/client"),
		"get":                 specRoutes("GET /v1/client/{client_id}"),
		"create":              specRoutes("POST /v1/client"),
		"update":              specRoutesArgs(map[string]interface{}{"name": "spec"}, "PATCH /v1/client/{client_id}"),
		"delete":              specRoutes("DELETE /v1/client/{client_id}"),
		"list_reports":        specRoutes("GET /v1/report"),
		"get_report":          specRoutes("GET /v1/report/{report_id}"),
		"create_report":       specRoutes("POST /v1/report"),
		"update_report":       specRoutesArgs(map[string]interface{}{"name": "spec"}, "PATCH /v1/report/{report_id}"),
		"delete_report":       specRoutes("DELETE /v1/report/{report_id}"),
		"get_report_schedule": specRoutes("GET /v1/report/{report_id}/schedule"),
		"set_report_schedule": specRoutesArgs(map[string]interface{}{"day_of_week": 1}, "PUT /v1/report/{report_id}/schedule"),
		"update_report_schedule": specRoutesArgs(map[string]interface{}{"enabled": false},
			"PATCH /v1/report/{report_id}/schedule"),
		"delete_report_schedule": specRoutes("DELETE /v1/report/{report_id}/schedule"),
		"send_report":            specRoutes("POST /v1/report/{report_id}/send"),
	},
	"slide_admin": {
		"list_users":          specRoutes("GET /v1/user"),
		"get_user":            specRoutes("GET /v1/user/{user_id}"),
		"get_user_avatar":     specRoutes("GET /v1/user/{user_id}/avatar"),
		"list_accounts":       specRoutes("GET /v1/account"),
		"get_account":         specRoutes("GET /v1/account/{account_id}"),
		"update_account":      specRoutes("PATCH /v1/account/{account_id}"),
		"list_invoices":       specRoutes("GET /v1/billing/invoice"),
		"get_invoice_pdf":     specRoutes("GET /v1/billing/invoice/{invoice_id}/pdf"),
		"list_credit_memos":   specRoutes("GET /v1/billing/credit-memo"),
		"get_credit_memo_pdf": specRoutes("GET /v1/billing/credit-memo/{credit_memo_id}/pdf"),
		"list_quotes":         specRoutes("GET /v1/billing/quote"),
		"get_quote_pdf":       specRoutes("GET /v1/billing/quote/{quote_id}/pdf"),
		"list_subscriptions":  specRoutes("GET /v1/billing/subscription"),
	},
	"slide_devices": {
		"list":           specRoutes("GET /v1/device"),
		"get":            specRoutes("GET /v1/device/{device_id}"),
		"update":         specRoutesArgs(map[string]interface{}{"display_name": "spec"}, "PATCH /v1/device/{device_id}"),
		"poweroff":       specRoutes("POST /v1/device/{device_id}/shutdown/poweroff"),
		"reboot":         specRoutes("POST /v1/device/{device_id}/shutdown/reboot"),
		"get_network":    specRoutes("GET /v1/device/{device_id}/network"),
		"update_network": specRoutesArgs(map[string]interface{}{"network_mode": "dhcp"}, "PATCH /v1/device/{device_id}/network"),
		"list_vlans":     specRoutes("GET /v1/device/{device_id}/vlan"),
		"get_vlan":       specRoutes("GET /v1/device/{device_id}/vlan/{vlan_id}"),
		"create_vlan":    specRoutes("POST /v1/device/{device_id}/vlan"),
		"update_vlan":    specRoutesArgs(map[string]interface{}{"name": "spec"}, "PATCH /v1/device/{device_id}/vlan/{vlan_id}"),
		"delete_vlan":    specRoutes("DELETE /v1/device/{device_id}/vlan/{vlan_id}"),
	},
	"slide_agents": {
		"list":                   specRoutes("GET /v1/agent"),
		"get":                    specRoutes("GET /v1/agent/{agent_id}"),
		"create":                 specRoutes("POST /v1/agent"),
		"pair":                   specRoutes("POST /v1/agent/pair"),
		"update":                 specRoutesArgs(map[string]interface{}{"display_name": "spec"}, "PATCH /v1/agent/{agent_id}"),
		"add_passphrase":         specRoutes("POST /v1/agent/{agent_id}/passphrase"),
		"delete_passphrase":      specRoutes("DELETE /v1/agent/{agent_id}/passphrase/{agent_passphrase_id}"),
		"list_services":          specRoutes("GET /v1/agent/{agent_id}/service"),
		"update_services":        specRoutes("PATCH /v1/agent/{agent_id}/service"),
		"set_schedule":           specRoutes("PATCH /v1/agent/{agent_id}"),
		"clear_schedule":         specRoutes("PATCH /v1/agent/{agent_id}"),
		"pause_backups":          specRoutesArgs(map[string]interface{}{"indefinite": true}, "PATCH /v1/agent/{agent_id}"),
		"resume_backups":         specRoutes("PATCH /v1/agent/{agent_id}"),
		"set_retention":          specRoutes("PATCH /v1/agent/{agent_id}"),
		"set_restore_defaults":   specRoutesArgs(map[string]interface{}{"cpu_count": 2}, "PATCH /v1/agent/{agent_id}"),
		"set_volumes":            specRoutesArgs(map[string]interface{}{"volumes_include_default": true}, "PATCH /v1/agent/{agent_id}"),
		"set_file_index_enabled": specRoutes("PATCH /v1/agent/{agent_id}"),
		"set_timezone":           specRoutes("PATCH /v1/agent/{agent_id}"),
		"set_comments":           specRoutes("PATCH /v1/agent/{agent_id}"),
		"update_alert_config":    specRoutesArgs(map[string]interface{}{"resume": true}, "PATCH /v1/agent/{agent_id}"),
		"create_nas":             specRoutes("POST /v1/nas-agent"),
		"reset_services":         specRoutes("POST /v1/agent/{agent_id}/service/reset"),
		"list_hypervisors": {Routes: []string{"GET /v1/hypervisor"},
			MaxArgs: map[string]interface{}{"sort_by": "display_name"}},
		"get_hypervisor":     specRoutes("GET /v1/hypervisor/{hypervisor_id}"),
		"connect_hypervisor": specRoutes("POST /v1/hypervisor"),
		"update_hypervisor":  specRoutesArgs(map[string]interface{}{"auto_protect": false}, "PATCH /v1/hypervisor/{hypervisor_id}"),
		"list_hypervisor_capable_agents": {Routes: []string{"GET /v1/hypervisor/capable-agents"},
			MaxArgs: map[string]interface{}{"sort_by": "display_name"}},
		"list_hypervisor_vms": {Routes: []string{"GET /v1/hypervisor/{hypervisor_id}/vm"},
			MaxArgs: map[string]interface{}{"sort_by": "display_name"}},
		"get_hypervisor_vm": specRoutes("GET /v1/hypervisor/{hypervisor_id}/vm/{vm_id}"),
		"protect_vm":        specRoutes("POST /v1/hypervisor/{hypervisor_id}/vm/{vm_id}/protect"),
	},
	"slide_snapshots": {
		"list":                     specRoutes("GET /v1/snapshot"),
		"list_deleted":             specRoutes("GET /v1/snapshot"),
		"get":                      specRoutes("GET /v1/snapshot/{snapshot_id}"),
		"get_service_verification": specRoutes("GET /v1/snapshot/{snapshot_id}/service-verification"),
		"recent_for_agent":         specRoutes("GET /v1/snapshot"),
	},
	"slide_backups": {
		"list":              specRoutes("GET /v1/backup"),
		"get":               specRoutes("GET /v1/backup/{backup_id}"),
		"start":             specRoutes("POST /v1/backup"),
		"status_for_client": specRoutes("GET /v1/backup"),
		"status_for_device": specRoutes("GET /v1/agent", "GET /v1/backup"),
		"recent_for_agent":  specRoutes("GET /v1/backup"),
	},
	"slide_alerts": {
		"list":       specRoutes("GET /v1/alert"),
		"get":        specRoutes("GET /v1/alert/{alert_id}"),
		"update":     specRoutes("PATCH /v1/alert/{alert_id}"),
		"triage":     specRoutes("GET /v1/alert"),
		"list_types": specRoutes("GET /v1/alert-type"),
		"get_type":   specRoutes("GET /v1/alert-type/{alert_type}"),
	},
	"slide_saas": {
		"list_tenants": specRoutes("GET /v1/saas/tenant"),
		"get_tenant":   specRoutes("GET /v1/saas/tenant/{tenant_id}"),
		"update_tenant": {Routes: []string{"PATCH /v1/saas/tenant/{tenant_id}"}, Args: map[string]interface{}{"display_name": "spec"},
			MaxArgs: map[string]interface{}{"status": "paused"}},
		"list_resources": specRoutes("GET /v1/saas/resource"),
		"get_resource":   specRoutes("GET /v1/saas/resource/{resource_id}"),
		"set_resource_protection": {Routes: []string{"PATCH /v1/saas/resource/{resource_id}"},
			MaxArgs: map[string]interface{}{"status": "paused"}},
		"list_applications": specRoutes("GET /v1/saas/application"),
		"get_application":   specRoutes("GET /v1/saas/application/{application_id}"),
		"list_backups":      specRoutes("GET /v1/saas/backup"),
		"get_backup":        specRoutes("GET /v1/saas/backup/{backup_id}"),
		"start_backup":      specRoutes("POST /v1/saas/backup"),
		"cancel_backup":     specRoutes("POST /v1/saas/backup/{backup_id}/cancel"),
		"list_discoveries":  specRoutes("GET /v1/saas/discovery"),
		"get_discovery":     specRoutes("GET /v1/saas/discovery/{discovery_id}"),
		"start_discovery":   specRoutes("POST /v1/saas/discovery"),
		"cancel_discovery":  specRoutes("POST /v1/saas/discovery/{discovery_id}/cancel"),
		"list_snapshots":    specRoutes("GET /v1/saas/snapshot"),
		"browse": {Routes: []string{"GET /v1/saas/asset"},
			MaxArgs: map[string]interface{}{"anchor_asset_version_id": nil}},
		"search":                specRoutes("POST /v1/saas/asset/search"),
		"get_asset":             specRoutes("GET /v1/saas/asset/{asset_version_id}"),
		"asset_history":         specRoutes("GET /v1/saas/asset/{asset_version_id}/history"),
		"list_restores":         specRoutes("GET /v1/saas/restore"),
		"get_restore_selection": specRoutes("GET /v1/saas/restore/{restore_id}/selection"),
		"create_download_link": {Routes: []string{"POST /v1/saas/restore/link"},
			Args: map[string]interface{}{"selection": []interface{}{map[string]interface{}{
				"application_id": "app_0123456789ab", "snapshot_id": "snp_0123456789ab", "entire_snapshot": true}}},
			MaxArgs: map[string]interface{}{"selection": nil, "entire_snapshot": nil}},
		"restore_to_cloud": {Routes: []string{"POST /v1/saas/restore/cloud"},
			Args: map[string]interface{}{"selection": []interface{}{map[string]interface{}{
				"application_id": "app_0123456789ab", "snapshot_id": "snp_0123456789ab", "entire_snapshot": true}}},
			MaxArgs: map[string]interface{}{"selection": nil, "entire_snapshot": nil}},
		"cancel_restore":     specRoutes("POST /v1/saas/restore/{restore_id}/cancel"),
		"set_restore_expiry": specRoutes("PATCH /v1/saas/restore/{restore_id}/expiry"),
		"set_restore_limit":  specRoutes("PATCH /v1/saas/restore/{restore_id}/limit"),
		"revoke_restore":     specRoutes("POST /v1/saas/restore/{restore_id}/revoke"),
		"revive_restore":     specRoutes("POST /v1/saas/restore/{restore_id}/revive"),
	},
	"list_all_clients_devices_and_agents": {
		"": specRoutes("GET /v1/client", "GET /v1/device", "GET /v1/agent"),
	},
}

// ---------------------------------------------------------------------------
// (b) Input-schema enums vs spec enums
// ---------------------------------------------------------------------------

// specEnumLocations maps tool.property to the spec location(s) the value is
// sent to: "query METHOD /path name" or "body METHOD /path a.b[]". A tool
// property feeding several endpoints must stay within the union of their
// enums. Every tool property that declares an enum must be listed here (or
// in specMCPOnlyEnums) so new enums are checked as they are added.
var specEnumLocations = map[string][]string{
	"slide_files.restore_location": {"body POST /v1/restore/file/{file_restore_id}/push restore_location"},
	"slide_files.sort_by_search":   {"query GET /v1/agent/{agent_id}/file-search sort_by"},
	"slide_files.sort_by_versions": {"query GET /v1/agent/{agent_id}/file-search/version sort_by"},
	"slide_files.state":            {"body PATCH /v1/restore/file/{file_restore_id}/push/{file_restore_push_id} state"},

	"slide_recovery.boot_mods":     {"body POST /v1/restore/virt boot_mods[]", "body POST /v1/restore/image boot_mods[]"},
	"slide_recovery.cpu_count":     {"body POST /v1/restore/virt cpu_count", "body PATCH /v1/restore/virt/{virt_id} cpu_count"},
	"slide_recovery.disk_bus":      {"body POST /v1/restore/virt disk_bus"},
	"slide_recovery.image_type":    {"body POST /v1/restore/image image_type"},
	"slide_recovery.network_model": {"body POST /v1/restore/virt network_model", "body PATCH /v1/restore/virt/{virt_id} network_model"},
	"slide_recovery.network_type":  {"body POST /v1/restore/virt network_type", "body PATCH /v1/restore/virt/{virt_id} network_type"},
	"slide_recovery.proto":         {"body POST /v1/network/{network_id}/port-forward proto"},
	"slide_recovery.purpose":       {"body POST /v1/restore/virt purpose", "body PATCH /v1/restore/virt/{virt_id} purpose"},
	"slide_recovery.state":         {"body PATCH /v1/restore/virt/{virt_id} state"},
	"slide_recovery.type":          {"body POST /v1/network type"},
	"slide_recovery.vlan_tag":      {"body POST /v1/network vlan_tag", "body PATCH /v1/network/{network_id} vlan_tag"},

	"slide_audit.sort_by": {"query GET /v1/audit sort_by"},

	"slide_clients.datasets":  {"body POST /v1/report datasets[]", "body PATCH /v1/report/{report_id} datasets[]"},
	"slide_clients.frequency": {"body PUT /v1/report/{report_id}/schedule frequency", "body PATCH /v1/report/{report_id}/schedule frequency"},
	"slide_clients.sort_by":   {"query GET /v1/client sort_by", "query GET /v1/report sort_by"},
	"slide_clients.window":    {"body POST /v1/report window", "body PATCH /v1/report/{report_id} window"},

	"slide_devices.sort_by": {"query GET /v1/device sort_by"},
	"slide_devices.network_mode": {"body PATCH /v1/device/{device_id}/network network_mode",
		"body POST /v1/device/{device_id}/vlan network_mode", "body PATCH /v1/device/{device_id}/vlan/{vlan_id} network_mode"},

	"slide_agents.agent_mode":                      {"body PATCH /v1/agent/{agent_id} agent_mode"},
	"slide_agents.agent_type":                      {"query GET /v1/agent agent_type"},
	"slide_agents.alert_type":                      {"body PATCH /v1/agent/{agent_id} alert_configs[].alert_type"},
	"slide_agents.cpu_count":                       {"body PATCH /v1/agent/{agent_id} default_restore_settings.cpu_count"},
	"slide_agents.days":                            {"body PATCH /v1/agent/{agent_id} backup_schedule.days[]"},
	"slide_agents.default_snapshot_consistency":    {"body POST /v1/hypervisor default_snapshot_consistency", "body PATCH /v1/hypervisor/{hypervisor_id} default_snapshot_consistency"},
	"slide_agents.disk_bus":                        {"body PATCH /v1/agent/{agent_id} default_restore_settings.disk_bus"},
	"slide_agents.hypervisor_type":                 {"query GET /v1/hypervisor hypervisor_type", "body POST /v1/hypervisor connection.hypervisor_type"},
	"slide_agents.interval_in_minutes":             {"body PATCH /v1/agent/{agent_id} backup_schedule.interval_in_minutes"},
	"slide_agents.memory_mb":                       {"body PATCH /v1/agent/{agent_id} default_restore_settings.memory_mb"},
	"slide_agents.network_model":                   {"body PATCH /v1/agent/{agent_id} default_restore_settings.network_model"},
	"slide_agents.pause_for_minutes":               {"body PATCH /v1/agent/{agent_id} alert_configs[].pause_for_minutes"},
	"slide_agents.retention_policy_max_age_months": {"body PATCH /v1/agent/{agent_id} local_retention_policy.retention_policy_max_age_months"},
	"slide_agents.retention_policy_name":           {"body PATCH /v1/agent/{agent_id} local_retention_policy.retention_policy_name"},
	"slide_agents.sort_by": {"query GET /v1/agent sort_by", "query GET /v1/hypervisor sort_by",
		"query GET /v1/hypervisor/capable-agents sort_by", "query GET /v1/hypervisor/{hypervisor_id}/vm sort_by"},

	"slide_snapshots.snapshot_location": {"query GET /v1/snapshot snapshot_location"},
	"slide_snapshots.sort_by":           {"query GET /v1/snapshot sort_by"},

	"slide_backups.sort_by": {"query GET /v1/backup sort_by"},

	"slide_alerts.category": {"query GET /v1/alert category", "query GET /v1/alert-type category"},
	"slide_alerts.priority": {"query GET /v1/alert priority"},

	"slide_saas.application_type":  {"query GET /v1/saas/application application_type", "body POST /v1/saas/asset/search application_types[]"},
	"slide_saas.application_types": {"body POST /v1/saas/asset/search application_types[]"},
	"slide_saas.download_format":   {"body POST /v1/saas/restore/link payload.format"},
	"slide_saas.link_mode":         {"body POST /v1/saas/restore/link mode"},
	"slide_saas.platform":          {"query GET /v1/saas/tenant platform"},
	"slide_saas.resource_type":     {"query GET /v1/saas/resource resource_type"},
	"slide_saas.restore_location":  {"body POST /v1/saas/restore/cloud payload.restore_location"},
	"slide_saas.sort_by": {"query GET /v1/saas/tenant sort_by", "query GET /v1/saas/resource sort_by",
		"query GET /v1/saas/application sort_by"},
	"slide_saas.status": {"query GET /v1/saas/tenant status", "query GET /v1/saas/resource status",
		"query GET /v1/saas/application status", "body PATCH /v1/saas/tenant/{tenant_id} status",
		"body PATCH /v1/saas/resource/{resource_id} status"},
}

// specMCPOnlyEnums are enum properties that never reach the Slide API.
var specMCPOnlyEnums = map[string]bool{"operation": true, "format": true, "hints": true}

// specLocate resolves a specEnumLocations entry to its schema.
func (d *specDoc) locate(loc string) (map[string]interface{}, error) {
	parts := strings.Fields(loc)
	if len(parts) != 4 {
		return nil, fmt.Errorf("malformed location %q", loc)
	}
	route := d.byKey[parts[1]+" "+parts[2]]
	if route == nil {
		return nil, fmt.Errorf("%q: no such route", loc)
	}
	var cur map[string]interface{}
	segs := strings.Split(parts[3], ".")
	switch parts[0] {
	case "query":
		name := strings.TrimSuffix(segs[0], "[]")
		q, ok := route.query[name]
		if !ok {
			return nil, fmt.Errorf("%q: query param not declared", loc)
		}
		cur = d.flatten(q)
		if cur["type"] == "array" {
			cur = d.flatten(cur["items"])
		}
		return cur, nil
	case "body":
		if route.body == nil {
			return nil, fmt.Errorf("%q: route has no JSON body", loc)
		}
		cur = d.flatten(route.body)
	default:
		return nil, fmt.Errorf("%q: unknown location kind", loc)
	}
	for _, seg := range segs {
		isArray := strings.HasSuffix(seg, "[]")
		name := strings.TrimSuffix(seg, "[]")
		props := map[string]interface{}{}
		if own, ok := cur["properties"].(map[string]interface{}); ok {
			for k, v := range own {
				props[k] = v
			}
		}
		for _, kw := range []string{"oneOf", "anyOf"} {
			branches, _ := cur[kw].([]interface{})
			for _, b := range branches {
				if bp, ok := d.flatten(b)["properties"].(map[string]interface{}); ok {
					for k, v := range bp {
						props[k] = v
					}
				}
			}
		}
		next, ok := props[name]
		if !ok {
			return nil, fmt.Errorf("%q: %s not declared", loc, name)
		}
		cur = d.flatten(next)
		if isArray {
			cur = d.flatten(cur["items"])
		}
	}
	return cur, nil
}

func TestSpecContractInputEnums(t *testing.T) {
	setupTestEnv(t, ToolsFull)
	doc := loadSpec(t)
	limitMax := doc.flatten(doc.resolve(map[string]interface{}{"$ref": "#/components/parameters/QueryLimit"}).(map[string]interface{})["schema"])["maximum"]

	seen := map[string]bool{}
	for _, info := range allToolInfos() {
		schema := toolSchemaJSON(t, info)
		props, _ := schema["properties"].(map[string]interface{})
		for name, raw := range props {
			ps, _ := raw.(map[string]interface{})
			key := info.Name + "." + name
			if name == "limit" {
				if ps["maximum"] != limitMax {
					t.Errorf("%s: maximum=%v, spec QueryLimit maximum is %v", key, ps["maximum"], limitMax)
				}
				continue
			}
			toolEnum := ps["enum"]
			if toolEnum == nil {
				if items, ok := ps["items"].(map[string]interface{}); ok {
					toolEnum = items["enum"]
				}
			}
			locs, mapped := specEnumLocations[key]
			if toolEnum != nil && !mapped && !specMCPOnlyEnums[name] {
				t.Errorf("%s declares an enum but has no specEnumLocations entry; map it to the spec field it is sent as", key)
				continue
			}
			if !mapped {
				continue
			}
			seen[key] = true
			var union []string
			var specHasEnum bool
			var bounds []map[string]interface{}
			for _, loc := range locs {
				target, err := doc.locate(loc)
				if err != nil {
					t.Errorf("%s: %v", key, err)
					continue
				}
				if e := specEnumStrings(target); e != nil {
					specHasEnum = true
					union = append(union, e...)
				} else {
					bounds = append(bounds, target)
				}
			}
			values := specStrings(toolEnum)
			if values == nil {
				// No tool enum: a small integer range stands in for one.
				lo, okLo := specToFloat(specJSONNumber(ps, "minimum"))
				hi, okHi := specToFloat(specJSONNumber(ps, "maximum"))
				if items, ok := ps["items"].(map[string]interface{}); ok && !okLo {
					lo, okLo = specToFloat(specJSONNumber(items, "minimum"))
					hi, okHi = specToFloat(specJSONNumber(items, "maximum"))
				}
				if specHasEnum && okLo && okHi && hi-lo <= 100 {
					for v := lo; v <= hi; v++ {
						values = append(values, strconv.FormatFloat(v, 'f', -1, 64))
					}
				} else if specHasEnum {
					t.Errorf("%s has no enum but the spec restricts it to %v; declare the enum", key, union)
					continue
				}
			}
			for _, v := range values {
				if specHasEnum && !contains(union, v) {
					t.Errorf("%s enum value %q is not accepted by the spec (%v)", key, v, union)
				}
				n, err := strconv.ParseFloat(v, 64)
				for _, b := range bounds {
					if err != nil {
						continue
					}
					if max, ok := b["maximum"].(float64); ok && n > max {
						t.Errorf("%s enum value %v exceeds the spec maximum %v", key, v, max)
					}
					if min, ok := b["minimum"].(float64); ok && n < min {
						t.Errorf("%s enum value %v is below the spec minimum %v", key, v, min)
					}
				}
			}
		}
	}
	for key := range specEnumLocations {
		if !seen[key] {
			t.Errorf("specEnumLocations lists %s, which is not a tool input property", key)
		}
	}
}

func specJSONNumber(m map[string]interface{}, key string) interface{} {
	if m == nil {
		return nil
	}
	return m[key]
}

// ---------------------------------------------------------------------------
// Annotations and permission classification
// ---------------------------------------------------------------------------

// specNonIdempotentOp reports operations that create something new or send
// something each time they are called.
func specNonIdempotentOp(op string) bool {
	for _, prefix := range []string{"create", "start", "boot_vm", "export_image", "send_", "add_", "pair", "connect_", "protect_", "restore_to_cloud", "revive_"} {
		if strings.HasPrefix(op, prefix) {
			return true
		}
	}
	return false
}

func TestToolAnnotationsMatchOperations(t *testing.T) {
	setupTestEnv(t, ToolsFull)
	for _, info := range allToolInfos() {
		if _, ok := toolBehaviours[info.Name]; !ok {
			t.Errorf("%s has no toolBehaviours entry", info.Name)
		}
		a := annotationsForTool(info.Name)
		ops := operationsFromInfo(t, info)
		allRead, anyDestructive := true, false
		var nonIdempotent []string
		for _, op := range ops {
			if !isReadOperation(info.Name, op) {
				allRead = false
			}
			if isDestructiveOperation(info.Name, op) {
				anyDestructive = true
			}
			if specNonIdempotentOp(op) {
				nonIdempotent = append(nonIdempotent, op)
			}
		}
		ro := a.ReadOnlyHint != nil && *a.ReadOnlyHint
		if ro != allRead {
			t.Errorf("%s readOnlyHint=%v but all-operations-read=%v", info.Name, ro, allRead)
		}
		if anyDestructive && (a.DestructiveHint == nil || !*a.DestructiveHint) {
			t.Errorf("%s has full-tier destructive operations but destructiveHint is not true", info.Name)
		}
		if a.IdempotentHint != nil && *a.IdempotentHint && len(nonIdempotent) > 0 {
			t.Errorf("%s claims idempotentHint=true but has non-idempotent operations %v", info.Name, nonIdempotent)
		}
		if a.OpenWorldHint == nil || !*a.OpenWorldHint {
			if _, reachesAPI := specContractTable[info.Name]; reachesAPI {
				for op, entry := range specContractTable[info.Name] {
					if entry.NoHTTP == "" {
						t.Errorf("%s openWorldHint=false but %s calls the Slide API", info.Name, op)
					}
				}
			}
		}
	}
}

func TestOperationClassificationHasNoDeadEntries(t *testing.T) {
	setupTestEnv(t, ToolsFull)
	allOps := map[string]bool{}
	toolOps := map[string]map[string]bool{}
	for _, info := range allToolInfos() {
		toolOps[info.Name] = map[string]bool{}
		for _, op := range operationsFromInfo(t, info) {
			allOps[op] = true
			toolOps[info.Name][op] = true
		}
	}
	for op := range readOperationNames {
		if !allOps[op] {
			t.Errorf("readOperationNames lists %q, which no tool exposes", op)
		}
	}
	for tool, ops := range destructiveOperations {
		if toolOps[tool] == nil {
			t.Errorf("destructiveOperations lists unknown tool %s", tool)
			continue
		}
		for op := range ops {
			if !toolOps[tool][op] {
				t.Errorf("destructiveOperations lists %s/%s, which the tool does not expose", tool, op)
			}
		}
	}
}

// ---------------------------------------------------------------------------
// LLM-facing text: tool / operation / parameter / ID-prefix references
// ---------------------------------------------------------------------------

type specTextIndex struct {
	tools    map[string]map[string]bool                   // tool -> ops
	props    map[string]map[string]map[string]interface{} // tool -> prop -> schema
	allOps   map[string]bool
	prefixes map[string]bool // spec ID prefixes, e.g. "virt_"
}

// specAllowedSlideTokens are slide_* words that are not tool names.
var specAllowedSlideTokens = map[string]bool{
	"slide_bcdr": true, // report template_id
}

// specResponseFieldKeys are key=value words that name response fields, not
// tool parameters.
var specResponseFieldKeys = map[string]bool{"name_hint_error": true}

// specKnownTextIssues are text problems owned by a parallel branch. A
// matching finding is logged instead of failing; once fixed the entry is
// reported as stale so it gets deleted.
var specKnownTextIssues = map[string]string{}

var specKnownTextHit sync.Map

func specTextError(t *testing.T, format string, args ...interface{}) {
	t.Helper()
	msg := fmt.Sprintf(format, args...)
	for known, owner := range specKnownTextIssues {
		if strings.Contains(msg, known) {
			specKnownTextHit.Store(known, true)
			t.Logf("known text issue (%s): %s", owner, msg)
			return
		}
	}
	t.Error(msg)
}

func newSpecTextIndex(t *testing.T) *specTextIndex {
	t.Helper()
	doc := loadSpec(t)
	idx := &specTextIndex{tools: map[string]map[string]bool{}, props: map[string]map[string]map[string]interface{}{},
		allOps: map[string]bool{}, prefixes: map[string]bool{}}
	for _, info := range allToolInfos() {
		idx.tools[info.Name] = map[string]bool{}
		for _, op := range operationsFromInfo(t, info) {
			idx.tools[info.Name][op] = true
			idx.allOps[op] = true
		}
		props, _ := toolSchemaJSON(t, info)["properties"].(map[string]interface{})
		idx.props[info.Name] = map[string]map[string]interface{}{}
		for k, v := range props {
			idx.props[info.Name][k], _ = v.(map[string]interface{})
		}
	}
	schemas, _ := doc.root["components"].(map[string]interface{})["schemas"].(map[string]interface{})
	prefixRe := regexp.MustCompile(`^\^?([a-z]+_)`)
	for name, raw := range schemas {
		if !strings.HasSuffix(name, "ID") || name == "ReportTemplateID" {
			continue
		}
		s, _ := raw.(map[string]interface{})
		for _, key := range []string{"pattern", "example"} {
			if v, ok := s[key].(string); ok {
				if m := prefixRe.FindStringSubmatch(v); m != nil {
					idx.prefixes[m[1]] = true
					break
				}
			}
		}
	}
	return idx
}

var (
	specToolTokenRe = regexp.MustCompile(`(?:^|[^a-z0-9_.\-/])(slide_[a-z_]+|list_all_clients_devices_and_agents)\b`)
	specKVRe        = regexp.MustCompile(`(?:^|[\s(\[{,` + "`" + `])([a-z][a-z0-9_]*)=("[^"]*"|\[[^\]]*\]|[^\s,;)` + "`" + `]+)`)
	specNextWordRe  = regexp.MustCompile(`^[\s` + "`" + `'"]*(?:operation=)?([a-z][a-z0-9_]*)`)
	specPrefixRes   = []*regexp.Regexp{
		regexp.MustCompile(`\b([a-z]{1,6}_)x{4,}`),
		regexp.MustCompile(`\(([a-z]{1,6}_)(?:\.\.\.)?\)`),
		regexp.MustCompile("`([a-z]{1,6}_)`"),
		regexp.MustCompile(`(?:^|[\s(])([a-z]{1,6}_)\.\.\.`),
	}
)

// check scans one block of text. defaultTool scopes key=value tokens that
// appear before any tool is named on a line (tool descriptions, responses).
func (idx *specTextIndex) check(t *testing.T, source, text, defaultTool string) {
	t.Helper()
	for _, line := range strings.Split(text, "\n") {
		idx.checkPrefixes(t, source, line)
		locs := specToolTokenRe.FindAllStringSubmatchIndex(line, -1)
		type seg struct {
			tool string
			text string
			head bool
		}
		segs := []seg{}
		start := 0
		cur := defaultTool
		for _, l := range locs {
			segs = append(segs, seg{tool: cur, text: line[start:l[2]]})
			cur = line[l[2]:l[3]]
			start = l[3]
			if !idx.isTool(cur) {
				if !specAllowedSlideTokens[cur] {
					specTextError(t, "%s: references unknown tool %q in %q", source, cur, specTrim(strings.TrimSpace(line)))
				}
				cur = ""
				continue
			}
			segs = append(segs, seg{tool: cur, text: "", head: true})
		}
		segs = append(segs, seg{tool: cur, text: line[start:]})
		for i, s := range segs {
			if s.tool == "" || s.head {
				continue
			}
			// An operation right after the tool name: "slide_x op" or
			// "slide_x operation=op".
			if i > 0 && segs[i-1].head {
				if m := specNextWordRe.FindStringSubmatch(s.text); m != nil && (idx.allOps[m[1]] || strings.HasPrefix(strings.TrimSpace(s.text), "operation=")) {
					if !idx.tools[s.tool][m[1]] {
						specTextError(t, "%s: %s has no operation %q (%q)", source, s.tool, m[1], specTrim(strings.TrimSpace(line)))
					}
				}
			}
			for _, kv := range specKVRe.FindAllStringSubmatch(s.text, -1) {
				key, val := kv[1], kv[2]
				if key == "operation" {
					v := strings.Trim(val, "`'\".")
					if !strings.ContainsAny(v, "<.") && !idx.tools[s.tool][v] {
						specTextError(t, "%s: %s has no operation %q (%q)", source, s.tool, v, specTrim(strings.TrimSpace(line)))
					}
					continue
				}
				if specResponseFieldKeys[key] {
					continue
				}
				ps, ok := idx.props[s.tool][key]
				if !ok {
					specTextError(t, "%s: %s has no parameter %q (%q)", source, s.tool, key, specTrim(strings.TrimSpace(line)))
					continue
				}
				idx.checkValue(t, source, s.tool, key, ps, val, line)
			}
		}
	}
}

func (idx *specTextIndex) isTool(name string) bool {
	_, ok := idx.tools[name]
	return ok
}

func (idx *specTextIndex) checkValue(t *testing.T, source, tool, key string, ps map[string]interface{}, val, line string) {
	enum := specStrings(ps["enum"])
	if enum == nil {
		if items, ok := ps["items"].(map[string]interface{}); ok {
			enum = specStrings(items["enum"])
		}
	}
	if enum == nil {
		return
	}
	for _, v := range strings.FieldsFunc(strings.Trim(val, "[]"), func(r rune) bool { return r == ',' || r == '|' }) {
		v = strings.Trim(strings.TrimSpace(v), "`'\".")
		if v == "" || strings.ContainsAny(v, "<>.") {
			continue
		}
		if !contains(enum, v) {
			specTextError(t, "%s: %s %s=%s is not one of %v (%q)", source, tool, key, v, enum, specTrim(strings.TrimSpace(line)))
		}
	}
}

func (idx *specTextIndex) checkPrefixes(t *testing.T, source, line string) {
	for _, re := range specPrefixRes {
		for _, m := range re.FindAllStringSubmatch(line, -1) {
			if !idx.prefixes[m[1]] {
				specTextError(t, "%s: ID prefix %q is not a Slide API ID prefix (%q)", source, m[1], specTrim(strings.TrimSpace(line)))
			}
		}
	}
}

// checkJSON scans every string inside a JSON document.
func (idx *specTextIndex) checkJSON(t *testing.T, source, text, defaultTool string) {
	var v interface{}
	if json.Unmarshal([]byte(text), &v) != nil {
		idx.check(t, source, text, defaultTool)
		return
	}
	var walk func(interface{})
	walk = func(n interface{}) {
		switch x := n.(type) {
		case string:
			idx.check(t, source, x, defaultTool)
		case []interface{}:
			for _, c := range x {
				walk(c)
			}
		case map[string]interface{}:
			for _, c := range x {
				walk(c)
			}
		}
	}
	walk(v)
}

// specGlossaryPrefixes pins the noun -> ID prefix lines of the server
// instructions' glossary to the spec.
var specGlossaryPrefixes = map[string]string{
	"client": "c_", "device": "d_", "agent": "a_", "snapshot": "s_", "VM": "virt_",
	"hypervisor": "hv_", "report": "rep_", "file restore": "fr_", "alert": "al_",
}

func TestSpecContractTextReferences(t *testing.T) {
	fake := newSpecFakeAPI(t, ToolsFull)
	_ = fake
	idx := newSpecTextIndex(t)

	for _, mode := range []string{ToolsReadOnly, ToolsSafe, ToolsFull} {
		config.ToolsMode = mode
		instr := serverInstructions()
		idx.check(t, "serverInstructions("+mode+")", instr, "")
		for _, line := range strings.Split(instr, "\n") {
			m := regexp.MustCompile(`^- ([A-Za-z][A-Za-z ]*?)\s+=.*ID prefix ([a-z]+_)`).FindStringSubmatch(line)
			if m == nil {
				continue
			}
			if want, ok := specGlossaryPrefixes[m[1]]; ok && want != m[2] {
				t.Errorf("serverInstructions glossary: %s ID prefix is %s, spec says %s", m[1], m[2], want)
			}
		}
	}
	config.ToolsMode = ToolsFull

	for _, info := range allToolInfos() {
		idx.check(t, info.Name+" description", info.Description, info.Name)
		raw, _ := json.Marshal(info.InputSchema)
		var schema interface{}
		_ = json.Unmarshal(raw, &schema)
		var walk func(string, interface{})
		walk = func(path string, n interface{}) {
			switch x := n.(type) {
			case map[string]interface{}:
				for k, c := range x {
					if k == "description" {
						if s, ok := c.(string); ok {
							idx.check(t, info.Name+" schema "+path, s, info.Name)
						}
						continue
					}
					walk(path+"."+k, c)
				}
			case []interface{}:
				for _, c := range x {
					walk(path, c)
				}
			}
		}
		walk("", schema)

		hintArgs := map[string]interface{}{"agent_id": "a_0123456789ab", "device_id": "d_0123456789ab",
			"client_id": "c_0123456789ab", "report_id": "rep_0123456789ab", "hypervisor_id": "hv_0123456789ab",
			"tenant_id": "tnt_0123456789ab", "resource_id": "res_0123456789ab", "file_restore_id": "fr_0123456789ab"}
		for _, op := range operationsFromInfo(t, info) {
			for _, hint := range nextStepsFor(info.Name, op, hintArgs) {
				idx.check(t, "next_steps "+info.Name+"/"+op, hint, info.Name)
			}
		}
	}

	// Prompts, rendered with representative arguments.
	srv, err := buildMCPServer()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"slide.welcome", "slide.daily-status", "slide.triage-alerts", "slide.restore-file", "slide.boot-recovery-vm", "slide.dr-runbook"} {
		req, _ := json.Marshal(map[string]interface{}{"jsonrpc": "2.0", "id": 1, "method": "prompts/get",
			"params": map[string]interface{}{"name": name, "arguments": map[string]interface{}{
				"client": "ACME", "hours": "24", "filename": "Q4.xlsx", "agent": "bob", "device": "box1"}}})
		resp := marshalRPCResponse(t, srv.HandleMessage(context.Background(), req))
		raw, _ := json.Marshal(resp["result"])
		var result struct {
			Description string `json:"description"`
			Messages    []struct {
				Content struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"messages"`
		}
		_ = json.Unmarshal(raw, &result)
		if len(result.Messages) == 0 {
			t.Errorf("prompt %s rendered no messages: %v", name, resp)
		}
		for _, m := range result.Messages {
			idx.check(t, "prompt "+name, m.Content.Text, "")
		}
	}

	// slide_help bodies and every operation's live (fake) response.
	for _, info := range allToolInfos() {
		ops := operationsFromInfo(t, info)
		if len(ops) == 0 {
			ops = []string{""}
		}
		for _, op := range ops {
			entry := specContractTable[info.Name][op]
			args, _ := specOpArgs(t, fake.doc, info, op, false, false)
			for k, v := range entry.Args {
				if v == nil {
					delete(args, k)
				} else {
					args[k] = v
				}
			}
			text, isErr, _ := specCallTool(t, info.Name, args)
			if isErr {
				continue // TestSpecContractOperations reports failures
			}
			scope := info.Name
			if info.Name == "slide_help" {
				scope = "" // help text describes every tool
			}
			idx.checkJSON(t, "response "+info.Name+"/"+op, text, scope)
		}
	}
	for known, owner := range specKnownTextIssues {
		if _, hit := specKnownTextHit.Load(known); !hit {
			t.Errorf("specKnownTextIssues entry %q (%s) no longer occurs: delete it", known, owner)
		}
	}
}

// TestSchemaConditionalsAreEnforced drops each per-operation requirement
// in turn and expects the server's input-schema validation (not a handler)
// to reject the call, so grouped `if` blocks (operation enum) and
// withReq / reqEither combinations stay effective.
func TestSchemaConditionalsAreEnforced(t *testing.T) {
	fake := newSpecFakeAPI(t, ToolsFull)
	checked := 0
	for _, info := range allToolInfos() {
		schema := toolSchemaJSON(t, info)
		for _, op := range operationsFromInfo(t, info) {
			base, _ := specOpArgs(t, fake.doc, info, op, false, false)
			for k, v := range specContractTable[info.Name][op].Args {
				if v != nil {
					base[k] = v
				}
			}
			required, anyOf := specSchemaRequirements(schema, op, base)
			groups := anyOf
			for _, r := range required {
				groups = append(groups, []string{r})
			}
			for _, group := range groups {
				args := map[string]interface{}{}
				for k, v := range base {
					args[k] = v
				}
				for _, f := range group {
					delete(args, f)
				}
				text, isErr, _ := specCallTool(t, info.Name, args)
				checked++
				if !isErr || !strings.Contains(text, "schema") {
					t.Errorf("%s/%s without %v was not rejected by the input schema: %s", info.Name, op, group, specTrim(text))
				}
			}
		}
	}
	t.Logf("%d per-operation requirements checked", checked)
}

// TestSpecContractResources reads every slide:// resource against the spec
// fake, so the rollup paths behind resources are held to the same contract.
// slide://docs/openapi is skipped: it fetches the public spec itself.
func TestSpecContractResources(t *testing.T) {
	fake := newSpecFakeAPI(t, ToolsFull)
	srv, err := buildMCPServer()
	if err != nil {
		t.Fatal(err)
	}
	uris := []string{
		resourceURIWelcome, resourceURIHelpGlossary, resourceURIHelpTroubleshoot,
		resourceURIInventory, resourceURIHealth, resourceURIAlertsOpen, resourceURIAuditRecent,
		resourceURILegacyContext,
		"slide://client/c_0123456789ab", "slide://device/d_0123456789ab",
		"slide://agent/a_0123456789ab", "slide://agent/a_0123456789ab/snapshots/recent",
	}
	for _, uri := range uris {
		fake.reset()
		req, _ := json.Marshal(map[string]interface{}{"jsonrpc": "2.0", "id": 1, "method": "resources/read",
			"params": map[string]interface{}{"uri": uri}})
		resp := marshalRPCResponse(t, srv.HandleMessage(context.Background(), req))
		if e, ok := resp["error"]; ok && e != nil {
			t.Errorf("%s: %v", uri, e)
		}
		reqs, violations, egress := fake.snapshot()
		for _, v := range violations {
			t.Errorf("%s: %s", uri, v)
		}
		for _, e := range egress {
			t.Errorf("%s tried to contact a non-Slide host: %s", uri, e)
		}
		t.Logf("%s: %d Slide API requests", uri, len(reqs))
	}
}
