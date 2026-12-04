package main

// Tests for the Slide API v1.53.0 agent / hypervisor / device / recovery /
// file-push surfaces. Every test talks to an httptest fake of the Slide
// API with synthetic fixtures only.

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

type agentsFakeRoute struct {
	status int
	body   string
}

type agentsRecordedRequest struct {
	Method   string
	Path     string
	RawQuery string
	Body     map[string]interface{}
}

// agentsFakeAPI is a tiny route table keyed by "METHOD /path" (query ignored)
// that records every request it receives.
type agentsFakeAPI struct {
	t      *testing.T
	mu     sync.Mutex
	routes map[string]agentsFakeRoute
	reqs   []agentsRecordedRequest
}

func newAgentsFakeAPI(t *testing.T, mode string, routes map[string]agentsFakeRoute) *agentsFakeAPI {
	t.Helper()
	f := &agentsFakeAPI{t: t, routes: routes}
	if _, ok := f.routes["GET /v1/client"]; !ok {
		f.routes["GET /v1/client"] = agentsFakeRoute{200, `{"data":[],"pagination":{"total":0}}`}
	}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	setupTestEnv(t, mode)
	useTestHTTPServer(t, srv)
	resetNameCache()
	return f
}

func (f *agentsFakeAPI) serve(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	rec := agentsRecordedRequest{Method: r.Method, Path: r.URL.Path, RawQuery: r.URL.RawQuery}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &rec.Body); err != nil {
			f.t.Errorf("%s %s: request body is not a JSON object: %v", r.Method, r.URL.Path, err)
		}
	}
	f.mu.Lock()
	f.reqs = append(f.reqs, rec)
	route, ok := f.routes[r.Method+" "+r.URL.Path]
	f.mu.Unlock()
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(route.status)
	_, _ = w.Write([]byte(route.body))
}

// last returns the most recent request for METHOD /path, failing if none.
func (f *agentsFakeAPI) last(method, path string) agentsRecordedRequest {
	f.t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.reqs) - 1; i >= 0; i-- {
		if f.reqs[i].Method == method && f.reqs[i].Path == path {
			return f.reqs[i]
		}
	}
	f.t.Fatalf("no %s %s request recorded (saw %d requests)", method, path, len(f.reqs))
	return agentsRecordedRequest{}
}

func (f *agentsFakeAPI) count(method, path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.reqs {
		if r.Method == method && r.Path == path {
			n++
		}
	}
	return n
}

const agentsFixtureAgentJSON = `{
  "agent_id":"a_aaaaaaaaaaaa","device_id":"d_dddddddddddd","display_name":"Test NAS",
  "hostname":"nas-test","agent_type":"nas","agent_mode":"workstation","agent_mode_source":"manual",
  "alert_not_backing_up_minutes":0,"alert_not_checking_in_minutes":43200,"backup_interval_minutes":60,
  "nas_unc_path":"\\\\nas01\\share","nas_smb_username":"backupuser",
  "hypervisor":"hv_hhhhhhhhhhhh",
  "disks":[{"disk_id":"d_111111111111","include":true,"file_path":"D:\\VMs\\guest.vhdx","size_in_bytes":1024}],
  "volumes":[{"volume_id":"v_1","include":true,"mount_points":["C:"],"layout":"mirrored","member_disk_ids":["disk_1","disk_2"]}]
}`

const agentsFixtureHypervisorJSON = `{"hypervisor_id":"hv_hhhhhhhhhhhh","device_id":"d_dddddddddddd","agent_id":"a_hosthosthost",
  "hypervisor_type":"hyperv","display_name":"Lab Hyper-V Host","auto_protect":false,
  "default_snapshot_consistency":"application","state":"connected","protected_guest_count":1,
  "unprotected_guest_count":2,"created":"2026-01-01T00:00:00Z","updated":"2026-01-02T00:00:00Z"}`

const agentsFixtureVMJSON = `{"vm_id":"564d7dc3-0dda-1234-5678-9abcdef01234","hypervisor_id":"hv_hhhhhhhhhhhh",
  "display_name":"guest-01","power_state":"running","guest_tools_present":true,"cbt_available":true,
  "cpu_count":2,"memory_bytes":4294967296,"protected":false,"last_seen":"2026-01-02T00:00:00Z",
  "disks":[{"disk_id":"disk-a","file_path":"D:\\VMs\\guest-01.vhdx","disk_size_bytes":10737418240,"cbt_supported":true}],
  "guest_os_info":{"hostname":"GUEST-01","os_name":"Windows Server"}}`

func decodeAgentsJSONObject(t *testing.T, out string) map[string]interface{} {
	t.Helper()
	var m map[string]interface{}
	if err := json.Unmarshal([]byte(out), &m); err != nil {
		t.Fatalf("response is not a JSON object: %v\n%s", err, out)
	}
	return m
}

