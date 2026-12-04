package main

// name_hint resolution accuracy (audit findings #2, #6).

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

// --- #2: candidate lists are paginated and ranked as a whole ----------------

func TestNameHintExactMatchOnLaterPageBeatsEarlierSubstring(t *testing.T) {
	f := newRollupFake(t, ToolsSafe, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/agent":
			if r.URL.Query().Get("limit") != "50" {
				t.Errorf("candidate fetch must use limit=50, got %q", r.URL.RawQuery)
			}
			if r.URL.Query().Get("offset") == "50" {
				rollupJSON(w, 200, rollupPage([]string{fakeAgentJSON("a_page2exact01", "FS01", "fs01", "d_dddddddddddd")}, 0))
				return
			}
			page := []string{fakeAgentJSON("a_page1substr1", "Old FS01 backup", "old-fs01", "d_dddddddddddd")}
			for i := 1; i < 50; i++ {
				page = append(page, fakeAgentJSON(fmt.Sprintf("a_filler%06d", i), fmt.Sprintf("Workstation %d", i), fmt.Sprintf("ws-%d", i), "d_dddddddddddd"))
			}
			rollupJSON(w, 200, rollupPage(page, 50))
		case "/v1/agent/a_page2exact01/file-search":
			rollupJSON(w, 200, `{"data":[],"pagination":{}}`)
		default:
			http.NotFound(w, r)
		}
	})

	out, err := handleFilesTool(map[string]interface{}{"operation": "search", "name_hint": "fs01", "search_term": "budget"})
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(f.calls("GET", "/v1/agent/a_page2exact01/file-search")) != 1 {
		t.Fatalf("expected the exact page-2 match to be used; response: %s", out)
	}
	if n := len(f.calls("GET", "/v1/agent")); n != 2 {
		t.Errorf("expected both candidate pages to be fetched, got %d requests", n)
	}
	resolved := rollupDecode(t, out)["_resolved"].(map[string]interface{})
	if resolved["match"] != "exact" || resolved["resolved"].(map[string]interface{})["id"] != "a_page2exact01" {
		t.Errorf("unexpected _resolved: %v", resolved)
	}
}

func TestFetchPaginatedUpToCapsAndReportsTruncation(t *testing.T) {
	var requests atomic.Int32
	newRollupFake(t, ToolsSafe, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		page := make([]string, 0, 50)
		for i := 0; i < 50; i++ {
			page = append(page, fmt.Sprintf(`{"client_id":"c_%011d","name":"Client %d"}`, offset+i, offset+i))
		}
		rollupJSON(w, 200, rollupPage(page, offset+50)) // endless account
	})

	clients, truncated, err := fetchPaginatedUpTo[Client](requestContextFor(nil), "/v1/client", 120)
	if err != nil {
		t.Fatal(err)
	}
	if len(clients) != 120 || !truncated || requests.Load() != 3 {
		t.Errorf("got %d clients, truncated=%v, %d requests; want 120, true, 3", len(clients), truncated, requests.Load())
	}
}

// --- #6: state-changing operations only act on exact name matches ----------

func rollupDevicesFake(t *testing.T, mode string) *rollupFake {
	return newRollupFake(t, mode, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/device":
			rollupJSON(w, 200, rollupPage([]string{
				`{"device_id":"d_bobserver001","display_name":"bob-server","hostname":"BOBSRV","client_id":"c_cccccccccccc","last_seen_at":"2026-12-01T00:00:00Z"}`,
				`{"device_id":"d_filesrv00001","display_name":"Files","hostname":"FILES01","last_seen_at":"2026-12-01T00:00:00Z"}`,
			}, 0))
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/device/"):
			rollupJSON(w, 200, `{"device_id":"d_bobserver001","display_name":"bob-server","hostname":"BOBSRV"}`)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/device/d_bobserver001/shutdown/reboot":
			rollupJSON(w, 200, `{"device_id":"d_bobserver001","display_name":"bob-server","hostname":"BOBSRV"}`)
		case r.URL.Path == "/v1/client":
			rollupJSON(w, 200, rollupPage([]string{`{"client_id":"c_cccccccccccc","name":"Example Co"}`}, 0))
		default:
			http.NotFound(w, r)
		}
	})
}

