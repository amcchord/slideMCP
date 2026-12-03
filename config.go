package main

import (
	"fmt"
	"net"
	"net/url"
	"strings"
)

// Server constants. The version drives the manifest, the User-Agent header,
// and the `--version` flag.
const (
	ServerName = "slide-mcp-server"
	Version    = "5.2.0"
)

// Permission tiers. v4.0.0 collapses the old four-tier system
// (reporting/restores/full-safe/full) down to three, with backward-compat
// aliases so existing CLI flags / env vars / .mcpb user configs keep working.
const (
	ToolsReadOnly = "read-only" // pure read; lists, gets, searches, browses
	ToolsSafe     = "safe"      // default; read + restores + settings; no destructive ops
	ToolsFull     = "full"      // everything, including delete/poweroff/reboot
)

// legacy mode aliases (silently mapped to the new names)
var legacyToolsModes = map[string]string{
	"reporting": ToolsReadOnly,
	"restores":  ToolsSafe,
	"full-safe": ToolsSafe,
	"read":      ToolsReadOnly,
	"readonly":  ToolsReadOnly,
}

// ServerConfig holds all configuration for the MCP server.
type ServerConfig struct {
	APIKey        string
	BaseURL       string
	ToolsMode     string
	DisabledTools []string
	// ExternalHelpers opts in to the third-party slide.recipes helpers
	// (RDP bookmark upload, browser VNC viewer link). Off by default;
	// set with --external-helpers or SLIDE_EXTERNAL_HELPERS=1.
	ExternalHelpers bool
}

// NewServerConfig creates a new configuration with defaults.
func NewServerConfig() *ServerConfig {
	return &ServerConfig{
		BaseURL:       "https://api.slide.tech",
		ToolsMode:     ToolsSafe,
		DisabledTools: []string{},
	}
}

// SetDisabledTools parses a comma-separated string of tool names.
func (c *ServerConfig) SetDisabledTools(disabledToolsStr string) {
	c.DisabledTools = []string{}
	if disabledToolsStr != "" {
		for _, tool := range strings.Split(disabledToolsStr, ",") {
			tool = strings.TrimSpace(tool)
			if tool != "" {
				c.DisabledTools = append(c.DisabledTools, tool)
			}
		}
	}
}

// ValidateToolsMode validates that the tools mode is valid, mapping legacy
// names through the alias table.
func (c *ServerConfig) ValidateToolsMode() error {
	// The .mcpb tools_mode field is free text: accept " Safe " as safe
	// instead of refusing to start.
	c.ToolsMode = strings.ToLower(strings.TrimSpace(c.ToolsMode))
	if c.ToolsMode == "" {
		c.ToolsMode = ToolsSafe
		return nil
	}
	if mapped, ok := legacyToolsModes[c.ToolsMode]; ok {
		c.ToolsMode = mapped
		return nil
	}
	switch c.ToolsMode {
	case ToolsReadOnly, ToolsSafe, ToolsFull:
		return nil
	}
	return fmt.Errorf("invalid tools mode '%s'. Valid options: read-only, safe, full (legacy aliases reporting/restores/full-safe also accepted)", c.ToolsMode)
}

// ValidateBaseURL prevents malformed URLs and accidental clear-text API-key
// transmission. Plain HTTP remains available only for loopback test/dev
// servers; real Slide environments must use HTTPS.
func (c *ServerConfig) ValidateBaseURL() error {
	c.BaseURL = strings.TrimRight(strings.TrimSpace(c.BaseURL), "/")
	u, err := url.Parse(c.BaseURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return fmt.Errorf("invalid Slide API base URL %q", c.BaseURL)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("Slide API base URL must not contain credentials, query parameters, or a fragment")
	}
	host := u.Hostname()
	loopback := strings.EqualFold(host, "localhost")
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		loopback = true
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && loopback) {
		return fmt.Errorf("Slide API base URL must use HTTPS (HTTP is allowed only for localhost tests)")
	}
	return nil
}

func (c *ServerConfig) Validate() error {
	if err := c.ValidateToolsMode(); err != nil {
		return err
	}
	return c.ValidateBaseURL()
}

// IsToolDisabled checks if a tool is explicitly disabled.
func (c *ServerConfig) IsToolDisabled(toolName string) bool {
	for _, disabled := range c.DisabledTools {
		if disabled == toolName {
			return true
		}
	}
	return false
}

// IsToolAllowed checks if a tool is allowed at the tool level. Per-operation
// gating happens inside HandleToolWithOperations via IsOperationAllowed.
//
// slide_help is special-cased to be allowed in every mode and never
// disable-able: it's the LLM's escape hatch when a user is stuck.
func (c *ServerConfig) IsToolAllowed(toolName string) bool {
	if toolName == "slide_help" {
		return true
	}
	if c.IsToolDisabled(toolName) {
		return false
	}
	switch c.ToolsMode {
	case ToolsReadOnly:
		return isReadOnlyTool(toolName)
	case ToolsSafe, ToolsFull:
		return true
	}
	return false
}

