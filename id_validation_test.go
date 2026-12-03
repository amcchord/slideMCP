package main

// Tests for central ID / endpoint validation (#10), plus the fake Slide API
// shared by the security and request-layer tests.

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeSlide is an httptest Slide API that records requests, plus an HTTP
// client whose transport records every outbound host and refuses (or
// answers via `external`) anything that is not the fake API.
type fakeSlide struct {
	t        *testing.T
	srv      *httptest.Server
	mu       sync.Mutex
	requests []string // "METHOD path?query"
	hosts    []string // every outbound request host, fake API included
	routes   map[string]func(w http.ResponseWriter, r *http.Request)
	external func(r *http.Request) (*http.Response, error)
}

func newFakeSlide(t *testing.T, mode string) *fakeSlide {
	t.Helper()
	f := &fakeSlide{t: t, routes: map[string]func(http.ResponseWriter, *http.Request){}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.requests = append(f.requests, r.Method+" "+r.URL.RequestURI())
		h, ok := f.routes[r.Method+" "+r.URL.Path]
		f.mu.Unlock()
		if !ok {
			if r.Method == http.MethodGet && r.URL.Path == "/v1/client" {
				io.WriteString(w, `{"data":[],"pagination":{}}`)
				return
			}
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"codes":["err_entity_not_found"],"message":"not found","details":[]}`)
			return
		}
		h(w, r)
	}))
	t.Cleanup(f.srv.Close)
	setupTestEnv(t, mode)
	useTestHTTPServer(t, f.srv)
	testHost := strings.TrimPrefix(f.srv.URL, "http://")
	base := f.srv.Client().Transport
	httpClient = &http.Client{Timeout: 5 * time.Second, Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		f.mu.Lock()
		f.hosts = append(f.hosts, r.URL.Host)
		external := f.external
		f.mu.Unlock()
		if r.URL.Host == testHost {
			return base.RoundTrip(r)
		}
		if external != nil {
			return external(r)
		}
		return nil, fmt.Errorf("blocked egress to %s in test", r.URL.Host)
	})}
	resetNameCache()
	clientCache.Lock()
	clientCache.clients = map[string]Client{}
	clientCache.lastUpdate = time.Time{}
	clientCache.Unlock()
	t.Cleanup(func() {
		clientCache.Lock()
		clientCache.lastUpdate = time.Time{}
		clientCache.Unlock()
	})
	return f
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func (f *fakeSlide) json(method, path string, status int, body string) {
	f.routes[method+" "+path] = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		io.WriteString(w, body)
	}
}

func (f *fakeSlide) requestCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

func (f *fakeSlide) sawHost(sub string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, h := range f.hosts {
		if strings.Contains(h, sub) {
			return true
		}
	}
	return false
}

// #10: the allowlist accepts every ID example in docs/openapi.json.
func TestIDPatternAcceptsSpecExamples(t *testing.T) {
	raw, err := os.ReadFile("docs/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Components struct {
			Schemas map[string]struct {
				Example interface{} `json:"example"`
				Enum    []string    `json:"enum"`
			} `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	checked := 0
	for name, s := range spec.Components.Schemas {
		if !strings.HasSuffix(name, "ID") && !strings.HasSuffix(name, "IDOrEmpty") {
			continue
		}
		values := append([]string{}, s.Enum...)
		if ex, ok := s.Example.(string); ok {
			values = append(values, ex)
		}
		for _, v := range values {
			checked++
			if err := validateIDValue("x_id", v); err != nil {
				t.Errorf("schema %s example %q rejected: %v", name, v, err)
			}
		}
	}
	if checked < 30 {
		t.Fatalf("only %d ID examples found in the spec; schema walk is broken", checked)
	}
	// Non-*ID path parameters and IDs used by tools but typed as plain strings.
	for _, v := range []string{"in_AbCdEfGhIjKlMn", "cn_AbCdEfGhIjKlMn", "qt_TestQuote0001", "vlan_012345", "agent_backup_failed", "si_0123456789ab"} {
		if err := validateIDValue("x_id", v); err != nil {
			t.Errorf("%q rejected: %v", v, err)
		}
	}
}

func TestValidateIDValueRejectsInjection(t *testing.T) {
	cases := []struct{ key, value string }{
		{"file_restore_id", "../../device/d_abcdefabcdef/shutdown/reboot?"},
		{"device_id", "d_x&resolved=true"},
		{"agent_id", "a_1?limit=5"},
		{"agent_id", "a_1#frag"},
		{"agent_id", "a_1/../d_2"},
		{"agent_id", ".."},
		{"agent_id", "a_1%2F..%2Fx"},
		{"agent_id", "a 1"},
		{"agent_id", "a_1\n"},
		{"agent_id", "a_1\x00"},
		{"agent_id", "ä_1"},
		{"agent_id", "-a_1"},
		{"virt_id", ""},
		{"alert_type", "x/y"},
		{"agent_id", strings.Repeat("a", 129)},
	}
	for _, c := range cases {
		if err := validateIDValue(c.key, c.value); err == nil {
			t.Errorf("validateIDValue(%q, %q) accepted an unsafe value", c.key, c.value)
		}
	}
	if err := validateIDValue("client_id", ""); err != nil {
		t.Errorf("empty client_id unassigns and must stay allowed: %v", err)
	}
}

func TestValidateEndpointPath(t *testing.T) {
	ok := []string{"/v1/agent", "/v1/agent/a_1?offset=0&path=..%2F..%2Fsecret", "/v1/saas/tenant/tnt_1/resource", "/v1/agent/a_1/file-search?query=../x"}
	bad := []string{"v1/agent", "/v1/agent/../device", "/v1/agent/./x", "/v1//agent", "/v1/%2e%2e/device", "/v1/agent/a_1%2F..%2F..%2Fdevice",
		"/v1/agent\x00", "/v1/agent/a\x7f", "/v1\\agent", "/v1/agent#x", "/v1/agent/%zz"}
	for _, e := range ok {
		if err := validateEndpointPath(e); err != nil {
			t.Errorf("validateEndpointPath(%q) = %v, want nil", e, err)
		}
	}
	for _, e := range bad {
		if err := validateEndpointPath(e); err == nil {
			t.Errorf("validateEndpointPath(%q) accepted an unsafe endpoint", e)
		}
	}
}

// #10 end to end: the auditor's verified injections never reach the API.
func TestPathAndQueryInjectionBlockedAtDispatch(t *testing.T) {
	f := newFakeSlide(t, ToolsFull)
	cases := []struct {
		name string
		call func() (string, error)
	}{
		{"file restore traversal to reboot", func() (string, error) {
			return handleFilesTool(map[string]interface{}{
				"operation": "create_push", "file_restore_id": "../../device/d_abcdefabcdef/shutdown/reboot?",
				"source_file_path": "x", "destination_folder": `C:\SlideRestore`,
			})
		}},
		{"query parameter injection", func() (string, error) {
			return handleAlertsTool(map[string]interface{}{"operation": "triage", "device_id": "d_x&resolved=true"})
		}},
		{"empty id hits collection URL", func() (string, error) {
			return handleRecoveryTool(map[string]interface{}{"operation": "delete_vm", "virt_id": ""})
		}},
		{"alert type path segment", func() (string, error) {
			return handleAlertsTool(map[string]interface{}{"operation": "get_type", "alert_type": "../alert"})
		}},
		{"device update traversal", func() (string, error) {
			return handleDevicesTool(map[string]interface{}{"operation": "update", "device_id": "d_1/../../client/c_1", "display_name": "x"})
		}},
	}
	for _, c := range cases {
		before := f.requestCount()
		_, err := c.call()
		if err == nil || !strings.Contains(err.Error(), "_id") && !strings.Contains(err.Error(), "alert_type") {
			t.Errorf("%s: expected an ID validation error, got %v", c.name, err)
		}
		if got := f.requestCount(); got != before {
			t.Errorf("%s: %d request(s) reached the API: %v", c.name, got-before, f.requests[before:])
		}
	}

	// The request layer is a second line of defence for internal callers.
	before := f.requestCount()
	if _, err := makeAPIRequest("GET", "/v1/restore/file/../../device/d_1/shutdown/reboot", nil); err == nil {
		t.Error("makeAPIRequest accepted a dot-segment endpoint")
	}
	if f.requestCount() != before {
		t.Error("dot-segment endpoint reached the API")
	}
}

func TestResourceURIRejectsUnsafeIDs(t *testing.T) {
	for _, c := range []struct{ uri, prefix string }{
		{"slide://agent/a_1%2F..%2Fx", "slide://agent/"},
		{"slide://agent/a_1?x=1", "slide://agent/"},
		{"slide://agent//v1", "slide://agent/"},
		{"slide://client/c_1&resolved=true", "slide://client/"},
	} {
		if _, err := extractIDFromURI(c.uri, c.prefix); err == nil {
			t.Errorf("extractIDFromURI(%q) accepted an unsafe id", c.uri)
		}
	}
	if id, err := extractIDFromURI("slide://agent/a_0123456789ab/snapshots/recent", "slide://agent/"); err != nil || id != "a_0123456789ab" {
		t.Errorf("valid resource URI rejected: %q %v", id, err)
	}
}
