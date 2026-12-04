package main

// Tests for "setup needed" mode: with no Slide API token the server starts,
// lists its tools, serves slide_help, and answers every other tool with
// connection steps instead of crashing.

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// useNoToken switches the process to "no token configured" for one test.
func useNoToken(t *testing.T) {
	t.Helper()
	setupTestEnv(t, ToolsSafe)
	oldKey := apiKey
	apiKey, config.APIKey = "", ""
	t.Cleanup(func() { apiKey = oldKey })
}

func callJSON(t *testing.T, method string, params map[string]interface{}) map[string]interface{} {
	t.Helper()
	srv, err := buildMCPServer()
	if err != nil {
		t.Fatal(err)
	}
	req := map[string]interface{}{"jsonrpc": "2.0", "id": 1, "method": method}
	if params != nil {
		req["params"] = params
	}
	raw, _ := json.Marshal(req)
	resp := srv.HandleMessage(context.Background(), raw)
	b, err := json.Marshal(resp)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]interface{}
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func resultText(t *testing.T, resp map[string]interface{}) (string, bool) {
	t.Helper()
	result, ok := resp["result"].(map[string]interface{})
	if !ok {
		t.Fatalf("no result: %v", resp)
	}
	isErr, _ := result["isError"].(bool)
	var sb strings.Builder
	content, _ := result["content"].([]interface{})
	for _, c := range content {
		if m, ok := c.(map[string]interface{}); ok {
			if s, ok := m["text"].(string); ok {
				sb.WriteString(s)
			}
		}
	}
	return sb.String(), isErr
}

var notConnectedMarkers = []string{
	"isn't connected yet",
	"My Settings -> API Tokens",
	"Settings -> Extensions -> Slide Backup",
	"slide-mcp-server setup",
	"SLIDE_API_KEY",
}

func TestSetupNeededModeOverMCP(t *testing.T) {
	useNoToken(t)

	// tools/list still lists every tool.
	list := callJSON(t, "tools/list", nil)
	tools, _ := list["result"].(map[string]interface{})["tools"].([]interface{})
	if len(tools) != len(allToolInfos()) {
		t.Errorf("tools/list returned %d tools, want %d", len(tools), len(allToolInfos()))
	}

	// Every non-help tool answers with the connection steps.
	for name, args := range map[string]map[string]interface{}{
		"slide_overview":                      {"operation": "health"},
		"slide_files":                         {"operation": "list_restores"},
		"slide_alerts":                        {"operation": "triage"},
		"list_all_clients_devices_and_agents": {},
	} {
		text, isErr := resultText(t, callJSON(t, "tools/call", map[string]interface{}{
			"name": name, "arguments": args,
		}))
		if !isErr {
			t.Errorf("%s should be an error result in setup mode", name)
		}
		for _, want := range notConnectedMarkers {
			if !strings.Contains(text, want) {
				t.Errorf("%s message missing %q:\n%s", name, want, text)
			}
		}
	}

	// slide_help works and leads with how to connect.
	text, isErr := resultText(t, callJSON(t, "tools/call", map[string]interface{}{
		"name": "slide_help", "arguments": map[string]interface{}{"operation": "getting_started"},
	}))
	if isErr || !strings.Contains(text, "## Slide isn't connected yet") || !strings.Contains(text, "slide-mcp-server setup") || !strings.Contains(text, "First-pass routing") {
		t.Errorf("getting_started in setup mode (isError=%v):\n%s", isErr, text)
	}
	if text, isErr := resultText(t, callJSON(t, "tools/call", map[string]interface{}{
		"name": "slide_help", "arguments": map[string]interface{}{"operation": "what_can_you_do"},
	})); isErr || !strings.Contains(text, "permission_tier") {
		t.Errorf("what_can_you_do should work in setup mode: %s", text)
	}

	// Instructions tell the model up front; the trigger sentence stays first.
	init := callJSON(t, "initialize", map[string]interface{}{
		"protocolVersion": "2025-06-18", "capabilities": map[string]interface{}{},
		"clientInfo": map[string]interface{}{"name": "test", "version": "1"},
	})
	instr, _ := init["result"].(map[string]interface{})["instructions"].(string)
	if !strings.Contains(instr, "NOT CONNECTED YET") || !strings.HasPrefix(instr, "Slide MCP server v") {
		t.Errorf("instructions in setup mode:\n%.400s", instr)
	}

	// Help resources work; API-backed resources explain instead of 401ing.
	welcome := callJSON(t, "resources/read", map[string]interface{}{"uri": resourceURIWelcome})
	wb, _ := json.Marshal(welcome)
	if welcome["error"] != nil || !strings.Contains(string(wb), "isn't connected yet") {
		t.Errorf("slide://welcome in setup mode: %s", wb)
	}
	health := callJSON(t, "resources/read", map[string]interface{}{"uri": resourceURIHealth})
	hb, _ := json.Marshal(health)
	if health["error"] == nil || !strings.Contains(string(hb), "isn't connected yet") {
		t.Errorf("slide://overview/health in setup mode should explain: %s", hb)
	}

	// The welcome prompt leads with connecting.
	prompt := callJSON(t, "prompts/get", map[string]interface{}{"name": "slide.welcome"})
	pb, _ := json.Marshal(prompt)
	if !strings.Contains(string(pb), "not connected yet") {
		t.Errorf("slide.welcome prompt in setup mode: %.300s", pb)
	}
}

