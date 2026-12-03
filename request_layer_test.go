package main

// Tests for the request layer: error codes + permission hints (#11),
// retry policy (#16) and the per-tool-call context (#17).

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
)

// TestEndpointPermissionsMatchSpec fails when permissions_gen.go drifts
// from docs/openapi.json (run `go generate ./...` after refreshing it).
func TestEndpointPermissionsMatchSpec(t *testing.T) {
	raw, err := os.ReadFile("docs/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile("Required permission: `([^`]+)`")
	want := map[string]string{}
	for path, item := range spec.Paths {
		for method, rawOp := range item {
			var op struct {
				Description string `json:"description"`
			}
			if json.Unmarshal(rawOp, &op) != nil {
				continue
			}
			if m := re.FindStringSubmatch(op.Description); m != nil {
				want[strings.ToUpper(method)+" "+path] = m[1]
			}
		}
	}
	got := map[string]string{}
	for _, p := range endpointPermissions {
		got[p.Method+" "+p.Path] = p.Permission
	}
	if len(want) == 0 || len(got) != len(want) {
		t.Fatalf("generated table has %d rows, spec has %d", len(got), len(want))
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: generated %q, spec %q (run go generate ./...)", k, got[k], v)
		}
	}
}

func TestRequiredPermissionLookup(t *testing.T) {
	cases := []struct{ method, endpoint, want string }{
		{"GET", "/v1/account?limit=1", "account:read"},
		{"PATCH", "/v1/account/act_0123456789ab", "account:write"},
		{"GET", "/v1/agent/a_1/file-search?query=x", "file_restore:read"},
		{"POST", "/v1/agent/pair", "agent:write"},
		{"GET", "/v1/hypervisor/capable-agents?limit=1", "hypervisor:read"},
		{"POST", "/v1/restore/virt", "virt:create"},
		{"DELETE", "/v1/network/net_012345/wg-peer/wgp_1", "network:write"},
		{"POST", "/v1/device/d_1/shutdown/reboot", "device:write"},
		{"get", "/v1/saas/tenant/tnt_0123456789ab", "saas_tenant:read"},
		{"PATCH", "/v1/saas/restore/rst_0123456789abcdef01234567/expiry", "saas_restore:change"},
		{"GET", "/v1/does-not-exist", ""},
		{"GET", "/v1/agent//x", ""},
	}
	for _, c := range cases {
		if got := requiredPermission(c.method, c.endpoint); got != c.want {
			t.Errorf("requiredPermission(%s %s) = %q, want %q", c.method, c.endpoint, got, c.want)
		}
	}
}

func TestAPIErrorDistinguishesExpiredTokenFromMissingPermission(t *testing.T) {
	missing := newAPIError("GET", "/v1/account?limit=1", 403, []byte(`{"codes":["err_insufficient_permissions"],"message":"forbidden","details":[]}`), 0)
	msg := missing.Error()
	if !strings.Contains(msg, "`account:read`") || !strings.Contains(msg, "err_insufficient_permissions") {
		t.Errorf("403 should name the permission and code: %s", msg)
	}
	if strings.Contains(msg, "rejected the API token") || strings.Contains(msg, "expired") {
		t.Errorf("403 must not be described as a rejected/expired token: %s", msg)
	}

	expired := newAPIError("GET", "/v1/device", 401, []byte(`{"codes":["err_unauthorized"],"message":"unauthorized","details":[]}`), 0)
	msg = expired.Error()
	for _, want := range []string{"err_unauthorized", "expired", "90 days", "`device:read`", "My Settings -> API Tokens"} {
		if !strings.Contains(msg, want) {
			t.Errorf("401 message missing %q: %s", want, msg)
		}
	}

	restricted := newAPIError("GET", "/v1/saas/tenant/tnt_1", 403, []byte(`{"codes":["err_insufficient_permissions","err_saas_tenant_restricted"],"message":"forbidden","details":[]}`), 0)
	if msg := restricted.Error(); !strings.Contains(msg, "no token permission fixes this") {
		t.Errorf("tenant-restricted hint wrong: %s", msg)
	}

	payment := newAPIError("POST", "/v1/restore/virt", 402, []byte(`{"codes":["err_payment_required"],"message":"payment required","details":[]}`), 0)
	if msg := payment.Error(); !strings.Contains(msg, "unpaid invoices") || !strings.Contains(msg, "Billing -> Invoices") {
		t.Errorf("402 hint wrong: %s", msg)
	}

	apiKey = "tk_secret_value_for_redaction"
	t.Cleanup(func() { apiKey = "" })
	echoed := newAPIError("GET", "/v1/x", 500, []byte("upstream echoed tk_secret_value_for_redaction"), 0)
	if strings.Contains(echoed.Error(), "tk_secret_value_for_redaction") {
		t.Error("API key must be redacted from error text")
	}
}

func TestIDPrefixHintUsesSpecPrefixes(t *testing.T) {
	cases := map[string]string{
		"/v1/restore/virt/virt_0123456789ab":              "virtual machine",
		"/v1/restore/file/fr_0123456789ab/browse?path=":   "file_restore_id",
		"/v1/network/net_012345/wg-peer/wgp_0123456789ab": "wg_peer_id",
		"/v1/saas/restore/rst_0123456789abcdef01234567":   "SaaS restore_id",
		"/v1/hypervisor/hv_0123456789ab":                  "hypervisor_id",
		"/v1/report/rep_0123456789ab":                     "report_id",
		"/v1/agent/a_0123456789ab":                        "agent_id",
	}
	for endpoint, want := range cases {
		e := &APIError{Method: "GET", Endpoint: endpoint, StatusCode: 404}
		if got := e.idPrefixHint(); !strings.Contains(got, want) {
			t.Errorf("idPrefixHint(%s) = %q, want mention of %q", endpoint, got, want)
		}
	}
	if got := (&APIError{Endpoint: "/v1/device/v_0123456789ab"}).idPrefixHint(); !strings.Contains(got, "volume_id") {
		t.Errorf("v_ is a VolumeID, got %q", got)
	}
}

// retryServer answers the scripted responses in order, then 200.
func retryServer(t *testing.T, script ...func(w http.ResponseWriter)) (*atomic.Int32, *[]time.Duration) {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := int(calls.Add(1))
		if n <= len(script) {
			script[n-1](w)
			return
		}
		w.WriteHeader(http.StatusOK)
		io.WriteString(w, `{"ok":true}`)
	}))
	t.Cleanup(srv.Close)
	useTestHTTPServer(t, srv)
	waits := &[]time.Duration{}
	retrySleep = func(_ context.Context, d time.Duration) error {
		*waits = append(*waits, d)
		return nil
	}
	return &calls, waits
}

func slideError(status int, retryAfter, code string) func(w http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		if retryAfter != "" {
			w.Header().Set("Retry-After", retryAfter)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if code == "" {
			io.WriteString(w, "slow down")
			return
		}
		io.WriteString(w, `{"codes":["`+code+`"],"message":"limited","details":["Restores resume at 2026-12-04T00:00:00Z"]}`)
	}
}

func TestRetryPolicy(t *testing.T) {
	cases := []struct {
		name       string
		method     string
		script     []func(http.ResponseWriter)
		wantCalls  int32
		wantErr    string
		wantWaits  []time.Duration
		wantNoWait bool
	}{
		{"ordinary rate limit GET", "GET", []func(http.ResponseWriter){slideError(429, "1", codeRateLimitExceeded)}, 2, "", []time.Duration{time.Second}, false},
		{"ordinary rate limit POST is retried (not processed)", "POST", []func(http.ResponseWriter){slideError(429, "2", codeRateLimitExceeded)}, 2, "", []time.Duration{2 * time.Second}, false},
		{"rate limit without Retry-After backs off", "PATCH", []func(http.ResponseWriter){slideError(429, "", codeRateLimitExceeded)}, 2, "", []time.Duration{time.Second}, false},
		{"long limit is not retried", "POST", []func(http.ResponseWriter){slideError(429, "3600", "err_report_send_limit_reached")}, 1, "Slide paused this until", nil, true},
		{"volume pause is not retried", "GET", []func(http.ResponseWriter){slideError(429, "86400", "err_saas_restore_volume_paused")}, 1, "Restores resume at", nil, true},
		{"unknown 429 with a long Retry-After is not retried", "GET", []func(http.ResponseWriter){slideError(429, "3600", "")}, 1, "Slide paused this until", nil, true},
		{"rate limit retries are bounded", "GET", []func(http.ResponseWriter){
			slideError(429, "1", codeRateLimitExceeded), slideError(429, "1", codeRateLimitExceeded),
			slideError(429, "1", codeRateLimitExceeded), slideError(429, "1", codeRateLimitExceeded),
		}, 4, "after 4 attempts", nil, false},
		{"503 honours Retry-After for GET", "GET", []func(http.ResponseWriter){slideError(503, "2", "err_saas_browse_unavailable")}, 2, "", []time.Duration{2 * time.Second}, false},
		{"503 with a long Retry-After surfaces the time", "GET", []func(http.ResponseWriter){slideError(503, "900", "err_saas_browse_unavailable")}, 1, "asked to retry after", nil, true},
		{"503 is never retried for POST", "POST", []func(http.ResponseWriter){slideError(503, "1", "")}, 1, "503", nil, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			calls, waits := retryServer(t, c.script...)
			var body []byte
			if c.method != "GET" {
				body = []byte(`{}`)
			}
			_, err := makeAPIRequest(c.method, "/v1/x", body)
			if got := calls.Load(); got != c.wantCalls {
				t.Errorf("calls = %d, want %d (err=%v)", got, c.wantCalls, err)
			}
			if c.wantErr == "" && err != nil {
				t.Errorf("unexpected error: %v", err)
			}
			if c.wantErr != "" && (err == nil || !strings.Contains(err.Error(), c.wantErr)) {
				t.Errorf("error = %v, want it to contain %q", err, c.wantErr)
			}
			if c.wantWaits != nil && (len(*waits) != len(c.wantWaits) || (*waits)[0] != c.wantWaits[0]) {
				t.Errorf("waits = %v, want %v", *waits, c.wantWaits)
			}
			if c.wantNoWait && len(*waits) != 0 {
				t.Errorf("should not have slept, waited %v", *waits)
			}
		})
	}
}

// A Retry-After longer than the remaining deadline surfaces the API error
// instead of sleeping into a bare "context deadline exceeded".
func TestRetryAfterBeyondDeadlineSurfacesAPIError(t *testing.T) {
	calls, waits := retryServer(t, slideError(429, "30", codeRateLimitExceeded))
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err := makeAPIRequestContext(ctx, "GET", "/v1/x", nil)
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != 429 {
		t.Fatalf("want the 429 APIError, got %v", err)
	}
	if calls.Load() != 1 || len(*waits) != 0 {
		t.Errorf("calls=%d waits=%v, want 1 call and no sleep", calls.Load(), *waits)
	}
}

// #17: adaptToolHandler passes the host context (with one deadline) to the
// handler without mutating the SDK request, and host cancellation stops an
// in-flight Slide request.
func TestToolCallContextPlumbing(t *testing.T) {
	setupTestEnv(t, ToolsSafe)
	req := mcp.CallToolRequest{}
	req.Params.Name = "slide_devices"
	orig := map[string]interface{}{"operation": "list"}
	req.Params.Arguments = orig

	var seen context.Context
	var seenKeys []string
	handler := func(args map[string]interface{}) (string, error) {
		seen = requestContext(args)
		for k := range args {
			seenKeys = append(seenKeys, k)
		}
		return `{"ok":true}`, nil
	}
	parent, cancelParent := context.WithCancel(context.Background())
	res, err := adaptToolHandler("slide_devices", handler)(parent, req)
	if err != nil || res.IsError {
		t.Fatalf("handler failed: %v %+v", err, res)
	}
	deadline, ok := seen.Deadline()
	if !ok || time.Until(deadline) > toolCallTimeout {
		t.Errorf("tool ctx should carry the %v deadline, got %v %v", toolCallTimeout, deadline, ok)
	}
	if _, leaked := orig[ctxArgKey]; leaked {
		t.Error("the SDK request's argument map must not be mutated")
	}
	if seen.Err() == nil {
		t.Error("the per-call context should be cancelled once the call returns")
	}
	cancelParent()
	if b, _ := json.Marshal(res); strings.Contains(string(b), ctxArgKey) {
		t.Errorf("%s leaked into the result: %s", ctxArgKey, b)
	}

	// Cancellation reaches the HTTP request.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer srv.Close()
	useTestHTTPServer(t, srv)
	retrySleep = sleepWithContext
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(30 * time.Millisecond)
		cancel()
	}()
	started := time.Now()
	slow := func(args map[string]interface{}) (string, error) {
		_, err := makeAPIRequestContext(requestContext(args), "GET", "/v1/device", nil)
		return "", err
	}
	res, _ = adaptToolHandler("slide_devices", slow)(ctx, req)
	if !res.IsError || time.Since(started) > 5*time.Second {
		t.Fatalf("cancelled call should fail fast, took %v: %+v", time.Since(started), res)
	}
}

// End to end through the SDK: _ctx never appears in a tool response.
func TestToolResponsesNeverContainCtx(t *testing.T) {
	f := newFakeSlide(t, ToolsSafe)
	f.json("GET", "/v1/device", 200, `{"data":[{"device_id":"d_0123456789ab","hostname":"box"}],"pagination":{}}`)
	srv, err := buildMCPServer()
	if err != nil {
		t.Fatal(err)
	}
	msg := []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"slide_devices","arguments":{"operation":"list","format":"detailed"}}}`)
	resp := srv.HandleMessage(context.Background(), msg)
	b, _ := json.Marshal(resp)
	if !strings.Contains(string(b), "d_0123456789ab") {
		t.Fatalf("unexpected response: %s", b)
	}
	if strings.Contains(string(b), ctxArgKey) {
		t.Errorf("response leaked internal keys: %s", b)
	}
}

