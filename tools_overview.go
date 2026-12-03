package main

// slide_overview: hierarchical inventory + health summary. Replaces the
// `list_all_clients_devices_and_agents` top-level tool plus the bits of
// the retired slide_meta surface that an MSP tech actually asks for
// in natural language ("what's the state of things?").

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"
)

func handleOverviewTool(args map[string]interface{}) (string, error) {
	return HandleToolWithOperations(CreateToolConfigWithResolutions("slide_overview", ToolOperations{
		"inventory":  handleOverviewInventory,
		"health":     handleOverviewHealth,
		"for_client": handleOverviewForClient,
		"for_device": handleOverviewForDevice,
	}, map[string]ResolutionSpec{
		"for_client": {IDKey: "client_id", Kind: "client"},
		"for_device": {IDKey: "device_id", Kind: "device"},
	}), args)
}

var overviewOperationEnums = []string{"inventory", "health", "for_client", "for_device"}

func getOverviewToolInfo() ToolInfo {
	props := map[string]interface{}{
		"operation": map[string]interface{}{
			"type":        "string",
			"description": "The operation to perform.",
			"enum":        overviewOperationEnums,
		},
		"client_id": map[string]interface{}{
			"type":        "string",
			"description": "Client ID. Required for `for_client` (alternative: pass `name_hint`).",
		},
		"device_id": map[string]interface{}{
			"type":        "string",
			"description": "Device ID. Required for `for_device` (alternative: pass `name_hint`).",
		},
		"name_hint": map[string]interface{}{
			"type":        "string",
			"description": "Alternative to client_id / device_id: a client name, device hostname, or display name (case-insensitive substring match). For `for_client` resolves to a client; for `for_device` resolves to a device. Ambiguous matches return a structured `name_hint_error=ambiguous` response with candidates.",
		},
		"stale_minutes": map[string]interface{}{
			"type":        "number",
			"description": "Used by `health`. A device or agent is flagged unhealthy if last_seen_at is older than this. Default: 30.",
			"minimum":     1,
		},
	}
	for k, v := range commonSinglePropertiesNoList() {
		props[k] = v
	}

	return ToolInfo{
		Name: "slide_overview",
		Description: "Slide MCP - hierarchical inventory + health for the whole Slide-protected MSP environment. " +
			"REACH FOR THIS whenever the user mentions 'are all my Slide boxes healthy?', 'is everything OK', " +
			"'what clients/devices/agents do I have', or wants a one-screen health summary for BCDR / backup posture. " +
			"Operations: `inventory` (full clients -> devices -> agents tree, the answer to \"what do we have?\"), " +
			"`health` (one-line-per-device-and-agent summary with stale/healthy flags - the answer to \"are all my Slide boxes OK?\"), " +
			"`for_client` (deep view of a single client's devices + agents + open alerts; accepts client_id OR name_hint), " +
			"`for_device` (deep view of one device's agents + open alerts; accepts device_id OR name_hint). " +
			"If a sub-request fails (e.g. the token lacks `alert:read`) the response keeps what succeeded and adds `partial: true` + `errors[]`. " +
			"Read-only and safe to call at the start of any conversation - call it before asking the user clarifying questions about their environment.",
		InputSchema: map[string]interface{}{
			"type":       "object",
			"properties": props,
			"required":   []string{"operation"},
			"allOf": []map[string]interface{}{
				{"if": ifOp("for_client"), "then": reqEither("client_id", "name_hint")},
				{"if": ifOp("for_device"), "then": reqEither("device_id", "name_hint")},
			},
		},
	}
}

// handleOverviewInventory preserves the legacy clients->devices->agents
// hierarchy that the old list_all_clients_devices_and_agents returned, in a
// shape Claude Desktop is already used to.
func handleOverviewInventory(args map[string]interface{}) (string, error) {
	return listAllClientsDevicesAndAgents(args)
}

// healthEntry is one row in the health summary.
type healthEntry struct {
	Kind         string `json:"kind"` // "device" or "agent"
	ID           string `json:"id"`
	Name         string `json:"name"`
	ClientID     string `json:"client_id,omitempty"`
	LastSeenAt   string `json:"last_seen_at,omitempty"`
	MinutesStale int    `json:"minutes_stale,omitempty"`
	Status       string `json:"status"` // "healthy" | "stale" | "unknown"
	Detail       string `json:"detail,omitempty"`
}

