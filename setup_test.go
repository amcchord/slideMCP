package main

// Tests for `slide-mcp-server setup`. Every test runs against a temporary
// home directory and fake app CLIs; nothing here can reach the real
// ~/.claude.json, ~/.cursor, Claude Desktop config or a real `claude` /
// `codex` / `code` binary.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// testToken is a synthetic token. Tests assert it never reaches output.
const testToken = "tk_setupwizard_0123456789abcdefghijklmnopqrstuv"

type fakeCall struct {
	Name string
	Args []string
}

// setupHarness is a fake machine for the wizard.
type setupHarness struct {
	t        *testing.T
	env      *setupEnv
	home     string
	bin      string
	stdout   *bytes.Buffer
	stderr   *bytes.Buffer
	mu       sync.Mutex
	calls    []fakeCall
	commands map[string]string // command name -> fake path ("" = not installed)
	runErr   map[string]error  // "<name> <subcommand>" -> error to return
	runOut   map[string]string
	opened   []string
	checks   []string // tokens passed to CheckToken
	check    func(token string) tokenCheck
}

func newSetupHarness(t *testing.T, input string, interactive bool) *setupHarness {
	t.Helper()
	home := t.TempDir()
	binDir := filepath.Join(t.TempDir(), "apps")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(binDir, "slide-mcp-server")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	// The wizard registers the symlink-resolved path (macOS temp dirs live
	// under /var -> /private/var).
	if resolved, err := filepath.EvalSymlinks(bin); err == nil {
		bin = resolved
	}
	h := &setupHarness{
		t: t, home: home, bin: bin,
		stdout: &bytes.Buffer{}, stderr: &bytes.Buffer{},
		commands: map[string]string{}, runErr: map[string]error{}, runOut: map[string]string{},
		check: func(string) tokenCheck { return tokenCheck{Status: tokenOK} },
	}
	stdin := strings.NewReader(input)
	h.env = &setupEnv{
		Stdin:       stdin,
		Stdout:      h.stdout,
		Stderr:      h.stderr,
		Interactive: interactive,
		ReadSecret:  func() (string, error) { return readLineFrom(stdin) },
		Getenv:      func(string) string { return "" },
		GOOS:        "linux",
		Home:        home,
		LookPath: func(name string) (string, error) {
			if p := h.commands[name]; p != "" {
				return p, nil
			}
			return "", exec.ErrNotFound
		},
		Run: func(name string, args ...string) (string, error) {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.calls = append(h.calls, fakeCall{filepath.Base(name), append([]string(nil), args...)})
			key := filepath.Base(name)
			if len(args) > 0 {
				key += " " + args[0]
			}
			if len(args) > 1 && args[0] == "mcp" {
				key += " " + args[1]
			}
			return h.runOut[key], h.runErr[key]
		},
		OpenURL: func(u string) error { h.opened = append(h.opened, u); return nil },
		CheckToken: func(_ context.Context, token, _ string) tokenCheck {
			h.checks = append(h.checks, token)
			return h.check(token)
		},
		Executable: func() (string, error) { return bin, nil },
		Now:        func() time.Time { return time.Date(2026, 12, 3, 10, 15, 0, 0, time.UTC) },
	}
	return h
}

// installAll makes every supported app look installed.
func (h *setupHarness) installAll() {
	h.commands["claude"] = "/fake/bin/claude"
	h.commands["codex"] = "/fake/bin/codex"
	h.commands["code"] = "/fake/bin/code"
	h.mkdir(".cursor")
	h.mkdir(".codeium", "windsurf")
	h.mkdir(".config", "Claude")
}

func (h *setupHarness) mkdir(parts ...string) string {
	p := filepath.Join(append([]string{h.home}, parts...)...)
	if err := os.MkdirAll(p, 0o755); err != nil {
		h.t.Fatal(err)
	}
	return p
}

func (h *setupHarness) write(rel, content string) string {
	p := filepath.Join(h.home, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		h.t.Fatal(err)
	}
	return p
}

func (h *setupHarness) read(rel string) string {
	b, err := os.ReadFile(filepath.Join(h.home, rel))
	if err != nil {
		h.t.Fatal(err)
	}
	return string(b)
}

func (h *setupHarness) run(args ...string) int {
	h.t.Helper()
	h.stdout.Reset()
	h.stderr.Reset()
	h.calls = nil
	return runSetup(args, h.env)
}

func (h *setupHarness) output() string { return h.stdout.String() + h.stderr.String() }

// assertNoToken fails if the token (or a large chunk of it) was printed.
func (h *setupHarness) assertNoToken(token string) {
	h.t.Helper()
	out := h.output()
	if strings.Contains(out, token) || strings.Contains(out, token[8:30]) {
		h.t.Fatalf("token leaked into setup output:\n%s", out)
	}
}

func (h *setupHarness) callsTo(name string) []fakeCall {
	var out []fakeCall
	for _, c := range h.calls {
		if c.Name == name {
			out = append(out, c)
		}
	}
	return out
}

// homeSnapshot maps every file under home to its content.
func (h *setupHarness) homeSnapshot() map[string]string {
	snap := map[string]string{}
	_ = filepath.WalkDir(h.home, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			b, _ := os.ReadFile(p)
			snap[p] = string(b)
		}
		return nil
	})
	return snap
}

func backups(t *testing.T, dir string) []string {
	t.Helper()
	matches, _ := filepath.Glob(filepath.Join(dir, "*.slide-backup-*"))
	return matches
}

func parseFile(t *testing.T, path string) map[string]interface{} {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]interface{}
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("%s is not valid JSON: %v\n%s", path, err, b)
	}
	return m
}

