package main

// slide_recovery: the "I need to actually recover something" toolkit.
// Consolidates virtual machines (boot snapshots), image exports
// (download disk images), and DR networks (so booted VMs can talk to
// the world). Replaces the v3 trio of slide_vms + slide_restores image
// surface + slide_networks under one task-oriented umbrella.

func handleRecoveryTool(args map[string]interface{}) (string, error) {
	return HandleToolWithOperations(CreateToolConfig("slide_recovery", ToolOperations{
		// Virtual machines
		"list_vms":         listVirtualMachines,
		"get_vm":           getVirtualMachine,
		"boot_vm":          createVirtualMachine,
		"update_vm":        updateVirtualMachine,
		"delete_vm":        deleteVirtualMachine,
		"get_rdp_bookmark": generateRDPBookmark,

		// Image exports
		"list_images":  listImageExports,
		"get_image":    getImageExport,
		"export_image": createImageExport,
		"update_image": handleRecoveryUpdateImage,
		"delete_image": deleteImageExport,
		"browse_image": browseImageExport,

		// DR networks
		"list_networks":  listNetworks,
		"get_network":    getNetwork,
		"create_network": createNetwork,
		"update_network": updateNetwork,
		"delete_network": deleteNetwork,

		// IPSec / port-forward / WireGuard
		"create_ipsec":        createNetworkIPSecConn,
		"update_ipsec":        updateNetworkIPSecConn,
		"delete_ipsec":        deleteNetworkIPSecConn,
		"create_port_forward": createNetworkPortForward,
		"update_port_forward": updateNetworkPortForward,
		"delete_port_forward": deleteNetworkPortForward,
		"create_wg_peer":      createNetworkWGPeer,
		"update_wg_peer":      updateNetworkWGPeer,
		"delete_wg_peer":      deleteNetworkWGPeer,
	}), args)
}

var recoveryOperationEnums = []string{
	"list_vms", "get_vm", "boot_vm", "update_vm", "delete_vm", "get_rdp_bookmark",
	"list_images", "get_image", "export_image", "update_image", "delete_image", "browse_image",
	"list_networks", "get_network", "create_network", "update_network", "delete_network",
	"create_ipsec", "update_ipsec", "delete_ipsec",
	"create_port_forward", "update_port_forward", "delete_port_forward",
	"create_wg_peer", "update_wg_peer", "delete_wg_peer",
}

