package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"strings"

	"golang.org/x/term"
)

// Global configuration instance. Plumbed through tools_*.go via package
// scope rather than DI because slide-mcp-server is a single-process,
// single-tenant binary; the indirection cost outweighs the cleanliness
// benefit and would touch every handler signature.
var config *ServerConfig

func main() {
	var (
		cliAPIKey        = flag.String("api-key", "", "API key for the Slide API (overrides SLIDE_API_KEY environment variable)")
		cliBaseURL       = flag.String("base-url", "", "Base URL for the Slide API (overrides SLIDE_BASE_URL environment variable)")
		cliTools         = flag.String("tools", "", "Tools mode: read-only, safe, full (overrides SLIDE_TOOLS environment variable). Legacy aliases reporting/restores/full-safe still work.")
		cliDisabledTools = flag.String("disabled-tools", "", "Comma-separated list of tool names to disable (overrides SLIDE_DISABLED_TOOLS environment variable)")
		showVersion      = flag.Bool("version", false, "Show version information and exit")
		runDoctorFlag    = flag.Bool("doctor", false, "Run self-diagnostic checks (token, network, sample reads) and exit. Idempotent and CI-friendly.")
		runDebugFlag     = flag.Bool("debug", false, "Dump a full diagnostic bundle (version, runtime, config, env, DNS, TLS, live API probes, recent logs) as JSON and exit. Safe to paste into a support thread; API token is masked.")
		skipValidation   = flag.Bool("skip-startup-validation", false, "Skip the startup probe of the Slide API. Useful when launching offline.")
		externalHelpers  = flag.Bool("external-helpers", false, "Opt in to third-party helpers hosted at slide.recipes, which SENDS DATA TO slide.recipes: get_rdp_bookmark uploads the .rdp file (the recovered server's address) for a public 1-hour download link, and VM responses with include_secrets=true add a browser VNC viewer link that carries the VNC password. Off by default (also SLIDE_EXTERNAL_HELPERS=1).")

		// One-shot tool execution flags
		cliOneShotTool = flag.String("tool", "", "Run a single tool then exit (e.g. --tool slide_overview)")
		cliToolArgs    = flag.String("args", "", "JSON string with arguments for --tool (e.g. '{\"operation\":\"health\"}')")

		runSetupFlag = flag.Bool("setup", false, "Run the setup wizard that connects Slide to Claude Code, Codex, Cursor, VS Code or Windsurf (same as `slide-mcp-server setup`; see `setup --help`)")
	)
	flag.Usage = func() {
		out := flag.CommandLine.Output()
		fmt.Fprintf(out, "%s %s: the Slide MCP server. AI apps start it for you.\n\n", ServerName, Version)
		fmt.Fprintf(out, "First time? Connect Slide to your AI apps with:\n  %s setup\n\nFlags:\n", ServerName)
		flag.PrintDefaults()
	}

	// `setup` (or --setup anywhere) runs the setup wizard with its own flags.
	if setupArgs, ok := setupInvocation(os.Args[1:]); ok {
		os.Exit(runSetupCommand(setupArgs, false))
	}
	flag.Parse()
	if *runSetupFlag {
		os.Exit(runSetupCommand(flag.Args(), false))
	}

	if *showVersion {
		fmt.Printf("%s version %s\n", ServerName, Version)
		os.Exit(0)
	}

	config = NewServerConfig()

	if *cliTools != "" {
		config.ToolsMode = *cliTools
	} else if envTools := os.Getenv("SLIDE_TOOLS"); envTools != "" {
		config.ToolsMode = envTools
	}

	var disabledToolsStr string
	if *cliDisabledTools != "" {
		disabledToolsStr = *cliDisabledTools
	} else if envDisabledTools := os.Getenv("SLIDE_DISABLED_TOOLS"); envDisabledTools != "" {
		disabledToolsStr = envDisabledTools
	}
	config.SetDisabledTools(disabledToolsStr)

	if *cliBaseURL != "" {
		config.BaseURL = *cliBaseURL
	} else if envBaseURL := os.Getenv("SLIDE_BASE_URL"); envBaseURL != "" {
		config.BaseURL = envBaseURL
	}

	config.APIKey = resolveAPIKey(*cliAPIKey, os.Getenv("SLIDE_API_KEY"))
	config.ExternalHelpers = *externalHelpers || envFlagEnabled(os.Getenv("SLIDE_EXTERNAL_HELPERS"))

	if err := config.Validate(); err != nil {
		log.Fatal(err)
	}

	// No token: a person who started the program by hand (double-click, or
	// typed with no arguments) gets the setup wizard; an AI app gets a
	// working server in "setup needed" mode whose tools explain how to
	// connect (setup_mode.go) instead of a crashed extension.
	setupNeeded := config.APIKey == "" && !*runDoctorFlag && !*runDebugFlag
	if setupNeeded && len(os.Args) == 1 && term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd())) {
		fmt.Fprintln(os.Stderr, "No Slide API token is set up yet, so let's run setup. (AI apps start this program for you; you only need to run setup once.)")
		os.Exit(runSetupCommand(nil, true))
	}

	APIBaseURL = config.BaseURL
	apiKey = config.APIKey

	if len(config.DisabledTools) > 0 {
		log.Printf("Disabled tools: %v", config.DisabledTools)
	}
	if config.ExternalHelpers {
		log.Printf("External helpers enabled: RDP bookmarks are uploaded to slide.recipes and VNC viewer links (with include_secrets=true) point at slide.recipes")
	}

	if *runDoctorFlag {
		runDoctor()
		return
	}

	if *runDebugFlag {
		runDebug()
		return
	}

	if *cliOneShotTool != "" {
		argsMap := map[string]interface{}{}
		if *cliToolArgs != "" {
			if err := json.Unmarshal([]byte(*cliToolArgs), &argsMap); err != nil {
				log.Fatalf("Invalid JSON for --args: %v", err)
			}
		}
		if err := runOneShotTool(*cliOneShotTool, argsMap); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}

	log.Printf("Slide MCP Server v%s starting (mode=%s)...", Version, config.ToolsMode)
	if setupNeeded {
		stderrLogger.Println("slide-mcp-server: no Slide API token is configured, so the server is starting in setup-needed mode: " +
			"slide_help works and every other tool explains how to connect. Fix: paste a token in Claude Desktop -> Settings -> Extensions -> Slide Backup, " +
			"or run `slide-mcp-server setup` (other apps), or set SLIDE_API_KEY.")
	}

	// Validate the API token in the background so we never block the MCP
	// initialize handshake on a network round-trip to Slide. The goroutine
	// only logs to stderr - it can NEVER kill the process. If the token
	// is bad, each tool call surfaces the same friendly auth error via
	// APIError, and the warning lands in Claude Desktop's extension log.
	if !*skipValidation && !setupNeeded {
		go runStartupValidation()
	}

	if err := runStdioServer(); err != nil {
		log.Fatalf("Server error: %v", err)
	}
}

// resolveAPIKey applies the documented precedence (--api-key over
// SLIDE_API_KEY) and trims surrounding whitespace: a token pasted with a
// trailing newline would otherwise be sent verbatim and rejected with 401.
func resolveAPIKey(flagValue, envValue string) string {
	if v := strings.TrimSpace(flagValue); v != "" {
		return v
	}
	return strings.TrimSpace(envValue)
}

// envFlagEnabled interprets boolean-ish environment values (1/true/yes/on).
func envFlagEnabled(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}