const cursorExisting = `{
  "theme": "dark",
  "mcpServers": {
    "github": {"command": "gh-mcp", "env": {"GITHUB_TOKEN": "ghp_other_secret"}},
    "zeta": {"url": "https://example.invalid/mcp"}
  },
  "zzz": [1, 2, 3]
}`

func TestSetupRegistersEveryHost(t *testing.T) {
	h := newSetupHarness(t, "", false)
	h.installAll()
	cursorPath := h.write(".cursor/mcp.json", cursorExisting)

	code := h.run("--yes", "--api-key", testToken)
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, h.output())
	}
	h.assertNoToken(testToken)

	// Claude Code: remove (user scope) then add with the documented flags.
	cc := h.callsTo("claude")
	wantCC := [][]string{
		{"mcp", "remove", "slide", "-s", "user"},
		{"mcp", "add", "--scope", "user", "slide", "-e", "SLIDE_API_KEY=" + testToken, "-e", "SLIDE_TOOLS=safe", "--", h.bin},
	}
	if len(cc) != 2 || !reflect.DeepEqual(cc[0].Args, wantCC[0]) || !reflect.DeepEqual(cc[1].Args, wantCC[1]) {
		t.Errorf("claude calls = %v, want %v", cc, wantCC)
	}

	// Codex.
	cx := h.callsTo("codex")
	wantCX := [][]string{
		{"mcp", "remove", "slide"},
		{"mcp", "add", "slide", "--env", "SLIDE_API_KEY=" + testToken, "--env", "SLIDE_TOOLS=safe", "--", h.bin},
	}
	if len(cx) != 2 || !reflect.DeepEqual(cx[0].Args, wantCX[0]) || !reflect.DeepEqual(cx[1].Args, wantCX[1]) {
		t.Errorf("codex calls = %v, want %v", cx, wantCX)
	}

	// VS Code: one --add-mcp with the server definition.
	vs := h.callsTo("code")
	if len(vs) != 1 || len(vs[0].Args) != 2 || vs[0].Args[0] != "--add-mcp" {
		t.Fatalf("code calls = %v", vs)
	}
	var def map[string]interface{}
	if err := json.Unmarshal([]byte(vs[0].Args[1]), &def); err != nil {
		t.Fatalf("--add-mcp argument is not JSON: %v", err)
	}
	wantDef := map[string]interface{}{
		"name": "slide", "command": h.bin, "args": []interface{}{},
		"env": map[string]interface{}{"SLIDE_API_KEY": testToken, "SLIDE_TOOLS": "safe"},
	}
	if !reflect.DeepEqual(def, wantDef) {
		t.Errorf("--add-mcp definition = %v, want %v", def, wantDef)
	}

	// Cursor: merged, every other key and server preserved in order.
	cursor := parseFile(t, cursorPath)
	servers := cursor["mcpServers"].(map[string]interface{})
	if servers["github"].(map[string]interface{})["env"].(map[string]interface{})["GITHUB_TOKEN"] != "ghp_other_secret" || servers["zeta"] == nil {
		t.Errorf("other Cursor servers were not preserved: %v", servers)
	}
	if cursor["theme"] != "dark" || cursor["zzz"] == nil {
		t.Errorf("other Cursor keys were not preserved: %v", cursor)
	}
	wantEntry := map[string]interface{}{
		"command": h.bin, "args": []interface{}{},
		"env": map[string]interface{}{"SLIDE_API_KEY": testToken, "SLIDE_TOOLS": "safe"},
	}
	if !reflect.DeepEqual(servers["slide"], wantEntry) {
		t.Errorf("cursor slide entry = %v, want %v", servers["slide"], wantEntry)
	}
	raw := h.read(".cursor/mcp.json")
	if !(strings.Index(raw, `"theme"`) < strings.Index(raw, `"mcpServers"`) &&
		strings.Index(raw, `"mcpServers"`) < strings.Index(raw, `"zzz"`) &&
		strings.Index(raw, `"github"`) < strings.Index(raw, `"zeta"`) &&
		strings.Index(raw, `"zeta"`) < strings.Index(raw, `"slide"`)) {
		t.Errorf("key order not preserved:\n%s", raw)
	}
	if runtime.GOOS != "windows" {
		if info, _ := os.Stat(cursorPath); info.Mode().Perm() != 0o600 {
			t.Errorf("cursor config mode = %v, want 0600", info.Mode().Perm())
		}
	}
	// Backup of the original, byte for byte, 0600.
	bk := backups(t, filepath.Dir(cursorPath))
	if len(bk) != 1 || !strings.HasSuffix(bk[0], ".slide-backup-20261203-101500") {
		t.Fatalf("backups = %v", bk)
	}
	if b, _ := os.ReadFile(bk[0]); string(b) != cursorExisting {
		t.Errorf("backup content differs from the original")
	}
	if runtime.GOOS != "windows" {
		if info, _ := os.Stat(bk[0]); info.Mode().Perm() != 0o600 {
			t.Errorf("backup mode = %v, want 0600", info.Mode().Perm())
		}
	}

	// Windsurf: created fresh, 0600, no backup needed.
	wsPath := filepath.Join(h.home, ".codeium", "windsurf", "mcp_config.json")
	ws := parseFile(t, wsPath)
	if !reflect.DeepEqual(ws["mcpServers"].(map[string]interface{})["slide"], wantEntry) {
		t.Errorf("windsurf entry = %v", ws)
	}
	if len(backups(t, filepath.Dir(wsPath))) != 0 {
		t.Errorf("a new file needs no backup")
	}

	// Claude Desktop: never written; the .mcpb path is explained.
	if _, err := os.Stat(filepath.Join(h.home, ".config", "Claude", "claude_desktop_config.json")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("setup must not write Claude Desktop's config (err=%v)", err)
	}
	out := h.output()
	for _, want := range []string{mcpbDownloadURL, "Settings -> Extensions", "Windsurf: restart Windsurf", "Are all my Slide boxes healthy?", "--doctor", "setup --remove", "Cursor: quit Cursor completely"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	if len(h.opened) != 0 {
		t.Errorf("--yes must not open a browser, opened %v", h.opened)
	}
	if len(h.checks) != 1 || h.checks[0] != testToken {
		t.Errorf("token should be validated exactly once, got %d checks", len(h.checks))
	}
}

