package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// saasFake is a tiny scripted Slide API for slide_saas tests. Handlers are
// keyed by "METHOD /path"; every request is recorded for assertions.
type saasFake struct {
	t        *testing.T
	mu       sync.Mutex
	routes   map[string]func(w http.ResponseWriter, r *http.Request, body []byte)
	requests []saasRecorded
}

type saasRecorded struct {
	Method string
	Path   string
	Query  map[string][]string
	Body   string
}

func newSaasFake(t *testing.T, mode string) *saasFake {
	t.Helper()
	f := &saasFake{t: t, routes: map[string]func(http.ResponseWriter, *http.Request, []byte){}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.requests = append(f.requests, saasRecorded{Method: r.Method, Path: r.URL.Path, Query: r.URL.Query(), Body: string(body)})
		h := f.routes[r.Method+" "+r.URL.Path]
		f.mu.Unlock()
		if h == nil {
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"codes":["err_entity_not_found"],"message":"not found","details":[]}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		h(w, r, body)
	}))
	t.Cleanup(srv.Close)
	setupTestEnv(t, mode)
	useTestHTTPServer(t, srv)
	resetNameCache()
	t.Cleanup(resetNameCache)
	return f
}

func (f *saasFake) json(method, path string, status int, body string) {
	f.routes[method+" "+path] = func(w http.ResponseWriter, _ *http.Request, _ []byte) {
		w.WriteHeader(status)
		io.WriteString(w, body)
	}
}

func (f *saasFake) calls(method, path string) []saasRecorded {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []saasRecorded{}
	for _, r := range f.requests {
		if r.Method == method && r.Path == path {
			out = append(out, r)
		}
	}
	return out
}

func (f *saasFake) total() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

func decodeJSONObject(t *testing.T, s string) map[string]interface{} {
	t.Helper()
	var m map[string]interface{}
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatalf("response is not a JSON object: %v\n%s", err, s)
	}
	return m
}

const saasTenantsFixture = `{"tenants":[
	{"tenant_id":"tnt_aaaaaaaaaaaa","display_name":"Example Corp","primary_domain":"example.com","status":"protected","platform":"m365","external_id":"x","client_id":"c_111111111111","managed_type":"direct","flow_type":"standard","discovery_attempts":[{"status":"completed","error":"","created_at":"2026-11-01T00:00:00Z"},{"status":"failed","error":"boom","created_at":"2026-11-02T00:00:00Z"}]},
	{"tenant_id":"tnt_bbbbbbbbbbbb","display_name":"Sample Labs","primary_domain":"sample.test","status":"paused","platform":"m365","external_id":"y","client_id":"c_222222222222","managed_type":"direct","flow_type":"standard","discovery_attempts":[]}
],"next_offset":2}`

const saasResourcesFixture = `{"resources":[
	{"resource_id":"res_bob000000001","tenant_id":"tnt_aaaaaaaaaaaa","tenant_display_name":"Example Corp","display_name":"Bob Jones","resource_type":"user","status":"protected","platform":"m365","external_id":"e1","properties":"{\"mail\":\"bob@example.com\",\"user_principal_name\":\"bob.jones@example.com\"}","effective_backup_schedule":"0 * * * *","effective_timezone":"UTC","effective_schedule_source":"tenant"},
	{"resource_id":"res_bobby0000002","tenant_id":"tnt_aaaaaaaaaaaa","tenant_display_name":"Example Corp","display_name":"Bobby Tables","resource_type":"user","status":"protected","platform":"m365","external_id":"e2","properties":"{\"mail\":\"bobby@example.com\"}","effective_backup_schedule":"0 * * * *","effective_timezone":"UTC","effective_schedule_source":"tenant"},
	{"resource_id":"res_site00000003","tenant_id":"tnt_aaaaaaaaaaaa","tenant_display_name":"Example Corp","display_name":"Finance Site","resource_type":"site","status":"paused","platform":"m365","external_id":"e3","properties":"{}","effective_backup_schedule":"0 * * * *","effective_timezone":"UTC","effective_schedule_source":"tenant"}
]}`

const saasExchangeAppFixture = `{"application":{"application_id":"app_exch00000001","type":"exchange","status":"protected","resource_id":"res_bob000000001","resource_display_name":"Bob Jones","resource_type":"user","tenant_id":"tnt_aaaaaaaaaaaa","tenant_display_name":"Example Corp","platform":"m365","properties":"{}","retention_years":7,"backup_attempts":[],"effective_backup_schedule":"0 * * * *","effective_timezone":"UTC","effective_schedule_source":"tenant"}}`

