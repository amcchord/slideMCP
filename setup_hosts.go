package main

// The AI apps `slide-mcp-server setup` knows how to connect, how it finds
// them, and how it adds or removes the `slide` server in each one.
//
//   claude-code     `claude mcp add --scope user ...` (CLI)
//   codex           `codex mcp add ...` (CLI; Codex app, CLI and IDE share it)
//   cursor          ~/.cursor/mcp.json                       mcpServers.slide
//   vscode          `code --add-mcp {...}` (CLI); removal edits the user mcp.json
//   windsurf        ~/.codeium/windsurf/mcp_config.json      mcpServers.slide
//   claude-desktop  never written: the one-click .mcpb extension is the way
//                   in, and a manual entry would duplicate it.

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// setupServerName is the MCP server name registered in every app.
const setupServerName = "slide"

// mcpbDownloadURL is the stable "latest release" download of the Claude
// Desktop extension bundle.
const mcpbDownloadURL = "https://github.com/amcchord/slideMCP/releases/latest/download/slide-mcp-server.mcpb"

const (
	hostClaudeCode    = "claude-code"
	hostCodex         = "codex"
	hostCursor        = "cursor"
	hostVSCode        = "vscode"
	hostWindsurf      = "windsurf"
	hostClaudeDesktop = "claude-desktop"
)

// setupHost describes one supported app.
type setupHost struct {
	ID   string
	Name string
	// NextStep tells the user how to make the app pick up the change.
	NextStep string
}

// setupHosts is every supported app, in the order they are listed.
var setupHosts = []setupHost{
	{hostClaudeCode, "Claude Code", "Claude Code: start a new session (type `claude` in a terminal)."},
	{hostCodex, "Codex", "Codex: start a new session (run `codex`, or reopen the Codex app)."},
	{hostCursor, "Cursor", "Cursor: quit Cursor completely and open it again."},
	{hostVSCode, "VS Code", "VS Code: reload the window, open Chat in Agent mode, and allow the `slide` server to start if asked."},
	{hostWindsurf, "Windsurf", "Windsurf: restart Windsurf (or press refresh in Cascade's MCP servers panel)."},
	{hostClaudeDesktop, "Claude Desktop", ""},
}

func setupHostByID(id string) (setupHost, bool) {
	for _, h := range setupHosts {
		if h.ID == id {
			return h, true
		}
	}
	return setupHost{}, false
}

func setupHostIDs() []string {
	ids := make([]string, len(setupHosts))
	for i, h := range setupHosts {
		ids[i] = h.ID
	}
	return ids
}

// parseHostList parses --hosts. Accepts commas and/or spaces, any case, and
// a few natural aliases ("claude", "vs-code", "desktop", "all").
func parseHostList(s string) ([]string, error) {
	aliases := map[string]string{
		"claude": hostClaudeCode, "claudecode": hostClaudeCode, "claude_code": hostClaudeCode,
		"code": hostVSCode, "vs-code": hostVSCode, "vs_code": hostVSCode,
		"desktop": hostClaudeDesktop, "claudedesktop": hostClaudeDesktop, "claude_desktop": hostClaudeDesktop,
	}
	var out []string
	seen := map[string]bool{}
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' || r == ';' }) {
		id := strings.ToLower(strings.TrimSpace(f))
		if id == "all" {
			for _, h := range setupHosts {
				if !seen[h.ID] {
					seen[h.ID] = true
					out = append(out, h.ID)
				}
			}
			continue
		}
		if a, ok := aliases[id]; ok {
			id = a
		}
		if _, ok := setupHostByID(id); !ok {
			return nil, fmt.Errorf("unknown app %q in --hosts (choose from: %s)", f, strings.Join(setupHostIDs(), ", "))
		}
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("--hosts is empty (choose from: %s)", strings.Join(setupHostIDs(), ", "))
	}
	return out, nil
}

// --- per-OS config locations --------------------------------------------