func TestAgentStructDecodesV153Fields(t *testing.T) {
	newAgentsFakeAPI(t, ToolsSafe, map[string]agentsFakeRoute{
		"GET /v1/agent/a_aaaaaaaaaaaa": {200, agentsFixtureAgentJSON},
	})
	out, err := handleAgentsTool(map[string]interface{}{"operation": "get", "agent_id": "a_aaaaaaaaaaaa"})
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	m := decodeAgentsJSONObject(t, out)
	for _, key := range []string{"agent_type", "agent_mode", "agent_mode_source", "backup_interval_minutes",
		"alert_not_checking_in_minutes", "nas_unc_path", "nas_smb_username", "hypervisor", "disks"} {
		if _, ok := m[key]; !ok {
			t.Errorf("agent response dropped %q: %s", key, out)
		}
	}
	// A zero threshold means "mode default" and must not be dropped.
	if v, ok := m["alert_not_backing_up_minutes"]; !ok || v.(float64) != 0 {
		t.Errorf("alert_not_backing_up_minutes=0 should be preserved, got %v (present=%v)", v, ok)
	}
	vols := m["volumes"].([]interface{})
	vol := vols[0].(map[string]interface{})
	if vol["layout"] != "mirrored" || vol["member_disk_ids"] == nil {
		t.Errorf("volume layout/member_disk_ids dropped: %v", vol)
	}
}

func TestAgentListAgentTypeFilter(t *testing.T) {
	f := newAgentsFakeAPI(t, ToolsReadOnly, map[string]agentsFakeRoute{
		"GET /v1/agent": {200, `{"data":[` + agentsFixtureAgentJSON + `],"pagination":{"total":1}}`},
	})
	if _, err := handleAgentsTool(map[string]interface{}{
		"operation": "list", "agent_type": "nas", "paired_after": "2026-01-01T00:00:00Z",
	}); err != nil {
		t.Fatalf("list: %v", err)
	}
	q := f.last("GET", "/v1/agent").RawQuery
	if !strings.Contains(q, "agent_type=nas") || !strings.Contains(q, "paired_after=") {
		t.Errorf("list did not forward filters: %q", q)
	}
	if _, err := handleAgentsTool(map[string]interface{}{"operation": "list", "agent_type": "macos"}); err == nil ||
		!strings.Contains(err.Error(), "agent_type must be one of") {
		t.Errorf("expected agent_type validation error, got %v", err)
	}
}

func TestAgentCreateAndPairForwardClientID(t *testing.T) {
	f := newAgentsFakeAPI(t, ToolsSafe, map[string]agentsFakeRoute{
		"POST /v1/agent":      {201, `{"agent_id":"a_aaaaaaaaaaaa","display_name":"New","pair_code":"ABC123"}`},
		"POST /v1/agent/pair": {200, agentsFixtureAgentJSON},
	})
	if _, err := handleAgentsTool(map[string]interface{}{
		"operation": "create", "device_id": "d_dddddddddddd", "display_name": "New", "client_id": "c_cccccccccccc",
	}); err != nil {
		t.Fatalf("create: %v", err)
	}
	if got := f.last("POST", "/v1/agent").Body["client_id"]; got != "c_cccccccccccc" {
		t.Errorf("create client_id=%v", got)
	}
	if _, err := handleAgentsTool(map[string]interface{}{
		"operation": "pair", "device_id": "d_dddddddddddd", "pair_code": "ABC123", "client_id": "c_cccccccccccc",
	}); err != nil {
		t.Fatalf("pair: %v", err)
	}
	if got := f.last("POST", "/v1/agent/pair").Body["client_id"]; got != "c_cccccccccccc" {
		t.Errorf("pair client_id=%v", got)
	}
}

