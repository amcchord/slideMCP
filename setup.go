package main

// `slide-mcp-server setup`: the interactive wizard that connects Slide to
// the AI apps on this computer (Claude Code, Codex, Cursor, VS Code,
// Windsurf) and points Claude Desktop users at the one-click .mcpb
// extension, which stays the headline install for Claude Desktop.
//
// Interface (kept stable for install.sh / install.ps1, which run
// `"$BIN" setup [args]` with stdin attached to the terminal):
//
//	slide-mcp-server setup [--api-key TOKEN] [--tools read-only|safe|full]
//	                       [--hosts LIST] [--yes] [--dry-run] [--bin PATH]
//	                       [--remove] [--base-url URL]
//	slide-mcp-server --setup ...   (alias)
//
// Exit codes: 0 done (or nothing to do), 1 something failed or the user
// stopped, 2 bad command-line arguments.
//
// The token is never printed: output shows only a masked form, and any
// text from an app's CLI is scrubbed before it is shown.

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/term"
)

const defaultSlideBaseURL = "https://api.slide.tech"

// setupOptions are the parsed `setup` flags.
type setupOptions struct {
	APIKey        string
	TokenSource   string // "--api-key" or "SLIDE_API_KEY" when APIKey came from outside
	Tools         string
	ToolsExplicit bool
	Hosts         []string
	HostsSet      bool
	Yes           bool
	DryRun        bool
	Bin           string
	Remove        bool
	BaseURL       string
}

// setupEnv is everything the wizard touches outside its own memory, so
// tests can run it against a temp home, fake app CLIs and a fake Slide API.
type setupEnv struct {
	Stdin       io.Reader
	Stdout      io.Writer
	Stderr      io.Writer
	Interactive bool // stdin is a terminal a person can type into
	PauseAtEnd  bool // started by double-click: wait for Enter before the window closes
	ReadSecret  func() (string, error)
	Getenv      func(string) string
	GOOS        string
	Home        string
	TempDirs    []string
	LookPath    func(string) (string, error)
	Run         func(name string, args ...string) (string, error)
	OpenURL     func(string) error
	CheckToken  func(ctx context.Context, token, baseURL string) tokenCheck
	Executable  func() (string, error)
	Now         func() time.Time
}

// wizard holds one run's state.
type wizard struct {
	env     *setupEnv
	opts    setupOptions
	out     io.Writer
	token   string
	tools   string
	bin     string
	baseURL string
}

// --- entry points ------------------------------------------------------------

// setupInvocation reports whether the command line asks for the setup
// wizard (`setup` as the first argument, or --setup anywhere) and returns
// the remaining arguments for it.
func setupInvocation(args []string) ([]string, bool) {
	if len(args) > 0 && args[0] == "setup" {
		return args[1:], true
	}
	for i, a := range args {
		if a == "--" {
			break
		}
		if a != "--setup" && a != "-setup" {
			continue
		}
		if i > 0 && globalFlagTakesValue(args[i-1]) {
			continue // e.g. --args --setup: a value, not the flag
		}
		rest := append(append([]string{}, args[:i]...), args[i+1:]...)
		return rest, true
	}
	return nil, false
}

// globalFlagTakesValue reports whether arg is a main-command flag that
// consumes the next argument as its value.
func globalFlagTakesValue(arg string) bool {
	if !strings.HasPrefix(arg, "-") || strings.Contains(arg, "=") {
		return false
	}
	f := flag.CommandLine.Lookup(strings.TrimLeft(arg, "-"))
	if f == nil {
		return false
	}
	if bf, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && bf.IsBoolFlag() {
		return false
	}
	return true
}

// runSetupCommand runs the wizard against the real machine.
func runSetupCommand(args []string, pauseAtEnd bool) int {
	env := realSetupEnv()
	env.PauseAtEnd = pauseAtEnd && env.Interactive
	if env.Interactive {
		// Hidden token input turns terminal echo off; put it back if the
		// user presses Ctrl-C half way through.
		fd := int(os.Stdin.Fd())
		if state, err := term.GetState(fd); err == nil {
			sigs := make(chan os.Signal, 1)
			signal.Notify(sigs, os.Interrupt)
			defer signal.Stop(sigs)
			go func() {
				if _, ok := <-sigs; ok {
					_ = term.Restore(fd, state)
					fmt.Fprintln(os.Stderr, "\n\nSetup cancelled.")
					os.Exit(130)
				}
			}()
		}
	}
	return runSetup(args, env)
}