// configHome is the per-user application-config directory: %APPDATA% on
// Windows, ~/Library/Application Support on macOS, $XDG_CONFIG_HOME or
// ~/.config elsewhere.
func (e *setupEnv) configHome() string {
	switch e.GOOS {
	case "windows":
		if v := e.Getenv("APPDATA"); v != "" {
			return v
		}
		return filepath.Join(e.Home, "AppData", "Roaming")
	case "darwin":
		return filepath.Join(e.Home, "Library", "Application Support")
	}
	if v := e.Getenv("XDG_CONFIG_HOME"); v != "" {
		return v
	}
	return filepath.Join(e.Home, ".config")
}

func (e *setupEnv) cursorConfigPath() string {
	return filepath.Join(e.Home, ".cursor", "mcp.json")
}

func (e *setupEnv) windsurfDir() string {
	return filepath.Join(e.Home, ".codeium", "windsurf")
}

func (e *setupEnv) windsurfConfigPath() string {
	return filepath.Join(e.windsurfDir(), "mcp_config.json")
}

func (e *setupEnv) claudeDesktopDir() string {
	return filepath.Join(e.configHome(), "Claude")
}

func (e *setupEnv) claudeDesktopConfigPath() string {
	return filepath.Join(e.claudeDesktopDir(), "claude_desktop_config.json")
}

func (e *setupEnv) vscodeConfigPath() string {
	return filepath.Join(e.configHome(), "Code", "User", "mcp.json")
}

// displayPath shortens paths under the home directory to ~/... for output.
func (e *setupEnv) displayPath(p string) string {
	if e.Home == "" {
		return p
	}
	homes := []string{e.Home}
	if r, err := filepath.EvalSymlinks(e.Home); err == nil && r != e.Home {
		homes = append(homes, r)
	}
	for _, h := range homes {
		if rel, err := filepath.Rel(h, p); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
			return filepath.Join("~", rel)
		}
	}
	return p
}

// --- detection -------------------------------------------------------------

// findCommand locates an app's command-line tool: PATH first, then the
// per-user install locations the app's own installer uses (Claude Code's
// native installer puts `claude` in ~/.local/bin, which is not always on
// the PATH a fresh shell or an installer script sees).
func (e *setupEnv) findCommand(name string) (string, bool) {
	if p, err := e.LookPath(name); err == nil {
		return p, true
	}
	var extra []string
	if name == "claude" && e.GOOS != "windows" {
		extra = []string{
			filepath.Join(e.Home, ".local", "bin", "claude"),
			filepath.Join(e.Home, ".claude", "local", "claude"),
		}
	}
	for _, p := range extra {
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return p, true
		}
	}
	return "", false
}

func dirExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

// detectHost reports whether the app looks installed for this user.
func (e *setupEnv) detectHost(id string) bool {
	switch id {
	case hostClaudeCode:
		_, ok := e.findCommand("claude")
		return ok
	case hostCodex:
		_, ok := e.findCommand("codex")
		return ok
	case hostCursor:
		if dirExists(filepath.Join(e.Home, ".cursor")) {
			return true
		}
		_, ok := e.findCommand("cursor")
		return ok
	case hostVSCode:
		_, ok := e.findCommand("code")
		return ok
	case hostWindsurf:
		return dirExists(e.windsurfDir())
	case hostClaudeDesktop:
		return dirExists(e.claudeDesktopDir())
	}
	return false
}

// detectHosts returns the IDs of every app found, in display order.
func (e *setupEnv) detectHosts() []string {
	var found []string
	for _, h := range setupHosts {
		if e.detectHost(h.ID) {
			found = append(found, h.ID)
		}
	}
	return found
}

// --- the server entry ------------------------------------------------------

// serverRegistration is what gets registered: the absolute binary path and
// its environment. Env is ordered so CLI arguments are stable.
type serverRegistration struct {
	Command string
	Env     []envPair
}

type envPair struct{ Key, Value string }

func (r serverRegistration) envMap() map[string]string {
	m := make(map[string]string, len(r.Env))
	for _, p := range r.Env {
		m[p.Key] = p.Value
	}
	return m
}