func TestSetupRerunIsIdempotent(t *testing.T) {
	h := newSetupHarness(t, "", false)
	h.installAll()
	h.write(".cursor/mcp.json", cursorExisting)

	if code := h.run("--yes", "--api-key", testToken); code != 0 {
		t.Fatalf("first run exit %d\n%s", code, h.output())
	}
	first := h.read(".cursor/mcp.json")
	if code := h.run("--yes", "--api-key", testToken); code != 0 {
		t.Fatalf("second run exit %d\n%s", code, h.output())
	}
	if got := h.read(".cursor/mcp.json"); got != first {
		t.Errorf("re-run changed an already-correct file:\n%s\nvs\n%s", first, got)
	}
	if n := strings.Count(first, `"slide"`); n != 1 {
		t.Errorf("slide appears %d times", n)
	}
	if bk := backups(t, filepath.Join(h.home, ".cursor")); len(bk) != 1 {
		t.Errorf("an unchanged file must not get another backup: %v", bk)
	}
	if !strings.Contains(h.output(), "already set up in ~/.cursor/mcp.json") {
		t.Errorf("re-run should say Cursor is already set up:\n%s", h.output())
	}
	// CLI apps: remove-then-add on every run, so they never duplicate.
	if cc := h.callsTo("claude"); len(cc) != 2 || cc[0].Args[1] != "remove" || cc[1].Args[1] != "add" {
		t.Errorf("claude calls on re-run = %v", cc)
	}

	// Changing the mode replaces the entry (one backup more), still one slide.
	if code := h.run("--yes", "--api-key", testToken, "--tools", "read-only"); code != 0 {
		t.Fatalf("third run exit %d\n%s", code, h.output())
	}
	third := h.read(".cursor/mcp.json")
	if strings.Count(third, `"slide"`) != 1 || !strings.Contains(third, `"SLIDE_TOOLS": "read-only"`) {
		t.Errorf("mode change not applied cleanly:\n%s", third)
	}
	if bk := backups(t, filepath.Join(h.home, ".cursor")); len(bk) != 2 {
		t.Errorf("expected a second backup after a real change, got %v", bk)
	}
}

func TestSetupRemove(t *testing.T) {
	h := newSetupHarness(t, "", false)
	h.installAll()
	h.write(".cursor/mcp.json", cursorExisting)
	if code := h.run("--yes", "--api-key", testToken); code != 0 {
		t.Fatalf("setup exit %d\n%s", code, h.output())
	}
	vscodeRel := filepath.Join(".config", "Code", "User", "mcp.json")
	h.write(vscodeRel, `{"servers":{"other":{"command":"x"},"slide":{"command":"y"}},"inputs":[]}`)
	desktopRel := filepath.Join(".config", "Claude", "claude_desktop_config.json")
	h.write(desktopRel, `{"mcpServers":{"slide":{"command":"old"},"keep":{"command":"k"}},"globalShortcut":"x"}`)

	code := h.run("--remove", "--yes")
	if code != 0 {
		t.Fatalf("remove exit %d\n%s", code, h.output())
	}
	if cc := h.callsTo("claude"); len(cc) != 1 || !reflect.DeepEqual(cc[0].Args, []string{"mcp", "remove", "slide", "-s", "user"}) {
		t.Errorf("claude remove calls = %v", cc)
	}
	if cx := h.callsTo("codex"); len(cx) != 1 || !reflect.DeepEqual(cx[0].Args, []string{"mcp", "remove", "slide"}) {
		t.Errorf("codex remove calls = %v", cx)
	}
	cursor := parseFile(t, filepath.Join(h.home, ".cursor", "mcp.json"))
	servers := cursor["mcpServers"].(map[string]interface{})
	if _, ok := servers["slide"]; ok || servers["github"] == nil || servers["zeta"] == nil || cursor["theme"] != "dark" {
		t.Errorf("cursor after remove = %v", cursor)
	}
	ws := parseFile(t, filepath.Join(h.home, ".codeium", "windsurf", "mcp_config.json"))
	if _, ok := ws["mcpServers"].(map[string]interface{})["slide"]; ok {
		t.Errorf("windsurf still has slide: %v", ws)
	}
	vs := parseFile(t, filepath.Join(h.home, vscodeRel))
	if _, ok := vs["servers"].(map[string]interface{})["slide"]; ok || vs["servers"].(map[string]interface{})["other"] == nil || vs["inputs"] == nil {
		t.Errorf("vscode after remove = %v", vs)
	}
	desk := parseFile(t, filepath.Join(h.home, desktopRel))
	if _, ok := desk["mcpServers"].(map[string]interface{})["slide"]; ok || desk["mcpServers"].(map[string]interface{})["keep"] == nil || desk["globalShortcut"] != "x" {
		t.Errorf("claude desktop legacy entry not cleanly removed: %v", desk)
	}
	if !strings.Contains(h.output(), "Settings -> Extensions -> Slide Backup -> Uninstall") {
		t.Errorf("remove should explain how to uninstall the extension:\n%s", h.output())
	}

	// Removing again: nothing left, still success; "not found" from the CLIs is fine.
	h.runErr["claude mcp remove"] = errors.New("exit status 1")
	h.runOut["claude mcp remove"] = "No user-scoped MCP server found with name: slide"
	if code := h.run("--remove", "--yes"); code != 0 {
		t.Fatalf("second remove exit %d\n%s", code, h.output())
	}
	if !strings.Contains(h.output(), "Claude Code: Slide wasn't set up here") {
		t.Errorf("second remove should report nothing to remove:\n%s", h.output())
	}
}