func realSetupEnv() *setupEnv {
	home, _ := os.UserHomeDir()
	stdinFD := int(os.Stdin.Fd())
	temps := []string{os.TempDir()}
	if runtime.GOOS != "windows" {
		temps = append(temps, "/tmp", "/private/tmp", "/var/tmp", "/var/folders", "/private/var/folders")
	}
	return &setupEnv{
		Stdin:       os.Stdin,
		Stdout:      os.Stdout,
		Stderr:      os.Stderr,
		Interactive: term.IsTerminal(stdinFD),
		ReadSecret: func() (string, error) {
			b, err := term.ReadPassword(stdinFD)
			return string(b), err
		},
		Getenv:     os.Getenv,
		GOOS:       runtime.GOOS,
		Home:       home,
		TempDirs:   temps,
		LookPath:   exec.LookPath,
		Run:        runCommandCombined,
		OpenURL:    openInBrowser,
		CheckToken: checkTokenLive,
		Executable: os.Executable,
		Now:        time.Now,
	}
}

// runCommandCombined runs an app's CLI with no stdin and returns its
// combined output.
func runCommandCombined(name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func openInBrowser(url string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

// runSetup parses args and runs the add or remove flow.
func runSetup(args []string, env *setupEnv) int {
	opts, err := parseSetupFlags(args, env.Getenv)
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprint(env.Stdout, setupUsage)
		return 0
	}
	if err != nil {
		fmt.Fprintf(env.Stderr, "setup: %v\n\nRun `slide-mcp-server setup --help` to see the options.\n", err)
		return 2
	}
	w := &wizard{env: env, opts: opts, out: env.Stdout, token: opts.APIKey, tools: opts.Tools, baseURL: opts.BaseURL}
	var code int
	if opts.Remove {
		code = w.runRemove()
	} else {
		code = w.runAdd()
	}
	if env.PauseAtEnd {
		fmt.Fprint(w.out, "\nPress Enter to close this window.")
		_, _ = w.readLine()
	}
	return code
}

const setupUsage = `slide-mcp-server setup: connect Slide to the AI apps on this computer.

Usage:
  slide-mcp-server setup [options]

Run it with no options and it walks you through everything: it finds your
apps, asks for your Slide API token (create one at https://console.slide.tech
under My Settings -> API Tokens), checks the token, and adds Slide to each app.

Options:
  --api-key TOKEN   Your Slide API token (or set SLIDE_API_KEY). If neither is
                    given, setup asks for it with hidden input.
  --tools MODE      What the AI may do: read-only, safe (default) or full.
  --hosts LIST      Which apps, comma separated: claude-code, codex, cursor,
                    vscode, windsurf, claude-desktop (or all). Default: the
                    apps found on this computer.
  --yes, -y         Don't ask questions; accept the defaults. Without --hosts
                    this means every app found.
  --dry-run         Show what would change, and change nothing.
  --bin PATH        The slide-mcp-server program the apps should start.
                    Default: this program.
  --remove          Remove Slide from the chosen apps instead.
  --base-url URL    Slide API address (default https://api.slide.tech).
  --help            Show this help.

Claude Desktop uses the one-click Slide Backup extension instead
(` + mcpbDownloadURL + `);
setup shows you how to install it and never edits Claude Desktop's settings.

Examples:
  slide-mcp-server setup
  slide-mcp-server setup --hosts cursor,claude-code
  SLIDE_API_KEY=tk_... slide-mcp-server setup --yes
  slide-mcp-server setup --remove
`

func parseSetupFlags(args []string, getenv func(string) string) (setupOptions, error) {
	fs := flag.NewFlagSet("setup", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	apiKeyFlag := fs.String("api-key", "", "")
	tools := fs.String("tools", "", "")
	hosts := fs.String("hosts", "", "")
	var yes bool
	fs.BoolVar(&yes, "yes", false, "")
	fs.BoolVar(&yes, "y", false, "")
	dryRun := fs.Bool("dry-run", false, "")
	bin := fs.String("bin", "", "")
	remove := fs.Bool("remove", false, "")
	baseURL := fs.String("base-url", "", "")
	if err := fs.Parse(args); err != nil {
		return setupOptions{}, err
	}
	if fs.NArg() > 0 {
		return setupOptions{}, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}

	opts := setupOptions{Yes: yes, DryRun: *dryRun, Bin: strings.TrimSpace(*bin), Remove: *remove}

	opts.APIKey = resolveAPIKey(*apiKeyFlag, getenv("SLIDE_API_KEY"))
	switch {
	case strings.TrimSpace(*apiKeyFlag) != "":
		opts.TokenSource = "--api-key"
	case opts.APIKey != "":
		opts.TokenSource = "SLIDE_API_KEY"
	}
	opts.APIKey = cleanToken(opts.APIKey)

	opts.Tools = ToolsSafe
	if t := strings.TrimSpace(*tools); t != "" {
		mode, err := normalizeToolsMode(t)
		if err != nil {
			return opts, err
		}
		opts.Tools, opts.ToolsExplicit = mode, true
	} else if t := strings.TrimSpace(getenv("SLIDE_TOOLS")); t != "" {
		if mode, err := normalizeToolsMode(t); err == nil {
			opts.Tools = mode
		}
	}

	if strings.TrimSpace(*hosts) != "" {
		list, err := parseHostList(*hosts)
		if err != nil {
			return opts, err
		}
		opts.Hosts, opts.HostsSet = list, true
	}

	opts.BaseURL = defaultSlideBaseURL
	if v := strings.TrimSpace(*baseURL); v != "" {
		opts.BaseURL = v
	} else if v := strings.TrimSpace(getenv("SLIDE_BASE_URL")); v != "" {
		opts.BaseURL = v
	}
	cfg := ServerConfig{BaseURL: opts.BaseURL}
	if err := cfg.ValidateBaseURL(); err != nil {
		return opts, err
	}
	opts.BaseURL = cfg.BaseURL
	return opts, nil
}

func normalizeToolsMode(s string) (string, error) {
	cfg := ServerConfig{ToolsMode: s}
	if err := cfg.ValidateToolsMode(); err != nil {
		return "", fmt.Errorf("--tools must be read-only, safe or full (got %q)", s)
	}
	return cfg.ToolsMode, nil
}

// cleanToken trims whitespace and one pair of surrounding quotes, the two
// things a pasted token most often picks up.
func cleanToken(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && (s[0] == '"' || s[0] == '\'') && s[len(s)-1] == s[0] {
		s = strings.TrimSpace(s[1 : len(s)-1])
	}
	return s
}

// maskToken renders a token as tk_a...9f: enough to recognise, useless to
// anyone who sees it.
func maskToken(s string) string {
	if len(s) < 12 {
		return "****"
	}
	return s[:4] + "..." + s[len(s)-2:]
}

// --- add flow ----------------------------------------------------------------

func (w *wizard) runAdd() int {
	detected := w.env.detectHosts()
	candidates := detected
	if w.opts.HostsSet {
		candidates = w.opts.Hosts
	}

	// Fail fast, before printing anything, when nobody can answer.
	if !w.env.Interactive {
		if !w.opts.Yes && !w.opts.HostsSet {
			fmt.Fprint(w.env.Stderr, strings.TrimLeft(`
Setup needs to ask you a few questions, but there's no keyboard input here
(it isn't running in a terminal). Run it again in a terminal window, or add
--yes to set up every app found (or --hosts cursor,claude-code to pick).
`, "\n"))
			return 1
		}
		if w.token == "" && hostsNeedToken(candidates) {
			fmt.Fprint(w.env.Stderr, strings.TrimLeft(`
No Slide API token was given, and there's no keyboard input here to paste
one. Pass it with --api-key <token> or the SLIDE_API_KEY environment variable.
Create a token at https://console.slide.tech under My Settings -> API Tokens.
`, "\n"))
			return 1
		}
	}

	bin, err := w.resolveBinary()
	if err != nil {
		fmt.Fprintf(w.env.Stderr, "setup: %v\n", err)
		return 1
	}
	w.bin = bin

	w.printWelcome()
	if w.opts.DryRun {
		fmt.Fprintln(w.out, "DRY RUN: nothing will be changed. You'll see exactly what setup would do.")
		fmt.Fprintln(w.out)
	}
	if !w.checkBinaryLocation() {
		return 1
	}

	selected, ok := w.chooseHosts(detected, false)
	if !ok {
		return 1
	}
	if len(selected) == 0 {
		return 0
	}

	if hostsNeedToken(selected) {
		if !w.tokenStep() {
			return 1
		}
		w.modeStep()
	}

	w.heading("Connecting your apps")
	var outcomes []hostOutcome
	desktop := false
	reg := w.registration()
	for _, id := range selected {
		h, _ := setupHostByID(id)
		if id == hostClaudeDesktop {
			desktop = true
			continue
		}
		o := w.registerHost(h, reg)
		w.printOutcome(o)
		outcomes = append(outcomes, o)
	}
	if len(outcomes) == 0 {
		fmt.Fprintln(w.out, "  (nothing to change here)")
	}
	if desktop {
		w.desktopStep()
	}
	return w.printFinish(outcomes, desktop)
}

func hostsNeedToken(ids []string) bool {
	for _, id := range ids {
		if id != hostClaudeDesktop {
			return true
		}
	}
	return false
}

func (w *wizard) registration() serverRegistration {
	env := []envPair{{"SLIDE_API_KEY", w.token}, {"SLIDE_TOOLS", w.tools}}
	if w.baseURL != "" && w.baseURL != defaultSlideBaseURL {
		env = append(env, envPair{"SLIDE_BASE_URL", w.baseURL})
	}
	return serverRegistration{Command: w.bin, Env: env}
}

func (w *wizard) printWelcome() {
	fmt.Fprint(w.out, `
Slide setup
===========
This connects your AI apps to your Slide account, so you can ask things
like "Are all my Slide boxes healthy?" in plain English.

You'll need a Slide API token. To create one, sign in at
https://console.slide.tech and go to My Settings -> API Tokens. Give it:
  - read permissions, if the AI should only look (read-only);
  - read + create/write permissions for the usual "safe" mode;
  - every permission, including delete, only for "full" mode.
The token is saved only in your AI apps' own settings on this computer.

`)
}

func (w *wizard) heading(title string) {
	fmt.Fprintf(w.out, "%s\n%s\n", title, strings.Repeat("-", len(title)))
}

// --- the binary --------------------------------------------------------------

// resolveBinary is the absolute path the apps will start: --bin, or this
// program with symlinks resolved (except into versioned package stores,
// where the resolved path changes on every upgrade).
func (w *wizard) resolveBinary() (string, error) {
	p := w.opts.Bin
	if p == "" {
		exe, err := w.env.Executable()
		if err != nil {
			return "", fmt.Errorf("couldn't work out where this program is (%v); pass --bin /full/path/to/slide-mcp-server", err)
		}
		p = exe
		if resolved, err := filepath.EvalSymlinks(exe); err == nil && !inVersionedStore(resolved) {
			p = resolved
		}
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("can't find the slide-mcp-server program at %s", abs)
	}
	if info.IsDir() {
		return "", fmt.Errorf("%s is a folder, not the slide-mcp-server program", abs)
	}
	if w.env.GOOS != "windows" && info.Mode().Perm()&0o111 == 0 {
		return "", fmt.Errorf("%s isn't executable; fix it with: chmod +x %s", abs, shellQuoteArgs([]string{abs}))
	}
	return abs, nil
}

func inVersionedStore(p string) bool {
	s := filepath.ToSlash(p)
	return strings.Contains(s, "/Cellar/") || strings.HasPrefix(s, "/nix/store/")
}

// checkBinaryLocation warns when the apps would be pointed at a file that
// is likely to vanish (Downloads, temp folders). Returns false if the user
// chose to stop.
func (w *wizard) checkBinaryLocation() bool {
	where := ""
	if pathWithin(w.bin, filepath.Join(w.env.Home, "Downloads")) {
		where = "your Downloads folder"
	} else {
		for _, t := range w.env.TempDirs {
			if t != "" && pathWithin(w.bin, t) {
				where = "a temporary folder"
				break
			}
		}
	}
	if where == "" {
		return true
	}
	fmt.Fprintf(w.out, `Heads up: this program is running from %s:
  %s
Your apps will start Slide from exactly that spot, so if the file is moved
or cleaned up later, Slide stops working. It's better to move it somewhere
permanent first (for example a "bin" folder in your home folder, or use the
Slide installer) and run setup from there.

`, where, w.bin)
	if !w.env.Interactive || w.opts.Yes {
		return true
	}
	ok, err := w.confirm("Continue with this location anyway?", false)
	if err != nil || !ok {
		fmt.Fprintln(w.out, "Setup stopped. Nothing was changed.")
		return false
	}
	fmt.Fprintln(w.out)
	return true
}

// pathWithin reports whether p is inside dir (symlinks in dir resolved, so
// /var/folders matches /private/var/folders on macOS).
func pathWithin(p, dir string) bool {
	dirs := []string{dir}
	if r, err := filepath.EvalSymlinks(dir); err == nil && r != dir {
		dirs = append(dirs, r)
	}
	for _, d := range dirs {
		rel, err := filepath.Rel(d, p)
		if err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel) {
			return true
		}
	}
	return false
}

// --- choosing apps -----------------------------------------------------------

// chooseHosts picks the apps to act on. ok=false means stop with an error.
func (w *wizard) chooseHosts(detected []string, removing bool) ([]string, bool) {
	verb, verbAll := "set up", "Set up Slide in all of them?"
	if removing {
		verb, verbAll = "remove Slide from", "Remove Slide from all of them?"
	}
	if !removing {
		w.heading("Your apps")
	}
	if w.opts.HostsSet {
		names := make([]string, len(w.opts.Hosts))
		for i, id := range w.opts.Hosts {
			h, _ := setupHostByID(id)
			names[i] = h.Name
		}
		fmt.Fprintf(w.out, "Apps to %s: %s\n\n", verb, strings.Join(names, ", "))
		return w.opts.Hosts, true
	}
	if len(detected) == 0 {
		if removing {
			fmt.Fprintln(w.out, "I didn't find any supported apps on this computer, so there's nothing to remove.")
			return nil, true
		}
		fmt.Fprint(w.out, `I didn't find any supported AI apps on this computer.
Setup works with Claude Code, Codex, Cursor, VS Code and Windsurf. Install
one of them, then run "slide-mcp-server setup" again.

Using Claude Desktop? Install the one-click Slide Backup extension:
  `+mcpbDownloadURL+`
Double-click the downloaded file, then paste your Slide API token.

If your app is installed but wasn't found, name it, for example:
  slide-mcp-server setup --hosts cursor
`)
		return nil, true
	}

	fmt.Fprintln(w.out, "I found these apps on this computer:")
	for i, id := range detected {
		h, _ := setupHostByID(id)
		note := ""
		if id == hostClaudeDesktop && !removing {
			note = "  (uses the one-click Slide extension)"
		}
		fmt.Fprintf(w.out, "  %d. %s%s\n", i+1, h.Name, note)
	}
	if !removing {
		var missing []string
		for _, h := range setupHosts {
			if !slices.Contains(detected, h.ID) {
				missing = append(missing, h.Name)
			}
		}
		if len(missing) > 0 {
			fmt.Fprintf(w.out, "(Also supported, but not found here: %s.)\n", strings.Join(missing, ", "))
		}
	}
	if !w.env.Interactive || w.opts.Yes {
		fmt.Fprintf(w.out, "Going ahead with all of them.\n\n")
		return detected, true
	}
	all, err := w.confirm(verbAll, true)
	if err != nil {
		return nil, false
	}
	if all {
		fmt.Fprintln(w.out)
		return detected, true
	}
	for tries := 0; tries < 3; tries++ {
		answer, err := w.ask("Which ones? Type their numbers separated by commas (for example 1,3), or press Enter to cancel: ")
		if err != nil {
			return nil, false
		}
		if answer == "" {
			fmt.Fprintln(w.out, "Nothing chosen, so nothing was changed.")
			return nil, true
		}
		picked, perr := pickNumbers(answer, detected)
		if perr == nil {
			fmt.Fprintln(w.out)
			return picked, true
		}
		fmt.Fprintf(w.out, "%v\n", perr)
	}
	fmt.Fprintln(w.out, "Setup stopped. Nothing was changed.")
	return nil, false
}

func pickNumbers(answer string, list []string) ([]string, error) {
	var out []string
	for _, f := range strings.FieldsFunc(answer, func(r rune) bool { return r == ',' || r == ' ' }) {
		n, err := strconv.Atoi(f)
		if err != nil || n < 1 || n > len(list) {
			return nil, fmt.Errorf("%q isn't one of the numbers 1 to %d.", f, len(list))
		}
		if !slices.Contains(out, list[n-1]) {
			out = append(out, list[n-1])
		}
	}
	if len(out) == 0 {
		return nil, errors.New("please type at least one number")
	}
	return out, nil
}

// --- the token -----------------------------------------------------------------

// tokenStep gets a token Slide accepts. Returns false to stop setup.
func (w *wizard) tokenStep() bool {
	w.heading("Your Slide API token")
	if w.token != "" {
		fmt.Fprintf(w.out, "Using the token from %s: %s (%d characters).\n", w.opts.TokenSource, maskToken(w.token), len(w.token))
	}
	for tries := 1; ; tries++ {
		if w.token == "" {
			t, ok := w.promptToken()
			if !ok {
				return false
			}
			w.token = t
		}
		check := w.checkToken()
		switch check.Status {
		case tokenOK:
			fmt.Fprintln(w.out, "Slide accepted the token.")
			if len(check.CantSee) > 0 {
				fmt.Fprintf(w.out, "It works, but it can't see: %s.\n", strings.Join(check.CantSee, ", "))
				fmt.Fprintln(w.out, "That's fine if you meant to limit it; otherwise add those permissions to the token in the Slide Console.")
			}
			fmt.Fprintln(w.out)
			return true
		case tokenRejected, tokenNoAccess:
			if check.Status == tokenRejected {
				fmt.Fprint(w.out, `Slide didn't accept that token. It may be mistyped or incomplete, revoked,
or expired (tokens expire after 90 days unless you chose otherwise).
`)
			} else {
				fmt.Fprint(w.out, `Slide accepted that token, but it can't see any of your Slide data: it was
created without read permissions.
`)
			}
			fmt.Fprintln(w.out, "Create a new token at https://console.slide.tech (My Settings -> API Tokens).")
			if !w.env.Interactive || tries >= 3 {
				fmt.Fprintln(w.out, "Setup stopped. Nothing was changed.")
				return false
			}
			fmt.Fprintln(w.out)
			w.token = ""
			continue
		default: // unreachable or unexpected answer: let the user carry on
			if check.Status == tokenUnreachable {
				fmt.Fprint(w.out, `I couldn't reach Slide to check the token (no internet, or a firewall is
blocking api.slide.tech). You can carry on: your apps will use the token
as soon as Slide can be reached.
`)
			} else {
				fmt.Fprintf(w.out, "Slide gave an unexpected answer while checking the token (%s).\nYou can carry on; if Slide doesn't work afterwards, run setup again.\n", check.Detail)
			}
			if w.env.Interactive && !w.opts.Yes {
				ok, err := w.confirm("Keep going with this token?", true)
				if err != nil || !ok {
					fmt.Fprintln(w.out, "Setup stopped. Nothing was changed.")
					return false
				}
			}
			fmt.Fprintln(w.out)
			return true
		}
	}
}

// promptToken asks for the token with hidden input.
func (w *wizard) promptToken() (string, bool) {
	for tries := 0; tries < 3; tries++ {
		fmt.Fprint(w.out, "Paste your token and press Enter (it stays hidden while you type): ")
		raw, err := w.env.ReadSecret()
		fmt.Fprintln(w.out)
		if err != nil {
			fmt.Fprintln(w.out, "Setup stopped. Nothing was changed.")
			return "", false
		}
		t := cleanToken(raw)
		switch {
		case t == "":
			fmt.Fprintln(w.out, "Nothing was pasted. Copy the token from the Slide Console and try again (Ctrl-C to quit).")
		case strings.ContainsAny(t, " \t\r\n"):
			fmt.Fprintln(w.out, "That doesn't look like a token (it has spaces in it). Copy just the token and try again.")
		default:
			fmt.Fprintf(w.out, "Got it: %s (%d characters).\n", maskToken(t), len(t))
			return t, true
		}
	}
	fmt.Fprintln(w.out, "Setup stopped. Nothing was changed.")
	return "", false
}

func (w *wizard) checkToken() tokenCheck {
	fmt.Fprintln(w.out, "Checking it with Slide (read-only, takes a few seconds)...")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	return w.env.CheckToken(ctx, w.token, w.baseURL)
}

type tokenStatus int

const (
	tokenOK          tokenStatus = iota
	tokenRejected                // HTTP 401 everywhere: wrong, revoked or expired
	tokenNoAccess                // accepted, but every read was refused
	tokenUnreachable             // no HTTP answer at all
	tokenUnexpected              // something else (5xx, odd status)
)

type tokenCheck struct {
	Status  tokenStatus
	CantSee []string // plain-English areas the token can't read
	Detail  string
}

// checkTokenLive validates token with the --doctor permission probes (all
// read-only GETs). The first probe runs alone so an unreachable network
// fails fast; the rest run in parallel.
func checkTokenLive(ctx context.Context, token, baseURL string) tokenCheck {
	oldKey, oldBase := apiKey, APIBaseURL
	apiKey, APIBaseURL = token, baseURL
	defer func() { apiKey, APIBaseURL = oldKey, oldBase }()

	results := runProbes(ctx, doctorProbes[:1])
	if results[0].Outcome != probeUnreachable {
		rest := make([]probeResult, len(doctorProbes)-1)
		var wg sync.WaitGroup
		for i, p := range doctorProbes[1:] {
			wg.Add(1)
			go func(i int, p permissionProbe) {
				defer wg.Done()
				rest[i] = runProbes(ctx, []permissionProbe{p})[0]
			}(i, p)
		}
		wg.Wait()
		results = append(results, rest...)
	}
	return classifyTokenProbes(results)
}

// probeAreaNames are the plain-English names for doctorProbes.
var probeAreaNames = map[string]string{
	"Account": "account details", "Clients": "clients", "Devices": "Slide boxes",
	"Agents": "protected systems", "Backups": "backups", "Snapshots": "snapshots",
	"Alerts": "alerts", "Users": "users", "Audit log": "audit log",
	"File restores": "file restores", "Image exports": "image exports",
	"Recovery VMs": "recovery VMs", "DR networks": "DR networks",
	"Hypervisors": "Hyper-V hosts", "Reports": "reports", "Billing": "billing",
	"SaaS tenants": "Microsoft 365 backup",
}

func classifyTokenProbes(results []probeResult) tokenCheck {
	a := assessProbes(results)
	switch {
	case len(results) == 0:
		return tokenCheck{Status: tokenUnexpected, Detail: "no checks ran"}
	case a.AllUnreached:
		return tokenCheck{Status: tokenUnreachable}
	case a.AllRejected:
		return tokenCheck{Status: tokenRejected}
	}
	if !a.AnyOK {
		if len(a.OtherFailures) > 0 {
			return tokenCheck{Status: tokenUnexpected, Detail: probeDetail(a.OtherFailures[0])}
		}
		return tokenCheck{Status: tokenNoAccess}
	}
	var cantSee []string
	for _, r := range results {
		switch r.Outcome {
		case probeMissingPermission, probeTokenRejected, probeForbidden:
			name := probeAreaNames[r.Probe.Name]
			if name == "" {
				name = strings.ToLower(r.Probe.Name)
			}
			if !slices.Contains(cantSee, name) {
				cantSee = append(cantSee, name)
			}
		}
	}
	return tokenCheck{Status: tokenOK, CantSee: cantSee}
}

// --- tools mode ----------------------------------------------------------------

var toolsModeChoices = []struct{ Mode, Text string }{
	{ToolsReadOnly, "Look only: health, lists, searches and reports. Changes nothing."},
	{ToolsSafe, "Also start backups, restore files and boot recovery VMs.\n                 Never deletes anything or reboots a Slide box. (recommended)"},
	{ToolsFull, "Everything, including deleting things and rebooting Slide boxes."},
}

func (w *wizard) modeStep() {
	if w.opts.ToolsExplicit || !w.env.Interactive || w.opts.Yes {
		fmt.Fprintf(w.out, "Permission level: %s.\n\n", w.tools)
		return
	}
	w.heading("What should the AI be allowed to do?")
	def := 2
	for i, c := range toolsModeChoices {
		fmt.Fprintf(w.out, "  %d. %-10s  %s\n", i+1, c.Mode, c.Text)
		if c.Mode == w.tools {
			def = i + 1
		}
	}
	for tries := 0; tries < 3; tries++ {
		answer, err := w.ask(fmt.Sprintf("Choose 1, 2 or 3 [%d]: ", def))
		if err != nil {
			break
		}
		if answer == "" {
			w.tools = toolsModeChoices[def-1].Mode
			break
		}
		if n, err := strconv.Atoi(answer); err == nil && n >= 1 && n <= len(toolsModeChoices) {
			w.tools = toolsModeChoices[n-1].Mode
			break
		}
		if mode, err := normalizeToolsMode(answer); err == nil {
			w.tools = mode
			break
		}
		fmt.Fprintln(w.out, "Please type 1, 2 or 3.")
	}
	fmt.Fprintf(w.out, "Permission level: %s. (Change it any time by running setup again.)\n\n", w.tools)
}

// --- Claude Desktop ----------------------------------------------------------

func (w *wizard) desktopStep() {
	fmt.Fprintln(w.out)
	w.heading("Claude Desktop")
	fmt.Fprint(w.out, `Claude Desktop uses the one-click Slide Backup extension, so setup doesn't
change its settings. To install the extension:
  1. Download it: `+mcpbDownloadURL+`
  2. Double-click the downloaded slide-mcp-server.mcpb file (or drag it into
     Claude Desktop -> Settings -> Extensions).
  3. Click Install, then paste your Slide API token when Claude Desktop asks.
`)
	if hasJSONServer(w.env.claudeDesktopConfigPath(), "mcpServers", setupServerName) {
		fmt.Fprint(w.out, `Note: Claude Desktop's settings also have an older, manually added "slide"
server. After installing the extension, remove the old one so Slide doesn't
show up twice:
  slide-mcp-server setup --remove --hosts claude-desktop
`)
	}
	if !w.env.Interactive || w.opts.Yes || w.opts.DryRun {
		return
	}
	ok, err := w.confirm("Open the download link in your browser now?", true)
	if err != nil || !ok {
		return
	}
	if err := w.env.OpenURL(mcpbDownloadURL); err != nil {
		fmt.Fprintln(w.out, "I couldn't open a browser here. Copy the link above into your browser instead.")
		return
	}
	fmt.Fprintln(w.out, "Opened the download in your browser.")
}

// --- results ------------------------------------------------------------------

func (w *wizard) printOutcome(o hostOutcome) {
	label := map[hostStatus]string{hostDone: "Done", hostUnchanged: "OK", hostPlanned: "Dry run", hostFailed: "Problem"}[o.Status]
	fmt.Fprintf(w.out, "  %-8s %s: %s\n", label, o.Host.Name, o.Detail)
	if o.Fix != "" {
		for _, line := range strings.Split(o.Fix, "\n") {
			fmt.Fprintf(w.out, "           %s\n", line)
		}
	}
}

// commandHint is how the user should type this program's name: the bare
// name when it is on PATH, otherwise the full path.
func (w *wizard) commandHint() string {
	if p, err := w.env.LookPath(ServerName); err == nil {
		if rp, err := filepath.EvalSymlinks(p); err == nil && rp == w.bin {
			return ServerName
		}
		if p == w.bin {
			return ServerName
		}
	}
	if w.bin == "" {
		return ServerName
	}
	return shellQuoteArgs([]string{w.bin})
}

func (w *wizard) printFinish(outcomes []hostOutcome, desktop bool) int {
	var ready, failed []hostOutcome
	for _, o := range outcomes {
		if o.Status == hostFailed {
			failed = append(failed, o)
		} else {
			ready = append(ready, o)
		}
	}
	fmt.Fprintln(w.out)
	if w.opts.DryRun {
		fmt.Fprintln(w.out, "Dry run finished: nothing was changed. Run the same command without --dry-run to do it for real.")
		if len(failed) > 0 {
			return 1
		}
		return 0
	}
	switch {
	case len(ready) > 0 && len(failed) == 0:
		fmt.Fprintln(w.out, "All set! What to do next:")
	case len(ready) > 0:
		fmt.Fprintln(w.out, "Almost there. What to do next:")
	case desktop && len(failed) == 0:
		fmt.Fprintln(w.out, "What to do next:")
	}
	for _, o := range ready {
		fmt.Fprintf(w.out, "  - %s\n", o.Host.NextStep)
	}
	if desktop {
		fmt.Fprintln(w.out, "  - Claude Desktop: install the Slide Backup extension as shown above.")
	}
	if len(ready) > 0 || desktop {
		fmt.Fprintln(w.out, `  Then ask: "Are all my Slide boxes healthy?"`)
	}
	if len(failed) > 0 {
		names := make([]string, len(failed))
		for i, o := range failed {
			names[i] = o.Host.Name
		}
		fmt.Fprintf(w.out, "\nThese apps weren't set up: %s. See \"Problem\" above for what to do.\n", strings.Join(names, ", "))
	}
	if len(outcomes) > 0 {
		cmd := w.commandHint()
		fmt.Fprintf(w.out, "\nSomething not working? Run:  %s --doctor --api-key <your token>\n", cmd)
		fmt.Fprintf(w.out, "To undo all of this, run:   %s setup --remove\n", cmd)
	}
	if len(failed) > 0 {
		return 1
	}
	return 0
}

// --- remove flow -------------------------------------------------------------

func (w *wizard) runRemove() int {
	detected := w.env.detectHosts()
	if !w.env.Interactive && !w.opts.Yes && !w.opts.HostsSet {
		fmt.Fprint(w.env.Stderr, strings.TrimLeft(`
Setup needs you to confirm which apps to remove Slide from, but there's no
keyboard input here. Run it again in a terminal window, or add --yes (every
app found) or --hosts cursor,claude-code.
`, "\n"))
		return 1
	}
	fmt.Fprintln(w.out)
	w.heading("Remove Slide from your apps")
	if w.opts.DryRun {
		fmt.Fprintln(w.out, "DRY RUN: nothing will be changed.")
	}
	selected, ok := w.chooseHosts(detected, true)
	if !ok {
		return 1
	}
	if len(selected) == 0 {
		return 0
	}
	failed := 0
	for _, id := range selected {
		h, _ := setupHostByID(id)
		o := w.removeHost(h)
		w.printOutcome(o)
		if o.Status == hostFailed {
			failed++
		}
	}
	fmt.Fprintln(w.out)
	if w.opts.DryRun {
		fmt.Fprintln(w.out, "Dry run finished: nothing was changed.")
	} else {
		fmt.Fprintln(w.out, "Restart those apps to finish. Your Slide account and its API tokens are unchanged;")
		fmt.Fprintln(w.out, "you can delete a token you no longer need in the Slide Console (My Settings -> API Tokens).")
	}
	if failed > 0 {
		return 1
	}
	return 0
}

// --- prompts -------------------------------------------------------------------

func (w *wizard) readLine() (string, error) {
	return readLineFrom(w.env.Stdin)
}

// readLineFrom reads one line, unbuffered so nothing typed after the line
// is swallowed before a hidden-input prompt. io.EOF with no input means the
// user closed input (Ctrl-D).
func readLineFrom(r io.Reader) (string, error) {
	var b strings.Builder
	buf := make([]byte, 1)
	for {
		n, err := r.Read(buf)
		if n == 1 {
			if buf[0] == '\n' {
				return strings.TrimSpace(b.String()), nil
			}
			b.WriteByte(buf[0])
			continue
		}
		if err != nil {
			if b.Len() > 0 {
				return strings.TrimSpace(b.String()), nil
			}
			return "", err
		}
	}
}

func (w *wizard) ask(question string) (string, error) {
	fmt.Fprint(w.out, question)
	answer, err := w.readLine()
	if err != nil {
		fmt.Fprintln(w.out)
	}
	return answer, err
}

func (w *wizard) confirm(question string, def bool) (bool, error) {
	hint := "[Y/n]"
	if !def {
		hint = "[y/N]"
	}
	for tries := 0; tries < 3; tries++ {
		answer, err := w.ask(question + " " + hint + ": ")
		if err != nil {
			return false, err
		}
		switch strings.ToLower(answer) {
		case "":
			return def, nil
		case "y", "yes":
			return true, nil
		case "n", "no":
			return false, nil
		}
		fmt.Fprintln(w.out, "Please answer y or n.")
	}
	return def, nil
}
