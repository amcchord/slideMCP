package main

// slide_backups: list/get/start backup runs PLUS the v4 status_for_client
// and status_for_device convenience ops that answer "did backups run last
// night for X?" in a single tool call.

import (
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

func handleBackupsTool(args map[string]interface{}) (string, error) {
	return HandleToolWithOperations(CreateToolConfigWithResolutions("slide_backups", ToolOperations{
		"list":              handleBackupsList,
		"get":               handleBackupsGet,
		"start":             handleBackupsStart,
		"status_for_client": handleBackupsStatusForClient,
		"status_for_device": handleBackupsStatusForDevice,
		"recent_for_agent":  handleBackupsRecentForAgent,
	}, map[string]ResolutionSpec{
		"start":             {IDKey: "agent_id", Kind: "agent"},
		"status_for_client": {IDKey: "client_id", Kind: "client"},
		"status_for_device": {IDKey: "device_id", Kind: "device"},
		"recent_for_agent":  {IDKey: "agent_id", Kind: "agent"},
	}), args)
}

var backupsOperationEnums = []string{"list", "get", "start", "status_for_client", "status_for_device", "recent_for_agent"}

func getBackupsToolInfo() ToolInfo {
	props := map[string]interface{}{
		"operation": map[string]interface{}{
			"type":        "string",
			"description": "The operation to perform.",
			"enum":        backupsOperationEnums,
		},
		"agent_id": map[string]interface{}{
			"type":        "string",
			"description": "Agent ID. Required for `start` and `recent_for_agent` (alternative: `name_hint`). Optional filter for `list`.",
		},
		"device_id": map[string]interface{}{
			"type":        "string",
			"description": "Device ID. Required for `status_for_device` (alternative: `name_hint`). Optional filter for `list`.",
		},
		"client_id": map[string]interface{}{
			"type":        "string",
			"description": "Client ID. Required for `status_for_client` (alternative: `name_hint`).",
		},
		"name_hint": map[string]interface{}{
			"type":        "string",
			"description": "Alternative to *_id: a hostname / display name / client name (case-insensitive; reads accept a prefix/substring). For `start` and `recent_for_agent` resolves to an agent; for `status_for_device` to a device; for `status_for_client` to a client. `start` launches a backup, so it only acts on an exact name match - a partial match returns `name_hint_error=confirmation_required` with the candidate to confirm.",
		},
		"snapshot_id": map[string]interface{}{
			"type":        "string",
			"description": "Snapshot ID filter (used with `list`).",
		},
		"backup_id": map[string]interface{}{
			"type":        "string",
			"description": "Backup ID. Required for `get`.",
		},
		"hours": map[string]interface{}{
			"type":        "number",
			"description": "Time window in hours for `status_for_*` and `recent_for_agent` (filtered server-side on backup start time). Default 24.",
			"minimum":     1,
			"maximum":     720,
		},
		"sort_by": map[string]interface{}{
			"type":        "string",
			"description": "Sort field for `list`.",
			"enum":        []string{"id", "start_time"},
		},
	}
	for k, v := range commonListProperties() {
		if _, exists := props[k]; !exists {
			props[k] = v
		}
	}

	return ToolInfo{
		Name: "slide_backups",
		Description: "Slide MCP - inspect and launch backup runs. " +
			"REACH FOR THIS whenever the user mentions a backup, 'did backups run', 'did backups run last night', " +
			"'backup failed', 'kick off a backup', 'start a backup', 'incremental backup', 'why did the backup fail', " +
			"or any per-run backup question. (For backup-SCHEDULE changes use slide_agents set_schedule.) " +
			"Operations: `list` (paginated history with filters), `get` (single backup detail), `start` (kick off a new backup), " +
			"`status_for_client` (last-N-hours summary for every agent belonging to a client, including agents on multi-tenant Boxes), " +
			"`status_for_device` (last-N-hours summary for every agent on a device), " +
			"`recent_for_agent` (last-N-hours runs for one agent, newest first; page with limit/offset). " +
			"All three status_for_*/recent_for_agent ops accept name_hint as an alternative to the *_id. " +
			"The `status_for_*` ops answer \"did backups run last night for X?\" in one call: counts are successful / failed (incl. failing) / canceled (incl. canceling) / in_progress, " +
			"and any agent whose backups could not be read is listed in `errors[]` with `partial: true`.",
		InputSchema: map[string]interface{}{
			"type":       "object",
			"properties": props,
			"required":   []string{"operation"},
			"allOf": []map[string]interface{}{
				{"if": ifOp("get"), "then": req("backup_id")},
				{"if": ifOp("start"), "then": reqEither("agent_id", "name_hint")},
				{"if": ifOp("status_for_client"), "then": reqEither("client_id", "name_hint")},
				{"if": ifOp("status_for_device"), "then": reqEither("device_id", "name_hint")},
				{"if": ifOp("recent_for_agent"), "then": reqEither("agent_id", "name_hint")},
			},
		},
	}
}

func handleBackupsList(args map[string]interface{}) (string, error) {
	return listBackups(args)
}
func handleBackupsGet(args map[string]interface{}) (string, error) {
	return getBackup(args)
}
func handleBackupsStart(args map[string]interface{}) (string, error) {
	return startBackup(args)
}

// Caps for the status_for_* rollups. 720 hours of hourly backups fits in
// one agent's cap; agent lists are capped well above real client sizes.
const (
	backupsMaxAgents   = 1000
	backupsMaxPerAgent = 1000
)

// agentBackupStatus is the per-agent rollup returned by status_for_*.
type agentBackupStatus struct {
	AgentID          string `json:"agent_id"`
	AgentName        string `json:"agent_name,omitempty"`
	Total            int    `json:"total"`
	Successful       int    `json:"successful"`
	Failed           int    `json:"failed"`
	Canceled         int    `json:"canceled"`
	InProgress       int    `json:"in_progress"`
	Other            int    `json:"other,omitempty"`
	LastEndedAt      string `json:"last_ended_at,omitempty"`
	LastStatus       string `json:"last_status,omitempty"`
	LastErrorCode    *int   `json:"last_error_code,omitempty"`
	LastErrorMessage string `json:"last_error_message,omitempty"`
	// Truncated: more than backupsMaxPerAgent backups in the window, so
	// the counts are lower bounds.
	Truncated bool `json:"truncated,omitempty"`
	// FetchError is set when this agent's backups could not be read; the
	// counts are then unknown (not zero) and errors[] has the detail.
	FetchError string `json:"fetch_error,omitempty"`
}

// Backup outcome buckets for status_for_*.
const (
	backupOutcomeSuccessful = "successful"
	backupOutcomeFailed     = "failed"
	backupOutcomeCanceled   = "canceled"
	backupOutcomeInProgress = "in_progress"
	backupOutcomeOther      = "other"
)

// backupOutcome maps every Backup.status value in the v1.53.0 spec to a
// bucket. "failing" and "canceling" are a run already on its way to failed
// / canceled, so they count with their final state rather than as work in
// progress. Values the spec doesn't list yet land in "other" instead of
// inflating in_progress.
func backupOutcome(status string) string {
	switch status {
	case "succeeded":
		return backupOutcomeSuccessful
	case "failed", "failing":
		return backupOutcomeFailed
	case "canceled", "canceling":
		return backupOutcomeCanceled
	case "created", "pending", "started", "preflight", "contacting",
		"creating_vss", "preparing", "transferring", "snapshot", "finalizing":
		return backupOutcomeInProgress
	}
	return backupOutcomeOther
}

// backupWindowHours reads `hours` (default 24, capped at the schema's 720).
func backupWindowHours(args map[string]interface{}) int {
	hours, ok := optionalInt(args, "hours")
	if !ok || hours <= 0 {
		return 24
	}
	if hours > 720 {
		return 720
	}
	return hours
}

// backupWindowQuery is the server-side filter for one agent's backups that
// started after cutoff, newest first.
func backupWindowQuery(agentID string, cutoff time.Time) url.Values {
	return url.Values{
		"agent_id":             {agentID},
		"backup_started_after": {cutoff.UTC().Format(time.RFC3339)},
		"sort_by":              {"start_time"},
		"sort_asc":             {"false"},
	}
}

func handleBackupsStatusForClient(args map[string]interface{}) (string, error) {
	clientID, err := requireString(args, "client_id")
	if err != nil {
		return "", err
	}
	hours := backupWindowHours(args)

	// List the client's agents directly: each agent carries its own
	// client_id, so this includes the client's agents on multi-tenant
	// Boxes and excludes other clients' agents on this client's Box (a
	// device walk gets both wrong).
	agents, truncated, err := fetchPaginatedUpTo[Agent](requestContextFor(args),
		"/v1/agent?"+url.Values{"client_id": {clientID}}.Encode(), backupsMaxAgents)
	if err != nil {
		return "", withTokenPermissionHint(fmt.Errorf("list agents for client %s: %w", clientID, err), "agent:read")
	}
	return runBackupsStatus(args, agents, truncated, hours, fmt.Sprintf("client %s", clientID))
}

func handleBackupsStatusForDevice(args map[string]interface{}) (string, error) {
	deviceID, err := requireString(args, "device_id")
	if err != nil {
		return "", err
	}
	hours := backupWindowHours(args)
	agents, truncated, err := fetchPaginatedUpTo[Agent](requestContextFor(args),
		"/v1/agent?"+url.Values{"device_id": {deviceID}}.Encode(), backupsMaxAgents)
	if err != nil {
		return "", withTokenPermissionHint(fmt.Errorf("list agents for device %s: %w", deviceID, err), "agent:read")
	}
	return runBackupsStatus(args, agents, truncated, hours, fmt.Sprintf("device %s", deviceID))
}

// handleBackupsRecentForAgent lists one agent's backups that started in the
// window, newest first. The window is applied server-side, so paging with
// limit/offset (pagination.next_offset) walks every run in the window.
func handleBackupsRecentForAgent(args map[string]interface{}) (string, error) {
	agentID, err := requireString(args, "agent_id")
	if err != nil {
		return "", err
	}
	cutoff := time.Now().UTC().Add(-time.Duration(backupWindowHours(args)) * time.Hour)
	params := backupWindowQuery(agentID, cutoff)
	limit, ok := optionalInt(args, "limit")
	if !ok || limit <= 0 || limit > slideMaxPageSize {
		limit = slideMaxPageSize
	}
	params.Set("limit", strconv.Itoa(limit))
	if offset, ok := optionalInt(args, "offset"); ok && offset > 0 {
		params.Set("offset", strconv.Itoa(offset))
	}
	data, err := apiGetContext(requestContextFor(args), "/v1/backup?"+params.Encode())
	if err != nil {
		return "", withTokenPermissionHint(err, "backup:read")
	}
	var p PaginatedResponse[Backup]
	if err := json.Unmarshal(data, &p); err != nil {
		return "", fmt.Errorf("parse backups: %w", err)
	}
	filtered := filterBackupsAfter(p.Data, cutoff)
	sortBackupsNewestFirst(filtered)
	return formatList(filtered, p.Pagination, args, formatSummary, summarizeBackup)
}

// runBackupsStatus is the shared implementation: fetch each agent's backups
// in the window (server-side filter, every page up to a cap), summarise
// outcomes, and emit a per-client/device rollup. Agents whose backups can't
// be read are reported in errors[] rather than counted as "no backups".
func runBackupsStatus(args map[string]interface{}, agents []Agent, agentsTruncated bool, hours int, scope string) (string, error) {
	ctx := requestContextFor(args)
	cutoff := time.Now().UTC().Add(-time.Duration(hours) * time.Hour)

	statuses := make([]agentBackupStatus, len(agents))
	var errs rollupErrors
	runParallel(len(agents), rollupFanOutWorkers, func(i int) {
		a := agents[i]
		s := agentBackupStatus{AgentID: a.AgentID, AgentName: bestAgentName(a)}
		backups, truncated, err := fetchPaginatedUpTo[Backup](ctx, "/v1/backup?"+backupWindowQuery(a.AgentID, cutoff).Encode(), backupsMaxPerAgent)
		if err != nil {
			errs.add("backups:"+a.AgentID, "backup:read", err)
			s.FetchError = "backups could not be read; see errors[]"
			statuses[i] = s
			return
		}
		recent := filterBackupsAfter(backups, cutoff)
		s.Truncated = truncated
		for _, b := range recent {
			s.Total++
			switch backupOutcome(b.Status) {
			case backupOutcomeSuccessful:
				s.Successful++
			case backupOutcomeFailed:
				s.Failed++
			case backupOutcomeCanceled:
				s.Canceled++
			case backupOutcomeInProgress:
				s.InProgress++
			default:
				s.Other++
			}
		}
		sortBackupsNewestFirst(recent)
		if len(recent) > 0 {
			latest := recent[0]
			s.LastStatus = latest.Status
			if latest.EndedAt != nil {
				s.LastEndedAt = *latest.EndedAt
			}
			s.LastErrorCode = latest.ErrorCode
			if latest.ErrorMessage != nil {
				s.LastErrorMessage = *latest.ErrorMessage
			}
		}
		statuses[i] = s
	})

	totalSuccess, totalFail, totalCanceled, totalProg, totalOther := 0, 0, 0, 0, 0
	noBackups, unreadable, truncatedAgents := 0, 0, 0
	for _, s := range statuses {
		if s.FetchError != "" {
			unreadable++
			continue
		}
		totalSuccess += s.Successful
		totalFail += s.Failed
		totalCanceled += s.Canceled
		totalProg += s.InProgress
		totalOther += s.Other
		if s.Total == 0 {
			noBackups++
		}
		if s.Truncated {
			truncatedAgents++
		}
	}

	summary := map[string]interface{}{
		"agents":                 len(agents),
		"agents_with_no_backups": noBackups,
		"successful":             totalSuccess,
		"failed":                 totalFail,
		"canceled":               totalCanceled,
		"in_progress":            totalProg,
		"window_start":           cutoff.Format(time.RFC3339),
	}
	if totalOther > 0 {
		summary["other"] = totalOther
	}
	if unreadable > 0 {
		summary["agents_unreadable"] = unreadable
	}
	out := map[string]interface{}{
		"scope":         scope,
		"window_hours":  hours,
		"summary":       summary,
		"agents_status": statuses,
	}
	var notes []string
	if agentsTruncated {
		notes = append(notes, fmt.Sprintf("only the first %d agents were checked", backupsMaxAgents))
	}
	if truncatedAgents > 0 {
		notes = append(notes, fmt.Sprintf("%d agent(s) had more than %d backups in the window; their counts are lower bounds", truncatedAgents, backupsMaxPerAgent))
	}
	if len(notes) > 0 {
		out["truncated_note"] = strings.Join(notes, "; ")
	}
	errs.apply(out)
	return formatSingle(out, args, formatCompact)
}

// backupStartTime parses Backup.started_at (RFC3339, optionally with
// fractional seconds).
func backupStartTime(b Backup) (time.Time, bool) {
	t, err := time.Parse(time.RFC3339, b.StartedAt)
	return t, err == nil
}

// sortBackupsNewestFirst orders by parsed start time (string comparison
// mis-orders timestamps with and without fractional seconds).
func sortBackupsNewestFirst(backups []Backup) {
	sort.SliceStable(backups, func(i, j int) bool {
		ti, okI := backupStartTime(backups[i])
		tj, okJ := backupStartTime(backups[j])
		if okI && okJ {
			return ti.After(tj)
		}
		return okI && !okJ
	})
}

func filterBackupsAfter(backups []Backup, cutoff time.Time) []Backup {
	out := backups[:0:0]
	for _, b := range backups {
		t, ok := backupStartTime(b)
		if !ok {
			continue
		}
		if t.After(cutoff) {
			out = append(out, b)
		}
	}
	return out
}

func bestAgentName(a Agent) string {
	if a.DisplayName != "" {
		return a.DisplayName
	}
	return a.Hostname
}

func summarizeBackup(b Backup) map[string]interface{} {
	out := map[string]interface{}{
		"backup_id":  b.BackupID,
		"started_at": b.StartedAt,
		"status":     b.Status,
	}
	if b.EndedAt != nil {
		out["ended_at"] = *b.EndedAt
	}
	if b.SnapshotID != nil {
		out["snapshot_id"] = *b.SnapshotID
	}
	if b.ErrorCode != nil {
		out["error_code"] = *b.ErrorCode
	}
	if b.ErrorMessage != nil {
		out["error_message"] = *b.ErrorMessage
	}
	return out
}