func TestSaasToolRegistrationAndModes(t *testing.T) {
	setupTestEnv(t, ToolsReadOnly)
	if !config.IsToolAllowed("slide_saas") {
		t.Fatal("slide_saas must stay visible in read-only mode (per-op gating)")
	}
	reads := map[string]bool{}
	for _, op := range saasOperationEnums {
		reads[op] = isReadOperation("slide_saas", op)
		if isDestructiveOperation("slide_saas", op) {
			t.Errorf("slide_saas/%s should not be full-only (the family has no deletes)", op)
		}
	}
	for _, op := range []string{"list_tenants", "browse", "search", "get_asset", "asset_history", "list_restores", "get_restore_selection"} {
		if !reads[op] {
			t.Errorf("slide_saas/%s should be a read operation", op)
		}
	}
	for _, op := range []string{"update_tenant", "set_resource_protection", "start_backup", "start_discovery", "restore_to_cloud", "create_download_link", "revoke_restore", "set_restore_limit"} {
		if reads[op] {
			t.Errorf("slide_saas/%s must not be allowed in read-only mode", op)
		}
	}
	// "list_resources" is a slide_help read too; make sure the slide_saas
	// classification doesn't leak write ops into the global read list.
	if isReadOperation("slide_agents", "start_backup") {
		t.Error("slide_saas classification leaked into other tools")
	}

	setupTestEnv(t, ToolsFull)
	ann := annotationsForTool("slide_saas")
	if ann.DestructiveHint == nil || !*ann.DestructiveHint || ann.ReadOnlyHint == nil || *ann.ReadOnlyHint {
		t.Errorf("slide_saas annotations should be destructive, not read-only: %+v", ann)
	}
	info := getSaasToolInfo()
	if got := operationsFromInfo(t, info); len(got) != 30 {
		t.Errorf("expected 30 slide_saas operations, got %d", len(got))
	}
	for _, phrase := range []string{"Microsoft 365", "OneDrive", "SharePoint", "recovery point", "Share Link"} {
		if !strings.Contains(info.Description, phrase) {
			t.Errorf("slide_saas description missing %q", phrase)
		}
	}
	if strings.Contains(strings.ToLower(info.Description), "google") {
		t.Error("slide_saas must not claim Google Workspace support (not in the v1.53.0 enums)")
	}
}

func TestSaasListTenantsEnvelopeAndHints(t *testing.T) {
	f := newSaasFake(t, ToolsSafe)
	f.json("GET", "/v1/saas/tenant", 200, saasTenantsFixture)

	out, err := handleSaasTool(map[string]interface{}{"operation": "list_tenants", "limit": float64(2), "status": "protected", "sort_asc": true})
	if err != nil {
		t.Fatal(err)
	}
	calls := f.calls("GET", "/v1/saas/tenant")
	if len(calls) != 1 {
		t.Fatalf("expected one tenant list call, got %d", len(calls))
	}
	q := calls[0].Query
	if q["limit"][0] != "2" || q["status"][0] != "protected" || q["sort_asc"][0] != "true" {
		t.Errorf("filters not forwarded: %v", q)
	}
	m := decodeJSONObject(t, out)
	if m["count"].(float64) != 2 {
		t.Errorf("count = %v", m["count"])
	}
	pg := m["pagination"].(map[string]interface{})
	if pg["next_offset"].(float64) != 2 {
		t.Errorf("next_offset not surfaced: %v", pg)
	}
	if _, ok := pg["total"]; ok {
		t.Error("SaaS lists have no total; don't invent one")
	}
	first := m["data"].([]interface{})[0].(map[string]interface{})
	if first["last_discovery_status"] != "failed" || first["primary_domain"] != "example.com" {
		t.Errorf("tenant summary wrong: %v", first)
	}
	if _, ok := m["next_steps"]; !ok {
		t.Error("expected next_steps on list_tenants")
	}
}

func TestSaasNameHintResolvesTenantForListResources(t *testing.T) {
	f := newSaasFake(t, ToolsSafe)
	f.json("GET", "/v1/saas/tenant", 200, saasTenantsFixture)
	f.json("GET", "/v1/saas/resource", 200, saasResourcesFixture)

	out, err := handleSaasTool(map[string]interface{}{"operation": "list_resources", "name_hint": "sample.test"})
	if err != nil {
		t.Fatal(err)
	}
	res := f.calls("GET", "/v1/saas/resource")
	if len(res) != 1 || res[0].Query["tenant_id"][0] != "tnt_bbbbbbbbbbbb" {
		t.Fatalf("resource list not filtered by resolved tenant: %+v", res)
	}
	m := decodeJSONObject(t, out)
	resolved := m["_resolved"].(map[string]interface{})["resolved"].(map[string]interface{})
	if resolved["id"] != "tnt_bbbbbbbbbbbb" || resolved["kind"] != saasKindTenant {
		t.Errorf("unexpected resolution: %v", resolved)
	}
	first := m["data"].([]interface{})[0].(map[string]interface{})
	if first["email"] != "bob.jones@example.com" && first["email"] != "bob@example.com" {
		t.Errorf("resource summary should surface an email from properties: %v", first)
	}
}

