package main

// Tests for the v1.53.0 report (slide_clients), billing (slide_admin) and
// alert-type / alert-filter (slide_alerts) surfaces. All fixtures are
// synthetic; every API call goes to an httptest server.

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

const testReportJSON = `{"report_id":"rep_aaaaaaaaaaaa","name":"Monthly BCDR summary","client_id":"c_aaaaaaaaaaaa","client_name":"Example Co","template_id":"slide_bcdr","window":"previous_month","datasets":["backups","alerts"],"created":"2026-11-02T14:05:00Z","updated":null,"schedule":null}`

const testScheduleJSON = `{"frequency":"weekly","day_of_week":1,"day_of_month":null,"send_time":"09:00","time_zone":"America/New_York","recipients":["it@example.com"],"enabled":true,"created":"2026-11-02T14:05:00Z","updated":null,"next_send":"2026-11-09T14:00:00Z"}`

type recordedRequest struct {
	Method string
	Path   string
	Query  string
	Body   map[string]interface{}
	Accept string
}

// recordingServer returns an httptest server that records every request
// and answers from the handler.
func recordingServer(t *testing.T, handler func(w http.ResponseWriter, r *http.Request, body map[string]interface{})) (*httptest.Server, func() []recordedRequest) {
	t.Helper()
	var mu sync.Mutex
	var seen []recordedRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]interface{}
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &body); err != nil {
				t.Errorf("request body is not JSON: %s", raw)
			}
		}
		mu.Lock()
		seen = append(seen, recordedRequest{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Body: body, Accept: r.Header.Get("Accept")})
		mu.Unlock()
		handler(w, r, body)
	}))
	t.Cleanup(srv.Close)
	return srv, func() []recordedRequest {
		mu.Lock()
		defer mu.Unlock()
		return append([]recordedRequest(nil), seen...)
	}
}

func writeJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	io.WriteString(w, body)
}

func apiErrorBody(code, detail string) string {
	b, _ := json.Marshal(map[string]interface{}{"codes": []string{code}, "details": []string{detail}, "message": "error"})
	return string(b)
}