// stdioEntry is the mcpServers.<name> object Cursor and Windsurf read.
type stdioEntry struct {
	Command string            `json:"command"`
	Args    []string          `json:"args"`
	Env     map[string]string `json:"env"`
}

func (r serverRegistration) stdioEntry() stdioEntry {
	return stdioEntry{Command: r.Command, Args: []string{}, Env: r.envMap()}
}

// --- outcomes ----------------------------------------------------------------

type hostStatus int

const (
	hostDone      hostStatus = iota // registered / removed
	hostUnchanged                   // already exactly right / nothing to remove
	hostPlanned                     // dry run: would change
	hostFailed
)

type hostOutcome struct {
	Host   setupHost
	Status hostStatus
	Detail string // one line, plain English, never contains the token
	Fix    string // optional follow-up the user must do by hand
}

// commandFailure turns a failed CLI run into one readable line. The
// command's output is included (it usually says what went wrong) with the
// token removed and its length bounded.
func commandFailure(tool string, out string, err error, token string) string {
	msg := strings.TrimSpace(redactToken(out, token))
	if msg == "" && err != nil {
		msg = redactToken(err.Error(), token)
	}
	if i := strings.IndexByte(msg, '\n'); i >= 0 {
		rest := strings.TrimSpace(msg[i+1:])
		msg = strings.TrimSpace(msg[:i])
		if rest != "" {
			msg += " ..."
		}
	}
	if len(msg) > 300 {
		msg = msg[:300] + "..."
	}
	return fmt.Sprintf("`%s` reported an error: %s", tool, msg)
}

// redactToken removes every occurrence of token from s.
func redactToken(s, token string) string {
	if token == "" {
		return s
	}
	return strings.ReplaceAll(s, token, "[token hidden]")
}

// notFoundOutput recognises "there was nothing to remove" answers from the
// app CLIs' remove commands.
func notFoundOutput(out string) bool {
	s := strings.ToLower(out)
	return strings.Contains(s, "not found") || strings.Contains(s, "does not exist") ||
		strings.Contains(s, "no such") || (strings.Contains(s, "no ") && strings.Contains(s, " found"))
}

// --- registration --------------------------------------------------------

// cliArgs returns the CLI invocations that register reg with a CLI-based
// app: an optional remove (whose failure is ignored, it only makes re-runs
// replace the old entry) and the add.
func cliRegisterArgs(id string, reg serverRegistration) (remove []string, add []string) {
	switch id {
	case hostClaudeCode:
		remove = []string{"mcp", "remove", setupServerName, "-s", "user"}
		add = []string{"mcp", "add", "--scope", "user", setupServerName}
		for _, p := range reg.Env {
			add = append(add, "-e", p.Key+"="+p.Value)
		}
		add = append(add, "--", reg.Command)
	case hostCodex:
		remove = []string{"mcp", "remove", setupServerName}
		add = []string{"mcp", "add", setupServerName}
		for _, p := range reg.Env {
			add = append(add, "--env", p.Key+"="+p.Value)
		}
		add = append(add, "--", reg.Command)
	case hostVSCode:
		def := struct {
			Name    string            `json:"name"`
			Command string            `json:"command"`
			Args    []string          `json:"args"`
			Env     map[string]string `json:"env"`
		}{setupServerName, reg.Command, []string{}, reg.envMap()}
		b, _ := json.Marshal(def)
		add = []string{"--add-mcp", string(b)}
	}
	return remove, add
}

func cliCommandName(id string) string {
	switch id {
	case hostClaudeCode:
		return "claude"
	case hostCodex:
		return "codex"
	case hostVSCode:
		return "code"
	}
	return ""
}

