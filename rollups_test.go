package main

// Rollup completeness: overview partial errors, backup/snapshot windows,
// triage pagination (audit findings #8, #12, #13, #14).

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// --- #8: overview rollups report partial failures ---------------------------

func TestOverviewForDeviceReportsForbiddenAlertsAsPartial(t *testing.T) {
	newRollupFake(t, ToolsReadOnly, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/device/d_dddddddddddd":
			rollupJSON(w, 200, `{"device_id":"d_dddddddddddd","display_name":"Main Box","hostname":"slide-main"}`)
		case "/v1/agent":
			if r.URL.Query().Get("device_id") != "d_dddddddddddd" {
				t.Errorf("agents must be filtered by device_id: %q", r.URL.RawQuery)
			}
			rollupJSON(w, 200, rollupPage([]string{fakeAgentJSON("a_aaaaaaaaaaaa", "Server A", "SRV-A", "d_dddddddddddd")}, 0))
		case "/v1/alert":
			rollupForbidden(w)
		default:
			http.NotFound(w, r)
		}
	})

	out, err := handleOverviewTool(map[string]interface{}{"operation": "for_device", "device_id": "d_dddddddddddd"})
	if err != nil {
		t.Fatalf("for_device: %v", err)
	}
	m := rollupDecode(t, out)
	if m["partial"] != true {
		t.Fatalf("a 403 on alerts must mark the rollup partial: %s", out)
	}
	errs, _ := m["errors"].([]interface{})
	if len(errs) != 1 {
		t.Fatalf("expected one error entry: %s", out)
	}
	e := errs[0].(map[string]interface{})
	if e["source"] != "alerts" || !strings.Contains(e["message"].(string), "alert:read") {
		t.Errorf("error should name the source and the missing permission: %v", e)
	}
	if agents, _ := m["agents"].([]interface{}); len(agents) != 1 {
		t.Errorf("successful sub-requests must be kept: %s", out)
	}
}

func TestOverviewForClientUsesClientFiltersAcrossPages(t *testing.T) {
	f := newRollupFake(t, ToolsReadOnly, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch r.URL.Path {
		case "/v1/client/c_cccccccccccc":
			rollupJSON(w, 200, `{"client_id":"c_cccccccccccc","name":"Example Co"}`)
		case "/v1/device":
			rollupJSON(w, 200, rollupPage([]string{`{"device_id":"d_dddddddddddd","display_name":"Box"}`}, 0))
		case "/v1/agent":
			if q.Get("offset") == "50" {
				rollupJSON(w, 200, rollupPage([]string{fakeAgentJSON("a_page2agent01", "Late agent", "LATE", "d_multitenant1")}, 0))
				return
			}
			page := []string{}
			for i := 0; i < 50; i++ {
				page = append(page, fakeAgentJSON(fmt.Sprintf("a_agent%07d", i), fmt.Sprintf("Agent %d", i), fmt.Sprintf("ag-%d", i), "d_dddddddddddd"))
			}
			rollupJSON(w, 200, rollupPage(page, 50))
		case "/v1/alert":
			rollupJSON(w, 200, rollupPage([]string{`{"alert_id":"al_aaaaaaaaaaaa","alert_type":"agent_backup_failed","created_at":"2026-11-02T00:00:00Z","priority":"high","category":"backup"}`}, 0))
		default:
			http.NotFound(w, r)
		}
	})

	out, err := handleOverviewTool(map[string]interface{}{"operation": "for_client", "client_id": "c_cccccccccccc"})
	if err != nil {
		t.Fatalf("for_client: %v", err)
	}
	m := rollupDecode(t, out)
	if _, partial := m["partial"]; partial {
		t.Fatalf("nothing failed, response must not be partial: %s", out)
	}
	counts := m["counts"].(map[string]interface{})
	if counts["agents"] != float64(51) || counts["devices"] != float64(1) || counts["open_alerts"] != float64(1) {
		t.Errorf("unexpected counts (agents must span both pages): %v", counts)
	}
	for _, path := range []string{"/v1/device", "/v1/agent", "/v1/alert"} {
		for _, r := range f.calls("GET", path) {
			if r.Query.Get("client_id") != "c_cccccccccccc" || r.Query.Get("limit") != "50" {
				t.Errorf("%s must be filtered by client_id with limit=50: %v", path, r.Query)
			}
		}
	}
	if alerts := f.calls("GET", "/v1/alert"); len(alerts) != 1 || alerts[0].Query.Get("resolved") != "false" {
		t.Errorf("alerts must be unresolved-only: %+v", alerts)
	}
}

