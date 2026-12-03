package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/mark3labs/mcp-go/server"
)

// serverDisplayName is the human-readable serverInfo.title (MCP
// 2025-06-18+; websiteUrl is 2025-11-25+). Kept in lockstep with
// dxt/manifest.json display_name by TestDistributionManifestMatchesServer.
const serverDisplayName = "Slide Backup"

// buildMCPServer constructs the SDK-backed MCP server, registers every
// tool, prompt, and resource, and installs the mode-aware tool filter.
func buildMCPServer() (*server.MCPServer, error) {
	srv := server.NewMCPServer(
		ServerName,
		Version,
		server.WithTitle(serverDisplayName),
		server.WithWebsiteURL("https://slide.tech"),
		server.WithToolCapabilities(true),
		server.WithResourceCapabilities(true, false),
		server.WithPromptCapabilities(true),
		server.WithInputSchemaValidation(),
		server.WithOutputSchemaValidation(),
		server.WithRecovery(),
		server.WithInstructions(serverInstructions()),
		server.WithToolFilter(toolFilterForMode()),
	)

	if err := registerTools(srv); err != nil {
		return nil, fmt.Errorf("register tools: %w", err)
	}
	registerResources(srv)
	registerPrompts(srv)

	return srv, nil
}

// runStdioServer wires the MCP server to stdio. Blocks until stdin closes.
func runStdioServer() error {
	srv, err := buildMCPServer()
	if err != nil {
		return err
	}
	log.Printf("%s %s ready on stdio (mode=%s)", ServerName, Version, config.ToolsMode)

	// Same as server.ServeStdio, but stdin is wrapped so tool calls the host
	// already sent can finish when it closes stdin (see drainOnHostEOF).
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(sigChan)
	go func() {
		select {
		case <-sigChan:
			cancel()
		case <-ctx.Done():
		}
	}()
	return serveStdio(ctx, srv, os.Stdin, os.Stdout)
}

// serveStdio runs the SDK stdio transport over in/out until in reaches EOF
// or ctx is cancelled.
func serveStdio(ctx context.Context, srv *server.MCPServer, in io.Reader, out io.Writer) error {
	return server.NewStdioServer(srv).Listen(ctx, eofFlagReader{r: in}, out)
}