func handleOverviewHealth(args map[string]interface{}) (string, error) {
	staleMinutes, ok := optionalInt(args, "stale_minutes")
	if !ok || staleMinutes <= 0 {
		staleMinutes = 30
	}

	ctx := requestContextFor(args)
	var (
		devices                 []Device
		agents                  []Agent
		deviceTrunc, agentTrunc bool
		deviceErr, agentErr     error
		wg                      sync.WaitGroup
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		devices, deviceTrunc, deviceErr = fetchPaginatedUpTo[Device](ctx, "/v1/device", maxPaginatedEntities)
	}()
	go func() {
		defer wg.Done()
		agents, agentTrunc, agentErr = fetchPaginatedUpTo[Agent](ctx, "/v1/agent", maxPaginatedEntities)
	}()
	wg.Wait()
	if deviceErr != nil && agentErr != nil {
		return "", fmt.Errorf("failed to list devices: %w; failed to list agents: %v",
			withTokenPermissionHint(deviceErr, "device:read"), withTokenPermissionHint(agentErr, "agent:read"))
	}
	// One list failing must not read as "everything is healthy": keep the
	// half that worked and say which half is missing.
	var errs rollupErrors
	errs.add("devices", "device:read", deviceErr)
	errs.add("agents", "agent:read", agentErr)

	now := time.Now().UTC()
	entries := make([]healthEntry, 0, len(devices)+len(agents))

	healthy, stale, unknown := 0, 0, 0
	classify := func(lastSeen string) (string, int) {
		if lastSeen == "" {
			return "unknown", 0
		}
		t, err := time.Parse(time.RFC3339, lastSeen)
		if err != nil {
			return "unknown", 0
		}
		mins := int(now.Sub(t).Minutes())
		if mins < 0 {
			mins = 0
		}
		if mins > staleMinutes {
			return "stale", mins
		}
		return "healthy", mins
	}

	for _, d := range devices {
		status, mins := classify(d.LastSeenAt)
		switch status {
		case "healthy":
			healthy++
		case "stale":
			stale++
		default:
			unknown++
		}
		name := d.DisplayName
		if name == "" {
			name = d.Hostname
		}
		clientID := ""
		if d.ClientID != nil {
			clientID = *d.ClientID
		}
		detail := d.ServiceStatus
		entries = append(entries, healthEntry{
			Kind:         "device",
			ID:           d.DeviceID,
			Name:         name,
			ClientID:     clientID,
			LastSeenAt:   d.LastSeenAt,
			MinutesStale: mins,
			Status:       status,
			Detail:       detail,
		})
	}

	for _, a := range agents {
		status, mins := classify(a.LastSeenAt)
		switch status {
		case "healthy":
			healthy++
		case "stale":
			stale++
		default:
			unknown++
		}
		name := a.DisplayName
		if name == "" {
			name = a.Hostname
		}
		clientID := ""
		if a.ClientID != nil {
			clientID = *a.ClientID
		}
		entries = append(entries, healthEntry{
			Kind:         "agent",
			ID:           a.AgentID,
			Name:         name,
			ClientID:     clientID,
			LastSeenAt:   a.LastSeenAt,
			MinutesStale: mins,
			Status:       status,
			Detail:       strings.TrimSpace(a.OS + " " + a.OSVersion),
		})
	}

	out := map[string]interface{}{
		"summary": map[string]interface{}{
			"total":        len(entries),
			"healthy":      healthy,
			"stale":        stale,
			"unknown":      unknown,
			"stale_cutoff": fmt.Sprintf("%d minutes", staleMinutes),
			"generated_at": now.Format(time.RFC3339),
		},
		"entries": entries,
	}
	if deviceTrunc || agentTrunc {
		out["truncated_note"] = fmt.Sprintf("Only the first %d devices and %d agents were checked.", maxPaginatedEntities, maxPaginatedEntities)
	}
	errs.apply(out)
	return formatSingle(out, args, formatCompact)
}

