package main

// API client wrappers for agent / hypervisor / recovery surfaces added or
// changed in Slide API v1.53.0:
//
//   - Hypervisors (agentless Hyper-V protection): GET/POST /v1/hypervisor,
//     GET /v1/hypervisor/capable-agents, GET/PATCH /v1/hypervisor/{id},
//     GET /v1/hypervisor/{id}/vm[/{vm_id}], POST .../vm/{vm_id}/protect.
//   - NAS agents: POST /v1/nas-agent.
//   - Agent service verification reset: POST /v1/agent/{id}/service/reset.
//   - Image export sharing update: PATCH /v1/restore/image/{id}.
//
// Older endpoints stay in api.go / api_v127.go.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// -------------------------------------------------------------------------
// Types
// -------------------------------------------------------------------------

// AgentDiskSetting is the per-disk backup selection reported for agentless
// (hypervisor) systems in Agent.disks.
type AgentDiskSetting struct {
	DiskID      string  `json:"disk_id"`
	Include     bool    `json:"include"`
	FilePath    *string `json:"file_path,omitempty"`
	SizeInBytes *int64  `json:"size_in_bytes,omitempty"`
}

// Hypervisor is a managed hypervisor connection used to discover and
// protect VMs without an in-guest agent. Only Hyper-V exists today.
type Hypervisor struct {
	HypervisorID               string `json:"hypervisor_id"`
	DeviceID                   string `json:"device_id"`
	AgentID                    string `json:"agent_id"`
	HypervisorType             string `json:"hypervisor_type"`
	DisplayName                string `json:"display_name"`
	AutoProtect                bool   `json:"auto_protect"`
	DefaultSnapshotConsistency string `json:"default_snapshot_consistency"`
	State                      string `json:"state"`
	ProtectedGuestCount        int    `json:"protected_guest_count"`
	UnprotectedGuestCount      int    `json:"unprotected_guest_count"`
	Created                    string `json:"created"`
	Updated                    string `json:"updated"`
}

// HypervisorCapableAgent is an agent that can host a hypervisor connection
// and is not yet linked to one.
type HypervisorCapableAgent struct {
	AgentID      string `json:"agent_id"`
	DisplayName  string `json:"display_name"`
	Hostname     string `json:"hostname"`
	ComputedName string `json:"computed_name"`
	DeviceID     string `json:"device_id"`
	Platform     string `json:"platform"`
	OSVersion    string `json:"os_version"`
	LastSeen     string `json:"last_seen"`
}

// HypervisorVMDisk is a virtual disk attached to a discovered VM.
type HypervisorVMDisk struct {
	DiskID        string `json:"disk_id"`
	FilePath      string `json:"file_path"`
	DiskSizeBytes int64  `json:"disk_size_bytes"`
	CBTSupported  bool   `json:"cbt_supported"`
}

// HypervisorVMGuestOSInfo is populated only while guest tools are running.
type HypervisorVMGuestOSInfo struct {
	Hostname    string   `json:"hostname,omitempty"`
	IPAddresses []string `json:"ip_addresses,omitempty"`
	OSName      string   `json:"os_name,omitempty"`
	OSType      string   `json:"os_type,omitempty"`
	OSVersion   string   `json:"os_version,omitempty"`
}

// HypervisorVM is a VM discovered through hypervisor inventory. It is not a
// backupable agent until protected.
type HypervisorVM struct {
	VMID              string                   `json:"vm_id"`
	HypervisorID      string                   `json:"hypervisor_id"`
	DisplayName       string                   `json:"display_name"`
	PowerState        string                   `json:"power_state"`
	GuestToolsPresent bool                     `json:"guest_tools_present"`
	CBTAvailable      bool                     `json:"cbt_available"`
	CPUCount          int                      `json:"cpu_count"`
	MemoryBytes       int64                    `json:"memory_bytes"`
	Disks             []HypervisorVMDisk       `json:"disks"`
	Protected         bool                     `json:"protected"`
	LastSeen          string                   `json:"last_seen"`
	GuestOSInfo       *HypervisorVMGuestOSInfo `json:"guest_os_info,omitempty"`
}

// Enumerations from the v1.53.0 spec, shared by validation + schemas.
var (
	agentTypeValues                  = []string{"windows", "linux", "nas"}
	agentModeValues                  = []string{"server", "workstation"}
	hypervisorTypeValues             = []string{"hyperv"}
	snapshotConsistencyValues        = []string{"fallback", "application", "crash"}
	hypervisorSortValues             = []string{"hypervisor_id", "display_name", "last_seen", "created"}
	hypervisorCapableAgentSortValues = []string{"agent_id", "display_name", "last_seen"}
	hypervisorVMSortValues           = []string{"vm_id", "display_name", "power_state"}
	agentListSortValues              = []string{"id", "hostname", "name"}
)