func TestSetupDryRunWritesNothing(t *testing.T) {
	h := newSetupHarness(t, "", false)
	h.installAll()
	h.write(".cursor/mcp.json", cursorExisting)
	h.write(filepath.Join(".config", "Claude", "claude_desktop_config.json"), `{"mcpServers":{"slide":{"command":"old"}}}`)
	before := h.homeSnapshot()

	if code := h.run("--yes", "--dry-run", "--api-key", testToken); code != 0 {
		t.Fatalf("exit %d\n%s", code, h.output())
	}
	if len(h.calls) != 0 {
		t.Errorf("dry run ran commands: %v", h.calls)
	}
	if after := h.homeSnapshot(); !reflect.DeepEqual(before, after) {
		t.Errorf("dry run changed files")
	}
	h.assertNoToken(testToken)
	out := h.output()
	for _, want := range []string{"DRY RUN", "would run: claude mcp remove slide -s user", "SLIDE_API_KEY=" + maskToken(testToken), "would have added to ~/.codeium/windsurf/mcp_config.json", "nothing was changed"} {
		if !strings.Contains(out, want) {
			t.Errorf("dry-run output missing %q:\n%s", want, out)
		}
	}

	// --remove --dry-run is just as inert.
	if code := h.run("--remove", "--yes", "--dry-run"); code != 0 {
		t.Fatalf("remove dry-run exit %d\n%s", code, h.output())
	}
	if len(h.calls) != 0 {
		t.Errorf("remove dry run ran commands: %v", h.calls)
	}
	if after := h.homeSnapshot(); !reflect.DeepEqual(before, after) {
		t.Errorf("remove dry run changed files")
	}
}

func TestSetupNonInteractiveFailsFast(t *testing.T) {
	h := newSetupHarness(t, "", false)
	h.installAll()
	before := h.homeSnapshot()

	start := time.Now()
	code := h.run("--yes")
	if code != 1 || !strings.Contains(h.stderr.String(), "No Slide API token was given") || !strings.Contains(h.stderr.String(), "SLIDE_API_KEY") {
		t.Errorf("no token, no TTY: exit %d\n%s", code, h.output())
	}
	if code := h.run("--api-key", testToken); code != 1 || !strings.Contains(h.stderr.String(), "--yes") {
		t.Errorf("no TTY and no --yes/--hosts should fail fast: exit %d\n%s", code, h.output())
	}
	if time.Since(start) > 5*time.Second {
		t.Errorf("fail-fast took %v", time.Since(start))
	}
	if len(h.calls) != 0 || len(h.checks) != 0 || !reflect.DeepEqual(before, h.homeSnapshot()) {
		t.Errorf("fail-fast must not touch anything (calls=%v checks=%d)", h.calls, len(h.checks))
	}
	h.assertNoToken(testToken)
}

func TestSetupClaudeDesktopOnlyNeedsNoToken(t *testing.T) {
	h := newSetupHarness(t, "", false)
	h.mkdir(".config", "Claude")
	before := h.homeSnapshot()
	if code := h.run("--hosts", "claude-desktop", "--yes"); code != 0 {
		t.Fatalf("exit %d\n%s", code, h.output())
	}
	if len(h.checks) != 0 {
		t.Errorf("Claude Desktop alone must not ask for or check a token")
	}
	if !reflect.DeepEqual(before, h.homeSnapshot()) {
		t.Errorf("Claude Desktop setup must not write files")
	}
	if !strings.Contains(h.output(), mcpbDownloadURL) || !strings.Contains(h.output(), "Double-click") {
		t.Errorf("missing .mcpb instructions:\n%s", h.output())
	}
}

func TestSetupInteractiveFlow(t *testing.T) {
	const badToken = "tk_wrong_000000000000000000000000"
	// Apps: not all -> pick 1 and 3 (Claude Code, Claude Desktop is #3 below).
	// Token: bad, then good. Mode: 3 (full). Browser: yes.
	input := strings.Join([]string{"n", "1,3", badToken, "  " + testToken + "  ", "3", "y"}, "\n") + "\n"
	h := newSetupHarness(t, input, true)
	h.commands["claude"] = "/fake/bin/claude"
	h.mkdir(".cursor")
	h.mkdir(".config", "Claude")
	h.check = func(tok string) tokenCheck {
		if tok == badToken {
			return tokenCheck{Status: tokenRejected}
		}
		return tokenCheck{Status: tokenOK, CantSee: []string{"billing", "reports"}}
	}

	code := h.run()
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, h.output())
	}
	h.assertNoToken(testToken)
	h.assertNoToken(badToken)
	out := h.output()
	for _, want := range []string{
		"1. Claude Code", "2. Cursor", "3. Claude Desktop",
		"Slide didn't accept that token", "it can't see: billing, reports",
		"Got it: " + maskToken(testToken), "Permission level: full",
		"Opened the download in your browser",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	if !slices.Equal(h.checks, []string{badToken, testToken}) {
		t.Errorf("token checks = %d, want bad then good (trimmed)", len(h.checks))
	}
	cc := h.callsTo("claude")
	if len(cc) != 2 || !slices.Contains(cc[1].Args, "SLIDE_TOOLS=full") || !slices.Contains(cc[1].Args, "SLIDE_API_KEY="+testToken) {
		t.Errorf("claude add = %v", cc)
	}
	if _, err := os.Stat(filepath.Join(h.home, ".cursor", "mcp.json")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Cursor was not chosen and must not be written")
	}
	if !slices.Equal(h.opened, []string{mcpbDownloadURL}) {
		t.Errorf("opened = %v", h.opened)
	}
}