func TestAgentUpdateV153Fields(t *testing.T) {
	const secret = "smb-Secret-Value-123"
	f := newAgentsFakeAPI(t, ToolsSafe, map[string]agentsFakeRoute{
		"PATCH /v1/agent/a_aaaaaaaaaaaa": {200, agentsFixtureAgentJSON},
	})
	out, err := handleAgentsTool(map[string]interface{}{
		"operation":                     "update",
		"agent_id":                      "a_aaaaaaaaaaaa",
		"agent_mode":                    "workstation",
		"backup_interval_minutes":       float64(120),
		"alert_not_backing_up_minutes":  float64(0),
		"alert_not_checking_in_minutes": float64(2880),
		"client_id":                     "",
		"nas_unc_path":                  `\\nas02\finance`,
		"nas_smb_username":              "svc-backup",
		"nas_smb_password":              secret,
	})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if strings.Contains(out, secret) {
		t.Fatalf("update response echoed the SMB password")
	}
	body := f.last("PATCH", "/v1/agent/a_aaaaaaaaaaaa").Body
	want := map[string]interface{}{
		"agent_mode": "workstation", "backup_interval_minutes": float64(120),
		"alert_not_backing_up_minutes": float64(0), "alert_not_checking_in_minutes": float64(2880),
		"client_id": "", "nas_unc_path": `\\nas02\finance`, "nas_smb_username": "svc-backup",
		"nas_smb_password": secret,
	}
	for k, v := range want {
		if body[k] != v {
			t.Errorf("PATCH body %s=%v, want %v", k, body[k], v)
		}
	}

	for _, tc := range []struct {
		args map[string]interface{}
		want string
	}{
		{map[string]interface{}{"backup_interval_minutes": float64(10)}, "backup_interval_minutes must be 30-1440"},
		{map[string]interface{}{"agent_mode": "laptop"}, "agent_mode must be one of"},
		{map[string]interface{}{"alert_not_checking_in_minutes": float64(600000)}, "0-525600"},
		{map[string]interface{}{}, "provide at least one field"},
	} {
		args := map[string]interface{}{"operation": "update", "agent_id": "a_aaaaaaaaaaaa"}
		for k, v := range tc.args {
			args[k] = v
		}
		if _, err := handleAgentsTool(args); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("update %v: expected error containing %q, got %v", tc.args, tc.want, err)
		}
	}
}

func TestAgentUpdateRedactsSMBPasswordFromErrors(t *testing.T) {
	const secret = "echoed-Secret-987"
	newAgentsFakeAPI(t, ToolsSafe, map[string]agentsFakeRoute{
		"PATCH /v1/agent/a_aaaaaaaaaaaa": {400, `{"code":"err_bad_request","message":"bad password echoed-Secret-987"}`},
	})
	_, err := handleAgentsTool(map[string]interface{}{
		"operation": "update", "agent_id": "a_aaaaaaaaaaaa", "nas_smb_password": secret,
	})
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), secret) || !strings.Contains(err.Error(), "[REDACTED]") {
		t.Errorf("SMB password not redacted from error: %v", err)
	}
}

func TestAgentCreateNAS(t *testing.T) {
	const secret = "nas-Secret-Value-456"
	f := newAgentsFakeAPI(t, ToolsSafe, map[string]agentsFakeRoute{
		"GET /v1/device":     {200, `{"data":[{"device_id":"d_dddddddddddd","display_name":"Main Box","hostname":"slide-main"}],"pagination":{"total":1}}`},
		"POST /v1/nas-agent": {201, agentsFixtureAgentJSON},
	})
	out, err := handleAgentsTool(map[string]interface{}{
		"operation":        "create_nas",
		"name_hint":        "main box",
		"display_name":     "Finance share",
		"nas_unc_path":     `\\nas01\finance`,
		"timezone":         "America/New_York",
		"client_id":        "c_cccccccccccc",
		"nas_smb_username": "backupuser",
		"nas_smb_password": secret,
	})
	if err != nil {
		t.Fatalf("create_nas: %v", err)
	}
	if strings.Contains(out, secret) {
		t.Fatal("create_nas response echoed the SMB password")
	}
	if !strings.Contains(out, `"_resolved"`) || !strings.Contains(out, "next_steps") {
		t.Errorf("expected _resolved + next_steps in create_nas response: %s", out)
	}
	body := f.last("POST", "/v1/nas-agent").Body
	if body["device_id"] != "d_dddddddddddd" || body["nas_smb_password"] != secret ||
		body["timezone"] != "America/New_York" || body["client_id"] != "c_cccccccccccc" {
		t.Errorf("unexpected create_nas body: %v", body)
	}

	if _, err := handleAgentsTool(map[string]interface{}{
		"operation": "create_nas", "device_id": "d_dddddddddddd", "display_name": "x",
		"nas_unc_path": `\\nas\x`, "timezone": "UTC", "nas_smb_password": secret,
	}); err == nil || !strings.Contains(err.Error(), "requires nas_smb_username") || strings.Contains(err.Error(), secret) {
		t.Errorf("expected username-required error without the secret, got %v", err)
	}
	if _, err := handleAgentsTool(map[string]interface{}{
		"operation": "create_nas", "device_id": "d_dddddddddddd", "display_name": "x", "nas_unc_path": `\\nas\x`,
	}); err == nil || !strings.Contains(err.Error(), "timezone is required") {
		t.Errorf("expected timezone-required error, got %v", err)
	}
}