func TestSaasNameHintResolvesResourceScopedByTenant(t *testing.T) {
	f := newSaasFake(t, ToolsSafe)
	f.json("GET", "/v1/saas/resource", 200, saasResourcesFixture)
	f.json("GET", "/v1/saas/resource/res_bob000000001", 200, `{"resource_id":"res_bob000000001","tenant_id":"tnt_aaaaaaaaaaaa","tenant_display_name":"Example Corp","display_name":"Bob Jones","resource_type":"user","status":"protected","platform":"m365","external_id":"e1","properties":"{\"mail\":\"bob@example.com\"}","effective_backup_schedule":"0 * * * *","effective_timezone":"UTC","effective_schedule_source":"tenant"}`)

	t.Run("email resolves uniquely", func(t *testing.T) {
		out, err := handleSaasTool(map[string]interface{}{"operation": "get_resource", "name_hint": "bob@example.com", "tenant_id": "tnt_aaaaaaaaaaaa"})
		if err != nil {
			t.Fatal(err)
		}
		list := f.calls("GET", "/v1/saas/resource")
		if len(list) == 0 || list[0].Query["tenant_id"][0] != "tnt_aaaaaaaaaaaa" {
			t.Fatalf("resolver should scan resources with the tenant filter: %+v", list)
		}
		m := decodeJSONObject(t, out)
		if m["resource_id"] != "res_bob000000001" {
			t.Errorf("wrong resource: %v", m["resource_id"])
		}
		// properties is re-emitted as a JSON object, not an escaped string.
		if _, ok := m["properties"].(map[string]interface{}); !ok {
			t.Errorf("properties should be decoded JSON, got %T", m["properties"])
		}
	})

	t.Run("ambiguous returns candidates without calling the target", func(t *testing.T) {
		before := len(f.calls("GET", "/v1/saas/resource/res_bob000000001"))
		out, err := handleSaasTool(map[string]interface{}{"operation": "start_backup", "name_hint": "bob", "tenant_id": "tnt_aaaaaaaaaaaa"})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, `"name_hint_error": "ambiguous"`) || !strings.Contains(out, "res_bobby0000002") || !strings.Contains(out, "SaaS resource") {
			t.Errorf("expected ambiguous SaaS resource payload, got %s", out)
		}
		if len(f.calls("POST", "/v1/saas/backup")) != 0 || len(f.calls("GET", "/v1/saas/resource/res_bob000000001")) != before {
			t.Error("ambiguous name_hint must not start a backup")
		}
	})

	t.Run("no match suggests slide_saas list call", func(t *testing.T) {
		out, err := handleSaasTool(map[string]interface{}{"operation": "get_resource", "name_hint": "nobody-here", "tenant_id": "tnt_aaaaaaaaaaaa"})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "no_match") || !strings.Contains(out, "slide_saas operation=list_resources") {
			t.Errorf("expected SaaS-specific no_match suggestion, got %s", out)
		}
	})

	t.Run("literal SaaS id in name_hint passes through", func(t *testing.T) {
		n := len(f.calls("GET", "/v1/saas/resource"))
		if _, err := handleSaasTool(map[string]interface{}{"operation": "get_resource", "name_hint": "res_bob000000001"}); err != nil {
			t.Fatal(err)
		}
		if len(f.calls("GET", "/v1/saas/resource")) != n {
			t.Error("a literal res_ id should not trigger a candidate scan")
		}
	})
}