// IsOperationAllowed checks if a specific operation on a tool is allowed in
// the active mode. Read operations are always permitted; safe-mode blocks
// destructive ops; full unlocks everything.
func (c *ServerConfig) IsOperationAllowed(toolName, operation string) bool {
	switch c.ToolsMode {
	case ToolsReadOnly:
		return isReadOperation(toolName, operation)
	case ToolsSafe:
		return !isDestructiveOperation(toolName, operation)
	case ToolsFull:
		return true
	}
	return false
}

// isReadOnlyTool returns true for tools whose entire surface is reads.
func isReadOnlyTool(toolName string) bool {
	switch toolName {
	case "slide_help",
		"slide_overview", "slide_audit", "list_all_clients_devices_and_agents":
		return true
	}
	// Mixed-purpose tools are still allowed in read-only mode at the tool
	// level; per-op gating filters writes via isReadOperation.
	switch toolName {
	case "slide_files", "slide_recovery", "slide_clients", "slide_admin",
		"slide_devices", "slide_agents", "slide_snapshots", "slide_backups", "slide_alerts":
		return true
	case "slide_saas":
		return true
	}
	return false
}

// readOperationNames are the operation names that only read, in every tool
// that uses them (slide_saas has its own vocabulary in tools_saas.go).
// TestOperationClassificationHasNoDeadEntries keeps this list free of
// names no tool exposes.
var readOperationNames = map[string]bool{
	"list": true, "get": true, "browse": true, "search": true, "versions": true,
	"recent": true, "actions": true, "resources": true,
	"list_users": true, "get_user": true, "get_user_avatar": true,
	"list_accounts": true, "get_account": true,
	"list_services": true, "list_vlans": true, "get_vlan": true,
	"get_network": true, "list_networks": true,
	"get_service_verification": true,
	"recent_for_agent":         true, "status_for_client": true, "status_for_device": true,
	"inventory": true, "health": true, "for_client": true, "for_device": true,
	"list_restores": true, "get_restore": true, "list_pushes": true, "get_push_status": true,
	"list_vms": true, "get_vm": true, "get_rdp_bookmark": true,
	"list_images": true, "get_image": true, "browse_image": true,
	"list_deleted": true,
	"triage":       true,
	// v1.53.0: client reports (slide_clients), billing (slide_admin;
	// *_pdf saves a local file but never mutates Slide state), and the
	// alert type catalog (slide_alerts)
	"list_reports": true, "get_report": true, "get_report_schedule": true,
	"list_invoices": true, "get_invoice_pdf": true, "list_credit_memos": true, "get_credit_memo_pdf": true,
	"list_quotes": true, "get_quote_pdf": true, "list_subscriptions": true,
	"list_types": true, "get_type": true,
	// slide_agents v1.53.0 hypervisor reads
	"list_hypervisors": true, "get_hypervisor": true, "list_hypervisor_capable_agents": true,
	"list_hypervisor_vms": true, "get_hypervisor_vm": true,
}

// isReadOperation returns true if (tool, op) is a read.
func isReadOperation(toolName, op string) bool {
	// slide_help is read-only end-to-end: every operation serves baked-in
	// content or non-mutating capability metadata.
	if toolName == "slide_help" {
		return true
	}
	// slide_saas has its own op vocabulary (tools_saas.go).
	if toolName == "slide_saas" {
		return isSaasReadOperation(op)
	}
	return readOperationNames[op]
}

// destructiveOperations lists, per tool, the ops that delete, power-cycle,
// or otherwise irreversibly mutate. These are blocked outside `full` mode.
// TestOperationClassificationHasNoDeadEntries checks every entry exists.
var destructiveOperations = map[string]map[string]bool{
	"slide_devices": {"poweroff": true, "reboot": true, "delete_vlan": true},
	"slide_agents":  {"delete_passphrase": true},
	"slide_clients": {"delete": true, "delete_report": true, "delete_report_schedule": true},
	"slide_recovery": {"delete_vm": true, "delete_image": true, "delete_network": true,
		"delete_ipsec": true, "delete_port_forward": true, "delete_wg_peer": true},
	// File restore deletion is destructive.
	"slide_files": {"delete_restore": true},
}

// isDestructiveOperation returns true for ops that delete, power-cycle, or
// otherwise irreversibly mutate. These are blocked outside `full` mode.
func isDestructiveOperation(toolName, op string) bool {
	return destructiveOperations[toolName][op]
}