// -------------------------------------------------------------------------
// Helpers
// -------------------------------------------------------------------------

// callSlideJSON issues a request with an optional JSON payload and decodes
// the response into T.
func callSlideJSON[T any](method, endpoint string, payload interface{}) (*T, error) {
	return callSlideJSONContext[T](context.Background(), method, endpoint, payload)
}

// callSlideJSONContext is callSlideJSON bounded by ctx (normally
// requestContext(args)).
func callSlideJSONContext[T any](ctx context.Context, method, endpoint string, payload interface{}) (*T, error) {
	var body []byte
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return nil, fmt.Errorf("failed to marshal %s %s request: %w", method, endpoint, err)
		}
		body = b
	}
	resp, err := makeAPIRequestContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, err
	}
	var out T
	if err := json.Unmarshal(resp, &out); err != nil {
		return nil, fmt.Errorf("failed to parse %s %s response: %w", method, endpoint, err)
	}
	return &out, nil
}

// redactSecrets scrubs secret request values (SMB passwords, passphrases)
// from an error before it is surfaced to the LLM, in case an upstream
// error body ever echoes the request.
func redactSecrets(err error, secrets ...string) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	changed := false
	for _, s := range secrets {
		if s != "" && strings.Contains(msg, s) {
			msg = strings.ReplaceAll(msg, s, "[REDACTED]")
			changed = true
		}
	}
	if !changed {
		return err
	}
	return errors.New(msg)
}

// requireEnum validates an optional string arg against an allowed set.
func requireEnum(key, value string, allowed []string) error {
	if slices.Contains(allowed, value) {
		return nil
	}
	return fmt.Errorf("%s must be one of: %s (got %q)", key, strings.Join(allowed, ", "), value)
}

// listQueryFromArgs builds limit/offset/sort_asc/sort_by plus the named
// string filters into a query string. sort_by is validated against
// allowedSort because several list operations on one meta-tool share the
// same `sort_by` parameter but accept different values.
func listQueryFromArgs(args map[string]interface{}, allowedSort []string, filters ...string) (url.Values, error) {
	q := url.Values{}
	if v, ok := optionalInt(args, "limit"); ok && v > 0 {
		q.Set("limit", strconv.Itoa(v))
	}
	if v, ok := optionalInt(args, "offset"); ok && v >= 0 {
		q.Set("offset", strconv.Itoa(v))
	}
	if v, ok := optionalBool(args, "sort_asc"); ok {
		q.Set("sort_asc", strconv.FormatBool(v))
	}
	if v, ok := optionalString(args, "sort_by"); ok && v != "" {
		if err := requireEnum("sort_by", v, allowedSort); err != nil {
			return nil, err
		}
		q.Set("sort_by", v)
	}
	for _, f := range filters {
		if v, ok := optionalString(args, f); ok && v != "" {
			q.Set(f, v)
		}
	}
	return q, nil
}

// agentUpdatePayload builds the PATCH /v1/agent/{id} body for the generic
// slide_agents `update` operation. It also returns the secret values in
// the payload so callers can scrub them from error text.
func agentUpdatePayload(args map[string]interface{}) (map[string]interface{}, []string, error) {
	payload := map[string]interface{}{}
	var secrets []string

	if v, ok := args["display_name"].(string); ok {
		payload["display_name"] = v
	}
	if v, ok := args["passphrase"].(string); ok {
		payload["passphrase"] = v
		secrets = append(secrets, v)
	}
	if v, ok := args["sealed"].(bool); ok {
		payload["sealed"] = v
	}
	if v, ok := args["vss_writer_configs"]; ok {
		payload["vss_writer_configs"] = v
	}

	// v1.53.0 fields
	if v, ok := optionalString(args, "agent_mode"); ok && v != "" {
		if err := requireEnum("agent_mode", v, agentModeValues); err != nil {
			return nil, nil, err
		}
		payload["agent_mode"] = v
	}
	for _, key := range []string{"alert_not_backing_up_minutes", "alert_not_checking_in_minutes"} {
		if v, ok := optionalInt(args, key); ok {
			if v < 0 || v > 525600 {
				return nil, nil, fmt.Errorf("%s must be 0-525600 minutes; 0 restores the workstation-mode default (got %d)", key, v)
			}
			payload[key] = v
		}
	}
	if v, ok := optionalInt(args, "backup_interval_minutes"); ok {
		if v < 30 || v > 1440 {
			return nil, nil, fmt.Errorf("backup_interval_minutes must be 30-1440 (got %d)", v)
		}
		payload["backup_interval_minutes"] = v
	}
	// An empty client_id is meaningful: it unassigns the agent from its client.
	if v, ok := args["client_id"].(string); ok {
		payload["client_id"] = v
	}
	if v, ok := optionalString(args, "nas_unc_path"); ok && v != "" {
		payload["nas_unc_path"] = v
	}
	if v, ok := optionalString(args, "nas_smb_username"); ok {
		payload["nas_smb_username"] = v
	}
	if v, ok := optionalString(args, "nas_smb_password"); ok && v != "" {
		payload["nas_smb_password"] = v
		secrets = append(secrets, v)
	}

	if len(payload) == 0 {
		return nil, nil, fmt.Errorf("provide at least one field to update: display_name, client_id, agent_mode, " +
			"backup_interval_minutes, alert_not_backing_up_minutes, alert_not_checking_in_minutes, " +
			"nas_unc_path, nas_smb_username, nas_smb_password, sealed, passphrase, vss_writer_configs " +
			"(or use a focused operation such as set_schedule / set_retention)")
	}
	return payload, secrets, nil
}