// registerHost adds (or replaces) the slide server in one app.
func (w *wizard) registerHost(h setupHost, reg serverRegistration) hostOutcome {
	token := w.token
	switch h.ID {
	case hostClaudeCode, hostCodex, hostVSCode:
		name := cliCommandName(h.ID)
		bin, ok := w.env.findCommand(name)
		if !ok {
			return hostOutcome{Host: h, Status: hostFailed,
				Detail: fmt.Sprintf("%s doesn't seem to be installed here (couldn't find the `%s` command).", h.Name, name),
				Fix:    fmt.Sprintf("Install %s, then run `slide-mcp-server setup --hosts %s` again.", h.Name, h.ID)}
		}
		remove, add := cliRegisterArgs(h.ID, reg)
		if w.opts.DryRun {
			detail := "would run: " + shellQuoteArgs(append([]string{name}, w.maskArgs(add)...))
			if remove != nil {
				detail = "would run: " + shellQuoteArgs(append([]string{name}, remove...)) + " (to replace any older entry), then " +
					shellQuoteArgs(append([]string{name}, w.maskArgs(add)...))
			}
			return hostOutcome{Host: h, Status: hostPlanned, Detail: detail}
		}
		if remove != nil {
			_, _ = w.env.Run(bin, remove...)
		}
		if out, err := w.env.Run(bin, add...); err != nil {
			return hostOutcome{Host: h, Status: hostFailed, Detail: commandFailure(name+" "+strings.Join(add[:2], " "), out, err, token)}
		}
		switch h.ID {
		case hostClaudeCode:
			return hostOutcome{Host: h, Status: hostDone, Detail: "added for your user account (all projects)."}
		case hostCodex:
			return hostOutcome{Host: h, Status: hostDone, Detail: "added (shared by the Codex app, CLI and IDE extension)."}
		default:
			return hostOutcome{Host: h, Status: hostDone, Detail: "added to your VS Code user settings."}
		}

	case hostCursor, hostWindsurf:
		path := w.env.cursorConfigPath()
		if h.ID == hostWindsurf {
			path = w.env.windsurfConfigPath()
		}
		res, err := upsertJSONServer(path, "mcpServers", setupServerName, reg.stdioEntry(), w.opts.DryRun, w.env.Now())
		if err != nil {
			return w.jsonFailure(h, path, err)
		}
		return w.jsonOutcome(h, res, "added to", "already set up in")
	}
	return hostOutcome{Host: h, Status: hostFailed, Detail: "not supported."}
}

// removeHost deletes the slide server from one app.
func (w *wizard) removeHost(h setupHost) hostOutcome {
	switch h.ID {
	case hostClaudeCode, hostCodex:
		name := cliCommandName(h.ID)
		bin, ok := w.env.findCommand(name)
		if !ok {
			return hostOutcome{Host: h, Status: hostUnchanged, Detail: fmt.Sprintf("not installed here (no `%s` command), nothing to remove.", name)}
		}
		remove, _ := cliRegisterArgs(h.ID, serverRegistration{})
		if w.opts.DryRun {
			return hostOutcome{Host: h, Status: hostPlanned, Detail: "would run: " + shellQuoteArgs(append([]string{name}, remove...))}
		}
		out, err := w.env.Run(bin, remove...)
		if err != nil {
			if notFoundOutput(out) {
				return hostOutcome{Host: h, Status: hostUnchanged, Detail: "Slide wasn't set up here, nothing to remove."}
			}
			return hostOutcome{Host: h, Status: hostFailed, Detail: commandFailure(name+" mcp remove", out, err, "")}
		}
		return hostOutcome{Host: h, Status: hostDone, Detail: "removed."}

	case hostCursor, hostWindsurf, hostVSCode:
		path, container := w.env.cursorConfigPath(), "mcpServers"
		switch h.ID {
		case hostWindsurf:
			path = w.env.windsurfConfigPath()
		case hostVSCode:
			path, container = w.env.vscodeConfigPath(), "servers"
		}
		res, err := removeJSONServer(path, container, setupServerName, w.opts.DryRun, w.env.Now())
		if err != nil {
			return w.jsonFailure(h, path, err)
		}
		if !res.Changed {
			return hostOutcome{Host: h, Status: hostUnchanged, Detail: "Slide wasn't set up here, nothing to remove."}
		}
		return w.jsonOutcome(h, res, "removed from", "")

	case hostClaudeDesktop:
		out := hostOutcome{Host: h, Status: hostUnchanged,
			Detail: "the Slide Backup extension is managed inside Claude Desktop.",
			Fix:    "To remove it: Claude Desktop -> Settings -> Extensions -> Slide Backup -> Uninstall."}
		path := w.env.claudeDesktopConfigPath()
		if !hasJSONServer(path, "mcpServers", setupServerName) {
			return out
		}
		// An older install script wrote a manual entry; removing it is
		// the undo for that.
		res, err := removeJSONServer(path, "mcpServers", setupServerName, w.opts.DryRun, w.env.Now())
		if err != nil {
			return w.jsonFailure(h, path, err)
		}
		o := w.jsonOutcome(h, res, "removed the older manual `slide` entry from", "")
		o.Fix = out.Fix
		return o
	}
	return hostOutcome{Host: h, Status: hostFailed, Detail: "not supported."}
}