func TestAgentCreateNASRedactsPasswordFromAPIError(t *testing.T) {
	const secret = "nas-Echo-Secret-000"
	newAgentsFakeAPI(t, ToolsSafe, map[string]agentsFakeRoute{
		"POST /v1/nas-agent": {400, `{"code":"err_smb_auth_failed","message":"login failed for backupuser/nas-Echo-Secret-000"}`},
	})
	_, err := handleAgentsTool(map[string]interface{}{
		"operation": "create_nas", "device_id": "d_dddddddddddd", "display_name": "x", "nas_unc_path": `\\nas\x`,
		"timezone": "UTC", "nas_smb_username": "backupuser", "nas_smb_password": secret,
	})
	if err == nil || strings.Contains(err.Error(), secret) || !strings.Contains(err.Error(), "err_smb_auth_failed") {
		t.Errorf("expected redacted SMB error, got %v", err)
	}
}

func TestAgentResetServices(t *testing.T) {
	f := newAgentsFakeAPI(t, ToolsSafe, map[string]agentsFakeRoute{
		"POST /v1/agent/a_aaaaaaaaaaaa/service/reset": {200, ``},
	})
	out, err := handleAgentsTool(map[string]interface{}{"operation": "reset_services", "agent_id": "a_aaaaaaaaaaaa"})
	if err != nil {
		t.Fatalf("reset_services: %v", err)
	}
	if f.count("POST", "/v1/agent/a_aaaaaaaaaaaa/service/reset") != 1 {
		t.Error("reset endpoint not called exactly once")
	}
	if !strings.Contains(out, `"reset":true`) || !strings.Contains(out, "list_services") {
		t.Errorf("unexpected reset_services response: %s", out)
	}
}

