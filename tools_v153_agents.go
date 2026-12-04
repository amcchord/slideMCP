package main

// Operation handlers for Slide API v1.53.0 agent / hypervisor / recovery
// surfaces. Wired from tools_agents.go (slide_agents) and
// tools_recovery.go (slide_recovery `update_image`).

import (
	"fmt"
	"regexp"
)

// agent: NAS agents + service verification reset ----------------------------

func handleAgentCreateNAS(args map[string]interface{}) (string, error) {
	payload := map[string]interface{}{}
	for _, key := range []string{"device_id", "display_name", "nas_unc_path", "timezone"} {
		v, err := requireString(args, key)
		if err != nil {
			return "", err
		}
		payload[key] = v
	}
	if v, ok := args["client_id"].(string); ok {
		payload["client_id"] = v
	}
	username, hasUser := optionalString(args, "nas_smb_username")
	password, hasPass := optionalString(args, "nas_smb_password")
	if hasPass && password != "" && (!hasUser || username == "") {
		return "", fmt.Errorf("nas_smb_password requires nas_smb_username (omit both for an anonymous share)")
	}
	if hasUser && username != "" {
		payload["nas_smb_username"] = username
	}
	if hasPass && password != "" {
		payload["nas_smb_password"] = password
	}
	agent, err := createNASAgentAPI(payload)
	if err != nil {
		return "", err
	}
	return formatSingle(enrichWithClientNameContext(requestContext(args), agent), args, formatCompact)
}

func handleAgentResetServices(args map[string]interface{}) (string, error) {
	agentID, err := requireString(args, "agent_id")
	if err != nil {
		return "", err
	}
	if err := resetAgentServicesAPI(agentID); err != nil {
		return "", err
	}
	return formatSingle(map[string]interface{}{
		"agent_id": agentID,
		"reset":    true,
		"message":  "Service verification settings were reset to Slide's system defaults.",
	}, args, formatCompact)
}

// hypervisors ---------------------------------------------------------------

func summarizeHypervisor(h Hypervisor) map[string]interface{} {
	return map[string]interface{}{
		"hypervisor_id":           h.HypervisorID,
		"display_name":            h.DisplayName,
		"hypervisor_type":         h.HypervisorType,
		"state":                   h.State,
		"device_id":               h.DeviceID,
		"agent_id":                h.AgentID,
		"auto_protect":            h.AutoProtect,
		"protected_guest_count":   h.ProtectedGuestCount,
		"unprotected_guest_count": h.UnprotectedGuestCount,
	}
}

func handleListHypervisors(args map[string]interface{}) (string, error) {
	if v, ok := optionalString(args, "hypervisor_type"); ok && v != "" {
		if err := requireEnum("hypervisor_type", v, hypervisorTypeValues); err != nil {
			return "", err
		}
	}
	q, err := listQueryFromArgs(args, hypervisorSortValues, "device_id", "client_id", "hypervisor_type")
	if err != nil {
		return "", err
	}
	resp, err := listHypervisorsAPI(q)
	if err != nil {
		return "", err
	}
	return formatList(resp.Data, resp.Pagination, args, formatCompact, summarizeHypervisor)
}

func handleGetHypervisor(args map[string]interface{}) (string, error) {
	id, err := requireString(args, "hypervisor_id")
	if err != nil {
		return "", err
	}
	h, err := getHypervisorAPI(id)
	if err != nil {
		return "", err
	}
	return formatSingle(h, args, formatCompact)
}

// hypervisorSettingsPayload collects the optional settings shared by
// connect_hypervisor and update_hypervisor.
func hypervisorSettingsPayload(args map[string]interface{}) (map[string]interface{}, error) {
	payload := map[string]interface{}{}
	if v, ok := optionalString(args, "display_name"); ok && v != "" {
		payload["display_name"] = v
	}
	if v, ok := optionalBool(args, "auto_protect"); ok {
		payload["auto_protect"] = v
	}
	if v, ok := optionalString(args, "default_snapshot_consistency"); ok && v != "" {
		if err := requireEnum("default_snapshot_consistency", v, snapshotConsistencyValues); err != nil {
			return nil, err
		}
		payload["default_snapshot_consistency"] = v
	}
	return payload, nil
}