func (w *wizard) jsonOutcome(h setupHost, res jsonEditResult, verb, unchangedVerb string) hostOutcome {
	p := w.env.displayPath(res.Path)
	if !res.Changed {
		return hostOutcome{Host: h, Status: hostUnchanged, Detail: fmt.Sprintf("%s %s (nothing to change).", unchangedVerb, p)}
	}
	detail := fmt.Sprintf("%s %s", verb, p)
	saved := "is saved"
	if w.opts.DryRun {
		detail, saved = "would have "+detail, "would be saved"
	}
	if res.Backup != "" {
		detail += fmt.Sprintf(" (your previous file %s as %s)", saved, filepath.Base(res.Backup))
	}
	detail += "."
	if w.opts.DryRun {
		return hostOutcome{Host: h, Status: hostPlanned, Detail: detail}
	}
	return hostOutcome{Host: h, Status: hostDone, Detail: detail}
}

func (w *wizard) jsonFailure(h setupHost, path string, err error) hostOutcome {
	p := w.env.displayPath(path)
	if errors.Is(err, errConfigNotJSON) {
		fix := fmt.Sprintf("Open %s and add this inside \"mcpServers\" (use your token):\n%s", p, w.manualSnippet())
		if h.ID == hostVSCode {
			fix = "In VS Code, run the command \"MCP: List Servers\", pick `slide` and remove it."
		}
		return hostOutcome{Host: h, Status: hostFailed,
			Detail: fmt.Sprintf("%s has comments or other content I can't safely edit, so I left it alone.", p),
			Fix:    fix}
	}
	return hostOutcome{Host: h, Status: hostFailed, Detail: fmt.Sprintf("couldn't update %s: %v", p, err)}
}

// manualSnippet is the entry to paste by hand, with a placeholder instead
// of the token.
func (w *wizard) manualSnippet() string {
	reg := w.registration()
	env := reg.envMap()
	env["SLIDE_API_KEY"] = "<your Slide API token>"
	var buf strings.Builder
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("    ", "  ")
	_ = enc.Encode(map[string]interface{}{
		setupServerName: stdioEntry{Command: reg.Command, Args: []string{}, Env: env},
	})
	return "    " + strings.TrimRight(buf.String(), "\n")
}

// maskArgs hides the token inside CLI arguments for display.
func (w *wizard) maskArgs(args []string) []string {
	out := make([]string, len(args))
	for i, a := range args {
		if w.token != "" {
			a = strings.ReplaceAll(a, w.token, maskToken(w.token))
		}
		out[i] = a
	}
	return out
}

// shellQuoteArgs renders a command line for display.
func shellQuoteArgs(args []string) string {
	out := make([]string, len(args))
	for i, a := range args {
		if a != "" && !strings.ContainsAny(a, " \t\"'{}$\\*?;&|<>()`") {
			out[i] = a
			continue
		}
		out[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
	}
	return strings.Join(out, " ")
}