// requestContext falls back to Background and never panics on odd input.
func TestRequestContextFallback(t *testing.T) {
	if requestContext(nil) != context.Background() {
		t.Error("nil args should give Background")
	}
	if requestContext(map[string]interface{}{ctxArgKey: "nope"}) != context.Background() {
		t.Error("non-context value should give Background")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if requestContext(map[string]interface{}{ctxArgKey: ctx}) != ctx {
		t.Error("stored context not returned")
	}
}

// Resource reads and rollup fan-outs use the same per-call context: a
// cancelled read stops issuing Slide requests.
func TestResourceReadsAndRollupsHonourContext(t *testing.T) {
	setupTestEnv(t, ToolsSafe)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer srv.Close()
	useTestHTTPServer(t, srv)
	retrySleep = sleepWithContext

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(30 * time.Millisecond)
		cancel()
	}()
	started := time.Now()
	if _, err := resourceHandler(handleResourceAgent).read(ctx, "slide://agent/a_0123456789ab"); err == nil {
		t.Fatal("cancelled resource read should fail")
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("cancellation took %v to reach the request", elapsed)
	}

	args, done := withToolCallContext(context.Background(), map[string]interface{}{"operation": "health"})
	defer done()
	if requestContextFor(args) != args[ctxArgKey] {
		t.Error("requestContextFor must return the per-call context from args")
	}
	if got := withArgs(args, map[string]interface{}{"agent_id": "a_1"}); got[ctxArgKey] != args[ctxArgKey] || got["agent_id"] != "a_1" {
		t.Errorf("withArgs should carry the context into delegated handler args: %v", got)
	}
}