func TestReportOperationsHTTP(t *testing.T) {
	srv, requests := recordingServer(t, func(w http.ResponseWriter, r *http.Request, body map[string]interface{}) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/report":
			writeJSON(w, 200, `{"pagination":{"total":1},"data":[`+testReportJSON+`]}`)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/report":
			writeJSON(w, 201, testReportJSON)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/report/rep_aaaaaaaaaaaa":
			writeJSON(w, 200, testReportJSON)
		case r.Method == http.MethodPatch && r.URL.Path == "/v1/report/rep_aaaaaaaaaaaa":
			writeJSON(w, 200, testReportJSON)
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/report/rep_aaaaaaaaaaaa":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/report/rep_aaaaaaaaaaaa/schedule":
			writeJSON(w, 404, apiErrorBody("err_report_schedule_not_found", "no schedule"))
		case (r.Method == http.MethodPut || r.Method == http.MethodPatch) && r.URL.Path == "/v1/report/rep_aaaaaaaaaaaa/schedule":
			writeJSON(w, 200, testScheduleJSON)
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/report/rep_aaaaaaaaaaaa/schedule":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/report/rep_aaaaaaaaaaaa/send":
			writeJSON(w, 202, `{"report_run_id":"rrun_aaaaaaaaaaaa","state":"queued","period_start":"2026-10-01T00:00:00Z","period_end":"2026-11-01T00:00:00Z","recipients":["it@example.com"]}`)
		default:
			http.NotFound(w, r)
		}
	})
	setupTestEnv(t, ToolsFull)
	useTestHTTPServer(t, srv)
	resetNameCache()

	call := func(args map[string]interface{}) string {
		t.Helper()
		out, err := handleClientsTool(args)
		if err != nil {
			t.Fatalf("%v: %v", args["operation"], err)
		}
		return out
	}

	out := call(map[string]interface{}{"operation": "list_reports", "client_id": "c_aaaaaaaaaaaa", "sort_by": "name", "limit": float64(5)})
	if !strings.Contains(out, `"report_id":"rep_aaaaaaaaaaaa"`) || !strings.Contains(out, `"count":1`) {
		t.Errorf("list_reports summary missing report: %s", out)
	}

	out = call(map[string]interface{}{"operation": "create_report", "client_id": "c_aaaaaaaaaaaa", "name": "Monthly BCDR summary", "window": "previous_month", "datasets": []interface{}{"backups", "alerts"}})
	if !strings.Contains(out, "set_report_schedule") {
		t.Errorf("create_report should suggest set_report_schedule in next_steps: %s", out)
	}

	call(map[string]interface{}{"operation": "get_report", "report_id": "rep_aaaaaaaaaaaa"})
	call(map[string]interface{}{"operation": "update_report", "report_id": "rep_aaaaaaaaaaaa", "window": "last_30_days"})

	out = call(map[string]interface{}{"operation": "get_report_schedule", "report_id": "rep_aaaaaaaaaaaa"})
	if !strings.Contains(out, `"has_schedule":false`) {
		t.Errorf("missing schedule should be a normal response, got: %s", out)
	}

	out = call(map[string]interface{}{
		"operation": "set_report_schedule", "report_id": "rep_aaaaaaaaaaaa",
		"frequency": "weekly", "day_of_week": float64(1), "send_time": "09:00", "time_zone": "America/New_York",
		"recipients": []interface{}{"it@example.com"}, "enabled": true,
	})
	if !strings.Contains(out, `"next_send":"2026-11-09T14:00:00Z"`) {
		t.Errorf("set_report_schedule response missing schedule: %s", out)
	}
	call(map[string]interface{}{"operation": "update_report_schedule", "report_id": "rep_aaaaaaaaaaaa", "enabled": false})

	out = call(map[string]interface{}{"operation": "send_report", "report_id": "rep_aaaaaaaaaaaa"})
	if !strings.Contains(out, `"state":"queued"`) || !strings.Contains(out, "not yet delivered") {
		t.Errorf("send_report response: %s", out)
	}
	call(map[string]interface{}{"operation": "delete_report_schedule", "report_id": "rep_aaaaaaaaaaaa"})
	out = call(map[string]interface{}{"operation": "delete_report", "report_id": "rep_aaaaaaaaaaaa"})
	if !strings.Contains(out, `"deleted":true`) {
		t.Errorf("delete_report response: %s", out)
	}

	byKey := map[string]recordedRequest{}
	for _, r := range requests() {
		byKey[r.Method+" "+r.Path] = r
	}
	if q := byKey["GET /v1/report"].Query; !strings.Contains(q, "client_id=c_aaaaaaaaaaaa") || !strings.Contains(q, "sort_by=name") || !strings.Contains(q, "limit=5") {
		t.Errorf("list_reports query = %q", q)
	}
	create := byKey["POST /v1/report"].Body
	if create["name"] != "Monthly BCDR summary" || create["client_id"] != "c_aaaaaaaaaaaa" || create["window"] != "previous_month" {
		t.Errorf("create body = %v", create)
	}
	if !reflect.DeepEqual(create["datasets"], []interface{}{"backups", "alerts"}) {
		t.Errorf("create datasets = %v", create["datasets"])
	}
	if _, ok := create["template_id"]; ok {
		t.Errorf("template_id should be omitted (API default) when not given: %v", create)
	}
	patch := byKey["PATCH /v1/report/rep_aaaaaaaaaaaa"].Body
	if len(patch) != 1 || patch["window"] != "last_30_days" {
		t.Errorf("update_report must send only changed fields (never client_id): %v", patch)
	}
	put := byKey["PUT /v1/report/rep_aaaaaaaaaaaa/schedule"].Body
	for _, k := range []string{"frequency", "day_of_week", "send_time", "time_zone", "recipients", "enabled"} {
		if _, ok := put[k]; !ok {
			t.Errorf("PUT schedule missing %s: %v", k, put)
		}
	}
	schedPatch := byKey["PATCH /v1/report/rep_aaaaaaaaaaaa/schedule"].Body
	if len(schedPatch) != 1 || schedPatch["enabled"] != false {
		t.Errorf("PATCH schedule body = %v", schedPatch)
	}
}

func TestReportSchedulePayloadValidation(t *testing.T) {
	full := map[string]interface{}{
		"frequency": "monthly", "day_of_month": float64(0), "send_time": "14:30", "time_zone": "Europe/London",
		"recipients": []interface{}{"a@example.com"}, "enabled": true,
	}
	if _, err := reportSchedulePayload(full, true); err != nil {
		t.Fatalf("valid PUT payload rejected: %v", err)
	}
	cases := []struct {
		name string
		args map[string]interface{}
		full bool
		want string
	}{
		{"put missing fields", map[string]interface{}{"frequency": "weekly", "day_of_week": float64(1)}, true, "needs: send_time, time_zone, recipients, enabled"},
		{"weekly without day", map[string]interface{}{"frequency": "weekly", "send_time": "09:00", "time_zone": "UTC", "recipients": []interface{}{"a@example.com"}, "enabled": true}, true, "day_of_week"},
		{"monthly without day", map[string]interface{}{"frequency": "quarterly", "send_time": "09:00", "time_zone": "UTC", "recipients": []interface{}{"a@example.com"}, "enabled": true}, true, "day_of_month"},
		{"bad send_time", map[string]interface{}{"send_time": "09:15"}, false, "half hour"},
		{"local time zone", map[string]interface{}{"time_zone": "Local"}, false, "IANA"},
		{"too many recipients", map[string]interface{}{"recipients": strings.Split(strings.Repeat("x@example.com,", 21), ",")}, false, "1-20"},
		{"empty patch", map[string]interface{}{}, false, "at least one"},
		{"day out of range", map[string]interface{}{"day_of_month": float64(31)}, false, "1-28"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := reportSchedulePayload(c.args, c.full)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("want error containing %q, got %v", c.want, err)
			}
		})
	}
}

