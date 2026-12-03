package main

// Client report wrappers (Slide API v1.53.0, tag "Reports").
//
// A report is a saved, per-client definition (window + datasets + template)
// that Slide renders and emails on an optional schedule. Reports that cover
// all clients, made in Slide Console, are invisible to the API: they are not
// listed and are not found by ID.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// ReportSchedule is when a report is emailed and to whom. Nullable fields
// stay pointers so `null` round-trips instead of becoming 0.
type ReportSchedule struct {
	Frequency  string   `json:"frequency"`
	DayOfWeek  *int     `json:"day_of_week"`
	DayOfMonth *int     `json:"day_of_month"`
	SendTime   string   `json:"send_time"`
	TimeZone   string   `json:"time_zone"`
	Recipients []string `json:"recipients"`
	Enabled    bool     `json:"enabled"`
	Created    string   `json:"created,omitempty"`
	Updated    *string  `json:"updated"`
	NextSend   *string  `json:"next_send"`
}

// Report is a saved client report definition.
type Report struct {
	ReportID   string          `json:"report_id"`
	Name       string          `json:"name"`
	ClientID   string          `json:"client_id"`
	ClientName string          `json:"client_name"`
	TemplateID string          `json:"template_id"`
	Window     string          `json:"window"`
	Datasets   []string        `json:"datasets"`
	Created    string          `json:"created"`
	Updated    *string         `json:"updated"`
	Schedule   *ReportSchedule `json:"schedule"`
}

// ReportRun is a started send ("Send now"). Only the start is reported;
// the outcome is not available through the API.
type ReportRun struct {
	ReportRunID string   `json:"report_run_id"`
	State       string   `json:"state"`
	PeriodStart string   `json:"period_start"`
	PeriodEnd   string   `json:"period_end"`
	Recipients  []string `json:"recipients"`
}

// Enumerations from the v1.53.0 spec. The API may add values; these feed
// the tool's JSON Schema so the LLM picks valid ones.
var (
	reportWindows     = []string{"last_7_days", "last_30_days", "last_90_days", "previous_week", "previous_month", "previous_quarter"}
	reportDatasets    = []string{"backups", "snapshots", "alerts", "storage"}
	reportFrequencies = []string{"weekly", "monthly", "quarterly"}
	reportSortFields  = []string{"id", "name", "client_name", "created"}
)

const defaultReportTemplateID = "slide_bcdr"

// Token permissions (v1.53 scoped tokens) required by the report endpoints.
const (
	permReportRead   = "report:read"
	permReportCreate = "report:create"
	permReportWrite  = "report:write"
	permReportDelete = "report:delete"
)

// withTokenPermissionHint annotates a 403 from the Slide API with the
// scoped-token permission the endpoint needs, so the user knows exactly
// which permission to add when creating a token in Slide Console.
func withTokenPermissionHint(err error, permission string) error {
	var apiErr *APIError
	// APIError already names the permission when the spec documents it.
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusForbidden && !strings.Contains(err.Error(), "`"+permission+"`") {
		return fmt.Errorf("%w (this endpoint needs the API token permission `%s`; create a token that includes it in Slide Console)", err, permission)
	}
	return err
}

// apiErrorHasCode reports whether err is a Slide APIError whose JSON body
// lists the given error code (e.g. err_report_schedule_not_found).
func apiErrorHasCode(err error, code string) bool {
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	var body struct {
		Codes []string `json:"codes"`
	}
	if json.Unmarshal([]byte(apiErr.Body), &body) == nil {
		for _, c := range body.Codes {
			if c == code {
				return true
			}
		}
		return false
	}
	return strings.Contains(apiErr.Body, code)
}

// reportErrorHints maps report-specific API error codes to the next action.
var reportErrorHints = []struct{ code, hint string }{
	{"err_report_limit_reached", "the account already has the maximum of 500 reports; delete unused ones (slide_clients operation=delete_report, full mode) before creating more"},
	{"err_report_send_limit_reached", "this report was already sent 20 times with Send now in the last 24 hours (rolling window); do not retry - wait, or rely on its schedule"},
	{"err_report_no_recipients", "the report has no schedule or no recipients; set one first with slide_clients operation=set_report_schedule"},
	{"err_report_schedule_not_found", "the report has no schedule; create one with slide_clients operation=set_report_schedule"},
	{"err_report_recipient_refused", "a recipient address cannot receive reports; remove or correct it"},
	{"err_report_run_in_progress", "a download of this report is in progress; try again shortly"},
	{"err_report_send_disabled", "sending reports is switched off for this account"},
}

// wrapReportError adds the permission hint and any report-specific hint.
func wrapReportError(err error, permission string) error {
	if err == nil {
		return nil
	}
	for _, h := range reportErrorHints {
		if apiErrorHasCode(err, h.code) {
			return fmt.Errorf("%w (%s)", err, h.hint)
		}
	}
	// Observed live: a token that works for every other endpoint can get
	// 401 err_unauthorized from /v1/report, so don't only blame staleness.
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusUnauthorized {
		return fmt.Errorf("%w (if other Slide tools work with this token, this token or account does not have access to the Reports API; check the token's permissions (`%s`) in Slide Console)", err, permission)
	}
	return withTokenPermissionHint(err, permission)
}