func handleConnectHypervisor(args map[string]interface{}) (string, error) {
	agentID, err := requireString(args, "agent_id")
	if err != nil {
		return "", fmt.Errorf("%w (the Slide agent on the Hyper-V host; see list_hypervisor_capable_agents)", err)
	}
	hvType := "hyperv"
	if v, ok := optionalString(args, "hypervisor_type"); ok && v != "" {
		if err := requireEnum("hypervisor_type", v, hypervisorTypeValues); err != nil {
			return "", err
		}
		hvType = v
	}
	payload, err := hypervisorSettingsPayload(args)
	if err != nil {
		return "", err
	}
	payload["connection"] = map[string]interface{}{
		"hypervisor_type": hvType,
		"agent_id":        agentID,
	}
	h, err := createHypervisorAPI(payload)
	if err != nil {
		return "", err
	}
	return formatSingle(h, args, formatCompact)
}

func handleUpdateHypervisor(args map[string]interface{}) (string, error) {
	id, err := requireString(args, "hypervisor_id")
	if err != nil {
		return "", err
	}
	payload, err := hypervisorSettingsPayload(args)
	if err != nil {
		return "", err
	}
	if len(payload) == 0 {
		return "", fmt.Errorf("provide at least one of: display_name, auto_protect, default_snapshot_consistency")
	}
	h, err := updateHypervisorAPI(id, payload)
	if err != nil {
		return "", err
	}
	return formatSingle(h, args, formatCompact)
}

func handleListHypervisorCapableAgents(args map[string]interface{}) (string, error) {
	q, err := listQueryFromArgs(args, hypervisorCapableAgentSortValues, "device_id", "client_id")
	if err != nil {
		return "", err
	}
	resp, err := listHypervisorCapableAgentsAPI(q)
	if err != nil {
		return "", err
	}
	return formatList(resp.Data, resp.Pagination, args, formatCompact, func(a HypervisorCapableAgent) map[string]interface{} {
		return map[string]interface{}{
			"agent_id":      a.AgentID,
			"computed_name": a.ComputedName,
			"device_id":     a.DeviceID,
			"platform":      a.Platform,
			"last_seen":     a.LastSeen,
		}
	})
}

func handleListHypervisorVMs(args map[string]interface{}) (string, error) {
	id, err := requireString(args, "hypervisor_id")
	if err != nil {
		return "", err
	}
	q, err := listQueryFromArgs(args, hypervisorVMSortValues)
	if err != nil {
		return "", err
	}
	resp, err := listHypervisorVMsAPI(id, q)
	if err != nil {
		return "", err
	}
	return formatList(resp.Data, resp.Pagination, args, formatCompact, func(vm HypervisorVM) map[string]interface{} {
		return map[string]interface{}{
			"vm_id":        vm.VMID,
			"display_name": vm.DisplayName,
			"power_state":  vm.PowerState,
			"protected":    vm.Protected,
			"cpu_count":    vm.CPUCount,
			"memory_bytes": vm.MemoryBytes,
			"disk_count":   len(vm.Disks),
		}
	})
}

func handleGetHypervisorVM(args map[string]interface{}) (string, error) {
	id, err := requireString(args, "hypervisor_id")
	if err != nil {
		return "", err
	}
	vmID, err := requireString(args, "vm_id")
	if err != nil {
		return "", err
	}
	vm, err := getHypervisorVMAPI(id, vmID)
	if err != nil {
		return "", err
	}
	return formatSingle(vm, args, formatCompact)
}

func handleProtectHypervisorVM(args map[string]interface{}) (string, error) {
	id, err := requireString(args, "hypervisor_id")
	if err != nil {
		return "", err
	}
	vmID, err := requireString(args, "vm_id")
	if err != nil {
		return "", err
	}
	payload := map[string]interface{}{}
	if v, ok := args["client_id"].(string); ok {
		payload["client_id"] = v
	}
	agent, err := protectHypervisorVMAPI(id, vmID, payload)
	if err != nil {
		return "", err
	}
	return formatSingle(enrichWithClientNameContext(requestContext(args), agent), args, formatCompact)
}