func TestConnectedModeHasNoSetupNotes(t *testing.T) {
	setupTestEnv(t, ToolsSafe)
	if text, _ := handleHelpGettingStarted(nil); strings.Contains(text, "isn't connected") {
		t.Errorf("getting_started must not show setup notes when a token is set")
	}
	if strings.Contains(serverInstructions(), "NOT CONNECTED") {
		t.Errorf("instructions must not show setup notes when a token is set")
	}
}

func TestOneShotToolWithoutToken(t *testing.T) {
	useNoToken(t)
	err := runOneShotTool("slide_overview", map[string]interface{}{"operation": "health"})
	if err == nil || !strings.Contains(err.Error(), "isn't connected yet") || !strings.Contains(err.Error(), "slide-mcp-server setup") {
		t.Errorf("one-shot without token: %v", err)
	}
}

func TestUnauthorizedHintMentionsSetup(t *testing.T) {
	setupTestEnv(t, ToolsSafe)
	msg := newAPIError("GET", "/v1/device", 401, []byte(`{"codes":["err_unauthorized"],"message":"unauthorized","details":[]}`), 0).Error()
	for _, want := range []string{"slide-mcp-server setup", "Settings -> Extensions -> Slide Backup", "My Settings -> API Tokens"} {
		if !strings.Contains(msg, want) {
			t.Errorf("401 hint missing %q: %s", want, msg)
		}
	}
	if !strings.Contains(tokenRejectedHint(), "slide-mcp-server setup") {
		t.Errorf("doctor's token-rejected hint should mention setup")
	}
}

