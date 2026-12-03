package main

// Shared fake Slide API for the name-resolution and rollup tests. All
// fixtures are synthetic; every API call goes to an httptest server.

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
)

type rollupRequest struct {
	Method string
	Path   string
	Query  url.Values
}

// rollupFake is a recording fake Slide API. handler writes the response;
// every request is recorded first.
type rollupFake struct {
	mu   sync.Mutex
	seen []rollupRequest
}

func newRollupFake(t *testing.T, mode string, handler func(w http.ResponseWriter, r *http.Request)) *rollupFake {
	t.Helper()
	f := &rollupFake{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		f.mu.Lock()
		f.seen = append(f.seen, rollupRequest{Method: r.Method, Path: r.URL.Path, Query: r.URL.Query()})
		f.mu.Unlock()
		handler(w, r)
	}))
	t.Cleanup(srv.Close)
	setupTestEnv(t, mode)
	useTestHTTPServer(t, srv)
	resetNameCache()
	resetClientCache()
	t.Cleanup(resetNameCache)
	t.Cleanup(resetClientCache)
	return f
}

func (f *rollupFake) calls(method, path string) []rollupRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []rollupRequest
	for _, r := range f.seen {
		if r.Method == method && r.Path == path {
			out = append(out, r)
		}
	}
	return out
}

func rollupJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func rollupForbidden(w http.ResponseWriter) {
	rollupJSON(w, http.StatusForbidden, `{"codes":["err_insufficient_permissions"],"details":["missing permission"],"message":"forbidden"}`)
}

func rollupDecode(t *testing.T, s string) map[string]interface{} {
	t.Helper()
	var m map[string]interface{}
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatalf("response is not a JSON object: %v\n%s", err, s)
	}
	return m
}

// rollupPage renders one page of a paginated list.
func rollupPage(items []string, next int) string {
	pagination := `{}`
	if next > 0 {
		pagination = fmt.Sprintf(`{"next_offset":%d}`, next)
	}
	return `{"pagination":` + pagination + `,"data":[` + strings.Join(items, ",") + `]}`
}

func fakeAgentJSON(id, displayName, hostname, deviceID string) string {
	return fmt.Sprintf(`{"agent_id":%q,"device_id":%q,"display_name":%q,"hostname":%q,"platform":"windows"}`, id, deviceID, displayName, hostname)
}
