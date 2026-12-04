package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// These profiles cover the initialize-handshake protocol revisions used by
// current Anthropic and OpenAI local MCP hosts. Claude Desktop/MCPB
// compatibility still needs the 2025-06-18 path, while current Codex uses the
// official Rust MCP SDK and the 2025-11-25 tool/output-schema surface. The
// handshake was removed in 2026-07-28, so a client that asks initialize for
// it is answered with the newest handshake revision (2025-11-25); the
// stateless 2026-07-28 path is covered by TestMCPModernStatelessProfile.
func TestMCPClientCompatibilityProfiles(t *testing.T) {
	profiles := []struct {
		name            string
		clientName      string
		protocolVersion string
		wantNegotiated  string
	}{
		{name: "anthropic-claude-desktop", clientName: "claude-desktop", protocolVersion: "2025-06-18", wantNegotiated: "2025-06-18"},
		{name: "openai-codex", clientName: "codex-mcp-client", protocolVersion: "2025-11-25", wantNegotiated: "2025-11-25"},
		{name: "modern-client-via-initialize", clientName: "future-client", protocolVersion: modernProtocolVersion, wantNegotiated: "2025-11-25"},
	}

	for _, profile := range profiles {
		t.Run(profile.name, func(t *testing.T) {
			setupTestEnv(t, ToolsSafe)
			srv, err := buildMCPServer()
			if err != nil {
				t.Fatalf("buildMCPServer: %v", err)
			}

			initialize := map[string]interface{}{
				"jsonrpc": "2.0",
				"id":      1,
				"method":  "initialize",
				"params": map[string]interface{}{
					"protocolVersion": profile.protocolVersion,
					"capabilities":    map[string]interface{}{},
					"clientInfo": map[string]interface{}{
						"name":    profile.clientName,
						"version": "compat-harness",
					},
				},
			}
			initBody, _ := json.Marshal(initialize)
			initResponse := marshalRPCResponse(t, srv.HandleMessage(context.Background(), initBody))
			result := requireObject(t, initResponse["result"], "initialize.result")
			if got := result["protocolVersion"]; got != profile.wantNegotiated {
				t.Fatalf("negotiated protocol = %v, want %s", got, profile.wantNegotiated)
			}
			serverInfo := requireObject(t, result["serverInfo"], "initialize.serverInfo")
			if serverInfo["name"] != ServerName || serverInfo["version"] != Version || serverInfo["title"] != serverDisplayName {
				t.Fatalf("unexpected serverInfo: %v", serverInfo)
			}
			instructions, _ := result["instructions"].(string)
			if !strings.Contains(instructions, "USE THIS SERVER") || !strings.Contains(instructions, "name_hint") {
				t.Fatalf("initialize instructions missing routing contract")
			}

			initialized := []byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
			if response := srv.HandleMessage(context.Background(), initialized); response != nil {
				t.Fatalf("initialized notification unexpectedly returned %v", response)
			}

			ping := marshalRPCResponse(t, srv.HandleMessage(context.Background(), []byte(`{"jsonrpc":"2.0","id":2,"method":"ping"}`)))
			if ping["error"] != nil {
				t.Fatalf("ping error: %v", ping["error"])
			}

			toolsResponse := marshalRPCResponse(t, srv.HandleMessage(context.Background(), []byte(`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`)))
			toolsResult := requireObject(t, toolsResponse["result"], "tools/list.result")
			tools, ok := toolsResult["tools"].([]interface{})
			if !ok || len(tools) != len(allToolInfos()) {
				t.Fatalf("tools/list returned %T len=%d, want %d tools", toolsResult["tools"], len(tools), len(allToolInfos()))
			}
			for _, rawTool := range tools {
				tool := requireObject(t, rawTool, "tool")
				schema := requireObject(t, tool["inputSchema"], "tool.inputSchema")
				if schema["type"] != "object" {
					t.Fatalf("tool %v has non-object input schema: %v", tool["name"], schema)
				}
				if _, ok := tool["annotations"].(map[string]interface{}); !ok {
					t.Fatalf("tool %v is missing MCP annotations", tool["name"])
				}
				if title, _ := tool["title"].(string); title == "" {
					t.Fatalf("tool %v is missing a display title", tool["name"])
				}
			}

			helpResponse := marshalRPCResponse(t, srv.HandleMessage(context.Background(), []byte(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"slide_help","arguments":{"operation":"getting_started"}}}`)))
			helpResult := requireObject(t, helpResponse["result"], "tools/call.result")
			if helpResult["isError"] == true {
				t.Fatalf("slide_help failed: %v", helpResult)
			}
			content, ok := helpResult["content"].([]interface{})
			if !ok || len(content) == 0 {
				t.Fatalf("slide_help omitted content: %v", helpResult)
			}
		})
	}
}

// modernProtocolVersion is the stateless MCP revision (no initialize
// handshake; every request self-describes in params._meta).
const modernProtocolVersion = "2026-07-28"

// modernMeta returns the per-request _meta a 2026-07-28 client sends.
func modernMeta() map[string]interface{} {
	return map[string]interface{}{
		"io.modelcontextprotocol/protocolVersion":    modernProtocolVersion,
		"io.modelcontextprotocol/clientInfo":         map[string]interface{}{"name": "modern-harness", "version": "1"},
		"io.modelcontextprotocol/clientCapabilities": map[string]interface{}{},
	}
}

// modernResponse sends one stateless 2026-07-28 request (no initialize) and
// returns the whole JSON-RPC response.
func modernResponse(t *testing.T, srv *server.MCPServer, id int, method string, params map[string]interface{}) map[string]interface{} {
	t.Helper()
	if params == nil {
		params = map[string]interface{}{}
	}
	params["_meta"] = modernMeta()
	body, err := json.Marshal(map[string]interface{}{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	if err != nil {
		t.Fatal(err)
	}
	return marshalRPCResponse(t, srv.HandleMessage(context.Background(), body))
}

// modernRequest is modernResponse that returns the result object and fails
// on a JSON-RPC error.
func modernRequest(t *testing.T, srv *server.MCPServer, id int, method string, params map[string]interface{}) map[string]interface{} {
	t.Helper()
	response := modernResponse(t, srv, id, method, params)
	if response["error"] != nil {
		t.Fatalf("%s returned JSON-RPC error: %v", method, response["error"])
	}
	return requireObject(t, response["result"], method+".result")
}

// TestMCPModernStatelessProfile covers MCP 2026-07-28 clients: discovery via
// server/discover instead of initialize, and tools/prompts/resources served
// statelessly with the same filtering, annotations, and structuredContent as
// the handshake path.
func TestMCPModernStatelessProfile(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/device" {
			w.Write([]byte(`{"data":[{"device_id":"d_test","hostname":"dev01","display_name":""}],"pagination":{"total":1}}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer api.Close()

	setupTestEnv(t, ToolsSafe)
	APIBaseURL = api.URL
	config.DisabledTools = []string{"slide_audit"}
	srv, err := buildMCPServer()
	if err != nil {
		t.Fatalf("buildMCPServer: %v", err)
	}

	discover := modernRequest(t, srv, 1, "server/discover", nil)
	versions, _ := discover["supportedVersions"].([]interface{})
	if len(versions) == 0 || versions[0] != mcp.LATEST_PROTOCOL_VERSION {
		t.Fatalf("supportedVersions = %v, want newest SDK revision %s first", versions, mcp.LATEST_PROTOCOL_VERSION)
	}
	for _, want := range []string{modernProtocolVersion, "2025-11-25", "2025-06-18"} {
		found := false
		for _, v := range versions {
			found = found || v == want
		}
		if !found {
			t.Errorf("supportedVersions %v missing %s", versions, want)
		}
	}
	caps := requireObject(t, discover["capabilities"], "discover.capabilities")
	for _, key := range []string{"tools", "prompts", "resources"} {
		if _, ok := caps[key]; !ok {
			t.Errorf("discover capabilities missing %q: %v", key, caps)
		}
	}
	if instructions, _ := discover["instructions"].(string); !strings.Contains(instructions, "USE THIS SERVER") {
		t.Error("discover instructions missing routing contract")
	}
	meta := requireObject(t, discover["_meta"], "discover._meta")
	serverInfo := requireObject(t, meta["io.modelcontextprotocol/serverInfo"], "discover serverInfo")
	if serverInfo["name"] != ServerName || serverInfo["version"] != Version {
		t.Fatalf("unexpected discover serverInfo: %v", serverInfo)
	}

	toolsResult := modernRequest(t, srv, 2, "tools/list", nil)
	tools, _ := toolsResult["tools"].([]interface{})
	if len(tools) != len(allToolInfos())-1 {
		t.Fatalf("modern tools/list returned %d tools, want %d (slide_audit disabled)", len(tools), len(allToolInfos())-1)
	}
	for _, rawTool := range tools {
		tool := requireObject(t, rawTool, "tool")
		if tool["name"] == "slide_audit" {
			t.Fatal("disabled tool leaked into modern tools/list")
		}
		if _, ok := tool["annotations"].(map[string]interface{}); !ok {
			t.Fatalf("tool %v is missing MCP annotations", tool["name"])
		}
		name, _ := tool["name"].(string)
		if len(outputSchemaForTool(name)) > 0 {
			if _, ok := tool["outputSchema"].(map[string]interface{}); !ok {
				t.Fatalf("tool %s lost its outputSchema", name)
			}
		}
	}

	help := modernRequest(t, srv, 3, "tools/call", map[string]interface{}{
		"name": "slide_help", "arguments": map[string]interface{}{"operation": "getting_started"},
	})
	if help["isError"] == true {
		t.Fatalf("slide_help failed: %v", help)
	}

	devices := modernRequest(t, srv, 4, "tools/call", map[string]interface{}{
		"name": "slide_devices", "arguments": map[string]interface{}{"operation": "list"},
	})
	if devices["isError"] == true || devices["structuredContent"] == nil {
		t.Fatalf("modern slide_devices list must succeed with structuredContent: %v", devices)
	}

	// The tool filter hides disabled tools from calls as well as from
	// tools/list (same JSON-RPC "tool not found" as the handshake path).
	disabled := modernResponse(t, srv, 5, "tools/call", map[string]interface{}{
		"name": "slide_audit", "arguments": map[string]interface{}{"operation": "recent"},
	})
	if disabled["error"] == nil {
		t.Fatalf("disabled tool call should be rejected: %v", disabled)
	}

	prompts := modernRequest(t, srv, 6, "prompts/list", nil)
	if list, _ := prompts["prompts"].([]interface{}); len(list) == 0 {
		t.Fatal("modern prompts/list returned no prompts")
	}
	templates := modernRequest(t, srv, 7, "resources/templates/list", nil)
	if list, _ := templates["resourceTemplates"].([]interface{}); len(list) == 0 {
		t.Fatal("modern resources/templates/list returned no templates")
	}
}

func marshalRPCResponse(t *testing.T, response interface{}) map[string]interface{} {
	t.Helper()
	if response == nil {
		t.Fatal("expected JSON-RPC response, got nil")
	}
	body, err := json.Marshal(response)
	if err != nil {
		t.Fatalf("marshal JSON-RPC response: %v", err)
	}
	var parsed map[string]interface{}
	if err := json.Unmarshal(body, &parsed); err != nil {
		t.Fatalf("parse JSON-RPC response: %v; body=%s", err, body)
	}
	return parsed
}

func requireObject(t *testing.T, value interface{}, label string) map[string]interface{} {
	t.Helper()
	object, ok := value.(map[string]interface{})
	if !ok {
		t.Fatalf("%s = %T, want object (%v)", label, value, value)
	}
	return object
}

// TestStdioTransportBlackBox launches the production binary and drives raw
// JSONL over stdio. It catches startup/logging regressions that in-process SDK
// tests cannot: stdout contamination, missed notifications, broken framing,
// and failure to shut down cleanly when the host closes stdin.
func TestStdioTransportBlackBox(t *testing.T) {
	if testing.Short() {
		t.Skip("black-box binary build skipped in short mode")
	}

	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(t.TempDir(), "slide-mcp-server")
	build := exec.Command("go", "build", "-o", binary, ".")
	build.Dir = root
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build production binary: %v\n%s", err, output)
	}

	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"codex-mcp-client","version":"black-box"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"slide_help","arguments":{"operation":"what_can_you_do"}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"server/discover","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"` + modernProtocolVersion + `","io.modelcontextprotocol/clientCapabilities":{}}}}`,
	}, "\n") + "\n"

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "--skip-startup-validation")
	cmd.Dir = root
	cmd.Env = withoutEnvironmentKey(os.Environ(), "SLIDE_API_KEY")
	cmd.Env = append(cmd.Env, "SLIDE_API_KEY=tk_black_box_test")
	cmd.Stdin = strings.NewReader(input)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("stdio server failed: %v\nstderr:\n%s\nstdout:\n%s", err, stderr.String(), stdout.String())
	}
	if ctx.Err() != nil {
		t.Fatalf("stdio server did not exit after EOF: %v", ctx.Err())
	}

	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	if len(lines) != 5 {
		t.Fatalf("stdout contained %d lines, want 5 JSON-RPC responses:\n%s\nstderr:\n%s", len(lines), stdout.String(), stderr.String())
	}
	seenIDs := map[float64]bool{}
	for _, line := range lines {
		var message map[string]interface{}
		if err := json.Unmarshal([]byte(line), &message); err != nil {
			t.Fatalf("stdout is not pure JSONL; invalid line %q: %v", line, err)
		}
		if message["jsonrpc"] != "2.0" || message["error"] != nil {
			t.Fatalf("bad JSON-RPC response: %v", message)
		}
		if id, ok := message["id"].(float64); ok {
			seenIDs[id] = true
		}
	}
	for _, id := range []float64{1, 2, 3, 4, 5} {
		if !seenIDs[id] {
			t.Errorf("missing response id %.0f", id)
		}
	}
	if !strings.Contains(stderr.String(), "ready on stdio") {
		t.Fatalf("stderr did not contain readiness signal: %s", stderr.String())
	}
}

func withoutEnvironmentKey(env []string, key string) []string {
	prefix := key + "="
	filtered := make([]string, 0, len(env))
	for _, entry := range env {
		if !strings.HasPrefix(entry, prefix) {
			filtered = append(filtered, entry)
		}
	}
	return filtered
}