// Caps for the per-client / per-device deep views. Counts are exact up to
// the cap; past it the response says the list was truncated.
const (
	overviewMaxEntities = 1000
	overviewMaxAlerts   = 200
)

// overviewAlertSummary is the compact alert row used by for_client /
// for_device.
func overviewAlertSummary(al Alert, includeDevice bool) map[string]interface{} {
	row := map[string]interface{}{
		"alert_id":   al.AlertID,
		"alert_type": al.AlertType,
		"priority":   al.Priority,
		"category":   al.Category,
		"created_at": al.CreatedAt,
		"agent_id":   al.AgentID,
	}
	if includeDevice {
		row["device_id"] = al.DeviceID
	}
	return row
}

// handleOverviewForClient: client + its devices + its agents + its open
// alerts, each fetched with the API's client_id filter across every page.
// Agents are listed by their own client_id, so agents of this client on a
// multi-tenant Box are included and other clients' agents on this client's
// Box are not.
func handleOverviewForClient(args map[string]interface{}) (string, error) {
	clientID, err := requireString(args, "client_id")
	if err != nil {
		return "", err
	}

	ctx := requestContextFor(args)
	clientData, err := apiGetContext(ctx, "/v1/client/"+url.PathEscape(clientID))
	if err != nil {
		return "", withTokenPermissionHint(err, "client:read")
	}
	var client Client
	if err := json.Unmarshal(clientData, &client); err != nil {
		return "", fmt.Errorf("parse client: %w", err)
	}

	byClient := url.Values{"client_id": {clientID}}.Encode()
	var (
		devices                                []Device
		agents                                 []Agent
		alerts                                 []Alert
		devicesTrunc, agentsTrunc, alertsTrunc bool
		devicesErr, agentsErr, alertsErr       error
		wg                                     sync.WaitGroup
	)
	wg.Add(3)
	go func() {
		defer wg.Done()
		devices, devicesTrunc, devicesErr = fetchPaginatedUpTo[Device](ctx, "/v1/device?"+byClient, overviewMaxEntities)
	}()
	go func() {
		defer wg.Done()
		agents, agentsTrunc, agentsErr = fetchPaginatedUpTo[Agent](ctx, "/v1/agent?"+byClient, overviewMaxEntities)
	}()
	go func() {
		defer wg.Done()
		// v1.53.0 alerts carry client_id (the agent's own client on a
		// multi-tenant box, the tenant's client for SaaS), so filter
		// server-side and walk every page.
		alerts, alertsTrunc, alertsErr = fetchPaginatedUpTo[Alert](ctx, "/v1/alert?"+url.Values{
			"resolved":  {"false"},
			"client_id": {clientID},
		}.Encode(), overviewMaxAlerts)
	}()
	wg.Wait()

	var errs rollupErrors
	errs.add("devices", "device:read", devicesErr)
	errs.add("agents", "agent:read", agentsErr)
	errs.add("alerts", "alert:read", alertsErr)

	deviceSummaries := make([]map[string]interface{}, 0, len(devices))
	for _, d := range devices {
		name := d.DisplayName
		if name == "" {
			name = d.Hostname
		}
		deviceSummaries = append(deviceSummaries, map[string]interface{}{
			"device_id":      d.DeviceID,
			"name":           name,
			"hostname":       d.Hostname,
			"last_seen_at":   d.LastSeenAt,
			"service_status": d.ServiceStatus,
		})
	}

	agentSummaries := make([]map[string]interface{}, 0, len(agents))
	for _, a := range agents {
		agentSummaries = append(agentSummaries, map[string]interface{}{
			"agent_id":     a.AgentID,
			"name":         bestAgentName(a),
			"hostname":     a.Hostname,
			"device_id":    a.DeviceID,
			"last_seen_at": a.LastSeenAt,
			"os":           strings.TrimSpace(a.OS + " " + a.OSVersion),
		})
	}

	openAlerts := make([]map[string]interface{}, 0, len(alerts))
	for _, al := range alerts {
		openAlerts = append(openAlerts, overviewAlertSummary(al, true))
	}

	out := map[string]interface{}{
		"client": map[string]interface{}{
			"client_id": client.ClientID,
			"name":      client.Name,
			"comments":  client.Comments,
		},
		"devices":     deviceSummaries,
		"agents":      agentSummaries,
		"open_alerts": openAlerts,
		"counts": map[string]interface{}{
			"devices":     len(devices),
			"agents":      len(agents),
			"open_alerts": len(openAlerts),
		},
	}
	addTruncationNotes(out, map[string]bool{"devices": devicesTrunc, "agents": agentsTrunc, "open_alerts": alertsTrunc})
	errs.apply(out)
	return formatSingle(out, args, formatCompact)
}

