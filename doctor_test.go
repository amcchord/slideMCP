package main

// Tests for the startup probes and --doctor (#11, #26) and the paste-safe
// debug bundle (#24).

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
)

// doctorServer fakes the probes: status per path, 200 elsewhere.
func doctorServer(t *testing.T, statusFor func(path string) (int, string)) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		status, body := statusFor(r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	setupTestEnv(t, ToolsSafe)
	useTestHTTPServer(t, srv)
}

const accountOK = `{"data":[{"account_id":"act_0123456789ab","account_name":"Example MSP","primary_email":"owner@example.com","primary_phone":"+1 555 0100"}],"pagination":{}}`

func TestDoctorReportsMissingPermissionNotRejectedToken(t *testing.T) {
	doctorServer(t, func(path string) (int, string) {
		switch path {
		case "/v1/account":
			return 403, `{"codes":["err_insufficient_permissions"],"message":"forbidden","details":[]}`
		case "/v1/report":
			return 401, `{"codes":["err_unauthorized"],"message":"unauthorized","details":[]}`
		}
		return 200, `{"data":[],"pagination":{}}`
	})
	var out bytes.Buffer
	code := runDoctorChecks(&out)
	text := out.String()
	if code != 0 {
		t.Errorf("a working scoped token should pass doctor, exit=%d\n%s", code, text)
	}
	for _, want := range []string{"Account (account:read)", "token lacks `account:read`", "report:read", "[WARN ]", "[OK   ] Authentication"} {
		if !strings.Contains(text, want) {
			t.Errorf("doctor output missing %q:\n%s", want, text)
		}
	}
	for _, banned := range []string{"token rejected", "run --doctor", "--doctor for"} {
		if strings.Contains(text, banned) {
			t.Errorf("doctor output must not say %q:\n%s", banned, text)
		}
	}
}

func TestDoctorFailsWhenEveryProbeIs401(t *testing.T) {
	doctorServer(t, func(string) (int, string) {
		return 401, `{"codes":["err_unauthorized"],"message":"unauthorized","details":[]}`
	})
	var out bytes.Buffer
	if code := runDoctorChecks(&out); code == 0 {
		t.Fatalf("all-401 should fail doctor:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "expire after") || !strings.Contains(out.String(), "[FAIL ] Authentication") {
		t.Errorf("all-401 doctor output should explain expiry:\n%s", out.String())
	}
}

func TestStartupValidationReport(t *testing.T) {
	var accountCalls atomic.Int32
	doctorServer(t, func(path string) (int, string) {
		switch path {
		case "/v1/account":
			accountCalls.Add(1)
			return 200, accountOK
		case "/v1/agent":
			return 403, `{"codes":["err_insufficient_permissions"],"message":"forbidden","details":[]}`
		}
		return 200, `{"data":[],"pagination":{}}`
	})
	lines := strings.Join(startupValidationReport(runProbes(context.Background(), startupProbes)), "\n")
	if accountCalls.Load() != 1 {
		t.Errorf("startup should call /v1/account once, got %d", accountCalls.Load())
	}
	if !strings.Contains(lines, "act_0123456789ab") || !strings.Contains(lines, "agent:read") {
		t.Errorf("startup report should name the account id and missing permission:\n%s", lines)
	}
	for _, banned := range []string{"rejected", "Example MSP", "owner@example.com"} {
		if strings.Contains(lines, banned) {
			t.Errorf("startup report must not contain %q:\n%s", banned, lines)
		}
	}
}

// #24: the debug bundle reports status/codes only, never response bodies
// or personal data.
func TestDebugBundleIsPasteSafe(t *testing.T) {
	doctorServer(t, func(path string) (int, string) {
		if path == "/v1/account" {
			return 200, accountOK
		}
		if path == "/v1/device" {
			return 403, `{"codes":["err_insufficient_permissions"],"message":"forbidden","details":["owner@example.com"]}`
		}
		return 200, `{"data":[{"client_id":"c_0123456789ab","name":"Acme Dental"}],"pagination":{}}`
	})
	stderrLogger.Println("test log line mentioning owner@example.com")
	b, err := json.Marshal(gatherDebugInfo())
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	for _, banned := range []string{"Example MSP", "owner@example.com", "555 0100", "Acme Dental", "body_excerpt", `"hostname"`, string(os.PathSeparator) + "Users" + string(os.PathSeparator)} {
		if strings.Contains(text, banned) {
			t.Errorf("debug bundle contains %q", banned)
		}
	}
	for _, want := range []string{`"missing_permissions":["device:read"]`, `"err_insufficient_permissions"`} {
		if !strings.Contains(text, want) {
			t.Errorf("debug bundle missing %s", want)
		}
	}
}

// #26: Pagination carries only the spec's next_offset; lists no longer show
// a fabricated total of 0.
func TestPaginationHasNoTotal(t *testing.T) {
	b, err := json.Marshal(Pagination{})
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != "{}" {
		t.Errorf("empty Pagination marshals to %s, want {}", b)
	}
}