// serverInstructions is shown to clients in the initialize response and
// tells the LLM about the v5 surface up-front. The FIRST sentence is the
// trigger-vocabulary list - it's the single highest-leverage place an MCP
// host shows the model context at conversation start, so we use it to
// loudly route the model toward this server on first-mention.
func serverInstructions() string {
	mode := ""
	if config != nil {
		mode = config.ToolsMode
	}
	modeLine := "Active permission tier: " + mode + "."
	switch mode {
	case ToolsReadOnly:
		modeLine += " You can list, get, search, browse, and triage. You cannot start backups, create restores, boot VMs, or delete anything."
	case ToolsSafe:
		modeLine += " You can read everything, start backups, create restores, boot recovery VMs, update agent/device/network settings, and resolve alerts. Deletes and device poweroff/reboot are blocked."
	case ToolsFull:
		modeLine += " You can do everything, including deletes and device poweroff/reboot. Ask the user before destructive operations."
	}
	if !slideConnected() {
		modeLine += setupNeededInstructions()
	}

	return `Slide MCP server v` + Version + `.

USE THIS SERVER WHENEVER THE USER MENTIONS any of: Slide, slide.tech, a Slide box / Slide device / Slide appliance, BCDR, business continuity, disaster recovery (DR), DR runbook, failover, recovery point (RPO/RTO), backup, backups, "backed up", "did backups run", backup failed, backup schedule, pause/resume backups, snapshot, restore point, restore, recover, "recover a file", roll back, yesterday's copy, previous version, version history, recovery VM, "boot a VM from a snapshot", image export (VHD/VHDX/VMDK/QCOW2/RAW), RDP into a recovered server, DR network, VPN to a recovered VM, Slide alert, unresolved alert, triage alerts, "are all my Slide boxes OK", "is everything healthy", "what changed last night", audit log, alert type, a client report / scheduled report, Slide billing / invoice / subscription / license count, an MSP client, a Slide agent on a protected server, a protected system, "find <file> on <person>'s laptop", or "push it back to the server". If you see any of these phrases, reach for a slide-mcp-server tool before asking the user clarifying questions.

ALSO USE IT for Slide SaaS Backup (Microsoft 365 / M365 / Office 365 cloud backup, no Slide box): a Microsoft 365 tenant, an Exchange Online mailbox restore, "recover a deleted email", OneDrive or SharePoint file restore, Microsoft Teams or Entra ID backup, a mailbox's recovery points, a Share Link / download link -> slide_saas.
Also use it for Hyper-V / hypervisor agentless VM protection and NAS backup of an SMB share (slide_agents).

Glossary (Slide-specific - terms below are always interpreted in the Slide sense, not the generic IT sense):
- client      = an MSP customer / organisational unit. ID prefix c_xxxxxxxxxxxx.
- device      = a physical Slide backup appliance (the "Slide box"). ID prefix d_xxxxxxxxxxxx.
- agent       = a backup agent installed on a protected server / endpoint. ID prefix a_xxxxxxxxxxxx.
- snapshot    = a point-in-time backup (restore point). ID prefix s_xxxxxxxxxxxx.
- file restore = a session that mounts a snapshot's files so they can be browsed or pushed back. ID prefix fr_xxxxxxxxxxxx.
- VM          = a recovery VM booted from a snapshot on a Slide device. ID prefix virt_xxxxxxxxxxxx.
- hypervisor  = a connected Hyper-V host whose VMs can be protected agentlessly (slide_agents protect_vm). ID prefix hv_xxxxxxxxxxxx.
- alert       = an unresolved condition raised by a device or agent (storage low, backup failed, etc.). ID prefix al_xxxxxxxxxxxx. Has an API priority (critical..informational) and category.
- SaaS tenant / resource = a customer's Microsoft 365 org (tnt_) / a mailbox, OneDrive user, SharePoint site, group or Team in it (res_). A SaaS recovery point is a "snapshot" (snp_) in the API.
- report      = a saved per-client BCDR summary that Slide can email on a schedule. ID prefix rep_xxxxxxxxxxxx.

` + modeLine + `

When you don't know where to start, call slide_help operation=getting_started - it returns a concise tour of every capability for the current permission tier, plus example questions you can use to suggest follow-ups.

Cheap context you can read without burning a tool call:
- ` + resourceURIWelcome + ` - one-page primer with example questions.
- ` + resourceURIHealth + ` - one-screen health summary for every device + agent.
- ` + resourceURIInventory + ` - clients -> devices -> agents tree.
- ` + resourceURIAlertsOpen + ` - unresolved alerts, prioritised.
- ` + resourceURIHelpGlossary + ` - the glossary above, expanded.

Tool families:
- slide_help     -> discovery, examples, troubleshooting. Read-only, always available. Call this first if the user is vague.
- slide_overview -> inventory + health + per-client/per-device summaries. Read-only.
- slide_files    -> file search + restore + push (the headline "find and restore X" workflow).
- slide_recovery -> boot recovery VMs, export disk images, manage DR networks.
- slide_audit    -> account audit log queries (compliance / "what changed?").
- slide_clients  -> MSP clients, client reports + report schedules.
- slide_admin    -> users and accounts (read), account alert emails, read-only billing (invoices, credit memos, quotes, subscriptions/licenses; PDFs saved locally).
- slide_devices / slide_agents / slide_snapshots / slide_backups / slide_alerts -> lower-level CRUD with task-oriented additions (triage, status_for_client, recent_for_agent).
- slide_saas     -> SaaS Backup for Microsoft 365: tenants, resources, backups, Discovery, recovery-point browse/search, download links, restore back into the tenant.

Prompts (slash-command UI):
- slide.welcome          -> one-message intro for first-time users.
- slide.daily-status     -> daily ops summary across the account.
- slide.triage-alerts    -> prioritised unresolved-alert review.
- slide.restore-file     -> guided file recovery walkthrough.
- slide.boot-recovery-vm -> guided VM recovery walkthrough.
- slide.dr-runbook       -> tailored DR runbook for a device.

Worked examples (user question -> first tool call you should make):
- "Are all my Slide boxes healthy?"                        -> slide_overview operation=health
- "Did backups run last night for ACME?"                   -> slide_backups operation=status_for_client client_id=...
- "Find Q4-budget.xlsx on Bob's laptop"                    -> slide_files operation=search name_hint=Bob search_term=Q4-budget
- "I need yesterday's version of <file>"                   -> slide_files operation=versions ...
- "Boot a recovery VM for <server>"                        -> slide_recovery operation=boot_vm ...
- "What unresolved alerts do I have?"                      -> slide_alerts operation=triage
- "What changed in the last 24 hours?"                     -> slide_audit operation=recent
- "Recover Bob's deleted email about the Q3 contract"      -> slide_saas operation=search name_hint=Bob application_type=exchange query="Q3 contract"
- "Email ACME a monthly backup report"                     -> slide_clients operation=list (find ACME's client_id), then create_report client_id=... and set_report_schedule
- "How many Slide licenses do we have?"                    -> slide_admin operation=list_subscriptions

Identifying things by name: operations that take an agent, device, client, report, hypervisor or SaaS tenant/resource ID generally also accept name_hint (a hostname, display name or client/tenant name - "Bob's laptop", "ACME", "DC-01"); each tool's schema says where. Reads match exact > prefix > substring. Operations that change something act only on an exact (case-insensitive) name or an explicit *_id: a single partial match returns name_hint_error=confirmation_required with the candidate - confirm it with the user, then re-call with its *_id. Several matches return name_hint_error=ambiguous with candidates to relay. A response resolved from a name carries _resolved naming what was used.

Responses are JSON; lists carry pagination.next_offset (pass it back as offset). Most operations accept fields=a,b,c (projection) and format=summary|compact|detailed - summary gives one-line entries where an operation has a summary view and is otherwise the same as compact. Pass hints=off to suppress the next_steps array appended to most responses.`
}

// runOneShotTool runs a single tool by name with the supplied JSON arguments
// and writes the result to stdout. Used by the --tool / --args CLI mode.
func runOneShotTool(name string, args map[string]interface{}) error {
	if args == nil {
		args = map[string]interface{}{}
	}
	if config.IsToolDisabled(name) {
		return fmt.Errorf("tool '%s' is disabled", name)
	}
	if !config.IsToolAllowed(name) {
		return fmt.Errorf("tool '%s' not available in '%s' mode", name, config.ToolsMode)
	}
	handler, ok := toolRegistry[name]
	if !ok {
		return fmt.Errorf("unknown tool: %s", name)
	}
	if !slideConnected() && name != "slide_help" {
		return errors.New(notConnectedMessage())
	}
	result := createToolResult(handler(args))
	out, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return fmt.Errorf("encode result: %w", err)
	}
	fmt.Println(string(out))
	return nil
}