// TestNoTokenBinary runs the real binary with no token, a temporary home
// and an empty PATH, so nothing on this machine can be touched.
func TestNoTokenBinary(t *testing.T) {
	if testing.Short() {
		t.Skip("black-box binary build skipped in short mode")
	}
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "slide-mcp-server")
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Dir = root
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	home := t.TempDir()
	emptyPath := t.TempDir()
	baseEnv := []string{
		"HOME=" + home, "USERPROFILE=" + home, "APPDATA=" + filepath.Join(home, "AppData"),
		"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"), "PATH=" + emptyPath, "TMPDIR=" + os.TempDir(),
	}
	run := func(t *testing.T, stdin string, extraEnv []string, args ...string) (string, string, int) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Env = append(append([]string{}, baseEnv...), extraEnv...)
		cmd.Stdin = strings.NewReader(stdin)
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		if ctx.Err() != nil {
			t.Fatalf("%v timed out (must never hang)\nstderr:\n%s", args, stderr.String())
		}
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		return stdout.String(), stderr.String(), code
	}

	t.Run("stdio server starts in setup mode", func(t *testing.T) {
		input := strings.Join([]string{
			`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`,
			`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
			`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
			`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"slide_overview","arguments":{"operation":"health"}}}`,
			`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"slide_help","arguments":{"operation":"getting_started"}}}`,
		}, "\n") + "\n"
		stdout, stderr, code := run(t, input, nil)
		if code != 0 {
			t.Fatalf("exit %d\nstderr:\n%s", code, stderr)
		}
		if !strings.Contains(stderr, "setup-needed mode") || strings.Contains(stderr, "startup probe") {
			t.Errorf("stderr should note setup mode and skip validation:\n%s", stderr)
		}
		lines := strings.Split(strings.TrimSpace(stdout), "\n")
		if len(lines) != 4 {
			t.Fatalf("want 4 responses, got %d:\n%s", len(lines), stdout)
		}
		byID := map[float64]map[string]interface{}{}
		for _, l := range lines {
			var m map[string]interface{}
			if err := json.Unmarshal([]byte(l), &m); err != nil {
				t.Fatalf("stdout not JSONL: %q", l)
			}
			byID[m["id"].(float64)] = m
		}
		if text, isErr := resultText(t, byID[3]); !isErr || !strings.Contains(text, "isn't connected yet") {
			t.Errorf("slide_overview in setup mode: isError=%v %s", isErr, text)
		}
		if text, isErr := resultText(t, byID[4]); isErr || !strings.Contains(text, "isn't connected yet") {
			t.Errorf("slide_help getting_started in setup mode: isError=%v %.200s", isErr, text)
		}
	})

	t.Run("one-shot tool explains and exits non-zero", func(t *testing.T) {
		_, stderr, code := run(t, "", nil, "--tool", "slide_overview", "--args", `{"operation":"health"}`)
		if code == 0 || !strings.Contains(stderr, "isn't connected yet") {
			t.Errorf("exit %d\n%s", code, stderr)
		}
		stdout, _, code := run(t, "", nil, "--tool", "slide_help", "--args", `{"operation":"glossary"}`)
		if code != 0 || !strings.Contains(stdout, "content") {
			t.Errorf("slide_help one-shot without a token: exit %d %.200s", code, stdout)
		}
	})

	t.Run("setup without a terminal or token fails fast", func(t *testing.T) {
		_, stderr, code := run(t, "", nil, "setup")
		if code != 1 || !strings.Contains(stderr, "no keyboard input") {
			t.Errorf("setup, no TTY: exit %d\n%s", code, stderr)
		}
		_, stderr, code = run(t, "", nil, "setup", "--yes", "--hosts", "cursor")
		if code != 1 || !strings.Contains(stderr, "No Slide API token was given") {
			t.Errorf("setup --yes, no token: exit %d\n%s", code, stderr)
		}
		if entries, _ := os.ReadDir(home); len(entries) != 0 {
			t.Errorf("fail-fast setup wrote into HOME: %v", entries)
		}
	})

	t.Run("--setup alias with a dry run", func(t *testing.T) {
		const tok = "tk_blackbox_setup_0000000000000000000000"
		stdout, stderr, code := run(t, "", []string{"SLIDE_API_KEY=" + tok},
			"--setup", "--hosts", "cursor", "--yes", "--dry-run", "--base-url", "http://127.0.0.1:1")
		if code != 0 {
			t.Fatalf("exit %d\n%s\n%s", code, stdout, stderr)
		}
		if strings.Contains(stdout+stderr, tok) {
			t.Fatalf("token printed:\n%s%s", stdout, stderr)
		}
		for _, want := range []string{"DRY RUN", "couldn't reach Slide", "would have added to", "nothing was changed"} {
			if !strings.Contains(stdout, want) {
				t.Errorf("dry-run output missing %q:\n%s", want, stdout)
			}
		}
		if entries, _ := os.ReadDir(home); len(entries) != 0 {
			t.Errorf("dry run wrote into HOME: %v", entries)
		}
	})

	t.Run("help points at setup", func(t *testing.T) {
		_, stderr, code := run(t, "", nil, "-h")
		if code != 0 && code != 2 || !strings.Contains(stderr, "slide-mcp-server setup") {
			t.Errorf("-h should point at setup: exit %d\n%s", code, stderr)
		}
		stdout, _, _ := run(t, "", nil, "setup", "--help")
		if !strings.Contains(stdout, "--hosts LIST") {
			t.Errorf("setup --help:\n%s", stdout)
		}
	})
}