func TestSetupRejectedTokenStopsAfterThreeTries(t *testing.T) {
	input := "tk_bad_one_aaaaaaaaaaaa\ntk_bad_two_aaaaaaaaaaaa\ntk_bad_three_aaaaaaaaaa\n"
	h := newSetupHarness(t, input, true)
	h.commands["claude"] = "/fake/bin/claude"
	h.check = func(string) tokenCheck { return tokenCheck{Status: tokenRejected} }
	if code := h.run("--hosts", "claude-code"); code != 1 {
		t.Fatalf("exit %d, want 1\n%s", code, h.output())
	}
	if len(h.checks) != 3 || len(h.calls) != 0 {
		t.Errorf("checks=%d calls=%v", len(h.checks), h.calls)
	}
	if !strings.Contains(h.output(), "Setup stopped. Nothing was changed.") {
		t.Errorf("missing stop message:\n%s", h.output())
	}
	// Non-interactive: one rejection is final.
	h2 := newSetupHarness(t, "", false)
	h2.commands["claude"] = "/fake/bin/claude"
	h2.check = func(string) tokenCheck { return tokenCheck{Status: tokenRejected} }
	if code := h2.run("--hosts", "claude-code", "--api-key", testToken); code != 1 || len(h2.calls) != 0 {
		t.Errorf("non-interactive rejected token: exit %d calls %v", code, h2.calls)
	}
}

func TestSetupUnreachableNetworkContinues(t *testing.T) {
	h := newSetupHarness(t, "", false)
	h.mkdir(".cursor")
	h.check = func(string) tokenCheck { return tokenCheck{Status: tokenUnreachable} }
	if code := h.run("--yes", "--api-key", testToken); code != 0 {
		t.Fatalf("exit %d\n%s", code, h.output())
	}
	if !strings.Contains(h.output(), "couldn't reach Slide") {
		t.Errorf("missing network warning:\n%s", h.output())
	}
	if _, err := os.Stat(filepath.Join(h.home, ".cursor", "mcp.json")); err != nil {
		t.Errorf("Cursor should still be set up: %v", err)
	}
}

func TestSetupLeavesNonJSONConfigAlone(t *testing.T) {
	h := newSetupHarness(t, "", false)
	h.mkdir(".cursor")
	const jsonc = "{\n  // my servers\n  \"mcpServers\": {}\n}\n"
	p := h.write(".cursor/mcp.json", jsonc)
	code := h.run("--hosts", "cursor", "--api-key", testToken)
	if code != 1 {
		t.Fatalf("exit %d, want 1\n%s", code, h.output())
	}
	if b, _ := os.ReadFile(p); string(b) != jsonc {
		t.Errorf("non-JSON file was modified")
	}
	if len(backups(t, filepath.Dir(p))) != 0 {
		t.Errorf("no backup should be written when nothing changes")
	}
	out := h.output()
	if !strings.Contains(out, "I can't safely edit") || !strings.Contains(out, "<your Slide API token>") || !strings.Contains(out, h.bin) {
		t.Errorf("should explain the manual edit with a placeholder:\n%s", out)
	}
	h.assertNoToken(testToken)
}

func TestSetupCLIFailureIsReportedWithoutToken(t *testing.T) {
	h := newSetupHarness(t, "", false)
	h.commands["claude"] = "/fake/bin/claude"
	h.runErr["claude mcp add"] = errors.New("exit status 1")
	h.runOut["claude mcp add"] = "Error: invalid env value SLIDE_API_KEY=" + testToken + "\nmore detail"
	if code := h.run("--hosts", "claude-code", "--api-key", testToken); code != 1 {
		t.Fatalf("exit %d, want 1\n%s", code, h.output())
	}
	h.assertNoToken(testToken)
	if !strings.Contains(h.output(), "[token hidden]") || !strings.Contains(h.output(), "These apps weren't set up") {
		t.Errorf("failure should be reported with the token scrubbed:\n%s", h.output())
	}
}

func TestSetupMissingCLIHost(t *testing.T) {
	h := newSetupHarness(t, "", false)
	if code := h.run("--hosts", "codex", "--api-key", testToken); code != 1 {
		t.Fatalf("exit %d\n%s", code, h.output())
	}
	if !strings.Contains(h.output(), "couldn't find the `codex` command") {
		t.Errorf("missing friendly not-installed message:\n%s", h.output())
	}
}

func TestSetupNoAppsFound(t *testing.T) {
	h := newSetupHarness(t, "", true)
	if code := h.run(); code != 0 {
		t.Fatalf("exit %d\n%s", code, h.output())
	}
	if !strings.Contains(h.output(), "didn't find any supported AI apps") || !strings.Contains(h.output(), mcpbDownloadURL) {
		t.Errorf("output:\n%s", h.output())
	}
	if len(h.checks) != 0 {
		t.Errorf("no apps: don't ask for a token")
	}
}