func TestHypervisorOperations(t *testing.T) {
	vmPath := "/v1/hypervisor/hv_hhhhhhhhhhhh/vm/564d7dc3-0dda-1234-5678-9abcdef01234"
	f := newAgentsFakeAPI(t, ToolsSafe, map[string]agentsFakeRoute{
		"GET /v1/hypervisor":                    {200, `{"data":[` + agentsFixtureHypervisorJSON + `],"pagination":{"total":1}}`},
		"POST /v1/hypervisor":                   {201, agentsFixtureHypervisorJSON},
		"GET /v1/hypervisor/hv_hhhhhhhhhhhh":    {200, agentsFixtureHypervisorJSON},
		"PATCH /v1/hypervisor/hv_hhhhhhhhhhhh":  {200, agentsFixtureHypervisorJSON},
		"GET /v1/hypervisor/capable-agents":     {200, `{"data":[{"agent_id":"a_hosthosthost","display_name":"","hostname":"HV01","computed_name":"HV01","device_id":"d_dddddddddddd","platform":"Windows Server","os_version":"10.0","last_seen":"2026-01-02T00:00:00Z"}],"pagination":{"total":1}}`},
		"GET /v1/hypervisor/hv_hhhhhhhhhhhh/vm": {200, `{"data":[` + agentsFixtureVMJSON + `],"pagination":{"total":1}}`},
		"GET " + vmPath:                         {200, agentsFixtureVMJSON},
		"POST " + vmPath + "/protect":           {201, agentsFixtureAgentJSON},
		"GET /v1/agent":                         {200, `{"data":[{"agent_id":"a_hosthosthost","device_id":"d_dddddddddddd","display_name":"HV01","hostname":"HV01"}],"pagination":{"total":1}}`},
	})

	t.Run("list_hypervisors forwards filters and validates sort_by", func(t *testing.T) {
		out, err := handleAgentsTool(map[string]interface{}{
			"operation": "list_hypervisors", "device_id": "d_dddddddddddd", "hypervisor_type": "hyperv",
			"sort_by": "created", "limit": float64(5),
		})
		if err != nil {
			t.Fatalf("list_hypervisors: %v", err)
		}
		q := f.last("GET", "/v1/hypervisor").RawQuery
		for _, want := range []string{"device_id=d_dddddddddddd", "hypervisor_type=hyperv", "sort_by=created", "limit=5"} {
			if !strings.Contains(q, want) {
				t.Errorf("query %q missing %q", q, want)
			}
		}
		if !strings.Contains(out, "hv_hhhhhhhhhhhh") || !strings.Contains(out, "list_hypervisor_vms") {
			t.Errorf("unexpected list_hypervisors response: %s", out)
		}
		if _, err := handleAgentsTool(map[string]interface{}{"operation": "list_hypervisors", "sort_by": "hostname"}); err == nil ||
			!strings.Contains(err.Error(), "sort_by must be one of") {
			t.Errorf("expected sort_by validation error, got %v", err)
		}
	})

	t.Run("get_hypervisor resolves name_hint", func(t *testing.T) {
		resetNameCache()
		out, err := handleAgentsTool(map[string]interface{}{"operation": "get_hypervisor", "name_hint": "lab hyper"})
		if err != nil {
			t.Fatalf("get_hypervisor: %v", err)
		}
		if !strings.Contains(out, `"_resolved"`) || !strings.Contains(out, `"kind":"hypervisor"`) {
			t.Errorf("expected hypervisor _resolved block: %s", out)
		}
		// A literal hv_ ID passed as name_hint short-circuits the resolver.
		before := f.count("GET", "/v1/hypervisor")
		resetNameCache()
		if _, err := handleAgentsTool(map[string]interface{}{"operation": "get_hypervisor", "name_hint": "hv_hhhhhhhhhhhh"}); err != nil {
			t.Fatalf("get_hypervisor by literal id: %v", err)
		}
		if f.count("GET", "/v1/hypervisor") != before {
			t.Error("literal hv_ id should not trigger a hypervisor list lookup")
		}
	})

	t.Run("connect_hypervisor builds the connection body", func(t *testing.T) {
		out, err := handleAgentsTool(map[string]interface{}{
			"operation": "connect_hypervisor", "name_hint": "HV01", "display_name": "Lab",
			"auto_protect": false, "default_snapshot_consistency": "crash",
		})
		if err != nil {
			t.Fatalf("connect_hypervisor: %v", err)
		}
		body := f.last("POST", "/v1/hypervisor").Body
		conn, _ := body["connection"].(map[string]interface{})
		if conn["agent_id"] != "a_hosthosthost" || conn["hypervisor_type"] != "hyperv" {
			t.Errorf("unexpected connection block: %v", body)
		}
		if body["display_name"] != "Lab" || body["auto_protect"] != false || body["default_snapshot_consistency"] != "crash" {
			t.Errorf("unexpected connect body: %v", body)
		}
		if !strings.Contains(out, "list_hypervisor_vms") {
			t.Errorf("expected next_steps toward list_hypervisor_vms: %s", out)
		}
		if _, err := handleAgentsTool(map[string]interface{}{
			"operation": "connect_hypervisor", "agent_id": "a_hosthosthost", "default_snapshot_consistency": "eventual",
		}); err == nil || !strings.Contains(err.Error(), "default_snapshot_consistency must be one of") {
			t.Errorf("expected consistency validation error, got %v", err)
		}
	})

	t.Run("update_hypervisor", func(t *testing.T) {
		if _, err := handleAgentsTool(map[string]interface{}{
			"operation": "update_hypervisor", "hypervisor_id": "hv_hhhhhhhhhhhh", "auto_protect": true,
		}); err != nil {
			t.Fatalf("update_hypervisor: %v", err)
		}
		if body := f.last("PATCH", "/v1/hypervisor/hv_hhhhhhhhhhhh").Body; body["auto_protect"] != true || len(body) != 1 {
			t.Errorf("unexpected PATCH body: %v", body)
		}
		if _, err := handleAgentsTool(map[string]interface{}{"operation": "update_hypervisor", "hypervisor_id": "hv_hhhhhhhhhhhh"}); err == nil ||
			!strings.Contains(err.Error(), "provide at least one of") {
			t.Errorf("expected empty-update error, got %v", err)
		}
	})

	t.Run("capable agents + VMs + protect", func(t *testing.T) {
		out, err := handleAgentsTool(map[string]interface{}{"operation": "list_hypervisor_capable_agents", "format": "summary"})
		if err != nil {
			t.Fatalf("list_hypervisor_capable_agents: %v", err)
		}
		if !strings.Contains(out, "a_hosthosthost") || !strings.Contains(out, "connect_hypervisor") {
			t.Errorf("unexpected capable-agents response: %s", out)
		}

		out, err = handleAgentsTool(map[string]interface{}{
			"operation": "list_hypervisor_vms", "hypervisor_id": "hv_hhhhhhhhhhhh", "sort_by": "power_state",
		})
		if err != nil {
			t.Fatalf("list_hypervisor_vms: %v", err)
		}
		if !strings.Contains(out, "guest-01") || !strings.Contains(out, "protect_vm") || !strings.Contains(out, "guest_os_info") {
			t.Errorf("unexpected VM list response: %s", out)
		}

		if _, err := handleAgentsTool(map[string]interface{}{
			"operation": "get_hypervisor_vm", "hypervisor_id": "hv_hhhhhhhhhhhh", "vm_id": "564d7dc3-0dda-1234-5678-9abcdef01234",
		}); err != nil {
			t.Fatalf("get_hypervisor_vm: %v", err)
		}

		out, err = handleAgentsTool(map[string]interface{}{
			"operation": "protect_vm", "hypervisor_id": "hv_hhhhhhhhhhhh",
			"vm_id": "564d7dc3-0dda-1234-5678-9abcdef01234", "client_id": "c_cccccccccccc",
		})
		if err != nil {
			t.Fatalf("protect_vm: %v", err)
		}
		if body := f.last("POST", vmPath+"/protect").Body; body["client_id"] != "c_cccccccccccc" {
			t.Errorf("protect_vm body: %v", body)
		}
		if !strings.Contains(out, "a_aaaaaaaaaaaa") || !strings.Contains(out, "slide_backups operation=start") {
			t.Errorf("unexpected protect_vm response: %s", out)
		}
	})
}

