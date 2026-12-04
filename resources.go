package main

// MCP Resources - cheap, read-only context Claude Desktop can pull at the
// start of any conversation without burning a tool call. v4.0.0 expands
// from one resource (slide://context/...) to nine, including URI-templated
// per-client / per-device / per-agent views.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// Resource URIs the server advertises. The legacy slide://context URI
// keeps working as an alias for slide://overview/inventory so existing
// Claude Desktop installs that cached the old context resource don't break.
const (
	resourceURIInventory        = "slide://overview/inventory"
	resourceURIHealth           = "slide://overview/health"
	resourceURIAlertsOpen       = "slide://alerts/unresolved"
	resourceURIAuditRecent      = "slide://audit/recent"
	resourceURIDocsOpenAPI      = "slide://docs/openapi"
	resourceURIWelcome          = "slide://welcome"
	resourceURIHelpGlossary     = "slide://help/glossary"
	resourceURIHelpTroubleshoot = "slide://help/troubleshoot"
	resourceURITplClient        = "slide://client/{client_id}"
	resourceURITplDevice        = "slide://device/{device_id}"
	resourceURITplAgent         = "slide://agent/{agent_id}"
	resourceURITplAgentRecents  = "slide://agent/{agent_id}/snapshots/recent"
	resourceURILegacyContext    = "slide://context/clients-devices-agents"
)

// registerResources wires every v5 resource onto the SDK server.
func registerResources(s *server.MCPServer) {
	addStaticResource(s, resourceURIWelcome, "Slide MCP - welcome / first-time primer",
		"One-page primer for the Slide MCP extension. Trigger vocabulary, example questions, ID prefixes, and a first-pass routing table. Cheap (no API calls); safe to read at conversation start.",
		handleResourceWelcome)

	addStaticResource(s, resourceURIHelpGlossary, "Slide MCP - glossary",
		"Slide-specific terminology: client / device / agent / snapshot / restore / VM / alert / audit, plus BCDR jargon (RTO, RPO, failover). Cheap (no API calls).",
		handleResourceHelpGlossary)

	addStaticResource(s, resourceURIHelpTroubleshoot, "Slide MCP - troubleshooting",
		"Common setup, authentication, and connectivity problems and how to fix them. Cheap (no API calls).",
		handleResourceHelpTroubleshoot)

	addStaticResource(s, resourceURIInventory, "Slide overview - full inventory",
		"Hierarchical view of every client, device, and agent (clients -> devices -> agents).",
		handleResourceInventory)

	addStaticResource(s, resourceURIHealth, "Slide overview - health summary",
		"One-line-per-device-and-agent health flags using the default 30-minute stale cutoff.",
		handleResourceHealth)

	addStaticResource(s, resourceURIAlertsOpen, "Slide alerts - unresolved",
		"All currently unresolved alerts, prioritised by severity hint.",
		handleResourceAlertsOpen)

	addStaticResource(s, resourceURIAuditRecent, "Slide audit log - last 24h",
		"Most recent audit-log entries (last 24 hours, summary view).",
		handleResourceAuditRecent)

	addStaticResource(s, resourceURIDocsOpenAPI, "Slide API - OpenAPI spec",
		"Live OpenAPI spec for the Slide API (cached for 1 hour).",
		handleResourceOpenAPI)

	// Backward-compat alias for v3 installs.
	addStaticResource(s, resourceURILegacyContext, "Slide initial context (legacy)",
		"Backward-compat alias for slide://overview/inventory.",
		handleResourceInventory)

	addTemplate(s, resourceURITplClient, "Slide client (by ID)",
		"Single client + its devices + open alerts. URI: slide://client/{client_id}.",
		handleResourceClient)
	addTemplate(s, resourceURITplDevice, "Slide device (by ID)",
		"Single device + its agents + open alerts. URI: slide://device/{device_id}.",
		handleResourceDevice)
	addTemplate(s, resourceURITplAgent, "Slide agent (by ID)",
		"Single agent + recent snapshots + open alerts. URI: slide://agent/{agent_id}.",
		handleResourceAgent)
	addTemplate(s, resourceURITplAgentRecents, "Slide agent recent snapshots",
		"Last 14 days of snapshots for one agent. URI: slide://agent/{agent_id}/snapshots/recent.",
		handleResourceAgentRecentSnapshots)
}

// resourceHandler renders one resource. args carries the per-read context
// (ctxArgKey) so API-backed resources honour host cancellation and the
// same per-call deadline as tools; pass it on to any tool handler called.
type resourceHandler func(args map[string]interface{}, uri string) ([]byte, error)