func TestSendReportRequiresExplicitReportID(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		writeJSON(w, 200, `{"pagination":{},"data":[`+testReportJSON+`]}`)
	}))
	defer srv.Close()
	setupTestEnv(t, ToolsSafe)
	useTestHTTPServer(t, srv)
	resetNameCache()

	_, err := handleClientsTool(map[string]interface{}{"operation": "send_report", "name_hint": "Monthly BCDR summary"})
	if err == nil || !strings.Contains(err.Error(), "report_id is required") {
		t.Fatalf("send_report with only name_hint must fail, got %v", err)
	}
	if calls.Load() != 0 {
		t.Fatalf("send_report must not resolve name_hint or call the API (calls=%d)", calls.Load())
	}
}

func TestReportNameHintResolution(t *testing.T) {
	srv, requests := recordingServer(t, func(w http.ResponseWriter, r *http.Request, _ map[string]interface{}) {
		switch r.URL.Path {
		case "/v1/report":
			writeJSON(w, 200, `{"pagination":{},"data":[
				{"report_id":"rep_aaaaaaaaaaaa","name":"Monthly BCDR summary","client_id":"c_aaaaaaaaaaaa","client_name":"Example Co","template_id":"slide_bcdr","window":"previous_month","datasets":["backups"],"created":"2026-11-02T14:05:00Z","updated":null,"schedule":null},
				{"report_id":"rep_bbbbbbbbbbbb","name":"Weekly storage","client_id":"c_aaaaaaaaaaaa","client_name":"Example Co","template_id":"slide_bcdr","window":"previous_week","datasets":["storage"],"created":"2026-11-02T14:05:00Z","updated":null,"schedule":null}]}`)
		case "/v1/report/rep_bbbbbbbbbbbb":
			writeJSON(w, 200, strings.Replace(testReportJSON, "rep_aaaaaaaaaaaa", "rep_bbbbbbbbbbbb", 1))
		default:
			http.NotFound(w, r)
		}
	})
	setupTestEnv(t, ToolsFull)
	useTestHTTPServer(t, srv)
	resetNameCache()

	out, err := handleClientsTool(map[string]interface{}{"operation": "get_report", "name_hint": "weekly"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"_resolved"`) || !strings.Contains(out, "rep_bbbbbbbbbbbb") {
		t.Errorf("expected report name_hint to resolve to rep_bbbbbbbbbbbb: %s", out)
	}

	out, err = handleClientsTool(map[string]interface{}{"operation": "get_report", "name_hint": "Example Co"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"ambiguous"`) || !strings.Contains(out, "rep_aaaaaaaaaaaa") {
		t.Errorf("client name matching two reports should be ambiguous: %s", out)
	}

	out, err = handleClientsTool(map[string]interface{}{"operation": "get_report", "name_hint": "nothing-like-this"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "list_reports") {
		t.Errorf("no_match for reports should point at list_reports: %s", out)
	}

	// A literal report ID passed as name_hint short-circuits the lookup.
	before := len(requests())
	if _, err := handleClientsTool(map[string]interface{}{"operation": "get_report", "name_hint": "rep_bbbbbbbbbbbb"}); err != nil {
		t.Fatal(err)
	}
	after := requests()[before:]
	if len(after) != 1 || after[0].Path != "/v1/report/rep_bbbbbbbbbbbb" {
		t.Errorf("literal report id should go straight to GET /v1/report/{id}, saw %+v", after)
	}
}

func TestReportErrorHints(t *testing.T) {
	var sends atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/report/rep_aaaaaaaaaaaa/send":
			sends.Add(1)
			w.Header().Set("Retry-After", "3600")
			writeJSON(w, 429, apiErrorBody("err_report_send_limit_reached", "limit"))
		case r.URL.Path == "/v1/report":
			writeJSON(w, 403, apiErrorBody("err_insufficient_permissions", "missing permission"))
		case r.URL.Path == "/v1/report/rep_bbbbbbbbbbbb":
			writeJSON(w, 401, apiErrorBody("err_unauthorized", "unauthorized"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	setupTestEnv(t, ToolsFull)
	useTestHTTPServer(t, srv)

	_, err := handleClientsTool(map[string]interface{}{"operation": "send_report", "report_id": "rep_aaaaaaaaaaaa"})
	if err == nil || !strings.Contains(err.Error(), "20 times") {
		t.Fatalf("send limit error should explain the 20/24h limit, got %v", err)
	}
	if sends.Load() != 1 {
		t.Fatalf("send_report must never be retried (sends=%d)", sends.Load())
	}

	_, err = handleClientsTool(map[string]interface{}{"operation": "list_reports"})
	if err == nil || !strings.Contains(err.Error(), "report:read") {
		t.Fatalf("403 should name the report:read permission, got %v", err)
	}

	_, err = handleClientsTool(map[string]interface{}{"operation": "get_report", "report_id": "rep_bbbbbbbbbbbb"})
	if err == nil || !strings.Contains(err.Error(), "Reports API") {
		t.Fatalf("401 on a report endpoint should mention Reports API access, got %v", err)
	}
}

func TestReportAndBillingPermissionTiers(t *testing.T) {
	setupTestEnv(t, ToolsSafe)
	for _, op := range []string{"delete_report", "delete_report_schedule"} {
		if config.IsOperationAllowed("slide_clients", op) {
			t.Errorf("safe mode must block slide_clients/%s", op)
		}
	}
	for _, op := range []string{"create_report", "update_report", "set_report_schedule", "update_report_schedule", "send_report"} {
		if !config.IsOperationAllowed("slide_clients", op) {
			t.Errorf("safe mode should allow slide_clients/%s", op)
		}
	}
	setupTestEnv(t, ToolsReadOnly)
	for tool, ops := range map[string][]string{
		"slide_clients": {"list_reports", "get_report", "get_report_schedule"},
		"slide_admin":   {"list_invoices", "get_invoice_pdf", "list_credit_memos", "get_credit_memo_pdf", "list_quotes", "get_quote_pdf", "list_subscriptions"},
		"slide_alerts":  {"list_types", "get_type"},
	} {
		for _, op := range ops {
			if !config.IsOperationAllowed(tool, op) {
				t.Errorf("read-only mode should allow %s/%s", tool, op)
			}
		}
	}
	if config.IsOperationAllowed("slide_clients", "send_report") {
		t.Error("read-only mode must block send_report (it emails recipients)")
	}
	if ann := annotationsForTool("slide_clients"); ann.IdempotentHint == nil || *ann.IdempotentHint {
		t.Errorf("slide_clients must not advertise idempotentHint=true now that it can send email: %+v", ann)
	}
}

func TestBillingListsHTTP(t *testing.T) {
	srv, requests := recordingServer(t, func(w http.ResponseWriter, r *http.Request, _ map[string]interface{}) {
		switch r.URL.Path {
		case "/v1/billing/invoice":
			writeJSON(w, 200, `{"pagination":{"next_offset":1},"data":[{"invoice_id":"in_TestInvoice01","number":"000123-0001","status":"paid","currency":"usd","subtotal_amount":10000,"discount_amount":1000,"tax_amount":540,"total_amount":9540,"amount_due":9540,"amount_paid":9540,"amount_remaining":0,"created_at":"2026-11-01T00:00:00Z","issued_at":"2026-11-01T00:00:00Z","line_items":[{"description":"Synthetic line","subtotal_amount":10000,"discount_amount":1000,"tax_amount":540,"total_amount":9540,"proration":false,"device_ids":["d_aaaaaaaaaaaa"]}],"credit_memo_ids":[]}]}`)
		case "/v1/billing/subscription":
			writeJSON(w, 200, `{"pagination":{},"data":[
				{"subscription_id":"si_aaaaaaaaaaaa","sku":"sm_test_a","status":"active","quantity":1,"unit_amount":5000,"currency":"usd","billing_interval":"month","usage_billed":false,"fto":{"status":"active","applied_months":7,"required_months":36}},
				{"subscription_id":"si_bbbbbbbbbbbb","sku":"sm_test_a","status":"paused","quantity":1,"unit_amount":5000,"currency":"usd","billing_interval":"month","usage_billed":false},
				{"subscription_id":"si_cccccccccccc","sku":"sm_test_b","status":"active","quantity":1,"unit_amount":9000,"currency":"usd","billing_interval":"year","usage_billed":false}]}`)
		case "/v1/billing/quote":
			writeJSON(w, 200, `{"pagination":{},"data":[{"id":"qt_TestQuote0001","number":"QT-TEST-1","initial_amount_total":898,"recurring_hardware_installment_amount_total":0,"recurring_service_amount_total":99,"currency":"usd","created":"2026-11-01T00:00:00Z","expires_at":"2026-12-01T00:00:00Z","status":"open","pdf_download_url":"https://example.invalid/pdf","account_id":"act_aaaaaaaaaaaa","shipping_option":"ship_immediately","is_service_change":false,"is_reactivation":false}]}`)
		case "/v1/billing/credit-memo":
			writeJSON(w, 200, `{"pagination":{},"data":[]}`)
		default:
			http.NotFound(w, r)
		}
	})
	setupTestEnv(t, ToolsReadOnly)
	useTestHTTPServer(t, srv)

	out, err := handleAdminTool(map[string]interface{}{"operation": "list_invoices", "limit": float64(1)})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"invoice_id":"in_TestInvoice01"`, `"total_amount":9540`, `"amount_units"`, "get_invoice_pdf", `"next_offset":1`} {
		if !strings.Contains(out, want) {
			t.Errorf("list_invoices missing %s: %s", want, out)
		}
	}

	out, err = handleAdminTool(map[string]interface{}{"operation": "list_subscriptions"})
	if err != nil {
		t.Fatal(err)
	}
	var subs struct {
		Licenses []struct {
			SKU      string         `json:"sku"`
			Total    int            `json:"total"`
			ByStatus map[string]int `json:"by_status"`
		} `json:"licenses_by_sku"`
		Count int `json:"count"`
	}
	if err := json.Unmarshal([]byte(out), &subs); err != nil {
		t.Fatalf("list_subscriptions not JSON: %v\n%s", err, out)
	}
	if subs.Count != 3 || len(subs.Licenses) != 2 || subs.Licenses[0].SKU != "sm_test_a" || subs.Licenses[0].Total != 2 || subs.Licenses[0].ByStatus["paused"] != 1 {
		t.Errorf("unexpected license rollup: %+v", subs)
	}

	out, err = handleAdminTool(map[string]interface{}{"operation": "list_quotes", "format": "detailed"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "major currency units") || !strings.Contains(out, "\n  ") {
		t.Errorf("list_quotes detailed should be indented and carry the units note: %s", out)
	}

	if _, err := handleAdminTool(map[string]interface{}{"operation": "list_credit_memos"}); err != nil {
		t.Fatal(err)
	}

	for _, r := range requests() {
		if r.Path == "/v1/billing/invoice" && r.Query != "limit=1" {
			t.Errorf("list_invoices query = %q", r.Query)
		}
	}
}

func TestBillingPDFDownload(t *testing.T) {
	pdf := []byte("%PDF-1.7\n% synthetic test document\n%%EOF\n")
	var attempts atomic.Int32
	srv, requests := recordingServer(t, func(w http.ResponseWriter, r *http.Request, _ map[string]interface{}) {
		switch r.URL.Path {
		case "/v1/billing/invoice/in_TestInvoice01/pdf":
			if attempts.Add(1) == 1 {
				http.Error(w, "temporary", http.StatusServiceUnavailable) // exercises the shared retry path
				return
			}
			w.Header().Set("Content-Type", "application/pdf")
			w.Write(pdf)
		case "/v1/billing/quote/qt_TestQuote0001/pdf":
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, "<html>not a pdf</html>")
		default:
			writeJSON(w, 404, apiErrorBody("err_not_found", "not found"))
		}
	})
	setupTestEnv(t, ToolsReadOnly)
	useTestHTTPServer(t, srv)
	dir := filepath.Join(t.TempDir(), "downloads")
	t.Setenv(downloadDirEnv, dir)

	out, err := handleAdminTool(map[string]interface{}{"operation": "get_invoice_pdf", "invoice_id": "in_TestInvoice01"})
	if err != nil {
		t.Fatalf("get_invoice_pdf: %v", err)
	}
	var resp struct {
		Path        string `json:"path"`
		Bytes       int    `json:"bytes"`
		SHA256      string `json:"sha256"`
		ContentType string `json:"content_type"`
		InvoiceID   string `json:"invoice_id"`
	}
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		t.Fatalf("response not JSON: %v\n%s", err, out)
	}
	wantPath := filepath.Join(dir, "invoice-in_TestInvoice01.pdf")
	sum := sha256.Sum256(pdf)
	if resp.Path != wantPath || resp.Bytes != len(pdf) || resp.SHA256 != hex.EncodeToString(sum[:]) || resp.ContentType != "application/pdf" || resp.InvoiceID != "in_TestInvoice01" {
		t.Errorf("unexpected download metadata: %+v (want path %s)", resp, wantPath)
	}
	if strings.Contains(out, "%PDF") || strings.Contains(out, base64.StdEncoding.EncodeToString(pdf)[:16]) {
		t.Errorf("tool output must not contain the PDF bytes: %s", out)
	}
	saved, err := os.ReadFile(wantPath)
	if err != nil || string(saved) != string(pdf) {
		t.Fatalf("saved file mismatch: %v", err)
	}
	if runtime.GOOS != "windows" {
		if info, _ := os.Stat(wantPath); info.Mode().Perm() != 0o600 {
			t.Errorf("file mode = %v, want 0600", info.Mode().Perm())
		}
		if info, _ := os.Stat(dir); info.Mode().Perm() != 0o700 {
			t.Errorf("dir mode = %v, want 0700", info.Mode().Perm())
		}
	}
	for _, r := range requests() {
		if strings.HasSuffix(r.Path, "/pdf") && !strings.Contains(r.Accept, "application/pdf") {
			t.Errorf("PDF request Accept = %q", r.Accept)
		}
	}

	// A non-PDF body is refused and nothing is written.
	_, err = handleAdminTool(map[string]interface{}{"operation": "get_quote_pdf", "quote_id": "qt_TestQuote0001"})
	if err == nil || !strings.Contains(err.Error(), "not a PDF") {
		t.Fatalf("non-PDF response should fail, got %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "quote-qt_TestQuote0001.pdf")); !os.IsNotExist(statErr) {
		t.Errorf("non-PDF response must not be saved (stat err=%v)", statErr)
	}

	// IDs that could escape the URL path or download directory never reach the API.
	before := len(requests())
	_, err = handleAdminTool(map[string]interface{}{"operation": "get_credit_memo_pdf", "credit_memo_id": "../../etc/passwd"})
	if err == nil || !strings.Contains(err.Error(), "credit_memo_id") || !strings.Contains(err.Error(), "not a valid Slide ID") {
		t.Fatalf("path-like id should be rejected, got %v", err)
	}
	if len(requests()) != before {
		t.Error("invalid id must not trigger an API request")
	}

	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		names := []string{}
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("download dir should hold only the invoice, has %v", names)
	}
}

func TestAlertTypesAndFiltersHTTP(t *testing.T) {
	srv, requests := recordingServer(t, func(w http.ResponseWriter, r *http.Request, _ map[string]interface{}) {
		switch r.URL.Path {
		case "/v1/alert-type":
			writeJSON(w, 200, `{"pagination":{},"data":[{"alert_type":"agent_backup_failed","name":"Backup Failed","category":"backup","default_priority":"high","applies_to":["standard_agent"],"resolve_rule":"consecutive_successful_backups","resolve_min_age_hours":0,"always_on":false}]}`)
		case "/v1/alert-type/agent_backup_failed":
			writeJSON(w, 200, `{"alert_type":"agent_backup_failed","name":"Backup Failed","category":"backup","default_priority":"high","applies_to":["standard_agent"],"resolve_rule":"consecutive_successful_backups","resolve_min_age_hours":0,"always_on":false}`)
		case "/v1/alert":
			writeJSON(w, 200, `{"pagination":{},"data":[{"alert_id":"al_aaaaaaaaaaaa","alert_type":"agent_backup_failed","alert_fields":"{}","created_at":"2026-11-02T14:05:00Z","resolved":false,"priority":"high","category":"backup","client_id":"c_aaaaaaaaaaaa","delivery_paused":false,"occurrence_count":3,"last_occurred_at":"2026-11-03T14:05:00Z"}]}`)
		default:
			http.NotFound(w, r)
		}
	})
	setupTestEnv(t, ToolsReadOnly)
	useTestHTTPServer(t, srv)

	out, err := handleAlertsTool(map[string]interface{}{"operation": "list_types", "category": []interface{}{"backup"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"default_priority":"high"`) || !strings.Contains(out, "update_alert_config") {
		t.Errorf("list_types response: %s", out)
	}
	out, err = handleAlertsTool(map[string]interface{}{"operation": "get_type", "alert_type": "agent_backup_failed"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"resolve_rule":"consecutive_successful_backups"`) {
		t.Errorf("get_type response: %s", out)
	}

	out, err = handleAlertsTool(map[string]interface{}{
		"operation": "list", "client_id": "c_aaaaaaaaaaaa", "priority": []interface{}{"critical", "high"},
		"category": []interface{}{"backup"}, "alert_type": "agent_backup_failed", "created_after": "2026-11-01T00:00:00Z",
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"priority": "high"`, `"occurrence_count": 3`, `"delivery_paused": false`, `"client_id": "c_aaaaaaaaaaaa"`} {
		if !strings.Contains(out, want) {
			t.Errorf("alert list should surface v1.53 field %s: %s", want, out)
		}
	}

	for _, r := range requests() {
		switch r.Path {
		case "/v1/alert-type":
			if !strings.Contains(r.Query, "limit=50") || !strings.Contains(r.Query, "category=backup") {
				t.Errorf("list_types query = %q", r.Query)
			}
		case "/v1/alert":
			for _, want := range []string{"client_id=c_aaaaaaaaaaaa", "priority=critical", "priority=high", "category=backup", "alert_type=agent_backup_failed", "created_after=2026-11-01T00%3A00%3A00Z"} {
				if !strings.Contains(r.Query, want) {
					t.Errorf("alert list query %q missing %s", r.Query, want)
				}
			}
		}
	}
}

func TestAlertTriageRanksByAPIPriority(t *testing.T) {
	srv, requests := recordingServer(t, func(w http.ResponseWriter, r *http.Request, _ map[string]interface{}) {
		if r.URL.Query().Get("offset") == "3" { // triage walks every page
			writeJSON(w, 200, `{"pagination":{},"data":[]}`)
			return
		}
		writeJSON(w, 200, `{"pagination":{"next_offset":3},"data":[
			{"alert_id":"al_medium00000","alert_type":"agent_backup_failed","alert_fields":"","created_at":"2026-11-01T00:00:00Z","resolved":false,"priority":"medium","category":"backup"},
			{"alert_id":"al_critical000","alert_type":"device_out_of_date","alert_fields":"","created_at":"2026-11-02T00:00:00Z","resolved":false,"priority":"critical","category":"appliance"},
			{"alert_id":"al_noprio00000","alert_type":"device_storage_space_low","alert_fields":"","created_at":"2026-11-03T00:00:00Z","resolved":false}]}`)
	})
	setupTestEnv(t, ToolsReadOnly)
	useTestHTTPServer(t, srv)

	out, err := handleAlertsTool(map[string]interface{}{"operation": "triage", "priority": []interface{}{"critical", "high", "medium"}, "limit": float64(500)})
	if err != nil {
		t.Fatal(err)
	}
	var resp struct {
		Summary struct {
			BySeverity     map[string]int `json:"by_severity"`
			ByCategory     map[string]int `json:"by_category"`
			MoreUnresolved bool           `json:"more_unresolved"`
		} `json:"summary"`
		Alerts []struct {
			Alert          Alert  `json:"alert"`
			Severity       string `json:"severity"`
			SeveritySource string `json:"severity_source"`
		} `json:"alerts"`
	}
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		t.Fatalf("triage not JSON: %v\n%s", err, out)
	}
	order := []string{}
	for _, a := range resp.Alerts {
		order = append(order, a.Alert.AlertID+"/"+a.Severity+"/"+a.SeveritySource)
	}
	want := []string{"al_critical000/critical/api_priority", "al_noprio00000/high/type_heuristic", "al_medium00000/medium/api_priority"}
	if !reflect.DeepEqual(order, want) {
		t.Errorf("triage order = %v, want %v", order, want)
	}
	if resp.Summary.BySeverity["critical"] != 1 || resp.Summary.ByCategory["backup"] != 1 || resp.Summary.MoreUnresolved {
		t.Errorf("unexpected triage summary: %+v", resp.Summary)
	}
	q := requests()[0].Query
	if !strings.Contains(q, "limit=50") || !strings.Contains(q, "resolved=false") || !strings.Contains(q, "priority=medium") {
		t.Errorf("triage query = %q (limit must be capped at 50)", q)
	}
}

func TestOverviewForClientFiltersAlertsByClient(t *testing.T) {
	srv, requests := recordingServer(t, func(w http.ResponseWriter, r *http.Request, _ map[string]interface{}) {
		switch r.URL.Path {
		case "/v1/client/c_aaaaaaaaaaaa":
			writeJSON(w, 200, `{"client_id":"c_aaaaaaaaaaaa","name":"Example Co","comments":""}`)
		case "/v1/device":
			writeJSON(w, 200, `{"pagination":{},"data":[]}`)
		case "/v1/alert":
			writeJSON(w, 200, `{"pagination":{},"data":[{"alert_id":"al_aaaaaaaaaaaa","alert_type":"agent_not_backing_up","alert_fields":"","created_at":"2026-11-02T00:00:00Z","resolved":false,"priority":"high","category":"backup","client_id":"c_aaaaaaaaaaaa","agent_id":"a_aaaaaaaaaaaa"}]}`)
		default:
			http.NotFound(w, r)
		}
	})
	setupTestEnv(t, ToolsReadOnly)
	useTestHTTPServer(t, srv)

	out, err := handleOverviewForClient(map[string]interface{}{"client_id": "c_aaaaaaaaaaaa"})
	if err != nil {
		t.Fatal(err)
	}
	// The alert is on an agent of this client but no device of the client
	// (e.g. a multi-tenant box): it must still be listed.
	if !strings.Contains(out, `"open_alerts":1`) || !strings.Contains(out, `"priority":"high"`) {
		t.Errorf("for_client should include the client's agent alert with priority: %s", out)
	}
	for _, r := range requests() {
		if r.Path == "/v1/alert" && !strings.Contains(r.Query, "client_id=c_aaaaaaaaaaaa") {
			t.Errorf("for_client alert query should filter by client_id: %q", r.Query)
		}
	}
}

// TestNewOperationsThroughMCPSchemaValidation drives the new operations
// through the SDK server so the input-schema conditionals (allOf/anyOf)
// and the output-schema validation both see real payloads.
func TestNewOperationsThroughMCPSchemaValidation(t *testing.T) {
	pdf := []byte("%PDF-1.4\n%%EOF\n")
	srv, _ := recordingServer(t, func(w http.ResponseWriter, r *http.Request, _ map[string]interface{}) {
		switch r.URL.Path {
		case "/v1/report":
			writeJSON(w, 200, `{"pagination":{},"data":[`+testReportJSON+`]}`)
		case "/v1/report/rep_aaaaaaaaaaaa/schedule":
			writeJSON(w, 200, testScheduleJSON)
		case "/v1/billing/subscription":
			writeJSON(w, 200, `{"pagination":{},"data":[{"subscription_id":"si_aaaaaaaaaaaa","sku":"sm_test_a","status":"active","quantity":1,"unit_amount":5000,"currency":"usd","billing_interval":"month","usage_billed":false}]}`)
		case "/v1/billing/invoice/in_TestInvoice01/pdf":
			w.Header().Set("Content-Type", "application/pdf")
			w.Write(pdf)
		case "/v1/alert-type":
			writeJSON(w, 200, `{"pagination":{},"data":[{"alert_type":"agent_backup_failed","name":"Backup Failed","category":"backup","default_priority":"high","applies_to":["standard_agent"],"resolve_rule":"consecutive_successful_backups","resolve_min_age_hours":0,"always_on":false}]}`)
		case "/v1/alert":
			writeJSON(w, 200, `{"pagination":{},"data":[{"alert_id":"al_aaaaaaaaaaaa","alert_type":"agent_backup_failed","alert_fields":"","created_at":"2026-11-02T00:00:00Z","resolved":false,"priority":"high","category":"backup"}]}`)
		default:
			http.NotFound(w, r)
		}
	})
	setupTestEnv(t, ToolsSafe)
	useTestHTTPServer(t, srv)
	t.Setenv(downloadDirEnv, t.TempDir())
	mcpServer, err := buildMCPServer()
	if err != nil {
		t.Fatal(err)
	}
	call := func(tool string, args map[string]interface{}) map[string]interface{} {
		t.Helper()
		req, _ := json.Marshal(map[string]interface{}{
			"jsonrpc": "2.0", "id": 1, "method": "tools/call",
			"params": map[string]interface{}{"name": tool, "arguments": args},
		})
		return marshalRPCResponse(t, mcpServer.HandleMessage(context.Background(), req))
	}
	ok := func(tool string, args map[string]interface{}) {
		t.Helper()
		resp := call(tool, args)
		if resp["error"] != nil {
			t.Fatalf("%s %v: JSON-RPC error %v", tool, args["operation"], resp["error"])
		}
		result := requireObject(t, resp["result"], tool+" result")
		if result["isError"] == true {
			t.Fatalf("%s %v returned isError: %v", tool, args["operation"], result)
		}
		if _, has := result["structuredContent"].(map[string]interface{}); !has {
			t.Fatalf("%s %v missing structuredContent: %v", tool, args["operation"], result)
		}
	}
	rejected := func(tool string, args map[string]interface{}) {
		t.Helper()
		resp := call(tool, args)
		if resp["error"] != nil {
			return
		}
		if result, _ := resp["result"].(map[string]interface{}); result["isError"] != true {
			t.Fatalf("%s %v should be rejected: %v", tool, args, resp)
		}
	}

	ok("slide_clients", map[string]interface{}{"operation": "list_reports"})
	ok("slide_clients", map[string]interface{}{"operation": "get_report_schedule", "report_id": "rep_aaaaaaaaaaaa"})
	ok("slide_admin", map[string]interface{}{"operation": "list_subscriptions"})
	ok("slide_admin", map[string]interface{}{"operation": "get_invoice_pdf", "invoice_id": "in_TestInvoice01"})
	ok("slide_alerts", map[string]interface{}{"operation": "list_types"})
	ok("slide_alerts", map[string]interface{}{"operation": "triage", "priority": []interface{}{"high"}})

	rejected("slide_clients", map[string]interface{}{"operation": "create_report", "name": "x", "window": "previous_month", "datasets": []interface{}{"backups"}}) // no client_id / name_hint
	rejected("slide_clients", map[string]interface{}{"operation": "create_report", "client_id": "c_aaaaaaaaaaaa", "name": "x", "window": "yesterday", "datasets": []interface{}{"backups"}})
	rejected("slide_clients", map[string]interface{}{"operation": "set_report_schedule", "report_id": "rep_aaaaaaaaaaaa", "frequency": "weekly"})
	rejected("slide_clients", map[string]interface{}{"operation": "send_report", "name_hint": "Monthly"})
	rejected("slide_clients", map[string]interface{}{"operation": "delete_report", "report_id": "rep_aaaaaaaaaaaa"}) // safe mode
	rejected("slide_admin", map[string]interface{}{"operation": "get_quote_pdf"})
	rejected("slide_alerts", map[string]interface{}{"operation": "get_type"})
}