func TestHypervisorReadsAllowedInReadOnlyMode(t *testing.T) {
	newAgentsFakeAPI(t, ToolsReadOnly, map[string]agentsFakeRoute{
		"GET /v1/hypervisor":                {200, `{"data":[],"pagination":{"total":0}}`},
		"GET /v1/hypervisor/capable-agents": {200, `{"data":[],"pagination":{"total":0}}`},
	})
	for _, op := range []string{"list_hypervisors", "list_hypervisor_capable_agents"} {
		if _, err := handleAgentsTool(map[string]interface{}{"operation": op}); err != nil {
			t.Errorf("%s should be allowed in read-only mode: %v", op, err)
		}
	}
	for _, op := range []string{"protect_vm", "connect_hypervisor", "update_hypervisor", "create_nas", "reset_services"} {
		if _, err := handleAgentsTool(map[string]interface{}{"operation": op}); err == nil || !strings.Contains(err.Error(), "not available") {
			t.Errorf("%s should be blocked in read-only mode, got %v", op, err)
		}
	}
	config.ToolsMode = ToolsSafe
	for _, op := range []string{"protect_vm", "connect_hypervisor", "update_hypervisor", "create_nas", "reset_services"} {
		if !config.IsOperationAllowed("slide_agents", op) {
			t.Errorf("%s should be allowed in safe mode", op)
		}
	}
}

func TestDeviceUpdateMultiTenant(t *testing.T) {
	f := newAgentsFakeAPI(t, ToolsSafe, map[string]agentsFakeRoute{
		"PATCH /v1/device/d_dddddddddddd": {200, `{"device_id":"d_dddddddddddd","hostname":"slide-main","multi_tenant":true}`},
	})
	out, err := handleDevicesTool(map[string]interface{}{"operation": "update", "device_id": "d_dddddddddddd", "multi_tenant": true})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if f.last("PATCH", "/v1/device/d_dddddddddddd").Body["multi_tenant"] != true {
		t.Error("multi_tenant not forwarded")
	}
	if !strings.Contains(out, `"multi_tenant": true`) {
		t.Errorf("multi_tenant missing from response: %s", out)
	}
}