func TestSetupWarnsAboutUnstableBinaryLocation(t *testing.T) {
	h := newSetupHarness(t, "n\n", true)
	h.mkdir(".cursor")
	dl := h.mkdir("Downloads")
	bin := filepath.Join(dl, "slide-mcp-server")
	if err := os.WriteFile(bin, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if code := h.run("--bin", bin, "--api-key", testToken); code != 1 {
		t.Fatalf("declining should stop: exit %d\n%s", code, h.output())
	}
	if !strings.Contains(h.output(), "running from your Downloads folder") {
		t.Errorf("missing Downloads warning:\n%s", h.output())
	}
	// --yes warns but carries on.
	if code := h.run("--bin", bin, "--api-key", testToken, "--yes"); code != 0 {
		t.Fatalf("--yes should continue: exit %d\n%s", code, h.output())
	}

	h.env.TempDirs = []string{filepath.Dir(h.bin)}
	if code := h.run("--api-key", testToken, "--yes"); code != 0 || !strings.Contains(h.output(), "temporary folder") {
		t.Errorf("temp-folder warning: exit %d\n%s", code, h.output())
	}
}

func TestSetupBinaryResolution(t *testing.T) {
	h := newSetupHarness(t, "", false)
	h.mkdir(".cursor")
	if code := h.run("--hosts", "cursor", "--api-key", testToken, "--bin", filepath.Join(h.home, "missing")); code != 1 || !strings.Contains(h.output(), "can't find") {
		t.Errorf("missing --bin: exit %d\n%s", code, h.output())
	}
	if runtime.GOOS != "windows" {
		noexec := filepath.Join(h.home, "noexec")
		os.WriteFile(noexec, []byte("x"), 0o644)
		if code := h.run("--hosts", "cursor", "--api-key", testToken, "--bin", noexec); code != 1 || !strings.Contains(h.output(), "chmod +x") {
			t.Errorf("non-executable --bin: exit %d\n%s", code, h.output())
		}
		// Default: this program, symlinks resolved, so the registration
		// survives the link being removed.
		link := filepath.Join(h.home, "link-to-bin")
		if err := os.Symlink(h.bin, link); err != nil {
			t.Fatal(err)
		}
		h.env.Executable = func() (string, error) { return link, nil }
		if code := h.run("--hosts", "cursor", "--api-key", testToken); code != 0 {
			t.Fatalf("exit %d\n%s", code, h.output())
		}
		real, _ := filepath.EvalSymlinks(h.bin)
		if !strings.Contains(h.read(".cursor/mcp.json"), real) {
			t.Errorf("registered command should be the resolved binary %s:\n%s", real, h.read(".cursor/mcp.json"))
		}
	}
	if !inVersionedStore("/opt/homebrew/Cellar/slide-mcp-server/5.2.0/bin/slide-mcp-server") || inVersionedStore("/usr/local/bin/slide-mcp-server") {
		t.Errorf("inVersionedStore misclassifies")
	}
}

func TestSetupFlags(t *testing.T) {
	h := newSetupHarness(t, "", false)
	if code := h.run("--help"); code != 0 || !strings.Contains(h.stdout.String(), "--hosts LIST") {
		t.Errorf("--help: exit %d\n%s", code, h.output())
	}
	if code := h.run("--hosts", "cursor,emacs"); code != 2 || !strings.Contains(h.stderr.String(), `unknown app "emacs"`) {
		t.Errorf("bad host: exit %d\n%s", code, h.output())
	}
	if code := h.run("--tools", "everything"); code != 2 {
		t.Errorf("bad tools: exit %d", code)
	}
	if code := h.run("extra"); code != 2 {
		t.Errorf("stray argument: exit %d", code)
	}
	if code := h.run("--base-url", "http://api.example.com"); code != 2 {
		t.Errorf("plain-HTTP base URL must be refused: exit %d", code)
	}

	got, err := parseHostList("Claude, VS-Code desktop,cursor,cursor")
	if err != nil || !slices.Equal(got, []string{hostClaudeCode, hostVSCode, hostClaudeDesktop, hostCursor}) {
		t.Errorf("parseHostList aliases = %v, %v", got, err)
	}
	if all, _ := parseHostList("all"); len(all) != len(setupHosts) {
		t.Errorf("all = %v", all)
	}

	env := map[string]string{"SLIDE_API_KEY": "  '" + testToken + "'\n", "SLIDE_TOOLS": "Reporting"}
	opts, err := parseSetupFlags(nil, func(k string) string { return env[k] })
	if err != nil || opts.APIKey != testToken || opts.TokenSource != "SLIDE_API_KEY" || opts.Tools != ToolsReadOnly || opts.ToolsExplicit {
		t.Errorf("env parsing = %+v, %v", opts, err)
	}
	opts, _ = parseSetupFlags([]string{"-y", "--api-key", "tk_flag_value_123456", "--tools", "full"}, func(k string) string { return env[k] })
	if !opts.Yes || opts.APIKey != "tk_flag_value_123456" || opts.TokenSource != "--api-key" || opts.Tools != ToolsFull || !opts.ToolsExplicit {
		t.Errorf("flag parsing = %+v", opts)
	}
}

func TestSetupCustomBaseURLIsRegistered(t *testing.T) {
	h := newSetupHarness(t, "", false)
	h.mkdir(".cursor")
	if code := h.run("--hosts", "cursor", "--api-key", testToken, "--base-url", "https://staging.example.com/"); code != 0 {
		t.Fatalf("exit %d\n%s", code, h.output())
	}
	if !strings.Contains(h.read(".cursor/mcp.json"), `"SLIDE_BASE_URL": "https://staging.example.com"`) {
		t.Errorf("custom base URL not registered:\n%s", h.read(".cursor/mcp.json"))
	}
}

func TestSetupInvocationParsing(t *testing.T) {
	cases := []struct {
		args []string
		want []string
		ok   bool
	}{
		{[]string{"setup"}, []string{}, true},
		{[]string{"setup", "--hosts", "cursor"}, []string{"--hosts", "cursor"}, true},
		{[]string{"--setup", "--yes"}, []string{"--yes"}, true},
		{[]string{"--api-key", "x", "-setup"}, []string{"--api-key", "x"}, true},
		{[]string{"--tool", "slide_help"}, nil, false},
		{[]string{"--", "--setup"}, nil, false},
		{[]string{"--tools", "safe", "setup"}, nil, false}, // only first position counts for the word
	}
	for _, c := range cases {
		got, ok := setupInvocation(c.args)
		if ok != c.ok || (ok && !slices.Equal(got, c.want)) {
			t.Errorf("setupInvocation(%q) = %q, %v; want %q, %v", c.args, got, ok, c.want, c.ok)
		}
	}
}

func TestSetupConfigLocations(t *testing.T) {
	cases := []struct {
		goos, appdata, xdg, want string
	}{
		{"darwin", "", "", filepath.Join("H", "Library", "Application Support", "Claude")},
		{"windows", filepath.Join("C", "Roaming"), "", filepath.Join("C", "Roaming", "Claude")},
		{"linux", "", "", filepath.Join("H", ".config", "Claude")},
		{"linux", "", filepath.Join("X", "cfg"), filepath.Join("X", "cfg", "Claude")},
	}
	for _, c := range cases {
		e := &setupEnv{GOOS: c.goos, Home: "H", Getenv: func(k string) string {
			switch k {
			case "APPDATA":
				return c.appdata
			case "XDG_CONFIG_HOME":
				return c.xdg
			}
			return ""
		}}
		if got := e.claudeDesktopDir(); got != c.want {
			t.Errorf("%s claudeDesktopDir = %s, want %s", c.goos, got, c.want)
		}
	}
	e := &setupEnv{GOOS: "darwin", Home: "H", Getenv: func(string) string { return "" }}
	if got, want := e.vscodeConfigPath(), filepath.Join("H", "Library", "Application Support", "Code", "User", "mcp.json"); got != want {
		t.Errorf("vscode path = %s", got)
	}
}

func TestSetupDetectsClaudeOutsidePATH(t *testing.T) {
	h := newSetupHarness(t, "", false)
	p := h.write(filepath.Join(".local", "bin", "claude"), "#!/bin/sh\n")
	os.Chmod(p, 0o755)
	if !h.env.detectHost(hostClaudeCode) {
		t.Errorf("claude in ~/.local/bin should be detected")
	}
	if h.env.detectHost(hostCodex) || h.env.detectHost(hostWindsurf) || h.env.detectHost(hostClaudeDesktop) {
		t.Errorf("nothing else is installed")
	}
}

// TestSetupRealCommandRunner drives the real exec path with fake `claude`
// and `codex` scripts that record their arguments.
func TestSetupRealCommandRunner(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell-script fakes")
	}
	h := newSetupHarness(t, "", false)
	fakeBin := t.TempDir()
	logFile := filepath.Join(t.TempDir(), "calls.log")
	for _, name := range []string{"claude", "codex"} {
		script := fmt.Sprintf("#!/bin/sh\nprintf '%%s' %s >> %q\nfor a in \"$@\"; do printf ' [%%s]' \"$a\" >> %q; done\necho >> %q\n", name, logFile, logFile, logFile)
		if err := os.WriteFile(filepath.Join(fakeBin, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", fakeBin)
	h.env.LookPath = exec.LookPath
	h.env.Run = runCommandCombined

	if code := runSetup([]string{"--hosts", "claude-code,codex", "--api-key", testToken, "--tools", "read-only"}, h.env); code != 0 {
		t.Fatalf("exit %d\n%s", code, h.output())
	}
	h.assertNoToken(testToken)
	b, _ := os.ReadFile(logFile)
	want := strings.Join([]string{
		"claude [mcp] [remove] [slide] [-s] [user]",
		"claude [mcp] [add] [--scope] [user] [slide] [-e] [SLIDE_API_KEY=" + testToken + "] [-e] [SLIDE_TOOLS=read-only] [--] [" + h.bin + "]",
		"codex [mcp] [remove] [slide]",
		"codex [mcp] [add] [slide] [--env] [SLIDE_API_KEY=" + testToken + "] [--env] [SLIDE_TOOLS=read-only] [--] [" + h.bin + "]",
	}, "\n") + "\n"
	if string(b) != want {
		t.Errorf("recorded calls:\n%s\nwant:\n%s", b, want)
	}
}

// --- token validation against a fake Slide API ------------------------------

func TestCheckTokenLive(t *testing.T) {
	var authOK atomic.Bool
	authOK.Store(true)
	status := map[string]int{}
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("token check sent %s %s; only GETs are allowed", r.Method, r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			authOK.Store(false)
		}
		mu.Lock()
		code := status[r.URL.Path]
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch code {
		case 0:
			fmt.Fprint(w, `{"data":[],"pagination":{}}`)
		case 401:
			w.WriteHeader(401)
			fmt.Fprint(w, `{"codes":["err_unauthorized"],"message":"unauthorized","details":[]}`)
		case 403:
			w.WriteHeader(403)
			fmt.Fprint(w, `{"codes":["err_insufficient_permissions"],"message":"forbidden","details":[]}`)
		default:
			w.WriteHeader(code)
		}
	}))
	defer srv.Close()
	useTestHTTPServer(t, srv)
	savedKey := apiKey

	ctx := context.Background()
	got := checkTokenLive(ctx, testToken, srv.URL)
	if got.Status != tokenOK || len(got.CantSee) != 0 || !authOK.Load() {
		t.Errorf("all-200 = %+v (auth ok %v)", got, authOK.Load())
	}
	if apiKey != savedKey {
		t.Errorf("checkTokenLive must restore the global token")
	}

	mu.Lock()
	status["/v1/billing/subscription"] = 403
	status["/v1/report"] = 401
	mu.Unlock()
	got = checkTokenLive(ctx, testToken, srv.URL)
	if got.Status != tokenOK || !slices.Equal(got.CantSee, []string{"reports", "billing"}) {
		t.Errorf("scoped token = %+v", got)
	}

	mu.Lock()
	for _, p := range doctorProbes {
		status[strings.SplitN(p.Endpoint, "?", 2)[0]] = 401
	}
	mu.Unlock()
	if got = checkTokenLive(ctx, testToken, srv.URL); got.Status != tokenRejected {
		t.Errorf("all-401 = %+v", got)
	}

	mu.Lock()
	for _, p := range doctorProbes {
		status[strings.SplitN(p.Endpoint, "?", 2)[0]] = 403
	}
	mu.Unlock()
	if got = checkTokenLive(ctx, testToken, srv.URL); got.Status != tokenNoAccess {
		t.Errorf("all-403 = %+v", got)
	}

	// Nothing listening: fails fast as unreachable after one probe.
	closed := httptest.NewServer(http.NotFoundHandler())
	url := closed.URL
	closed.Close()
	start := time.Now()
	if got = checkTokenLive(ctx, testToken, url); got.Status != tokenUnreachable {
		t.Errorf("closed port = %+v", got)
	}
	if time.Since(start) > 10*time.Second {
		t.Errorf("unreachable check took %v", time.Since(start))
	}
}