func TestSaasBrowseUsesCursorNeverOffset(t *testing.T) {
	f := newSaasFake(t, ToolsReadOnly)
	f.json("GET", "/v1/saas/application/app_exch00000001", 200, saasExchangeAppFixture)
	f.json("GET", "/v1/saas/asset", 200, `{"asset_versions":[
		{"asset_version_id":"av_folder000001","asset_type":"mail_folder","metadata":"{\"display_name\":\"Inbox\",\"item_count\":42}"},
		{"asset_version_id":"av_msg000000002","asset_type":"message","metadata":"{\"subject\":\"Q3 contract\",\"from\":\"alice@example.com\"}"}
	],"next_cursor":"opaque-cursor-2"}`)

	out, err := handleSaasTool(map[string]interface{}{
		"operation":      "browse",
		"application_id": "app_exch00000001",
		"snapshot_id":    "snp_000000000001",
		"cursor":         "opaque-cursor-1",
		"offset":         float64(10),
		"asset_types":    []interface{}{"mail_folder", "message"},
		"limit":          float64(2),
	})
	if err != nil {
		t.Fatal(err)
	}
	calls := f.calls("GET", "/v1/saas/asset")
	if len(calls) != 1 {
		t.Fatalf("expected one browse call, got %d", len(calls))
	}
	q := calls[0].Query
	if _, ok := q["offset"]; ok {
		t.Error("browse must never send offset (API answers 400 err_saas_browse_offset_not_supported)")
	}
	if q["cursor"][0] != "opaque-cursor-1" || q["tenant_id"][0] != "tnt_aaaaaaaaaaaa" || len(q["asset_types"]) != 2 {
		t.Errorf("unexpected browse query: %v", q)
	}
	m := decodeJSONObject(t, out)
	if m["next_cursor"] != "opaque-cursor-2" {
		t.Errorf("next_cursor not surfaced: %v", m["next_cursor"])
	}
	data := m["data"].([]interface{})
	if data[0].(map[string]interface{})["name"] != "Inbox" || data[1].(map[string]interface{})["name"] != "Q3 contract" {
		t.Errorf("asset summaries should carry a best-effort name: %v", data)
	}
	if !strings.Contains(out, "More rows: repeat the same browse call") {
		t.Error("next_steps should explain cursor paging")
	}

	if _, err := handleSaasTool(map[string]interface{}{
		"operation": "browse", "application_id": "app_exch00000001", "snapshot_id": "snp_000000000001",
		"cursor": "a", "anchor_asset_version_id": "av_x",
	}); err == nil || !strings.Contains(err.Error(), "mutually exclusive") {
		t.Errorf("cursor + anchor should be rejected locally, got %v", err)
	}
}

func TestSaasSearchFromResourceNameHint(t *testing.T) {
	f := newSaasFake(t, ToolsReadOnly)
	f.json("GET", "/v1/saas/resource", 200, saasResourcesFixture)
	f.json("GET", "/v1/saas/application", 200, `{"applications":[
		{"application_id":"app_exch00000001","type":"exchange","status":"protected","resource_id":"res_bob000000001","resource_display_name":"Bob Jones","resource_type":"user","tenant_id":"tnt_aaaaaaaaaaaa","tenant_display_name":"Example Corp","platform":"m365","properties":"{}","retention_years":7,"backup_attempts":[],"effective_backup_schedule":"","effective_timezone":"UTC","effective_schedule_source":"tenant"}
	]}`)
	f.json("POST", "/v1/saas/asset/search", 200, `{"hits":[{"application_id":"app_exch00000001",
		"asset_version":{"asset_version_id":"av_msg000000002","asset_type":"message","metadata":"{\"subject\":\"Q3 contract\"}"},
		"location":{"tenant_id":"tnt_aaaaaaaaaaaa","application_id":"app_exch00000001","snapshot":{"snapshot_id":"snp_000000000001","snapshot_time":"2026-12-01T00:00:00Z"},"parent_asset_version_id":"av_folder000001","anchor_asset_version_id":"av_msg000000002"}}],
		"next_offset":1}`)

	out, err := handleSaasTool(map[string]interface{}{
		"operation": "search", "name_hint": "Bob Jones", "application_type": "exchange", "query": "Q3 contract",
	})
	if err != nil {
		t.Fatal(err)
	}
	posts := f.calls("POST", "/v1/saas/asset/search")
	if len(posts) != 1 {
		t.Fatalf("expected one search call, got %d", len(posts))
	}
	var body SaasAssetSearchRequest
	if err := json.Unmarshal([]byte(posts[0].Body), &body); err != nil {
		t.Fatal(err)
	}
	if body.TenantID != "tnt_aaaaaaaaaaaa" || len(body.ApplicationIDs) != 1 || body.ApplicationIDs[0] != "app_exch00000001" {
		t.Errorf("search should be scoped to the resource's exchange application: %+v", body)
	}
	if len(body.ApplicationTypes) != 1 || body.ApplicationTypes[0] != "exchange" || body.SnapshotAfter == "" || body.SnapshotBefore == "" || body.SnapshotID != "" {
		t.Errorf("time-range search should default its window and keep the type: %+v", body)
	}
	m := decodeJSONObject(t, out)
	hit := m["data"].([]interface{})[0].(map[string]interface{})
	if hit["name"] != "Q3 contract" || hit["snapshot_id"] != "snp_000000000001" || hit["browse"] == nil {
		t.Errorf("hit summary missing restore coordinates: %v", hit)
	}
	if m["pagination"].(map[string]interface{})["next_offset"].(float64) != 1 {
		t.Error("search next_offset not surfaced")
	}
}