func getRecoveryToolInfo() ToolInfo {
	props := map[string]interface{}{
		"operation": map[string]interface{}{
			"type":        "string",
			"description": "The operation to perform.",
			"enum":        recoveryOperationEnums,
		},

		// VM identification
		"virt_id":        map[string]interface{}{"type": "string", "description": "VM ID. Required for `get_vm`, `update_vm`, `delete_vm`, `get_rdp_bookmark`."},
		"snapshot_id":    map[string]interface{}{"type": "string", "description": "Snapshot to boot/export. Required for `boot_vm` and `export_image`."},
		"device_id":      map[string]interface{}{"type": "string", "description": "Device that will host the VM/image. Required for `boot_vm` and `export_image`."},
		"cpu_count":      map[string]interface{}{"type": "number", "description": "VM vCPUs.", "enum": []int{1, 2, 4, 8, 16}},
		"memory_in_mb":   map[string]interface{}{"type": "number", "description": "VM memory in MB (1024-131072).", "minimum": 1024, "maximum": 131072},
		"disk_bus":       map[string]interface{}{"type": "string", "description": "Disk bus for `boot_vm` (`ide` added in API v1.53.0).", "enum": []string{"sata", "virtio", "ide"}},
		"network_model":  map[string]interface{}{"type": "string", "description": "Network model.", "enum": []string{"hypervisor_default", "e1000", "rtl8139", "virtio"}},
		"network_type":   map[string]interface{}{"type": "string", "description": "Network attachment for `boot_vm` / `update_vm`. `network-nat-shared` (NAT with internet) is the usual choice; `network-id` needs `network_source`.", "enum": []string{"network-none", "network-nat-shared", "network-nat-isolated", "network-hostonly", "bridge", "network-id"}},
		"network_source": map[string]interface{}{"type": "string", "description": "Network ID when `network_type` is `network-id`."},
		"boot_mods": map[string]interface{}{
			"type": "array",
			"description": "Boot mods. `passwordless_admin_user` lets the Windows Administrator log in (boot_vm and export_image). " +
				"`enable_slide_agent` (boot_vm only, API v1.53.0) continues backups from a Disaster VM (purpose=disaster): for agent-based systems it keeps the Slide Agent running; " +
				"for agentless systems on the protecting Box it makes the VM the backup source. Not supported for agentless backups from Slide Cloud VMs. " +
				"Omit it to restore with backups disabled; Test restores never take over protection, and backup enablement cannot be changed after creation.",
			"items": map[string]interface{}{"type": "string", "enum": []string{"passwordless_admin_user", "enable_slide_agent"}},
		},
		"purpose":         map[string]interface{}{"type": "string", "description": "Why the VM is being created (`boot_vm` / `update_vm`). `disaster` notifies Slide Support that you are in a disaster; use `test` for drills.", "enum": []string{"test", "disaster"}},
		"force_boot_menu": map[string]interface{}{"type": "boolean", "description": "Force the VM to boot to the boot menu (`boot_vm` / `update_vm`)."},
		"vnc_enabled":     map[string]interface{}{"type": "boolean", "description": "Enable VNC console access (`boot_vm` / `update_vm`)."},
		"passphrase":      map[string]interface{}{"type": "string", "description": "Agent's user-managed passphrase - required for `boot_vm` / `export_image` only if the agent uses one. Secret: never repeat it back.", "writeOnly": true},
		"state":           map[string]interface{}{"type": "string", "description": "VM lifecycle state for `update_vm`.", "enum": []string{"running", "stopped", "paused"}},
		"expires_at":      map[string]interface{}{"type": "string", "description": "RFC3339 expiry timestamp for `update_vm`."},

		// Image export
		"image_export_id": map[string]interface{}{"type": "string", "description": "Image export ID. Required for `get_image`, `update_image`, `delete_image`, `browse_image`."},
		"image_type":      map[string]interface{}{"type": "string", "description": "Disk image format. Required for `export_image`.", "enum": []string{"vhdx", "vhdx-dynamic", "vhd", "vmdk", "vmdk-flat", "qcow2", "raw"}},
		"iscsi":           map[string]interface{}{"type": "boolean", "description": "Share the image export over iSCSI (`export_image` / `update_image`, API v1.53.0)."},
		"nfs":             map[string]interface{}{"type": "boolean", "description": "Share the image export over NFS (`export_image` / `update_image`)."},
		"nfs_clients":     map[string]interface{}{"type": "array", "description": "IPv4 addresses or CIDRs allowed to mount the NFS share (`export_image` / `update_image`).", "items": map[string]interface{}{"type": "string"}},

		// Network identification
		"network_id":       map[string]interface{}{"type": "string", "description": "DR network ID. Required for `get_network`, `update_network`, `delete_network`, and all peer/port-forward/IPSec ops."},
		"name":             map[string]interface{}{"type": "string", "description": "Friendly name. Required for `create_network`."},
		"type":             map[string]interface{}{"type": "string", "description": "DR network type. Required for `create_network`. (Note: use `network_type` for VM `boot_vm` operations.)", "enum": []string{"standard", "bridge-lan"}},
		"bridge_device_id": map[string]interface{}{"type": "string", "description": "Device whose LAN to bridge into. Used with `create_network` when type=bridge-lan."},
		"router_prefix":    map[string]interface{}{"type": "string", "description": "Router IP in CIDR notation (e.g. `192.168.1.1/24`)."},
		"comments":         map[string]interface{}{"type": "string", "description": "Free-form comments."},
		"client_id":        map[string]interface{}{"type": "string", "description": "Client ID to assign or filter by."},
		"dhcp":             map[string]interface{}{"type": "boolean", "description": "Enable DHCP on the DR network."},
		"dhcp_range_start": map[string]interface{}{"type": "string", "description": "DHCP range start IP."},
		"dhcp_range_end":   map[string]interface{}{"type": "string", "description": "DHCP range end IP."},
		"internet":         map[string]interface{}{"type": "boolean", "description": "Allow internet egress."},
		"nameservers":      map[string]interface{}{"type": "array", "description": "DNS servers.", "items": map[string]interface{}{"type": "string"}},
		"wg":               map[string]interface{}{"type": "boolean", "description": "Enable WireGuard on the DR network (`create_network` / `update_network`)."},
		"wg_prefix":        map[string]interface{}{"type": "string", "description": "WireGuard network address/netmask, e.g. `192.168.178.1/24` (`create_network` / `update_network`)."},
		"vlan_tag":         map[string]interface{}{"type": "number", "description": "VLAN tag for bridge-LAN networks: 0 = untagged, 1-4094 = tagged (`create_network` / `update_network`).", "minimum": 0, "maximum": 4094},

		// Port forward
		"port_forward_id": map[string]interface{}{"type": "string", "description": "Port-forward ID. Required for update/delete."},
		"proto":           map[string]interface{}{"type": "string", "description": "Port-forward protocol.", "enum": []string{"tcp", "udp"}},
		"dest":            map[string]interface{}{"type": "string", "description": "Port-forward destination host:port."},

		// IPSec
		"ipsec_id":        map[string]interface{}{"type": "string", "description": "IPSec connection ID. Required for update/delete."},
		"remote_addrs":    map[string]interface{}{"type": "array", "description": "Partner-side public IPs for `create_ipsec` / `update_ipsec`.", "items": map[string]interface{}{"type": "string"}},
		"remote_networks": map[string]interface{}{"type": "array", "description": "Partner-side networks in CIDR form reachable through the tunnel (`create_ipsec` / `update_ipsec` / `create_wg_peer` / `update_wg_peer`).", "items": map[string]interface{}{"type": "string"}},

		// Secrets are redacted by default (redaction.go)
		"include_secrets": map[string]interface{}{"type": "boolean", "description": "Return credentials instead of redacting them: VM `vnc_password`, image-export share `password`, WireGuard private keys / `_wireguard_config`, IPsec `psk` (VM, image and network list/get/create/update ops). Set only when the user explicitly needs the secret. `create_wg_peer`, `update_wg_peer`, `create_ipsec` and `update_ipsec` always return their own credential."},

		// WireGuard
		"wg_peer_id": map[string]interface{}{"type": "string", "description": "WireGuard peer ID. Required for update/delete."},
		"peer_name":  map[string]interface{}{"type": "string", "description": "WireGuard client name. Required for `create_wg_peer`."},
	}
	for k, v := range commonListProperties() {
		if _, exists := props[k]; !exists {
			props[k] = v
		}
	}

	return ToolInfo{
		Name: "slide_recovery",
		Description: "Slide MCP - actually recover something from a Slide backup. " +
			"REACH FOR THIS whenever the user mentions disaster recovery, DR, BCDR, RTO, failover, " +
			"'boot a VM from a snapshot', 'recovery VM', 'spin up a recovered server', 'image export' (VHD/VHDX/VMDK/QCOW2/RAW, shareable over SMB/NFS/iSCSI), " +
			"RDP into a recovered server, DR network, VPN/WireGuard/IPSec to a recovered VM, or 'I need to fail over to a Slide snapshot'. " +
			"Three families: " +
			"VMs (`list_vms`, `get_vm`, `boot_vm` <- creates a running VM from a snapshot; purpose=disaster + boot_mods=[enable_slide_agent] keeps backups running from a Disaster VM, " +
			"`update_vm` to start/stop/pause, `delete_vm`, `get_rdp_bookmark`), " +
			"image exports (`list_images`, `get_image`, `export_image` <- VHD/VHDX/VMDK/QCOW2/RAW for external virtualization, `update_image` to toggle NFS/iSCSI sharing, `delete_image`, `browse_image`), " +
			"and DR networks for booted VMs (`list_networks`/`get_network`/`create_network`/`update_network`/`delete_network` plus `create_ipsec`/`create_port_forward`/`create_wg_peer` and matching update/delete). " +
			"Use this when the user wants to actually recover something - boot a server, get a disk image, set up VPN access to recovered VMs.",
		InputSchema: map[string]interface{}{
			"type":       "object",
			"properties": props,
			"required":   []string{"operation"},
			"allOf": []map[string]interface{}{
				{"if": ifOp("get_vm"), "then": req("virt_id")},
				{"if": ifOp("boot_vm"), "then": req("snapshot_id", "device_id")},
				{"if": ifOp("update_vm"), "then": req("virt_id")},
				{"if": ifOp("delete_vm"), "then": req("virt_id")},
				{"if": ifOp("get_rdp_bookmark"), "then": req("virt_id")},

				{"if": ifOp("get_image"), "then": req("image_export_id")},
				{"if": ifOp("export_image"), "then": req("snapshot_id", "device_id", "image_type")},
				{"if": ifOp("update_image"), "then": req("image_export_id")},
				{"if": ifOp("delete_image"), "then": req("image_export_id")},
				{"if": ifOp("browse_image"), "then": req("image_export_id")},

				{"if": ifOp("get_network"), "then": req("network_id")},
				{"if": ifOp("create_network"), "then": req("name", "type")},
				{"if": ifOp("update_network"), "then": req("network_id")},
				{"if": ifOp("delete_network"), "then": req("network_id")},

				{"if": ifOp("create_ipsec"), "then": req("network_id", "name", "remote_addrs", "remote_networks")},
				{"if": ifOp("update_ipsec"), "then": req("network_id", "ipsec_id")},
				{"if": ifOp("delete_ipsec"), "then": req("network_id", "ipsec_id")},

				{"if": ifOp("create_port_forward"), "then": req("network_id", "proto", "dest")},
				{"if": ifOp("update_port_forward"), "then": req("network_id", "port_forward_id")},
				{"if": ifOp("delete_port_forward"), "then": req("network_id", "port_forward_id")},

				{"if": ifOp("create_wg_peer"), "then": req("network_id", "peer_name")},
				{"if": ifOp("update_wg_peer"), "then": req("network_id", "wg_peer_id")},
				{"if": ifOp("delete_wg_peer"), "then": req("network_id", "wg_peer_id")},
			},
		},
	}
}