// -------------------------------------------------------------------------
// Hypervisors
// -------------------------------------------------------------------------

func listHypervisorsAPI(q url.Values) (*PaginatedResponse[Hypervisor], error) {
	return callSlideJSON[PaginatedResponse[Hypervisor]]("GET", withQuery("/v1/hypervisor", q), nil)
}

func getHypervisorAPI(hypervisorID string) (*Hypervisor, error) {
	if hypervisorID == "" {
		return nil, fmt.Errorf("hypervisor_id is required")
	}
	return callSlideJSON[Hypervisor]("GET", "/v1/hypervisor/"+url.PathEscape(hypervisorID), nil)
}

func createHypervisorAPI(payload map[string]interface{}) (*Hypervisor, error) {
	return callSlideJSON[Hypervisor]("POST", "/v1/hypervisor", payload)
}

func updateHypervisorAPI(hypervisorID string, payload map[string]interface{}) (*Hypervisor, error) {
	if hypervisorID == "" {
		return nil, fmt.Errorf("hypervisor_id is required")
	}
	return callSlideJSON[Hypervisor]("PATCH", "/v1/hypervisor/"+url.PathEscape(hypervisorID), payload)
}

func listHypervisorCapableAgentsAPI(q url.Values) (*PaginatedResponse[HypervisorCapableAgent], error) {
	return callSlideJSON[PaginatedResponse[HypervisorCapableAgent]]("GET", withQuery("/v1/hypervisor/capable-agents", q), nil)
}

func listHypervisorVMsAPI(hypervisorID string, q url.Values) (*PaginatedResponse[HypervisorVM], error) {
	if hypervisorID == "" {
		return nil, fmt.Errorf("hypervisor_id is required")
	}
	return callSlideJSON[PaginatedResponse[HypervisorVM]]("GET",
		withQuery("/v1/hypervisor/"+url.PathEscape(hypervisorID)+"/vm", q), nil)
}

func getHypervisorVMAPI(hypervisorID, vmID string) (*HypervisorVM, error) {
	if hypervisorID == "" || vmID == "" {
		return nil, fmt.Errorf("hypervisor_id and vm_id are required")
	}
	return callSlideJSON[HypervisorVM]("GET",
		"/v1/hypervisor/"+url.PathEscape(hypervisorID)+"/vm/"+url.PathEscape(vmID), nil)
}

func protectHypervisorVMAPI(hypervisorID, vmID string, payload map[string]interface{}) (*Agent, error) {
	if hypervisorID == "" || vmID == "" {
		return nil, fmt.Errorf("hypervisor_id and vm_id are required")
	}
	return callSlideJSON[Agent]("POST",
		"/v1/hypervisor/"+url.PathEscape(hypervisorID)+"/vm/"+url.PathEscape(vmID)+"/protect", payload)
}

// -------------------------------------------------------------------------
// NAS agents + agent service reset
// -------------------------------------------------------------------------

// createNASAgentAPI creates a NAS agent. The Slide API tests the SMB
// credentials against the device before creating the agent. The SMB
// password is write-only and is scrubbed from any error text.
func createNASAgentAPI(payload map[string]interface{}) (*Agent, error) {
	secret, _ := payload["nas_smb_password"].(string)
	agent, err := callSlideJSON[Agent]("POST", "/v1/nas-agent", payload)
	if err != nil {
		return nil, redactSecrets(err, secret)
	}
	return agent, nil
}

func resetAgentServicesAPI(agentID string) error {
	if agentID == "" {
		return fmt.Errorf("agent_id is required")
	}
	_, err := makeAPIRequest("POST", "/v1/agent/"+url.PathEscape(agentID)+"/service/reset", nil)
	return err
}

// -------------------------------------------------------------------------
// Image export sharing (PATCH /v1/restore/image/{id})
// -------------------------------------------------------------------------

func updateImageExportAPI(imageExportID string, payload map[string]interface{}) (*ImageExport, error) {
	if imageExportID == "" {
		return nil, fmt.Errorf("image_export_id is required")
	}
	return callSlideJSON[ImageExport]("PATCH", "/v1/restore/image/"+url.PathEscape(imageExportID), payload)
}