// addTruncationNotes records which lists hit their cap, so a capped count
// is never read as the whole account.
func addTruncationNotes(out map[string]interface{}, truncated map[string]bool) {
	lists := make([]string, 0, len(truncated))
	for _, key := range []string{"devices", "agents", "open_alerts"} {
		if truncated[key] {
			lists = append(lists, key)
		}
	}
	if len(lists) == 0 {
		return
	}
	out["truncated"] = lists
	out["truncated_note"] = fmt.Sprintf("Lists capped at %d entities (%d alerts); counts for %s are lower bounds. Use slide_devices / slide_agents / slide_alerts list with filters to page further.",
		overviewMaxEntities, overviewMaxAlerts, strings.Join(lists, ", "))
}

// handleOverviewForDevice: device + the agents it hosts + its open alerts,
// each list walked across every page.
func handleOverviewForDevice(args map[string]interface{}) (string, error) {
	deviceID, err := requireString(args, "device_id")
	if err != nil {
		return "", err
	}

	ctx := requestContextFor(args)
	deviceData, err := apiGetContext(ctx, "/v1/device/"+url.PathEscape(deviceID))
	if err != nil {
		return "", withTokenPermissionHint(err, "device:read")
	}
	var device Device
	if err := json.Unmarshal(deviceData, &device); err != nil {
		return "", fmt.Errorf("parse device: %w", err)
	}

	var (
		agents                   []Agent
		alerts                   []Alert
		agentsTrunc, alertsTrunc bool
		agentsErr, alertsErr     error
		wg                       sync.WaitGroup
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		agents, agentsTrunc, agentsErr = fetchPaginatedUpTo[Agent](ctx, "/v1/agent?"+url.Values{"device_id": {deviceID}}.Encode(), overviewMaxEntities)
	}()
	go func() {
		defer wg.Done()
		alerts, alertsTrunc, alertsErr = fetchPaginatedUpTo[Alert](ctx, "/v1/alert?"+url.Values{
			"device_id": {deviceID},
			"resolved":  {"false"},
		}.Encode(), overviewMaxAlerts)
	}()
	wg.Wait()

	var errs rollupErrors
	errs.add("agents", "agent:read", agentsErr)
	errs.add("alerts", "alert:read", alertsErr)

	agentSummaries := make([]map[string]interface{}, 0, len(agents))
	for _, a := range agents {
		agentSummaries = append(agentSummaries, map[string]interface{}{
			"agent_id":     a.AgentID,
			"name":         bestAgentName(a),
			"hostname":     a.Hostname,
			"last_seen_at": a.LastSeenAt,
			"os":           strings.TrimSpace(a.OS + " " + a.OSVersion),
		})
	}

	openAlerts := make([]map[string]interface{}, 0, len(alerts))
	for _, al := range alerts {
		openAlerts = append(openAlerts, overviewAlertSummary(al, false))
	}

	out := map[string]interface{}{
		"device": map[string]interface{}{
			"device_id":      device.DeviceID,
			"display_name":   device.DisplayName,
			"hostname":       device.Hostname,
			"last_seen_at":   device.LastSeenAt,
			"service_status": device.ServiceStatus,
			"image_version":  device.ImageVersion,
		},
		"agents":      agentSummaries,
		"open_alerts": openAlerts,
		"counts": map[string]interface{}{
			"agents":      len(agents),
			"open_alerts": len(openAlerts),
		},
	}
	addTruncationNotes(out, map[string]bool{"agents": agentsTrunc, "open_alerts": alertsTrunc})
	errs.apply(out)
	return formatSingle(out, args, formatCompact)
}