func TestRecoveryVMAndImageV153Fields(t *testing.T) {
	const passphrase = "user-Passphrase-123"
	f := newAgentsFakeAPI(t, ToolsSafe, map[string]agentsFakeRoute{
		"POST /v1/restore/virt": {201, `{"virt_id":"v_vvvvvvvvvvvv","device_id":"d_dddddddddddd","agent_id":"a_aaaaaaaaaaaa",
			"snapshot_id":"s_ssssssssssss","state":"running","created_at":"2026-01-01T00:00:00Z","cpu_count":2,"memory_in_mb":4096,
			"disk_bus":"ide","network_model":"virtio","mac_address":"00:00:00:00:00:01","vnc_enabled":true,"vnc":[],"vnc_password":"x","purpose":"disaster"}`},
		"PATCH /v1/restore/virt/v_vvvvvvvvvvvv": {200, `{"virt_id":"v_vvvvvvvvvvvv","state":"stopped","purpose":"test","vnc":[]}`},
		"POST /v1/restore/image": {201, `{"image_export_id":"i_iiiiiiiiiiii","device_id":"d_dddddddddddd","agent_id":"a_aaaaaaaaaaaa",
			"snapshot_id":"s_ssssssssssss","image_type":"vhdx-dynamic","created_at":"2026-01-01T00:00:00Z","iscsi":true,"nfs":true,"nfs_clients":["10.0.0.0/24"]}`},
		"PATCH /v1/restore/image/i_iiiiiiiiiiii": {200, `{"image_export_id":"i_iiiiiiiiiiii","image_type":"raw","iscsi":false}`},
	})

	out, err := handleRecoveryTool(map[string]interface{}{
		"operation": "boot_vm", "snapshot_id": "s_ssssssssssss", "device_id": "d_dddddddddddd",
		"disk_bus": "ide", "purpose": "disaster", "boot_mods": []interface{}{"enable_slide_agent"},
		"vnc_enabled": true, "force_boot_menu": false, "passphrase": passphrase,
	})
	if err != nil {
		t.Fatalf("boot_vm: %v", err)
	}
	body := f.last("POST", "/v1/restore/virt").Body
	if body["disk_bus"] != "ide" || body["purpose"] != "disaster" || body["vnc_enabled"] != true ||
		body["force_boot_menu"] != false || body["passphrase"] != passphrase {
		t.Errorf("unexpected boot_vm body: %v", body)
	}
	if mods, _ := body["boot_mods"].([]interface{}); len(mods) != 1 || mods[0] != "enable_slide_agent" {
		t.Errorf("boot_mods not forwarded: %v", body["boot_mods"])
	}
	if strings.Contains(out, passphrase) || !strings.Contains(out, `"purpose": "disaster"`) || !strings.Contains(out, `"vnc_enabled": true`) {
		t.Errorf("unexpected boot_vm response: %s", out)
	}

	if _, err := handleRecoveryTool(map[string]interface{}{
		"operation": "update_vm", "virt_id": "v_vvvvvvvvvvvv", "state": "stopped", "purpose": "test", "network_type": "network-nat-isolated",
	}); err != nil {
		t.Fatalf("update_vm: %v", err)
	}
	if body := f.last("PATCH", "/v1/restore/virt/v_vvvvvvvvvvvv").Body; body["purpose"] != "test" || body["network_type"] != "network-nat-isolated" {
		t.Errorf("unexpected update_vm body: %v", body)
	}

	out, err = handleRecoveryTool(map[string]interface{}{
		"operation": "export_image", "snapshot_id": "s_ssssssssssss", "device_id": "d_dddddddddddd",
		"image_type": "vhdx-dynamic", "iscsi": true, "nfs": true, "nfs_clients": []interface{}{"10.0.0.0/24"},
	})
	if err != nil {
		t.Fatalf("export_image: %v", err)
	}
	body = f.last("POST", "/v1/restore/image").Body
	if body["iscsi"] != true || body["nfs"] != true || body["image_type"] != "vhdx-dynamic" {
		t.Errorf("unexpected export_image body: %v", body)
	}
	if !strings.Contains(out, `"iscsi": true`) || !strings.Contains(out, "nfs_clients") {
		t.Errorf("image export response dropped sharing fields: %s", out)
	}

	out, err = handleRecoveryTool(map[string]interface{}{"operation": "update_image", "image_export_id": "i_iiiiiiiiiiii", "iscsi": false})
	if err != nil {
		t.Fatalf("update_image: %v", err)
	}
	if body := f.last("PATCH", "/v1/restore/image/i_iiiiiiiiiiii").Body; body["iscsi"] != false || len(body) != 1 {
		t.Errorf("unexpected update_image body: %v", body)
	}
	if !strings.Contains(out, `"iscsi":false`) {
		t.Errorf("unexpected update_image response: %s", out)
	}
	if _, err := handleRecoveryTool(map[string]interface{}{"operation": "update_image", "image_export_id": "i_iiiiiiiiiiii"}); err == nil ||
		!strings.Contains(err.Error(), "provide at least one of") {
		t.Errorf("expected empty update_image error, got %v", err)
	}
	if _, err := handleRecoveryTool(map[string]interface{}{"operation": "update_image", "image_export_id": "i_iiiiiiiiiiii", "nfs_clients": "10.0.0.1"}); err == nil {
		t.Error("expected nfs_clients type error")
	}
}