func (fn resourceHandler) read(ctx context.Context, uri string) ([]byte, error) {
	if !slideConnected() && resourceNeedsToken(uri) {
		return nil, errors.New(notConnectedMessage())
	}
	args, cancel := withToolCallContext(ctx, nil)
	defer cancel()
	return fn(args, uri)
}

// addStaticResource is a tiny wrapper for non-templated URIs.
func addStaticResource(s *server.MCPServer, uri, name, desc string, fn resourceHandler) {
	r := mcp.NewResource(uri, name,
		mcp.WithResourceDescription(desc),
		mcp.WithMIMEType("application/json"),
	)
	s.AddResource(r, func(ctx context.Context, req mcp.ReadResourceRequest) ([]mcp.ResourceContents, error) {
		body, err := fn.read(ctx, req.Params.URI)
		if err != nil {
			return nil, err
		}
		return []mcp.ResourceContents{
			mcp.TextResourceContents{
				URI:      req.Params.URI,
				MIMEType: "application/json",
				Text:     string(body),
			},
		}, nil
	})
}

// addTemplate is a wrapper for URI-templated resources.
func addTemplate(s *server.MCPServer, tpl, name, desc string, fn resourceHandler) {
	rt := mcp.NewResourceTemplate(tpl, name,
		mcp.WithTemplateDescription(desc),
		mcp.WithTemplateMIMEType("application/json"),
	)
	s.AddResourceTemplate(rt, func(ctx context.Context, req mcp.ReadResourceRequest) ([]mcp.ResourceContents, error) {
		body, err := fn.read(ctx, req.Params.URI)
		if err != nil {
			return nil, err
		}
		return []mcp.ResourceContents{
			mcp.TextResourceContents{
				URI:      req.Params.URI,
				MIMEType: "application/json",
				Text:     string(body),
			},
		}, nil
	})
}

// withArgs returns extra plus the per-read context from ctxArgs, for
// resource handlers that delegate to tool handlers.
func withArgs(ctxArgs, extra map[string]interface{}) map[string]interface{} {
	out := make(map[string]interface{}, len(extra)+1)
	for k, v := range extra {
		out[k] = v
	}
	if ctx, ok := ctxArgs[ctxArgKey]; ok {
		out[ctxArgKey] = ctx
	}
	return out
}

// --- Handlers ---------------------------------------------------------

// handleResourceWelcome returns the welcome.md content (also served by
// slide_help operation=getting_started). MIME-wise we keep
// application/json so clients that auto-attach resources don't expect a
// markdown renderer, but the body is structured as a JSON object with a
// `markdown` string field for readability.
func handleResourceWelcome(_ map[string]interface{}, _ string) ([]byte, error) {
	md := helpWelcomeMD
	if !slideConnected() {
		md = setupNeededMarkdown() + md
	}
	return json.Marshal(map[string]interface{}{
		"format":   "markdown",
		"markdown": md,
	})
}

func handleResourceHelpGlossary(_ map[string]interface{}, _ string) ([]byte, error) {
	return json.Marshal(map[string]interface{}{
		"format":   "markdown",
		"markdown": helpGlossaryMD,
	})
}

func handleResourceHelpTroubleshoot(_ map[string]interface{}, _ string) ([]byte, error) {
	return json.Marshal(map[string]interface{}{
		"format":   "markdown",
		"markdown": helpTroubleshootMD,
	})
}

func handleResourceInventory(ctxArgs map[string]interface{}, _ string) ([]byte, error) {
	body, err := listAllClientsDevicesAndAgents(ctxArgs)
	if err != nil {
		return nil, err
	}
	return []byte(body), nil
}

func handleResourceHealth(ctxArgs map[string]interface{}, _ string) ([]byte, error) {
	body, err := handleOverviewHealth(withArgs(ctxArgs, nil))
	if err != nil {
		return nil, err
	}
	return []byte(body), nil
}

func handleResourceAlertsOpen(ctxArgs map[string]interface{}, _ string) ([]byte, error) {
	body, err := handleAlertsTriage(withArgs(ctxArgs, nil))
	if err != nil {
		return nil, err
	}
	return []byte(body), nil
}

func handleResourceAuditRecent(ctxArgs map[string]interface{}, _ string) ([]byte, error) {
	body, err := handleAuditRecent(withArgs(ctxArgs, map[string]interface{}{"hours": float64(24)}))
	if err != nil {
		return nil, err
	}
	return []byte(body), nil
}

// OpenAPI cached fetch ---------------------------------------------------

var openapiCache = struct {
	sync.Mutex
	body    []byte
	fetched time.Time
}{}

const openapiCacheTTL = time.Hour