func reportPath(reportID string, suffix string) (string, error) {
	if strings.TrimSpace(reportID) == "" {
		return "", fmt.Errorf("report_id is required")
	}
	return "/v1/report/" + url.PathEscape(reportID) + suffix, nil
}

func decodeReportJSON[T any](data []byte, what string) (*T, error) {
	var out T
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("failed to parse %s response: %w", what, err)
	}
	return &out, nil
}

// listReportsAPI calls GET /v1/report.
func listReportsAPI(params url.Values) (*PaginatedResponse[Report], error) {
	endpoint := "/v1/report"
	if len(params) > 0 {
		endpoint += "?" + params.Encode()
	}
	data, err := makeAPIRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, wrapReportError(err, permReportRead)
	}
	return decodeReportJSON[PaginatedResponse[Report]](data, "report list")
}

// getReportAPI calls GET /v1/report/{report_id}.
func getReportAPI(reportID string) (*Report, error) {
	path, err := reportPath(reportID, "")
	if err != nil {
		return nil, err
	}
	data, err := makeAPIRequest(http.MethodGet, path, nil)
	if err != nil {
		return nil, wrapReportError(err, permReportRead)
	}
	return decodeReportJSON[Report](data, "report")
}

// createReportAPI calls POST /v1/report.
func createReportAPI(payload map[string]interface{}) (*Report, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal report: %w", err)
	}
	data, err := makeAPIRequest(http.MethodPost, "/v1/report", body)
	if err != nil {
		return nil, wrapReportError(err, permReportCreate)
	}
	return decodeReportJSON[Report](data, "report create")
}

// updateReportAPI calls PATCH /v1/report/{report_id}.
func updateReportAPI(reportID string, payload map[string]interface{}) (*Report, error) {
	path, err := reportPath(reportID, "")
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal report update: %w", err)
	}
	data, err := makeAPIRequest(http.MethodPatch, path, body)
	if err != nil {
		return nil, wrapReportError(err, permReportWrite)
	}
	return decodeReportJSON[Report](data, "report update")
}

// deleteReportAPI calls DELETE /v1/report/{report_id} (also deletes its schedule).
func deleteReportAPI(reportID string) error {
	path, err := reportPath(reportID, "")
	if err != nil {
		return err
	}
	if _, err := makeAPIRequest(http.MethodDelete, path, nil); err != nil {
		return wrapReportError(err, permReportDelete)
	}
	return nil
}

// getReportScheduleAPI calls GET /v1/report/{report_id}/schedule.
func getReportScheduleAPI(reportID string) (*ReportSchedule, error) {
	path, err := reportPath(reportID, "/schedule")
	if err != nil {
		return nil, err
	}
	data, err := makeAPIRequest(http.MethodGet, path, nil)
	if err != nil {
		return nil, wrapReportError(err, permReportRead)
	}
	return decodeReportJSON[ReportSchedule](data, "report schedule")
}

// setReportScheduleAPI calls PUT /v1/report/{report_id}/schedule (create or replace).
func setReportScheduleAPI(reportID string, payload map[string]interface{}) (*ReportSchedule, error) {
	return writeReportSchedule(http.MethodPut, reportID, payload)
}

// updateReportScheduleAPI calls PATCH /v1/report/{report_id}/schedule.
func updateReportScheduleAPI(reportID string, payload map[string]interface{}) (*ReportSchedule, error) {
	return writeReportSchedule(http.MethodPatch, reportID, payload)
}

func writeReportSchedule(method, reportID string, payload map[string]interface{}) (*ReportSchedule, error) {
	path, err := reportPath(reportID, "/schedule")
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal report schedule: %w", err)
	}
	data, err := makeAPIRequest(method, path, body)
	if err != nil {
		return nil, wrapReportError(err, permReportWrite)
	}
	return decodeReportJSON[ReportSchedule](data, "report schedule")
}

// deleteReportScheduleAPI calls DELETE /v1/report/{report_id}/schedule.
func deleteReportScheduleAPI(reportID string) error {
	path, err := reportPath(reportID, "/schedule")
	if err != nil {
		return err
	}
	if _, err := makeAPIRequest(http.MethodDelete, path, nil); err != nil {
		return wrapReportError(err, permReportWrite)
	}
	return nil
}

// sendReportAPI calls POST /v1/report/{report_id}/send. The API answers 202
// once the send is queued; POSTs are never retried by makeAPIRequest, so a
// transient failure cannot email recipients twice from this client.
func sendReportAPI(reportID string) (*ReportRun, error) {
	path, err := reportPath(reportID, "/send")
	if err != nil {
		return nil, err
	}
	data, err := makeAPIRequest(http.MethodPost, path, nil)
	if err != nil {
		return nil, wrapReportError(err, permReportWrite)
	}
	return decodeReportJSON[ReportRun](data, "report send")
}