func TestFilePushRestoreLocation(t *testing.T) {
	pushPath := "/v1/restore/file/fr_ffffffffffff/push"
	pushJSON := `{"file_restore_push_id":"frp_1","file_restore_id":"fr_ffffffffffff","start_time":"2026-01-01T00:00:00Z",
		"state":"created","source_file_path":"C/Users/a/doc.docx","destination_folder":"","restore_location":"in_place_append"}`
	f := newAgentsFakeAPI(t, ToolsSafe, map[string]agentsFakeRoute{
		"POST " + pushPath: {201, pushJSON},
		"GET " + pushPath + "/frp_1": {200, `{"file_restore_push_id":"frp_1","file_restore_id":"fr_ffffffffffff","start_time":"2026-01-01T00:00:00Z",
			"state":"completed","source_file_path":"C/Users/a/doc.docx","destination_folder":"C:\\Users\\a",
			"restore_location":"in_place_append","destination_file_path":"C:\\Users\\a\\doc (restored 2026-01-01 00-00).docx","warning":"permissions_not_applied"}`},
		"GET /v1/restore/file/fr_ffffffffffff": {200, `{"file_restore_id":"fr_ffffffffffff","device_id":"d_dddddddddddd","agent_id":"a_aaaaaaaaaaaa",
			"snapshot_id":"s_ssssssssssss","created_at":"2026-01-01T00:00:00Z","purpose":"test"}`},
	})
	base := func(extra map[string]interface{}) map[string]interface{} {
		args := map[string]interface{}{"operation": "create_push", "file_restore_id": "fr_ffffffffffff", "source_file_path": "C/Users/a/doc.docx"}
		for k, v := range extra {
			args[k] = v
		}
		return args
	}

	out, err := handleFilesTool(base(map[string]interface{}{"restore_location": "in_place_append"}))
	if err != nil {
		t.Fatalf("in_place_append: %v", err)
	}
	body := f.last("POST", pushPath).Body
	if body["restore_location"] != "in_place_append" {
		t.Errorf("restore_location not forwarded: %v", body)
	}
	if _, has := body["destination_folder"]; has {
		t.Errorf("destination_folder must be omitted for in_place_append: %v", body)
	}
	if !strings.Contains(out, `"restore_location": "in_place_append"`) {
		t.Errorf("restore_location missing from response: %s", out)
	}

	if _, err := handleFilesTool(base(map[string]interface{}{"destination_folder": "/data/SlideRestore"})); err != nil {
		t.Errorf("Linux SlideRestore path should be accepted: %v", err)
	}
	if body := f.last("POST", pushPath).Body; body["destination_folder"] != "/data/SlideRestore" {
		t.Errorf("destination_folder not forwarded: %v", body)
	}

	for _, tc := range []struct {
		extra map[string]interface{}
		want  string
	}{
		{map[string]interface{}{}, "destination_folder is required"},
		{map[string]interface{}{"destination_folder": `C:\Temp`}, "must be a SlideRestore folder"},
		{map[string]interface{}{"restore_location": "in_place_append", "destination_folder": `C:\SlideRestore`}, "not allowed"},
		{map[string]interface{}{"restore_location": "elsewhere"}, "restore_location must be one of"},
		{map[string]interface{}{"restore_location": "in_place_overwrite"}, "only available in 'full' tools mode"},
	} {
		if _, err := handleFilesTool(base(tc.extra)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("create_push %v: expected %q, got %v", tc.extra, tc.want, err)
		}
	}

	config.ToolsMode = ToolsFull
	if _, err := handleFilesTool(base(map[string]interface{}{"restore_location": "in_place_overwrite"})); err != nil {
		t.Errorf("in_place_overwrite should be allowed in full mode: %v", err)
	}

	out, err = handleFilesTool(map[string]interface{}{"operation": "get_push_status", "file_restore_id": "fr_ffffffffffff", "file_restore_push_id": "frp_1"})
	if err != nil {
		t.Fatalf("get_push_status: %v", err)
	}
	for _, want := range []string{"destination_file_path", "permissions_not_applied", "restore_location"} {
		if !strings.Contains(out, want) {
			t.Errorf("push status missing %q: %s", want, out)
		}
	}

	out, err = handleFilesTool(map[string]interface{}{"operation": "get_restore", "file_restore_id": "fr_ffffffffffff"})
	if err != nil {
		t.Fatalf("get_restore: %v", err)
	}
	if !strings.Contains(out, `"purpose": "test"`) {
		t.Errorf("file restore purpose dropped: %s", out)
	}
}

func TestSnapshotGetIncludesVerificationFields(t *testing.T) {
	newAgentsFakeAPI(t, ToolsReadOnly, map[string]agentsFakeRoute{
		"GET /v1/snapshot/s_ssssssssssss": {200, `{"snapshot_id":"s_ssssssssssss","agent_id":"a_aaaaaaaaaaaa","locations":[],
			"backup_started_at":"2026-01-01T00:00:00Z","backup_ended_at":"2026-01-01T00:10:00Z",
			"verify_boot_status":"success","verify_service_status":"success","verify_boot_duration_seconds":95}`},
	})
	out, err := handleSnapshotsTool(map[string]interface{}{"operation": "get", "snapshot_id": "s_ssssssssssss"})
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if !strings.Contains(out, `"verify_boot_duration_seconds": 95`) || !strings.Contains(out, `"verify_service_status": "success"`) {
		t.Errorf("snapshot verification fields dropped: %s", out)
	}
}

func TestV153OperationsAdvertised(t *testing.T) {
	setupTestEnv(t, ToolsFull)
	want := map[string][]string{
		"slide_agents": {"create_nas", "reset_services", "list_hypervisors", "get_hypervisor", "connect_hypervisor",
			"update_hypervisor", "list_hypervisor_capable_agents", "list_hypervisor_vms", "get_hypervisor_vm", "protect_vm"},
		"slide_recovery": {"update_image"},
	}
	for _, info := range allToolInfos() {
		ops, ok := want[info.Name]
		if !ok {
			continue
		}
		have := operationsFromInfo(t, info)
		for _, op := range ops {
			if !contains(have, op) {
				t.Errorf("%s missing operation %q", info.Name, op)
			}
		}
	}
}