func handleResourceOpenAPI(_ map[string]interface{}, _ string) ([]byte, error) {
	openapiCache.Lock()
	defer openapiCache.Unlock()
	if openapiCache.body != nil && time.Since(openapiCache.fetched) < openapiCacheTTL {
		return openapiCache.body, nil
	}
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Get("https://api.slide.tech/openapi.json")
	if err != nil {
		if openapiCache.body != nil {
			return openapiCache.body, nil
		}
		return nil, fmt.Errorf("failed to fetch openapi: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("openapi fetch returned HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	openapiCache.body = body
	openapiCache.fetched = time.Now()
	return body, nil
}

// Templated handlers ----------------------------------------------------

// extractIDFromURI pulls the trailing ID out of a slide://X/{id}[/...] URI.
func extractIDFromURI(uri, prefix string) (string, error) {
	if !strings.HasPrefix(uri, prefix) {
		return "", fmt.Errorf("URI %q does not match prefix %q", uri, prefix)
	}
	rest := strings.TrimPrefix(uri, prefix)
	if rest == "" {
		return "", fmt.Errorf("missing ID in URI %q", uri)
	}
	// Strip trailing path segments (e.g. /snapshots/recent).
	if idx := strings.Index(rest, "/"); idx > 0 {
		rest = rest[:idx]
	}
	// Same allowlist as tool arguments: the ID is interpolated into URLs.
	if err := validateIDValue("id", rest); err != nil {
		return "", fmt.Errorf("URI %q: %w", uri, err)
	}
	return rest, nil
}

func handleResourceClient(ctxArgs map[string]interface{}, uri string) ([]byte, error) {
	id, err := extractIDFromURI(uri, "slide://client/")
	if err != nil {
		return nil, err
	}
	body, err := handleOverviewForClient(withArgs(ctxArgs, map[string]interface{}{"client_id": id}))
	if err != nil {
		return nil, err
	}
	return []byte(body), nil
}

func handleResourceDevice(ctxArgs map[string]interface{}, uri string) ([]byte, error) {
	id, err := extractIDFromURI(uri, "slide://device/")
	if err != nil {
		return nil, err
	}
	body, err := handleOverviewForDevice(withArgs(ctxArgs, map[string]interface{}{"device_id": id}))
	if err != nil {
		return nil, err
	}
	return []byte(body), nil
}

func handleResourceAgent(ctxArgs map[string]interface{}, uri string) ([]byte, error) {
	id, err := extractIDFromURI(uri, "slide://agent/")
	if err != nil {
		return nil, err
	}
	// Compose: agent detail + recent snapshots + open alerts. A failed
	// snapshot or alert read is reported (partial/errors), never rendered
	// as "no snapshots" / "no alerts".
	ctx := requestContext(ctxArgs)
	agentData, err := makeAPIRequestContext(ctx, "GET", "/v1/agent/"+url.PathEscape(id), nil)
	if err != nil {
		return nil, err
	}
	var agent Agent
	if err := json.Unmarshal(agentData, &agent); err != nil {
		return nil, err
	}
	var errs rollupErrors
	snaps := []Snapshot{}
	snapshotsData, err := makeAPIRequestContext(ctx, "GET", "/v1/snapshot?"+url.Values{
		"agent_id": {id}, "limit": {"20"}, "sort_by": {"backup_start_time"}, "sort_asc": {"false"},
	}.Encode(), nil)
	if err == nil {
		var page PaginatedResponse[Snapshot]
		if err = json.Unmarshal(snapshotsData, &page); err == nil && page.Data != nil {
			snaps = page.Data
		}
	}
	errs.add("recent_snapshots", "snapshot:read", err)
	alerts, alertsTruncated, err := fetchPaginatedUpTo[Alert](ctx, "/v1/alert?"+url.Values{
		"agent_id": {id}, "resolved": {"false"},
	}.Encode(), overviewMaxAlerts)
	errs.add("open_alerts", "alert:read", err)
	if alerts == nil {
		alerts = []Alert{}
	}
	out := map[string]interface{}{
		"agent":            agent,
		"recent_snapshots": snaps,
		"open_alerts":      alerts,
	}
	if alertsTruncated {
		out["truncated"] = []string{"open_alerts"}
	}
	errs.apply(out)
	return json.Marshal(out)
}

func handleResourceAgentRecentSnapshots(ctxArgs map[string]interface{}, uri string) ([]byte, error) {
	id, err := extractIDFromURI(uri, "slide://agent/")
	if err != nil {
		return nil, err
	}
	body, err := handleSnapshotsRecentForAgent(withArgs(ctxArgs, map[string]interface{}{"agent_id": id}))
	if err != nil {
		return nil, err
	}
	return []byte(body), nil
}
