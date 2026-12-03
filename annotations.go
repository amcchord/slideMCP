package main

// Tool-level MCP annotations. The MCP spec (2025-06-18+) lets each tool
// advertise hints about its behaviour so well-behaved hosts can decide
// whether to ask the user for confirmation:
//
//	readOnlyHint:    Pure read; never mutates state. Safe to call freely.
//	destructiveHint: Mutation that's irreversible (deletes, power-off, etc).
//	idempotentHint:  Repeat calls with the same args produce the same result.
//	openWorldHint:   The result depends on external state (true for nearly
//	                 every tool here since they hit the live Slide API).
//
// We classify per-tool because all our meta-tools mix read and write
// operations behind a single `operation` enum. The classification leans
// conservative: if the tool *can* mutate, we drop the readOnly hint.

import "github.com/mark3labs/mcp-go/mcp"

// toolBehaviour is the per-tool hint set. TestToolAnnotationsMatchOperations
// re-derives it from each tool's operation enum and the permission
// classification in config.go, so keep the two in step:
//   - readOnly only when every operation is a read (isReadOperation);
//   - destructive when any operation is full-tier-only
//     (isDestructiveOperation) or can overwrite live data;
//   - idempotent only when no operation creates something new or sends
//     anything (create_*, start, boot_vm, export_image, send_report...);
//   - openWorld whenever the tool can reach the Slide API.
type toolBehaviour struct {
	readOnly, destructive, idempotent, openWorld bool
}

var toolBehaviours = map[string]toolBehaviour{
	// Embedded docs, except `debug`, which probes the live Slide API.
	"slide_help": {readOnly: true, idempotent: true, openWorld: true},

	// Pure reads.
	"slide_overview":                      {readOnly: true, idempotent: true, openWorld: true},
	"slide_audit":                         {readOnly: true, idempotent: true, openWorld: true},
	"slide_snapshots":                     {readOnly: true, idempotent: true, openWorld: true},
	"list_all_clients_devices_and_agents": {readOnly: true, idempotent: true, openWorld: true},

	// Reads + idempotent updates (resolve an alert, set account alert
	// emails; billing PDFs are re-saved under the same name).
	"slide_alerts": {idempotent: true, openWorld: true},
	"slide_admin":  {idempotent: true, openWorld: true},

	// Reads + creates, nothing deleted or overwritten.
	"slide_backups": {openWorld: true},

	// Deletes / poweroff / reboot (full mode), or writes that can replace
	// live data (file push and SaaS restore_to_cloud in_place_overwrite,
	// send_report emails recipients immediately).
	"slide_clients":  {destructive: true, openWorld: true},
	"slide_files":    {destructive: true, openWorld: true},
	"slide_recovery": {destructive: true, openWorld: true},
	"slide_devices":  {destructive: true, openWorld: true},
	"slide_agents":   {destructive: true, openWorld: true},
	"slide_saas":     {destructive: true, openWorld: true},
}

func annotationsForTool(name string) mcp.ToolAnnotation {
	b, ok := toolBehaviours[name]
	if !ok {
		// Unknown tool: conservative.
		b = toolBehaviour{destructive: true, openWorld: true}
	}
	ro, destructive, idempotent, openWorld := b.readOnly, b.destructive, b.idempotent, b.openWorld
	a := mcp.ToolAnnotation{
		Title:          humanTitle(name),
		ReadOnlyHint:   &ro,
		IdempotentHint: &idempotent,
		OpenWorldHint:  &openWorld,
	}
	// destructiveHint is only meaningful when readOnlyHint is false.
	if !ro {
		a.DestructiveHint = &destructive
	}
	return a
}

// humanTitle returns a friendly display title for a tool name.
func humanTitle(name string) string {
	switch name {
	case "slide_help":
		return "Slide Help"
	case "slide_overview":
		return "Slide Overview"
	case "slide_files":
		return "Slide Files"
	case "slide_recovery":
		return "Slide Recovery"
	case "slide_audit":
		return "Slide Audit Log"
	case "slide_clients":
		return "Slide Clients"
	case "slide_admin":
		return "Slide Admin"
	case "slide_devices":
		return "Slide Devices"
	case "slide_agents":
		return "Slide Agents"
	case "slide_snapshots":
		return "Slide Snapshots"
	case "slide_backups":
		return "Slide Backups"
	case "slide_alerts":
		return "Slide Alerts"
	case "slide_saas":
		return "Slide SaaS Backup (Microsoft 365)"
	case "list_all_clients_devices_and_agents":
		return "List Clients/Devices/Agents (legacy alias)"
	}
	return name
}