func TestSaasRestoreToCloudGuards(t *testing.T) {
	f := newSaasFake(t, ToolsSafe)
	f.json("GET", "/v1/saas/application/app_exch00000001", 200, saasExchangeAppFixture)
	f.json("GET", "/v1/saas/resource/res_bob000000001", 200, `{"resource_id":"res_bob000000001","tenant_id":"tnt_aaaaaaaaaaaa","tenant_display_name":"Example Corp","display_name":"Bob Jones","resource_type":"user","status":"protected","platform":"m365","external_id":"e1","properties":"{}","effective_backup_schedule":"","effective_timezone":"UTC","effective_schedule_source":"tenant"}`)
	f.json("POST", "/v1/saas/restore/cloud", 201, `{"restore_id":"rst_000000000000000000000001","job_ids":["job_r1"]}`)

	base := func() map[string]interface{} {
		return map[string]interface{}{
			"operation":          "restore_to_cloud",
			"target_resource_id": "res_bob000000001",
			"application_id":     "app_exch00000001",
			"snapshot_id":        "snp_000000000001",
			"asset_version_ids":  []interface{}{"av_msg000000002"},
			"restore_location":   "recovery_folder",
		}
	}

	t.Run("in_place_overwrite is full-mode only", func(t *testing.T) {
		args := base()
		args["restore_location"] = "in_place_overwrite"
		n := f.total()
		_, err := handleSaasTool(args)
		if err == nil || !strings.Contains(err.Error(), "full") {
			t.Fatalf("expected full-mode refusal, got %v", err)
		}
		if f.total() != n {
			t.Error("refused overwrite must not call the API")
		}
	})

	t.Run("selection needs ids xor entire_snapshot", func(t *testing.T) {
		args := base()
		delete(args, "asset_version_ids")
		if _, err := handleSaasTool(args); err == nil || !strings.Contains(err.Error(), "entire_snapshot") {
			t.Fatalf("empty selection must be rejected, got %v", err)
		}
		args["asset_version_ids"] = []interface{}{"av_x"}
		args["entire_snapshot"] = true
		if _, err := handleSaasTool(args); err == nil {
			t.Fatal("ids + entire_snapshot must be rejected")
		}
		if len(f.calls("POST", "/v1/saas/restore/cloud")) != 0 {
			t.Error("invalid selections must not reach the API")
		}
	})

	t.Run("tenant mismatch is rejected", func(t *testing.T) {
		args := base()
		args["tenant_id"] = "tnt_bbbbbbbbbbbb"
		if _, err := handleSaasTool(args); err == nil || !strings.Contains(err.Error(), "belongs to tenant") {
			t.Fatalf("expected tenant mismatch error, got %v", err)
		}
	})

	t.Run("recovery_folder restore builds the payload", func(t *testing.T) {
		out, err := handleSaasTool(base())
		if err != nil {
			t.Fatal(err)
		}
		posts := f.calls("POST", "/v1/saas/restore/cloud")
		if len(posts) != 1 {
			t.Fatalf("expected one cloud restore call, got %d", len(posts))
		}
		var body struct {
			Payload SaasCloudRestorePayload `json:"payload"`
		}
		if err := json.Unmarshal([]byte(posts[0].Body), &body); err != nil {
			t.Fatal(err)
		}
		p := body.Payload
		if p.TenantID != "tnt_aaaaaaaaaaaa" || p.TargetResourceID != "res_bob000000001" || p.RestoreLocation != "recovery_folder" {
			t.Errorf("bad payload: %+v", p)
		}
		if len(p.Selection) != 1 || p.Selection[0].ResourceID != "res_bob000000001" || p.Selection[0].EntireSnapshot {
			t.Errorf("selection resource_id should be looked up from the application: %+v", p.Selection)
		}
		if !strings.Contains(out, "rst_000000000000000000000001") || !strings.Contains(out, "Bob Jones") {
			t.Errorf("response should name the restore and its target: %s", out)
		}
	})

	t.Run("full mode allows in_place_overwrite", func(t *testing.T) {
		config.ToolsMode = ToolsFull
		defer func() { config.ToolsMode = ToolsSafe }()
		args := base()
		args["restore_location"] = "in_place_overwrite"
		if _, err := handleSaasTool(args); err != nil {
			t.Fatalf("full mode should allow overwrite: %v", err)
		}
	})
}