func TestMaskAndCleanToken(t *testing.T) {
	if got := maskToken(testToken); got != "tk_s...uv" {
		t.Errorf("maskToken = %q", got)
	}
	if maskToken("short") != "****" {
		t.Errorf("short tokens must be fully masked")
	}
	for in, want := range map[string]string{
		"  tk_abc \n": "tk_abc", `"tk_abc"`: "tk_abc", "'tk_abc'": "tk_abc", `"tk_abc`: `"tk_abc`,
	} {
		if got := cleanToken(in); got != want {
			t.Errorf("cleanToken(%q) = %q, want %q", in, got, want)
		}
	}
}

// --- JSON file helper --------------------------------------------------------

func TestJSONObjectRoundTripKeepsOrder(t *testing.T) {
	in := `{"b":1,"a":{"y":[1,2],"x":null},"c":"s"}`
	obj, err := parseJSONObject([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	obj.set("a", json.RawMessage(`2`))
	obj.set("d", json.RawMessage(`true`))
	obj.remove("b")
	got, _ := obj.compact()
	if string(got) != `{"a":2,"c":"s","d":true}` {
		t.Errorf("compact = %s", got)
	}
	for _, bad := range []string{`[]`, `{"a":1} {}`, `{"a":1,}`, "{\n// c\n}"} {
		if _, err := parseJSONObject([]byte(bad)); err == nil {
			t.Errorf("parseJSONObject(%q) should fail", bad)
		}
	}
	if obj, err := parseJSONObject([]byte("  \n")); err != nil || len(obj.keys) != 0 {
		t.Errorf("empty file should parse as {}: %v", err)
	}
}

func TestUpsertJSONServerEdgeCases(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	entry := map[string]string{"command": "/x"}

	// mcpServers: null is treated as empty.
	p := filepath.Join(dir, "null.json")
	os.WriteFile(p, []byte(`{"mcpServers":null,"k":1}`), 0o644)
	if _, err := upsertJSONServer(p, "mcpServers", "slide", entry, false, now); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); !strings.Contains(string(b), `"slide"`) || !strings.Contains(string(b), `"k": 1`) {
		t.Errorf("null container: %s", b)
	}

	// mcpServers of the wrong type is refused, file untouched.
	p = filepath.Join(dir, "wrong.json")
	os.WriteFile(p, []byte(`{"mcpServers":[1]}`), 0o644)
	if _, err := upsertJSONServer(p, "mcpServers", "slide", entry, false, now); !errors.Is(err, errConfigNotJSON) {
		t.Errorf("wrong container type err = %v", err)
	}
	if b, _ := os.ReadFile(p); string(b) != `{"mcpServers":[1]}` {
		t.Errorf("refused file was modified: %s", b)
	}

	// A missing directory is created; a symlinked file is edited at its target.
	p = filepath.Join(dir, "new", "sub", "mcp.json")
	res, err := upsertJSONServer(p, "mcpServers", "slide", entry, false, now)
	if err != nil || !res.Created || res.Backup != "" {
		t.Fatalf("create: %+v %v", res, err)
	}
	if runtime.GOOS != "windows" {
		target := filepath.Join(dir, "dotfiles", "mcp.json")
		os.MkdirAll(filepath.Dir(target), 0o755)
		os.WriteFile(target, []byte(`{"mcpServers":{"o":{}}}`), 0o644)
		link := filepath.Join(dir, "link.json")
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		if _, err := upsertJSONServer(link, "mcpServers", "slide", entry, false, now); err != nil {
			t.Fatal(err)
		}
		if fi, _ := os.Lstat(link); fi.Mode()&os.ModeSymlink == 0 {
			t.Errorf("symlink was replaced by a regular file")
		}
		if b, _ := os.ReadFile(target); !strings.Contains(string(b), `"slide"`) || !strings.Contains(string(b), `"o"`) {
			t.Errorf("symlink target not updated: %s", b)
		}
	}

	// Two backups in the same second get distinct names.
	p = filepath.Join(dir, "twice.json")
	os.WriteFile(p, []byte(`{}`), 0o644)
	r1, _ := upsertJSONServer(p, "mcpServers", "slide", map[string]string{"command": "/1"}, false, now)
	r2, _ := upsertJSONServer(p, "mcpServers", "slide", map[string]string{"command": "/2"}, false, now)
	if r1.Backup == "" || r2.Backup == "" || r1.Backup == r2.Backup {
		t.Errorf("backups %q and %q should be distinct", r1.Backup, r2.Backup)
	}
	// No temp files left behind.
	left, _ := filepath.Glob(filepath.Join(dir, ".*.tmp-*"))
	if len(left) != 0 {
		t.Errorf("temp files left: %v", left)
	}
}
