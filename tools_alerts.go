package main

// slide_alerts: list/get/update, the v4 `triage` convenience op that
// returns unresolved alerts worst-first, and (v1.53.0) the alert-type
// catalog via `list_types` / `get_type`.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"time"
	"unicode/utf8"
)

func handleAlertsTool(args map[string]interface{}) (string, error) {
	return HandleToolWithOperations(CreateToolConfig("slide_alerts", ToolOperations{
		"list":       handleAlertsList,
		"get":        getAlert,
		"update":     updateAlert,
		"triage":     handleAlertsTriage,
		"list_types": handleAlertTypesList,
		"get_type":   handleAlertTypeGet,
	}), args)
}

var alertsOperationEnums = []string{"list", "get", "update", "triage", "list_types", "get_type"}

// Enumerations from the v1.53.0 spec (the API may add values).
var (
	alertCategories = []string{"backup", "verification", "restore", "appliance", "connection", "security", "billing"}
	alertPriorities = []string{"critical", "high", "medium", "low", "informational"}
)

func getAlertsToolInfo() ToolInfo {
	props := map[string]interface{}{
		"operation": map[string]interface{}{
			"type":        "string",
			"description": "The operation to perform.",
			"enum":        alertsOperationEnums,
		},
		"alert_id": map[string]interface{}{
			"type":        "string",
			"description": "Alert ID. Required for `get`, `update`.",
		},
		"resolved": map[string]interface{}{
			"type":        "boolean",
			"description": "For `list`: filter by resolution status. For `update`: required, set true to resolve.",
		},
		"device_id": map[string]interface{}{
			"type":        "string",
			"description": "Filter by device (`list`, `triage`).",
		},
		"agent_id": map[string]interface{}{
			"type":        "string",
			"description": "Filter by agent (`list`, `triage`).",
		},
		"client_id": map[string]interface{}{
			"type":        "string",
			"description": "Filter by client (`list`, `triage`).",
		},
		"hypervisor_id": map[string]interface{}{
			"type":        "string",
			"description": "Filter by hypervisor (`list`, `triage`).",
		},
		"tenant_id": map[string]interface{}{
			"type":        "string",
			"description": "Filter by Microsoft 365 tenant (`list`, `triage`).",
		},
		"alert_type": map[string]interface{}{
			"type":        "string",
			"description": "Alert type key, e.g. `agent_backup_failed`. Required for `get_type`; optional filter for `list` / `triage`. `list_types` returns the valid keys.",
			"pattern":     "^[a-z0-9_]+$",
			"maxLength":   64,
		},
		"category": map[string]interface{}{
			"type":        "array",
			"description": "Only these categories (`list`, `triage`, `list_types`).",
			"items":       map[string]interface{}{"type": "string", "enum": alertCategories},
			"uniqueItems": true,
		},
		"priority": map[string]interface{}{
			"type":        "array",
			"description": "Only these priorities (`list`, `triage`), e.g. [\"critical\",\"high\"].",
			"items":       map[string]interface{}{"type": "string", "enum": alertPriorities},
			"uniqueItems": true,
		},
		"created_after": map[string]interface{}{
			"type":        "string",
			"description": "`list`: only alerts created after this RFC3339 timestamp.",
		},
		"created_before": map[string]interface{}{
			"type":        "string",
			"description": "`list`: only alerts created before this RFC3339 timestamp.",
		},
	}
	for k, v := range commonListProperties() {
		if _, exists := props[k]; !exists {
			props[k] = v
		}
	}

	return ToolInfo{
		Name: "slide_alerts",
		Description: "Slide MCP - Slide alert triage. " +
			"REACH FOR THIS whenever the user mentions a Slide alert, unresolved alert, 'triage alerts', " +
			"'what should I look at first', 'critical alerts', storage-low / backup-failed / not-checking-in alerts, " +
			"'is anything broken on the Slide side', or asks what an alert type means. " +
			"Operations: `list` (filters: device/agent/client/hypervisor/tenant, alert_type, category, priority, resolved, created_after/before), " +
			"`get`, `update` (resolve/unresolve), " +
			"`triage` (every page of unresolved alerts, up to 500, ranked worst-first by the API's priority then oldest first, with counts by severity and category; `limit` = how many ranked alerts to return - the answer to \"what should I look at first?\"), " +
			"`list_types` / `get_type` (alert type catalog: meaning, category, default priority, what it applies to and how it auto-resolves).",
		InputSchema: map[string]interface{}{
			"type":       "object",
			"properties": props,
			"required":   []string{"operation"},
			"allOf": []map[string]interface{}{
				{"if": ifOp("get"), "then": req("alert_id")},
				{"if": ifOp("update"), "then": req("alert_id", "resolved")},
				{"if": ifOp("get_type"), "then": req("alert_type")},
			},
		},
	}
}