func TestNonReadOperationRefusesFuzzyNameHint(t *testing.T) {
	f := rollupDevicesFake(t, ToolsFull)

	out, err := handleDevicesTool(map[string]interface{}{"operation": "reboot", "name_hint": "bob"})
	if err != nil {
		t.Fatalf("reboot: %v", err)
	}
	m := rollupDecode(t, out)
	if m["name_hint_error"] != "confirmation_required" || m["operation"] != "reboot" || m["match"] != "prefix" {
		t.Fatalf("expected confirmation_required for a prefix match on reboot, got %s", out)
	}
	if !strings.Contains(out, "d_bobserver001") || !strings.Contains(out, "device_id=d_bobserver001") {
		t.Errorf("payload should carry the candidate and the explicit re-call: %s", out)
	}
	if n := len(f.calls("POST", "/v1/device/d_bobserver001/shutdown/reboot")); n != 0 {
		t.Fatalf("a fuzzy name_hint must never reboot a device (POST calls=%d)", n)
	}
	// The cached list was fresh from this call, so it must not be refetched.
	if n := len(f.calls("GET", "/v1/device")); n != 1 {
		t.Errorf("expected exactly one candidate fetch, got %d", n)
	}

	// Reads keep fuzzy matching.
	out, err = handleDevicesTool(map[string]interface{}{"operation": "get", "name_hint": "bob"})
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if strings.Contains(out, "name_hint_error") || !strings.Contains(out, `"_resolved"`) {
		t.Errorf("read op should resolve a single prefix match: %s", out)
	}

	// An exact (case-insensitive) name acts, and the mutating response says
	// what it acted on.
	out, err = handleDevicesTool(map[string]interface{}{"operation": "reboot", "name_hint": "BOB-SERVER"})
	if err != nil {
		t.Fatalf("reboot exact: %v", err)
	}
	if n := len(f.calls("POST", "/v1/device/d_bobserver001/shutdown/reboot")); n != 1 {
		t.Fatalf("exact name_hint should reboot once, got %d", n)
	}
	m = rollupDecode(t, out)
	resolved, ok := m["_resolved"].(map[string]interface{})
	if !ok || resolved["match"] != "exact" || resolved["resolved"].(map[string]interface{})["id"] != "d_bobserver001" {
		t.Fatalf("mutating response must include _resolved: %s", out)
	}
	if _, leaked := m["_resolution"]; leaked {
		t.Errorf("internal _resolution key leaked into the response: %s", out)
	}
}

func TestNameHintResolvedBlockOnStartBackupAndLiteralID(t *testing.T) {
	f := newRollupFake(t, ToolsSafe, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/agent":
			rollupJSON(w, 200, rollupPage([]string{fakeAgentJSON("a_finance00001", "Finance PC", "FIN-01", "d_dddddddddddd")}, 0))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/backup":
			rollupJSON(w, 202, `{"backup_id":"b_bbbbbbbbbbbb"}`)
		default:
			http.NotFound(w, r)
		}
	})

	// Substring-only match on a state-changing op: refused.
	out, err := handleBackupsTool(map[string]interface{}{"operation": "start", "name_hint": "finance"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"confirmation_required"`) || len(f.calls("POST", "/v1/backup")) != 0 {
		t.Fatalf("start with a partial name must not launch a backup: %s", out)
	}

	out, err = handleBackupsTool(map[string]interface{}{"operation": "start", "name_hint": "fin-01"})
	if err != nil {
		t.Fatal(err)
	}
	m := rollupDecode(t, out)
	if m["backup_id"] != "b_bbbbbbbbbbbb" {
		t.Fatalf("unexpected start response: %s", out)
	}
	resolved, ok := m["_resolved"].(map[string]interface{})
	if !ok || resolved["resolved"].(map[string]interface{})["id"] != "a_finance00001" {
		t.Fatalf("start response must include _resolved: %s", out)
	}

	// A literal ID passed as name_hint is reported too, without a lookup.
	before := len(f.calls("GET", "/v1/agent"))
	out, err = handleBackupsTool(map[string]interface{}{"operation": "start", "name_hint": "a_finance00001"})
	if err != nil {
		t.Fatal(err)
	}
	literal, _ := rollupDecode(t, out)["_resolved"].(map[string]interface{})
	if literal["match"] != "id" || len(f.calls("GET", "/v1/agent")) != before {
		t.Errorf("literal ID should pass through with a match=id _resolved block: %s", out)
	}

	// Caller-supplied internal keys are ignored.
	out, err = handleBackupsTool(map[string]interface{}{
		"operation": "start", "agent_id": "a_finance00001",
		"_resolution": map[string]interface{}{"resolved": map[string]interface{}{"id": "a_spoofed00001"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "a_spoofed00001") || strings.Contains(out, "_resolved") {
		t.Errorf("caller-supplied _resolution must be dropped: %s", out)
	}
}

func TestWithResolvedBlockShapes(t *testing.T) {
	args := map[string]interface{}{"_resolution": map[string]interface{}{"name_hint": "x"}}
	for _, body := range []string{`[1,2]`, `plain text`, `{"broken":`, ``} {
		if got := withResolvedBlock(body, args); got != body {
			t.Errorf("non-object body %q must pass through unchanged, got %q", body, got)
		}
	}
	if got := withResolvedBlock(`{"_resolved":{"name_hint":"y"}}`, args); got != `{"_resolved":{"name_hint":"y"}}` {
		t.Errorf("existing _resolved must be kept: %s", got)
	}
	if got := withResolvedBlock(`{"a":1}`, map[string]interface{}{}); got != `{"a":1}` {
		t.Errorf("no resolution -> unchanged, got %s", got)
	}
	got := withResolvedBlock("{\n  \"a\": 12345678901234567890\n}", args)
	if !strings.Contains(got, "12345678901234567890") || !strings.Contains(got, `"_resolved"`) || !strings.Contains(got, "\n") {
		t.Errorf("indented object should gain _resolved and keep precision/indent: %s", got)
	}
}