func TestSaasDownloadLinkAndLinkManagement(t *testing.T) {
	f := newSaasFake(t, ToolsSafe)
	f.json("GET", "/v1/saas/application/app_exch00000001", 200, saasExchangeAppFixture)
	f.json("POST", "/v1/saas/restore/link", 201, `{"restore_id":"rst_link","url":"https://example.invalid/dl","expires_at":"2026-12-04T00:00:00Z"}`)
	f.json("PATCH", "/v1/saas/restore/rst_link/limit", 204, ``)
	f.json("POST", "/v1/saas/restore/rst_link/revoke", 204, ``)
	f.json("POST", "/v1/saas/restore/rst_link/revive", 200, `{"expires_at":"2026-12-05T00:00:00Z"}`)
	f.json("PATCH", "/v1/saas/restore/rst_link/expiry", 200, `{"expires_at":"2026-12-06T00:00:00Z"}`)
	f.json("POST", "/v1/saas/restore/rst_link/cancel", 204, ``)

	out, err := handleSaasTool(map[string]interface{}{
		"operation": "create_download_link", "download_format": "pst",
		"application_id": "app_exch00000001", "snapshot_id": "snp_000000000001", "entire_snapshot": true,
	})
	if err != nil {
		t.Fatal(err)
	}
	var req SaasRestoreLinkRequest
	if err := json.Unmarshal([]byte(f.calls("POST", "/v1/saas/restore/link")[0].Body), &req); err != nil {
		t.Fatal(err)
	}
	if req.Mode != "direct" || req.TTLSeconds != 86400 || req.Payload.Format != "pst" || req.Payload.TenantID != "tnt_aaaaaaaaaaaa" {
		t.Errorf("defaults/tenant lookup wrong: %+v", req)
	}
	if g := req.Payload.Selection[0]; !g.EntireSnapshot || len(g.AssetVersionIDs) != 0 || g.ResourceID != "res_bob000000001" {
		t.Errorf("entire_snapshot group wrong: %+v", g)
	}
	if !strings.Contains(out, "https://example.invalid/dl") {
		t.Errorf("url missing: %s", out)
	}

	if _, err := handleSaasTool(map[string]interface{}{"operation": "set_restore_limit", "restore_id": "rst_link"}); err == nil {
		t.Error("set_restore_limit without max_redemptions/remove_limit must not silently remove the limit")
	}
	if _, err := handleSaasTool(map[string]interface{}{"operation": "set_restore_limit", "restore_id": "rst_link", "remove_limit": true}); err != nil {
		t.Fatal(err)
	}
	if body := f.calls("PATCH", "/v1/saas/restore/rst_link/limit")[0].Body; body != "{}" {
		t.Errorf("remove_limit should send an empty body, got %q", body)
	}
	if _, err := handleSaasTool(map[string]interface{}{"operation": "set_restore_limit", "restore_id": "rst_link", "max_redemptions": float64(3)}); err != nil {
		t.Fatal(err)
	}
	if body := f.calls("PATCH", "/v1/saas/restore/rst_link/limit")[1].Body; body != `{"max_redemptions":3}` {
		t.Errorf("limit body = %q", body)
	}
	for _, op := range []string{"revoke_restore", "revive_restore", "cancel_restore"} {
		out, err := handleSaasTool(map[string]interface{}{"operation": op, "restore_id": "rst_link"})
		if err != nil {
			t.Fatalf("%s: %v", op, err)
		}
		decodeJSONObject(t, out)
	}
	out, err = handleSaasTool(map[string]interface{}{"operation": "set_restore_expiry", "restore_id": "rst_link", "ttl_seconds": float64(3600)})
	if err != nil || !strings.Contains(out, "2026-12-06") {
		t.Fatalf("set_restore_expiry: %v %s", err, out)
	}
	if body := f.calls("PATCH", "/v1/saas/restore/rst_link/expiry")[0].Body; body != `{"new_ttl_seconds":3600}` {
		t.Errorf("expiry body = %q", body)
	}
}