func handleAlertsList(args map[string]interface{}) (string, error) {
	return listAlerts(args)
}

// addAlertFilterParams adds the v1.53.0 /v1/alert filters. Multi-value
// filters (alert_type, category, priority) repeat the query parameter,
// which the API combines with OR. Used by `list` (api.go) and `triage`.
func addAlertFilterParams(params url.Values, args map[string]interface{}) {
	for _, key := range []string{"client_id", "hypervisor_id", "tenant_id", "created_after", "created_before"} {
		if v, ok := optionalString(args, key); ok && v != "" {
			params.Set(key, v)
		}
	}
	for _, key := range []string{"alert_type", "category", "priority"} {
		values, _, err := stringListArg(args, key)
		if err != nil {
			continue
		}
		seen := map[string]bool{}
		for _, v := range values {
			if !seen[v] { // the API rejects duplicate values with a 400
				seen[v] = true
				params.Add(key, v)
			}
		}
	}
}

// alertSeverity returns a rough priority hint based on the alert_type
// taxonomy v1.27.0 introduced. Higher = more important. Since v1.53.0 the
// API's own `priority` decides the severity bucket; this score is only the
// fallback label for alerts that arrive without a priority.
func alertSeverity(alertType string) int {
	switch alertType {
	case "device_storage_space_critical":
		return 100
	case "agent_backup_failed", "device_storage_not_healthy":
		return 90
	case "agent_not_backing_up":
		return 80
	case "device_storage_space_low":
		return 70
	case "agent_not_checking_in", "device_not_checking_in":
		return 60
	case "device_out_of_date":
		return 30
	}
	return 50
}

func alertSeverityLabel(score int) string {
	switch {
	case score >= 90:
		return "critical"
	case score >= 70:
		return "high"
	case score >= 50:
		return "medium"
	default:
		return "low"
	}
}

// alertPriorityRank orders the API's priority values (higher = worse).
// Unknown values rank 0 so a newly added priority is never dropped.
func alertPriorityRank(priority string) int {
	switch priority {
	case "critical":
		return 5
	case "high":
		return 4
	case "medium":
		return 3
	case "low":
		return 2
	case "informational":
		return 1
	}
	return 0
}

// triageMaxAlerts caps how many unresolved alerts triage pulls (10 pages).
// Counts cover everything fetched; `limit` only bounds how many ranked
// alerts are returned.
const triageMaxAlerts = 500

// triageMaxAlertFields caps each alert's alert_fields in triage output. Some
// alert types embed a base64 boot-verification screenshot (100+ KB) there,
// which would swamp the model's context; `slide_alerts get` returns the
// full alert.
const triageMaxAlertFields = 2000

