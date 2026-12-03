package main

// Client report operations, exposed on slide_clients because every report
// belongs to exactly one client (Slide API v1.53.0 /v1/report).
//
//   read  : list_reports, get_report, get_report_schedule
//   safe  : create_report, update_report, set_report_schedule,
//           update_report_schedule, send_report (emails recipients now)
//   full  : delete_report, delete_report_schedule

import (
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

var reportOperationEnums = []string{
	"list_reports", "get_report", "create_report", "update_report", "delete_report",
	"get_report_schedule", "set_report_schedule", "update_report_schedule", "delete_report_schedule",
	"send_report",
}

func reportOperations() ToolOperations {
	return ToolOperations{
		"list_reports":           handleReportsList,
		"get_report":             handleReportGet,
		"create_report":          handleReportCreate,
		"update_report":          handleReportUpdate,
		"delete_report":          handleReportDelete,
		"get_report_schedule":    handleReportScheduleGet,
		"set_report_schedule":    handleReportScheduleSet,
		"update_report_schedule": handleReportScheduleUpdate,
		"delete_report_schedule": handleReportScheduleDelete,
		"send_report":            handleReportSend,
	}
}

// reportResolutions wires name_hint for report operations. list/create
// resolve a client name; single-report operations resolve a report (by
// report name or its client's name). send_report deliberately requires an
// explicit report_id: it emails people, so a fuzzy match must never be the
// thing that decides which report goes out.
func reportResolutions() map[string]ResolutionSpec {
	reportSpec := ResolutionSpec{IDKey: "report_id", Kind: "report"}
	clientSpec := ResolutionSpec{IDKey: "client_id", Kind: "client"}
	return map[string]ResolutionSpec{
		"list_reports":           clientSpec,
		"create_report":          clientSpec,
		"get_report":             reportSpec,
		"update_report":          reportSpec,
		"delete_report":          reportSpec,
		"get_report_schedule":    reportSpec,
		"set_report_schedule":    reportSpec,
		"update_report_schedule": reportSpec,
		"delete_report_schedule": reportSpec,
	}
}

// reportSchemaProperties returns the JSON-Schema properties the report
// operations add to slide_clients (shared keys such as client_id, name and
// name_hint are described in tools_clients.go).
func reportSchemaProperties() map[string]interface{} {
	return map[string]interface{}{
		"report_id": map[string]interface{}{
			"type":        "string",
			"description": "Report ID (prefix `rep_`). Required for single-report operations; `send_report` accepts ONLY an explicit report_id. Others also accept `name_hint` (a report name or its client's name).",
		},
		"window": map[string]interface{}{
			"type":        "string",
			"description": "Period the report covers, worked out at each run. `last_*` = N days ending yesterday; `previous_*` = last complete week (Mon-Sun), month or quarter. Required for `create_report`.",
			"enum":        reportWindows,
		},
		"datasets": map[string]interface{}{
			"type":        "array",
			"description": "Data the report collects (at least one, each once). Required for `create_report`.",
			"items":       map[string]interface{}{"type": "string", "enum": reportDatasets},
			"minItems":    1,
			"uniqueItems": true,
		},
		"template_id": map[string]interface{}{
			"type":        "string",
			"description": "Report template. Defaults to `slide_bcdr` (currently the only template).",
		},
		"frequency": map[string]interface{}{
			"type":        "string",
			"description": "How often the report is emailed. `weekly` needs day_of_week; `monthly`/`quarterly` need day_of_month.",
			"enum":        reportFrequencies,
		},
		"day_of_week": map[string]interface{}{
			"type":        "integer",
			"description": "Weekly schedules: 0 (Sunday) to 6 (Saturday).",
			"minimum":     0,
			"maximum":     6,
		},
		"day_of_month": map[string]interface{}{
			"type":        "integer",
			"description": "Monthly/quarterly schedules: 1-28, or 0 for the last day of the month.",
			"minimum":     0,
			"maximum":     28,
		},
		"send_time": map[string]interface{}{
			"type":        "string",
			"description": "Time of day to send, HH:MM 24-hour on the hour or half hour (e.g. `09:00`), in time_zone.",
			"pattern":     `^([01][0-9]|2[0-3]):(00|30)$`,
		},
		"time_zone": map[string]interface{}{
			"type":        "string",
			"description": "IANA time zone for send_time, e.g. `America/New_York` (not empty, not `Local`).",
		},
		"recipients": map[string]interface{}{
			"type":        "array",
			"description": "Email addresses that receive the scheduled report (1-20). Replaces the whole list.",
			"items":       map[string]interface{}{"type": "string"},
			"minItems":    1,
			"maxItems":    20,
		},
		"enabled": map[string]interface{}{
			"type":        "boolean",
			"description": "Whether the schedule sends. Required for `set_report_schedule`; `update_report_schedule enabled=false` pauses it.",
		},
		"sort_by": map[string]interface{}{
			"type":        "string",
			"description": "Sort field. `list` (clients) supports only `id`; `list_reports` supports id, name, client_name, created.",
			"enum":        reportSortFields,
		},
	}
}

// reportSchemaConditions returns the per-operation required-field rules.
func reportSchemaConditions() []map[string]interface{} {
	reportOrHint := reqEither("report_id", "name_hint")
	return []map[string]interface{}{
		{"if": ifOp("get_report"), "then": reportOrHint},
		{"if": ifOp("create_report"), "then": map[string]interface{}{
			"required": []string{"name", "window", "datasets"},
			"anyOf":    reqEither("client_id", "name_hint")["anyOf"],
		}},
		{"if": ifOp("update_report"), "then": reportOrHint},
		{"if": ifOp("delete_report"), "then": reportOrHint},
		{"if": ifOp("get_report_schedule"), "then": reportOrHint},
		{"if": ifOp("set_report_schedule"), "then": map[string]interface{}{
			"required": []string{"frequency", "send_time", "time_zone", "recipients", "enabled"},
			"anyOf":    reqEither("report_id", "name_hint")["anyOf"],
		}},
		{"if": ifOp("update_report_schedule"), "then": reportOrHint},
		{"if": ifOp("delete_report_schedule"), "then": reportOrHint},
		{"if": ifOp("send_report"), "then": req("report_id")},
	}
}

// --- helpers ------------------------------------------------------------

// stringListArg accepts a JSON array of strings or (for --tool CLI use) a
// comma-separated string. Returns ok=false when the key is absent.
func stringListArg(args map[string]interface{}, key string) ([]string, bool, error) {
	raw, present := args[key]
	if !present || raw == nil {
		return nil, false, nil
	}
	var out []string
	switch v := raw.(type) {
	case []string:
		out = append(out, v...)
	case []interface{}:
		for i, item := range v {
			s, ok := item.(string)
			if !ok {
				return nil, true, fmt.Errorf("%s[%d] must be a string", key, i)
			}
			out = append(out, s)
		}
	case string:
		for _, part := range strings.Split(v, ",") {
			out = append(out, part)
		}
	default:
		return nil, true, fmt.Errorf("%s must be an array of strings", key)
	}
	cleaned := make([]string, 0, len(out))
	for _, s := range out {
		if s = strings.TrimSpace(s); s != "" {
			cleaned = append(cleaned, s)
		}
	}
	return cleaned, true, nil
}

var reportSendTimePattern = regexp.MustCompile(`^([01][0-9]|2[0-3]):(00|30)$`)

// reportSchedulePayload collects schedule fields from args. When full is
// true (PUT) every required field must be present and the day field must
// match the frequency; when false (PATCH) at least one field is required.
func reportSchedulePayload(args map[string]interface{}, full bool) (map[string]interface{}, error) {
	payload := map[string]interface{}{}
	frequency, _ := optionalString(args, "frequency")
	if frequency != "" {
		payload["frequency"] = frequency
	}
	if v, ok := optionalString(args, "send_time"); ok && v != "" {
		if !reportSendTimePattern.MatchString(v) {
			return nil, fmt.Errorf("send_time must be HH:MM on the hour or half hour, e.g. 09:00 or 14:30 (got %q)", v)
		}
		payload["send_time"] = v
	}
	if v, ok := optionalString(args, "time_zone"); ok && v != "" {
		if strings.EqualFold(v, "local") {
			return nil, fmt.Errorf("time_zone must be an IANA zone such as America/New_York, not %q", v)
		}
		payload["time_zone"] = v
	}
	recipients, hasRecipients, err := stringListArg(args, "recipients")
	if err != nil {
		return nil, err
	}
	if hasRecipients {
		if len(recipients) < 1 || len(recipients) > 20 {
			return nil, fmt.Errorf("recipients must contain 1-20 email addresses (got %d)", len(recipients))
		}
		payload["recipients"] = recipients
	}
	if v, ok := optionalBool(args, "enabled"); ok {
		payload["enabled"] = v
	}
	dow, hasDOW := optionalInt(args, "day_of_week")
	if hasDOW {
		if dow < 0 || dow > 6 {
			return nil, fmt.Errorf("day_of_week must be 0 (Sunday) to 6 (Saturday) (got %d)", dow)
		}
		payload["day_of_week"] = dow
	}
	dom, hasDOM := optionalInt(args, "day_of_month")
	if hasDOM {
		if dom < 0 || dom > 28 {
			return nil, fmt.Errorf("day_of_month must be 1-28, or 0 for the last day of the month (got %d)", dom)
		}
		payload["day_of_month"] = dom
	}

	if full {
		missing := []string{}
		for _, k := range []string{"frequency", "send_time", "time_zone", "recipients", "enabled"} {
			if _, ok := payload[k]; !ok {
				missing = append(missing, k)
			}
		}
		if len(missing) > 0 {
			return nil, fmt.Errorf("set_report_schedule replaces the whole schedule and needs: %s (use update_report_schedule to change only some fields)", strings.Join(missing, ", "))
		}
		// PUT needs the day field its frequency uses. (PATCH only needs it
		// when the frequency kind changes; the API reports that case.)
		switch frequency {
		case "weekly":
			if !hasDOW {
				return nil, fmt.Errorf("frequency=weekly needs day_of_week (0=Sunday .. 6=Saturday)")
			}
		case "monthly", "quarterly":
			if !hasDOM {
				return nil, fmt.Errorf("frequency=%s needs day_of_month (1-28, or 0 for the last day)", frequency)
			}
		}
	}
	if len(payload) == 0 {
		return nil, fmt.Errorf("provide at least one schedule field: frequency, day_of_week, day_of_month, send_time, time_zone, recipients, enabled")
	}
	return payload, nil
}

func summarizeReport(r Report) map[string]interface{} {
	out := map[string]interface{}{
		"report_id":   r.ReportID,
		"name":        r.Name,
		"client_id":   r.ClientID,
		"client_name": r.ClientName,
		"window":      r.Window,
		"datasets":    r.Datasets,
	}
	if r.Schedule == nil {
		out["schedule"] = nil
		return out
	}
	out["schedule"] = map[string]interface{}{
		"frequency":  r.Schedule.Frequency,
		"enabled":    r.Schedule.Enabled,
		"next_send":  r.Schedule.NextSend,
		"recipients": len(r.Schedule.Recipients),
	}
	return out
}

// --- handlers -------------------------------------------------------------

func handleReportsList(args map[string]interface{}) (string, error) {
	params := url.Values{}
	if v, ok := optionalInt(args, "limit"); ok {
		params.Set("limit", strconv.Itoa(v))
	}
	if v, ok := optionalInt(args, "offset"); ok {
		params.Set("offset", strconv.Itoa(v))
	}
	if v, ok := optionalString(args, "sort_by"); ok && v != "" {
		params.Set("sort_by", v)
	}
	if v, ok := optionalBool(args, "sort_asc"); ok {
		params.Set("sort_asc", strconv.FormatBool(v))
	}
	if v, ok := optionalString(args, "client_id"); ok && v != "" {
		params.Set("client_id", v)
	}
	page, err := listReportsAPI(params)
	if err != nil {
		return "", err
	}
	return formatList(page.Data, page.Pagination, args, formatSummary, summarizeReport)
}

func handleReportGet(args map[string]interface{}) (string, error) {
	reportID, err := requireString(args, "report_id")
	if err != nil {
		return "", err
	}
	report, err := getReportAPI(reportID)
	if err != nil {
		return "", err
	}
	return formatSingle(report, args, formatCompact)
}

func handleReportCreate(args map[string]interface{}) (string, error) {
	name, err := requireString(args, "name")
	if err != nil {
		return "", err
	}
	clientID, err := requireString(args, "client_id")
	if err != nil {
		return "", fmt.Errorf("client_id is required (or pass name_hint with the client's name)")
	}
	window, err := requireString(args, "window")
	if err != nil {
		return "", err
	}
	datasets, _, err := stringListArg(args, "datasets")
	if err != nil {
		return "", err
	}
	if len(datasets) == 0 {
		return "", fmt.Errorf("datasets is required: one or more of %s", strings.Join(reportDatasets, ", "))
	}
	payload := map[string]interface{}{
		"name":      name,
		"client_id": clientID,
		"window":    window,
		"datasets":  datasets,
	}
	if v, ok := optionalString(args, "template_id"); ok && v != "" {
		payload["template_id"] = v
	}
	report, err := createReportAPI(payload)
	if err != nil {
		return "", err
	}
	return formatSingle(report, args, formatCompact)
}

func handleReportUpdate(args map[string]interface{}) (string, error) {
	reportID, err := requireString(args, "report_id")
	if err != nil {
		return "", err
	}
	payload := map[string]interface{}{}
	if v, ok := optionalString(args, "name"); ok && v != "" {
		payload["name"] = v
	}
	if v, ok := optionalString(args, "window"); ok && v != "" {
		payload["window"] = v
	}
	if v, ok := optionalString(args, "template_id"); ok && v != "" {
		payload["template_id"] = v
	}
	datasets, hasDatasets, err := stringListArg(args, "datasets")
	if err != nil {
		return "", err
	}
	if hasDatasets {
		if len(datasets) == 0 {
			return "", fmt.Errorf("datasets must contain at least one of %s", strings.Join(reportDatasets, ", "))
		}
		payload["datasets"] = datasets
	}
	if len(payload) == 0 {
		return "", fmt.Errorf("provide at least one of name, window, datasets, template_id (a report's client cannot be changed; schedules change via set_report_schedule / update_report_schedule)")
	}
	report, err := updateReportAPI(reportID, payload)
	if err != nil {
		return "", err
	}
	return formatSingle(report, args, formatCompact)
}

func handleReportDelete(args map[string]interface{}) (string, error) {
	reportID, err := requireString(args, "report_id")
	if err != nil {
		return "", err
	}
	if err := deleteReportAPI(reportID); err != nil {
		return "", err
	}
	return formatSingle(map[string]interface{}{
		"report_id": reportID,
		"deleted":   true,
		"message":   "Report and its schedule deleted.",
	}, args, formatCompact)
}

func handleReportScheduleGet(args map[string]interface{}) (string, error) {
	reportID, err := requireString(args, "report_id")
	if err != nil {
		return "", err
	}
	schedule, err := getReportScheduleAPI(reportID)
	if err != nil {
		// "No schedule" is a normal state, not a failure.
		if apiErrorHasCode(err, "err_report_schedule_not_found") {
			return formatSingle(map[string]interface{}{
				"report_id":    reportID,
				"has_schedule": false,
				"schedule":     nil,
				"message":      "This report has no schedule. Create one with slide_clients operation=set_report_schedule.",
			}, args, formatCompact)
		}
		return "", err
	}
	return formatSingle(map[string]interface{}{
		"report_id":    reportID,
		"has_schedule": true,
		"schedule":     schedule,
	}, args, formatCompact)
}

func handleReportScheduleSet(args map[string]interface{}) (string, error) {
	return writeReportScheduleHandler(args, true)
}

func handleReportScheduleUpdate(args map[string]interface{}) (string, error) {
	return writeReportScheduleHandler(args, false)
}

func writeReportScheduleHandler(args map[string]interface{}, full bool) (string, error) {
	reportID, err := requireString(args, "report_id")
	if err != nil {
		return "", err
	}
	payload, err := reportSchedulePayload(args, full)
	if err != nil {
		return "", err
	}
	var schedule *ReportSchedule
	if full {
		schedule, err = setReportScheduleAPI(reportID, payload)
	} else {
		schedule, err = updateReportScheduleAPI(reportID, payload)
	}
	if err != nil {
		return "", err
	}
	return formatSingle(map[string]interface{}{
		"report_id":    reportID,
		"has_schedule": true,
		"schedule":     schedule,
	}, args, formatCompact)
}

func handleReportScheduleDelete(args map[string]interface{}) (string, error) {
	reportID, err := requireString(args, "report_id")
	if err != nil {
		return "", err
	}
	if err := deleteReportScheduleAPI(reportID); err != nil {
		return "", err
	}
	return formatSingle(map[string]interface{}{
		"report_id":        reportID,
		"schedule_deleted": true,
		"message":          "Schedule removed; the report itself is kept.",
	}, args, formatCompact)
}

func handleReportSend(args map[string]interface{}) (string, error) {
	reportID, err := requireString(args, "report_id")
	if err != nil {
		return "", err
	}
	run, err := sendReportAPI(reportID)
	if err != nil {
		return "", err
	}
	return formatSingle(map[string]interface{}{
		"report_id": reportID,
		"run":       run,
		"message":   "Send accepted and running in the background (not yet delivered). Slide allows 20 Send-now emails per report per rolling 24 hours; the schedule's own timing is unchanged.",
	}, args, formatCompact)
}