func TestSaasTenantAndResourceUpdatesValidate(t *testing.T) {
	f := newSaasFake(t, ToolsSafe)
	f.json("PATCH", "/v1/saas/tenant/tnt_aaaaaaaaaaaa", 200, `{"tenant_id":"tnt_aaaaaaaaaaaa","display_name":"Example Corp","status":"paused","platform":"m365","external_id":"x","primary_domain":"example.com","client_id":"c_1","managed_type":"direct","auto_protection_enabled":true,"retention_years":7,"flow_type":"standard","discovery_attempts":[],"backup_schedule":"0 * * * *","timezone":"UTC"}`)
	f.json("PATCH", "/v1/saas/resource/res_site00000003", 200, `{"resource_id":"res_site00000003","tenant_id":"tnt_aaaaaaaaaaaa","resource_type":"site","display_name":"Finance Site","previous_status":"paused","new_status":"protected","tenant_display_name":"Example Corp","platform":"m365"}`)

	bad := []map[string]interface{}{
		{"operation": "update_tenant", "tenant_id": "tnt_aaaaaaaaaaaa"},
		{"operation": "update_tenant", "tenant_id": "tnt_aaaaaaaaaaaa", "backup_schedule": "0 * * * *"},
		{"operation": "update_tenant", "tenant_id": "tnt_aaaaaaaaaaaa", "status": "unprotected"},
		{"operation": "update_tenant", "tenant_id": "tnt_aaaaaaaaaaaa", "status": "protected", "paused_until": "2026-12-31T00:00:00Z"},
		{"operation": "set_resource_protection", "resource_id": "res_site00000003"},
	}
	for _, args := range bad {
		if _, err := handleSaasTool(args); err == nil {
			t.Errorf("expected local validation error for %v", args)
		}
	}
	if f.total() != 0 {
		t.Errorf("invalid updates must not reach the API (%d calls)", f.total())
	}

	if _, err := handleSaasTool(map[string]interface{}{"operation": "update_tenant", "tenant_id": "tnt_aaaaaaaaaaaa", "status": "paused", "paused_until": "2026-12-31T00:00:00Z", "auto_protection_enabled": false}); err != nil {
		t.Fatal(err)
	}
	body := decodeJSONObject(t, f.calls("PATCH", "/v1/saas/tenant/tnt_aaaaaaaaaaaa")[0].Body)
	if body["status"] != "paused" || body["paused_until"] != "2026-12-31T00:00:00Z" || body["auto_protection_enabled"] != false || len(body) != 3 {
		t.Errorf("tenant patch body wrong: %v", body)
	}
	out, err := handleSaasTool(map[string]interface{}{"operation": "set_resource_protection", "resource_id": "res_site00000003", "status": "protected"})
	if err != nil || !strings.Contains(out, `"new_status":"protected"`) {
		t.Fatalf("set_resource_protection: %v %s", err, out)
	}
}