// truncateUTF8 cuts s to at most max bytes without splitting a rune.
func truncateUTF8(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// handleAlertsTriage walks every page of unresolved alerts (up to
// triageMaxAlerts), ranks them by the API's priority (falling back to an
// alert-type heuristic when an alert has none), then oldest first, and
// returns the worst `limit` (default 50) with counts over all of them.
func handleAlertsTriage(args map[string]interface{}) (string, error) {
	limit, _ := optionalInt(args, "limit")
	if limit <= 0 {
		limit = slideMaxPageSize
	}
	if limit > triageMaxAlerts {
		limit = triageMaxAlerts
	}

	params := url.Values{}
	params.Set("resolved", "false")
	if did, ok := args["device_id"].(string); ok && did != "" {
		params.Set("device_id", did)
	}
	if aid, ok := args["agent_id"].(string); ok && aid != "" {
		params.Set("agent_id", aid)
	}
	addAlertFilterParams(params, args)

	alerts, truncated, err := fetchPaginatedUpTo[Alert](requestContextFor(args), "/v1/alert?"+params.Encode(), triageMaxAlerts)
	if err != nil {
		return "", withTokenPermissionHint(err, permAlertRead)
	}

	type ranked struct {
		Alert          Alert  `json:"alert"`
		Severity       string `json:"severity"`
		SeveritySource string `json:"severity_source"`
		AgeHours       int    `json:"age_hours"`
		// AlertFieldsTruncated: alert.alert_fields was cut to
		// triageMaxAlertFields bytes; slide_alerts get has the full value.
		AlertFieldsTruncated bool `json:"alert_fields_truncated,omitempty"`
		rank                 int
		created              time.Time
	}
	now := time.Now().UTC()
	out := make([]ranked, 0, len(alerts))
	bySeverity := map[string]int{"critical": 0, "high": 0, "medium": 0, "low": 0, "informational": 0}
	byCategory := map[string]int{}
	for _, a := range alerts {
		label, source := a.Priority, "api_priority"
		if label == "" {
			label, source = alertSeverityLabel(alertSeverity(a.AlertType)), "type_heuristic"
		}
		bySeverity[label]++
		if a.Category != "" {
			byCategory[a.Category]++
		}
		r := ranked{Alert: a, Severity: label, SeveritySource: source, rank: alertPriorityRank(label)}
		if len(a.AlertFields) > triageMaxAlertFields {
			r.Alert.AlertFields = truncateUTF8(a.AlertFields, triageMaxAlertFields)
			r.AlertFieldsTruncated = true
		}
		if t, err := time.Parse(time.RFC3339, a.CreatedAt); err == nil {
			r.created = t
			r.AgeHours = int(now.Sub(t).Hours())
		}
		out = append(out, r)
	}
	// Worst priority first; within a priority the longest-open alert first.
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].rank != out[j].rank {
			return out[i].rank > out[j].rank
		}
		ci, cj := out[i].created, out[j].created
		if !ci.Equal(cj) {
			if ci.IsZero() || cj.IsZero() {
				return !ci.IsZero()
			}
			return ci.Before(cj)
		}
		return out[i].Alert.AlertID < out[j].Alert.AlertID
	})

	summary := map[string]interface{}{
		"unresolved":   len(out),
		"by_severity":  bySeverity,
		"by_category":  byCategory,
		"generated_at": now.Format(time.RFC3339),
	}
	shown := out
	if len(shown) > limit {
		shown = shown[:limit]
		summary["shown"] = len(shown)
		summary["shown_note"] = fmt.Sprintf("Showing the %d worst of %d unresolved alerts; counts cover all of them. Narrow with priority/category/client_id filters to see the rest.", len(shown), len(out))
	}
	if truncated {
		summary["more_unresolved"] = true
		summary["note"] = fmt.Sprintf("More than %d unresolved alerts match; only the %d newest were counted and ranked. Narrow with priority/category/client_id filters or page with slide_alerts operation=list resolved=false.", triageMaxAlerts, len(out))
	}
	resp := map[string]interface{}{
		"summary": summary,
		"alerts":  shown,
	}
	return formatSingle(resp, args, formatCompact)
}

// --- alert type catalog (v1.53.0) -------------------------------------------

// AlertTypeDefinition is one entry of GET /v1/alert-type.
type AlertTypeDefinition struct {
	AlertType          string   `json:"alert_type"`
	Name               string   `json:"name"`
	Category           string   `json:"category"`
	DefaultPriority    string   `json:"default_priority"`
	AppliesTo          []string `json:"applies_to"`
	ResolveRule        string   `json:"resolve_rule"`
	ResolveMinAgeHours int      `json:"resolve_min_age_hours"`
	AlwaysOn           bool     `json:"always_on"`
}

const permAlertRead = "alert:read"

func handleAlertTypesList(args map[string]interface{}) (string, error) {
	params := url.Values{}
	// The catalog is small (~20 types); default to one full page so the
	// model sees every type without paging.
	limit, ok := optionalInt(args, "limit")
	if !ok || limit <= 0 || limit > 50 {
		limit = 50
	}
	params.Set("limit", strconv.Itoa(limit))
	if v, ok := optionalInt(args, "offset"); ok && v > 0 {
		params.Set("offset", strconv.Itoa(v))
	}
	if values, _, err := stringListArg(args, "category"); err == nil {
		for _, v := range values {
			params.Add("category", v)
		}
	}
	data, err := makeAPIRequest(http.MethodGet, "/v1/alert-type?"+params.Encode(), nil)
	if err != nil {
		return "", withTokenPermissionHint(err, permAlertRead)
	}
	var page PaginatedResponse[AlertTypeDefinition]
	if err := json.Unmarshal(data, &page); err != nil {
		return "", fmt.Errorf("failed to parse alert type list: %w", err)
	}
	return formatList(page.Data, page.Pagination, args, formatSummary, func(t AlertTypeDefinition) map[string]interface{} {
		return map[string]interface{}{
			"alert_type":       t.AlertType,
			"name":             t.Name,
			"category":         t.Category,
			"default_priority": t.DefaultPriority,
			"applies_to":       t.AppliesTo,
			"always_on":        t.AlwaysOn,
		}
	})
}

func handleAlertTypeGet(args map[string]interface{}) (string, error) {
	alertType, err := requireString(args, "alert_type")
	if err != nil {
		return "", err
	}
	data, err := makeAPIRequest(http.MethodGet, "/v1/alert-type/"+url.PathEscape(alertType), nil)
	if err != nil {
		return "", withTokenPermissionHint(err, permAlertRead)
	}
	var def AlertTypeDefinition
	if err := json.Unmarshal(data, &def); err != nil {
		return "", fmt.Errorf("failed to parse alert type: %w", err)
	}
	return formatSingle(def, args, formatCompact)
}