// --- #12: backup status rollups --------------------------------------------

func TestBackupsStatusForClientUsesServerSideWindowAndClientAgents(t *testing.T) {
	f := newRollupFake(t, ToolsReadOnly, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch r.URL.Path {
		case "/v1/agent":
			rollupJSON(w, 200, rollupPage([]string{
				fakeAgentJSON("a_goodagent001", "Good", "GOOD", "d_multitenant1"),
				fakeAgentJSON("a_noaccess0001", "Locked", "LOCKED", "d_dddddddddddd"),
			}, 0))
		case "/v1/backup":
			switch q.Get("agent_id") {
			case "a_noaccess0001":
				rollupForbidden(w)
			case "a_goodagent001":
				now := time.Now().UTC()
				ts := func(h int) string { return now.Add(-time.Duration(h) * time.Hour).Format(time.RFC3339Nano) }
				if q.Get("offset") == "50" {
					rollupJSON(w, 200, rollupPage([]string{
						fmt.Sprintf(`{"backup_id":"b_page2000001","agent_id":"a_goodagent001","started_at":%q,"status":"succeeded"}`, ts(20)),
					}, 0))
					return
				}
				statuses := []string{"succeeded", "failed", "failing", "canceled", "canceling", "started", "transferring", "mystery_new_state"}
				page := []string{}
				for i := 0; i < 50; i++ {
					page = append(page, fmt.Sprintf(`{"backup_id":"b_%010d","agent_id":"a_goodagent001","started_at":%q,"status":%q}`, i, ts(1+i%10), statuses[i%len(statuses)]))
				}
				rollupJSON(w, 200, rollupPage(page, 50))
			default:
				t.Errorf("unexpected backup agent filter %q", q.Get("agent_id"))
			}
		default:
			http.NotFound(w, r)
		}
	})

	start := time.Now().UTC()
	out, err := handleBackupsTool(map[string]interface{}{"operation": "status_for_client", "client_id": "c_cccccccccccc", "hours": float64(48)})
	if err != nil {
		t.Fatalf("status_for_client: %v", err)
	}
	if len(f.calls("GET", "/v1/device")) != 0 {
		t.Error("status_for_client must not walk devices (multi-tenant boxes host other clients' agents)")
	}
	agentCalls := f.calls("GET", "/v1/agent")
	if len(agentCalls) != 1 || agentCalls[0].Query.Get("client_id") != "c_cccccccccccc" || agentCalls[0].Query.Get("limit") != "50" {
		t.Fatalf("agents must be listed with client_id + limit=50: %+v", agentCalls)
	}
	for _, r := range f.calls("GET", "/v1/backup") {
		after, err := time.Parse(time.RFC3339, r.Query.Get("backup_started_after"))
		if err != nil {
			t.Fatalf("backup list must send backup_started_after: %v", r.Query)
		}
		if d := start.Add(-48 * time.Hour).Sub(after); d > time.Minute || d < -time.Minute {
			t.Errorf("backup_started_after %v not ~48h ago", after)
		}
		if r.Query.Get("sort_by") != "start_time" || r.Query.Get("sort_asc") != "false" || r.Query.Get("limit") != "50" {
			t.Errorf("unexpected backup query: %v", r.Query)
		}
	}

	m := rollupDecode(t, out)
	summary := m["summary"].(map[string]interface{})
	// Page 1: 50 runs cycling 8 statuses (7 each of succeeded/failed, 6 of the rest);
	// page 2 adds one more success.
	want := map[string]float64{"successful": 8, "failed": 13, "canceled": 12, "in_progress": 12, "other": 6, "agents": 2, "agents_unreadable": 1}
	for k, v := range want {
		if summary[k] != v {
			t.Errorf("summary[%s] = %v, want %v (summary %v)", k, summary[k], v, summary)
		}
	}
	if m["partial"] != true {
		t.Fatalf("a 403 on one agent's backups must mark the rollup partial: %s", out)
	}
	errs := m["errors"].([]interface{})
	if len(errs) != 1 || errs[0].(map[string]interface{})["source"] != "backups:a_noaccess0001" ||
		!strings.Contains(errs[0].(map[string]interface{})["message"].(string), "backup:read") {
		t.Errorf("unexpected errors[]: %v", errs)
	}
	for _, raw := range m["agents_status"].([]interface{}) {
		s := raw.(map[string]interface{})
		if s["agent_id"] == "a_noaccess0001" && s["fetch_error"] == nil {
			t.Errorf("unreadable agent must carry fetch_error, not zero counts: %v", s)
		}
		if s["agent_id"] == "a_goodagent001" && s["last_status"] == "" {
			t.Errorf("readable agent missing last_status: %v", s)
		}
	}
}