func TestSaasErrorMapping(t *testing.T) {
	f := newSaasFake(t, ToolsSafe)
	f.json("GET", "/v1/saas/tenant/tnt_restricted01", 403, `{"codes":["err_insufficient_permissions","err_saas_tenant_restricted"],"message":"forbidden","details":[]}`)
	f.json("GET", "/v1/saas/tenant/tnt_noperm000001", 403, `{"codes":["err_insufficient_permissions"],"message":"forbidden","details":[]}`)
	var linkCalls atomic.Int32
	f.routes["POST /v1/saas/restore/link"] = func(w http.ResponseWriter, _ *http.Request, _ []byte) {
		linkCalls.Add(1)
		w.Header().Set("Retry-After", "7200")
		w.WriteHeader(http.StatusTooManyRequests)
		io.WriteString(w, `{"codes":["err_saas_restore_volume_paused"],"message":"too many requests","details":["Restores resume at 2026-12-03T20:00:00Z"]}`)
	}

	_, err := handleSaasTool(map[string]interface{}{"operation": "get_tenant", "tenant_id": "tnt_restricted01"})
	if err == nil || !strings.Contains(err.Error(), "No token permission fixes this") || !strings.Contains(err.Error(), "err_saas_tenant_restricted") {
		t.Errorf("restricted tenant message wrong: %v", err)
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != 403 {
		t.Error("mapped error should still wrap the APIError")
	}

	_, err = handleSaasTool(map[string]interface{}{"operation": "get_tenant", "tenant_id": "tnt_noperm000001"})
	if err == nil || !strings.Contains(err.Error(), "`saas_tenant:read`") {
		t.Errorf("missing-permission message should name the permission: %v", err)
	}

	_, err = handleSaasTool(map[string]interface{}{
		"operation": "create_download_link", "download_format": "zip", "tenant_id": "tnt_aaaaaaaaaaaa",
		"selection": []interface{}{map[string]interface{}{"resource_id": "res_bob000000001", "application_id": "app_exch00000001", "snapshot_id": "snp_000000000001", "asset_version_ids": []interface{}{"av_1"}}},
	})
	if err == nil || !strings.Contains(err.Error(), "Do NOT retry") || !strings.Contains(err.Error(), "Restores resume at") {
		t.Errorf("volume-paused message wrong: %v", err)
	}
	if linkCalls.Load() != 1 {
		t.Errorf("POST must not be retried on 429, got %d calls", linkCalls.Load())
	}
}

func TestSaasStartBackupAndDiscovery(t *testing.T) {
	f := newSaasFake(t, ToolsSafe)
	f.json("POST", "/v1/saas/backup", 201, `{"backups":[{"backup_id":"job_b1","tenant_id":"tnt_aaaaaaaaaaaa","resource_id":"res_bob000000001","application_id":"app_exch00000001","application_type":"exchange","status":"pending","progress":0,"error":"","already_active":false}]}`)
	f.json("POST", "/v1/saas/discovery", 201, `{"discovery_id":"job_d1","tenant_id":"tnt_aaaaaaaaaaaa","status":"pending","progress":0,"error":"","already_active":true}`)

	out, err := handleSaasTool(map[string]interface{}{"operation": "start_backup", "resource_id": "res_bob000000001"})
	if err != nil {
		t.Fatal(err)
	}
	if body := f.calls("POST", "/v1/saas/backup")[0].Body; body != `{"resource_id":"res_bob000000001"}` {
		t.Errorf("backup body = %q", body)
	}
	if !strings.Contains(out, "get_backup backup_id=job_b1") {
		t.Errorf("next_steps should reference the new backup: %s", out)
	}
	out, err = handleSaasTool(map[string]interface{}{"operation": "start_discovery", "tenant_id": "tnt_aaaaaaaaaaaa"})
	if err != nil || !strings.Contains(out, `"already_active":true`) || !strings.Contains(out, "discovery_id=job_d1") {
		t.Fatalf("start_discovery: %v %s", err, out)
	}
}

func TestSaasPathEscaping(t *testing.T) {
	if got := saasPath("tenant", "../agent"); got != "/v1/saas/tenant/..%2Fagent" {
		t.Errorf("IDs must be path-escaped, got %s", got)
	}
}

// TestSaasThroughMCPProtocol drives slide_saas through the SDK server so
// input-schema conditionals and output-schema validation are exercised.
func TestSaasThroughMCPProtocol(t *testing.T) {
	f := newSaasFake(t, ToolsReadOnly)
	f.json("GET", "/v1/saas/tenant", 200, saasTenantsFixture)
	f.json("GET", "/v1/saas/tenant/tnt_aaaaaaaaaaaa", 200, `{"tenant_id":"tnt_aaaaaaaaaaaa","display_name":"Example Corp","status":"protected","platform":"m365","external_id":"x","primary_domain":"example.com","client_id":"c_1","managed_type":"direct","auto_protection_enabled":true,"retention_years":7,"flow_type":"standard","discovery_attempts":[],"backup_schedule":"0 * * * *","timezone":"UTC"}`)

	srv, err := buildMCPServer()
	if err != nil {
		t.Fatal(err)
	}
	call := func(args map[string]interface{}) map[string]interface{} {
		argsJSON, _ := json.Marshal(args)
		req := []byte(fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"slide_saas","arguments":%s}}`, argsJSON))
		return marshalRPCResponse(t, srv.HandleMessage(context.Background(), req))
	}

	for _, args := range []map[string]interface{}{
		{"operation": "list_tenants"},
		{"operation": "get_tenant", "tenant_id": "tnt_aaaaaaaaaaaa"},
		{"operation": "get_tenant", "name_hint": "Example"},
	} {
		resp := call(args)
		if resp["error"] != nil {
			t.Fatalf("%v: rpc error %v", args, resp["error"])
		}
		result := requireObject(t, resp["result"], "result")
		if result["isError"] == true || result["structuredContent"] == nil {
			t.Errorf("%v: expected structured success, got %v", args, result)
		}
	}

	// Read-only mode blocks writes before any API call.
	n := f.total()
	resp := call(map[string]interface{}{"operation": "start_discovery", "tenant_id": "tnt_aaaaaaaaaaaa"})
	result := requireObject(t, resp["result"], "result")
	if result["isError"] != true || f.total() != n {
		t.Errorf("read-only mode must reject start_discovery without calling the API: %v", result)
	}

	// Conditional schema: get_tenant without tenant_id or name_hint.
	resp = call(map[string]interface{}{"operation": "get_tenant"})
	if resp["error"] == nil {
		if r, ok := resp["result"].(map[string]interface{}); !ok || r["isError"] != true {
			t.Errorf("get_tenant without an id should fail: %v", resp)
		}
	}
}