// recovery: image export sharing --------------------------------------------

func handleRecoveryUpdateImage(args map[string]interface{}) (string, error) {
	id, err := requireString(args, "image_export_id")
	if err != nil {
		return "", err
	}
	payload, err := imageExportSharingPayload(args)
	if err != nil {
		return "", err
	}
	if len(payload) == 0 {
		return "", fmt.Errorf("provide at least one of: iscsi, nfs, nfs_clients")
	}
	img, err := updateImageExportAPI(id, payload)
	if err != nil {
		return "", err
	}
	redactImageExportSecrets(img, args)
	return formatSingle(img, args, formatCompact)
}

// imageExportSharingPayload collects the iscsi / nfs / nfs_clients options
// accepted by both image export create and update.
func imageExportSharingPayload(args map[string]interface{}) (map[string]interface{}, error) {
	payload := map[string]interface{}{}
	if v, ok := optionalBool(args, "iscsi"); ok {
		payload["iscsi"] = v
	}
	if v, ok := optionalBool(args, "nfs"); ok {
		payload["nfs"] = v
	}
	if raw, ok := args["nfs_clients"]; ok {
		list, ok := raw.([]interface{})
		if !ok {
			return nil, fmt.Errorf("nfs_clients must be an array of IPv4 addresses or CIDRs")
		}
		clients := make([]string, 0, len(list))
		for i, item := range list {
			s, ok := item.(string)
			if !ok || s == "" {
				return nil, fmt.Errorf("nfs_clients[%d] must be a non-empty IPv4 address or CIDR string", i)
			}
			clients = append(clients, s)
		}
		payload["nfs_clients"] = clients
	}
	return payload, nil
}

// files: push restore location ---------------------------------------------

var pushRestoreLocationValues = []string{"recovery_folder", "in_place_append", "in_place_overwrite"}

// pushDestinationFolderPattern mirrors the v1.53.0 PushDestinationFolder
// pattern: `X:\SlideRestore` on Windows or an absolute path ending in
// `/SlideRestore` on Linux.
var pushDestinationFolderPattern = regexp.MustCompile(`^([A-Z]:\\SlideRestore|(/[^/]+)*/SlideRestore)$`)

// pushRestorePayload validates restore_location / destination_folder for
// slide_files create_push and builds the request body.
//
// in_place_overwrite permanently replaces the live file on the protected
// system, so it is gated to `full` tools mode (AGENTS.md section 7) even
// though create_push itself is a safe-tier operation.
func pushRestorePayload(args map[string]interface{}, sourceFilePath string) (map[string]interface{}, error) {
	payload := map[string]interface{}{"source_file_path": sourceFilePath}

	location := "recovery_folder"
	if v, ok := optionalString(args, "restore_location"); ok && v != "" {
		if err := requireEnum("restore_location", v, pushRestoreLocationValues); err != nil {
			return nil, err
		}
		location = v
		payload["restore_location"] = v
	}
	if location == "in_place_overwrite" && (config == nil || config.ToolsMode != ToolsFull) {
		return nil, fmt.Errorf("restore_location=in_place_overwrite permanently replaces the live file on the protected system and cannot be undone, " +
			"so it is only available in 'full' tools mode. Use in_place_append (restores next to the original without replacing it) or recovery_folder instead")
	}

	dest, _ := optionalString(args, "destination_folder")
	switch location {
	case "recovery_folder":
		if dest == "" {
			return nil, fmt.Errorf("destination_folder is required when restore_location is recovery_folder (the default), e.g. 'C:\\SlideRestore' or '/SlideRestore'")
		}
		if !pushDestinationFolderPattern.MatchString(dest) {
			return nil, fmt.Errorf("destination_folder must be a SlideRestore folder rooted at a known mount point: 'X:\\SlideRestore' on Windows "+
				"(X = drive letter) or an absolute path ending in '/SlideRestore' on Linux (e.g. '/SlideRestore', '/data/SlideRestore'); got %q", dest)
		}
		payload["destination_folder"] = dest
	default:
		if dest != "" {
			return nil, fmt.Errorf("destination_folder is not allowed when restore_location is %s (the file is restored into its original folder)", location)
		}
	}
	return payload, nil
}