func TestBackupOutcomeCoversSpecEnum(t *testing.T) {
	want := map[string]string{
		"succeeded": "successful", "failed": "failed", "failing": "failed",
		"canceled": "canceled", "canceling": "canceled",
		"created": "in_progress", "pending": "in_progress", "started": "in_progress", "preflight": "in_progress",
		"contacting": "in_progress", "creating_vss": "in_progress", "preparing": "in_progress",
		"transferring": "in_progress", "snapshot": "in_progress", "finalizing": "in_progress",
		"something_new": "other",
	}
	for status, bucket := range want {
		if got := backupOutcome(status); got != bucket {
			t.Errorf("backupOutcome(%q) = %q, want %q", status, got, bucket)
		}
	}
}

func TestBackupsRecentForAgentSendsWindowAndPages(t *testing.T) {
	f := newRollupFake(t, ToolsReadOnly, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/backup" {
			http.NotFound(w, r)
			return
		}
		rollupJSON(w, 200, rollupPage([]string{
			fmt.Sprintf(`{"backup_id":"b_older0000001","agent_id":"a_aaaaaaaaaaaa","started_at":%q,"status":"succeeded"}`, time.Now().UTC().Add(-3*time.Hour).Format(time.RFC3339)),
			fmt.Sprintf(`{"backup_id":"b_newer0000001","agent_id":"a_aaaaaaaaaaaa","started_at":%q,"status":"started"}`, time.Now().UTC().Add(-1*time.Hour).Format(time.RFC3339Nano)),
		}, 60))
	})
	out, err := handleBackupsTool(map[string]interface{}{"operation": "recent_for_agent", "agent_id": "a_aaaaaaaaaaaa", "hours": float64(6), "offset": float64(10)})
	if err != nil {
		t.Fatal(err)
	}
	calls := f.calls("GET", "/v1/backup")
	if len(calls) != 1 || calls[0].Query.Get("backup_started_after") == "" || calls[0].Query.Get("offset") != "10" || calls[0].Query.Get("agent_id") != "a_aaaaaaaaaaaa" {
		t.Fatalf("recent_for_agent must send the window and offset: %+v", calls)
	}
	if strings.Index(out, "b_newer0000001") > strings.Index(out, "b_older0000001") || !strings.Contains(out, `"next_offset":60`) {
		t.Errorf("expected newest-first runs and the API's next_offset: %s", out)
	}
}

// --- #13: snapshot window ----------------------------------------------------

func TestSnapshotsRecentForAgentSendsDaysFilter(t *testing.T) {
	f := newRollupFake(t, ToolsReadOnly, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/snapshot" {
			http.NotFound(w, r)
			return
		}
		rollupJSON(w, 200, rollupPage(nil, 0))
	})
	start := time.Now().UTC()
	out, err := handleSnapshotsTool(map[string]interface{}{"operation": "recent_for_agent", "agent_id": "a_aaaaaaaaaaaa", "days": float64(3)})
	if err != nil {
		t.Fatal(err)
	}
	calls := f.calls("GET", "/v1/snapshot")
	if len(calls) != 1 {
		t.Fatalf("expected one snapshot request, got %d", len(calls))
	}
	q := calls[0].Query
	after, err := time.Parse(time.RFC3339, q.Get("backup_started_after"))
	if err != nil {
		t.Fatalf("days must be sent as backup_started_after: %v", q)
	}
	if d := start.Add(-72 * time.Hour).Sub(after); d > time.Minute || d < -time.Minute {
		t.Errorf("backup_started_after %v is not ~3 days ago", after)
	}
	if q.Get("agent_id") != "a_aaaaaaaaaaaa" || q.Get("sort_by") != "backup_start_time" || q.Get("limit") != "50" {
		t.Errorf("unexpected snapshot query: %v", q)
	}
	if m := rollupDecode(t, out); m["window_days"] != float64(3) || m["count"] != float64(0) {
		t.Errorf("unexpected response: %s", out)
	}
}

// --- #14: triage spans pages -------------------------------------------------

func TestAlertTriageRanksAcrossPages(t *testing.T) {
	f := newRollupFake(t, ToolsReadOnly, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/alert" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("offset") == "50" {
			rollupJSON(w, 200, rollupPage([]string{
				`{"alert_id":"al_critical0001","alert_type":"agent_backup_failed","created_at":"2026-10-01T00:00:00Z","resolved":false,"priority":"critical","category":"backup","alert_fields":"` + strings.Repeat("x", 5000) + `"}`,
				`{"alert_id":"al_critical0002","alert_type":"agent_backup_failed","created_at":"2026-09-01T00:00:00Z","resolved":false,"priority":"critical","category":"backup"}`,
			}, 0))
			return
		}
		page := []string{}
		for i := 0; i < 50; i++ {
			page = append(page, fmt.Sprintf(`{"alert_id":"al_low%09d","alert_type":"device_out_of_date","created_at":"2026-11-%02dT00:00:00Z","resolved":false,"priority":"low","category":"appliance"}`, i, 1+i%28))
		}
		rollupJSON(w, 200, rollupPage(page, 50))
	})

	out, err := handleAlertsTool(map[string]interface{}{"operation": "triage", "limit": float64(5)})
	if err != nil {
		t.Fatal(err)
	}
	calls := f.calls("GET", "/v1/alert")
	if len(calls) != 2 || calls[1].Query.Get("offset") != "50" || calls[0].Query.Get("resolved") != "false" {
		t.Fatalf("triage must walk every page of unresolved alerts: %+v", calls)
	}
	var resp struct {
		Summary struct {
			Unresolved     int            `json:"unresolved"`
			Shown          int            `json:"shown"`
			BySeverity     map[string]int `json:"by_severity"`
			MoreUnresolved bool           `json:"more_unresolved"`
		} `json:"summary"`
		Alerts []struct {
			Alert                Alert `json:"alert"`
			AlertFieldsTruncated bool  `json:"alert_fields_truncated"`
		} `json:"alerts"`
	}
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Alerts) > 1 && (len(resp.Alerts[1].Alert.AlertFields) != triageMaxAlertFields || !resp.Alerts[1].AlertFieldsTruncated) {
		t.Errorf("oversized alert_fields must be capped and flagged (len=%d)", len(resp.Alerts[1].Alert.AlertFields))
	}
	if resp.Summary.Unresolved != 52 || resp.Summary.Shown != 5 || resp.Summary.BySeverity["critical"] != 2 || resp.Summary.BySeverity["low"] != 50 || resp.Summary.MoreUnresolved {
		t.Errorf("unexpected summary: %+v", resp.Summary)
	}
	if len(resp.Alerts) != 5 || resp.Alerts[0].Alert.AlertID != "al_critical0002" || resp.Alerts[1].Alert.AlertID != "al_critical0001" {
		t.Errorf("page-2 critical alerts must rank first, oldest first: %+v", resp.Alerts)
	}
}
