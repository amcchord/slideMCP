package main

// Doctor: startup validation + the `--doctor` self-check subcommand.
//
// Two entry points share the same probe machinery:
//
//   - runStartupValidation()  - runs in a goroutine alongside
//     runStdioServer. Never exits the process; logs a per-permission
//     summary (or a token / network remediation hint) to stderr so it
//     lands in Claude Desktop's extension log.
//
//   - runDoctor()             - called when the user passes --doctor.
//     Runs a wider probe set, prints a checklist, exits non-zero when the
//     token or network is unusable. Idempotent and CI-friendly.
//
// Slide API tokens can be permission-scoped and expire (90 days by
// default). Each probe is an independent read-only GET for one permission,
// so a token that lacks `account:read` is reported as "missing
// account:read", not as "token rejected". A 401 on every probe means the
// token itself is invalid or expired.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"
)

// permissionProbe is one read-only GET that exercises one token permission.
type permissionProbe struct {
	Name     string
	Endpoint string
}

// Permission is the scoped-token permission the probe exercises.
func (p permissionProbe) Permission() string {
	return requiredPermission(http.MethodGet, p.Endpoint)
}

// startupProbes run once at launch. /v1/account is called exactly once;
// its response also provides the account id for the log line.
var startupProbes = []permissionProbe{
	{"Account", "/v1/account?limit=1"},
	{"Clients", "/v1/client?limit=1"},
	{"Devices", "/v1/device?limit=1"},
	{"Agents", "/v1/agent?limit=1"},
}

// doctorProbes is the wider --doctor set: one read per permission family
// the tools use.
var doctorProbes = append(append([]permissionProbe{}, startupProbes...),
	permissionProbe{"Backups", "/v1/backup?limit=1"},
	permissionProbe{"Snapshots", "/v1/snapshot?limit=1"},
	permissionProbe{"Alerts", "/v1/alert?limit=1"},
	permissionProbe{"Users", "/v1/user?limit=1"},
	permissionProbe{"Audit log", "/v1/audit?limit=1"},
	permissionProbe{"File restores", "/v1/restore/file?limit=1"},
	permissionProbe{"Image exports", "/v1/restore/image?limit=1"},
	permissionProbe{"Recovery VMs", "/v1/restore/virt?limit=1"},
	permissionProbe{"DR networks", "/v1/network?limit=1"},
	permissionProbe{"Hypervisors", "/v1/hypervisor?limit=1"},
	permissionProbe{"Reports", "/v1/report?limit=1"},
	permissionProbe{"Billing", "/v1/billing/subscription?limit=1"},
	permissionProbe{"SaaS tenants", "/v1/saas/tenant?limit=1"},
)

// probeOutcome classifies one probe.
type probeOutcome string

const (
	probeOK                probeOutcome = "ok"
	probeTokenRejected     probeOutcome = "token_rejected"     // 401
	probeMissingPermission probeOutcome = "missing_permission" // 403 err_insufficient_permissions
	probeForbidden         probeOutcome = "forbidden"          // other 403 (feature not enabled, role)
	probeUnreachable       probeOutcome = "unreachable"        // no HTTP response
	probeError             probeOutcome = "error"              // anything else
)

type probeResult struct {
	Probe      permissionProbe
	Permission string
	Outcome    probeOutcome
	Status     int
	Codes      []string
	Latency    time.Duration
	Err        error
	body       []byte // successful response, used for the account id only
}

// runProbes issues every probe independently; one failure never skips
// the others.
func runProbes(ctx context.Context, probes []permissionProbe) []probeResult {
	results := make([]probeResult, 0, len(probes))
	for _, p := range probes {
		start := time.Now()
		body, err := makeAPIRequestContext(ctx, http.MethodGet, p.Endpoint, nil)
		r := probeResult{Probe: p, Permission: p.Permission(), Latency: time.Since(start), Err: err}
		var apiErr *APIError
		switch {
		case err == nil:
			r.Outcome, r.Status, r.body = probeOK, http.StatusOK, body
		case errors.As(err, &apiErr):
			r.Status, r.Codes = apiErr.StatusCode, apiErr.Codes
			switch {
			case apiErr.StatusCode == http.StatusUnauthorized:
				r.Outcome = probeTokenRejected
			case apiErr.StatusCode == http.StatusForbidden && apiErr.HasCode(codeInsufficientPermissions) && !apiErr.HasCode(codeSaasTenantRestricted):
				r.Outcome = probeMissingPermission
			case apiErr.StatusCode == http.StatusForbidden:
				r.Outcome = probeForbidden
			default:
				r.Outcome = probeError
			}
		case networkErrorHint(err) != "":
			r.Outcome = probeUnreachable
		default:
			r.Outcome = probeError
		}
		results = append(results, r)
	}
	return results
}

// probeAssessment summarises a probe run.
type probeAssessment struct {
	AnyOK         bool
	AllRejected   bool // every probe answered 401: invalid / expired token
	AllUnreached  bool // no probe got an HTTP response
	Missing       []string
	Forbidden     []string
	OtherFailures []probeResult
}

func assessProbes(results []probeResult) probeAssessment {
	a := probeAssessment{AllRejected: len(results) > 0, AllUnreached: len(results) > 0}
	for _, r := range results {
		if r.Outcome != probeTokenRejected {
			a.AllRejected = false
		}
		if r.Outcome != probeUnreachable {
			a.AllUnreached = false
		}
		switch r.Outcome {
		case probeOK:
			a.AnyOK = true
		case probeMissingPermission, probeTokenRejected:
			// A 401 on one endpoint while others succeed means the token's
			// user role lacks that permission (per the Slide API docs).
			if r.Permission != "" {
				a.Missing = append(a.Missing, r.Permission)
			}
		case probeForbidden:
			a.Forbidden = append(a.Forbidden, r.Probe.Name)
		default:
			a.OtherFailures = append(a.OtherFailures, r)
		}
	}
	if a.AllRejected {
		a.Missing = nil
	}
	sort.Strings(a.Missing)
	return a
}

// probeDetail renders a probe outcome for humans: status, codes, and what
// it means. It never includes response bodies.
func probeDetail(r probeResult) string {
	codes := ""
	if len(r.Codes) > 0 {
		codes = " " + strings.Join(r.Codes, ", ")
	}
	switch r.Outcome {
	case probeOK:
		return fmt.Sprintf("HTTP 200 in %s", r.Latency.Round(time.Millisecond))
	case probeTokenRejected:
		return fmt.Sprintf("HTTP 401%s - token invalid/expired, or its user role lacks %s", codes, orUnknown(r.Permission))
	case probeMissingPermission:
		return fmt.Sprintf("HTTP 403%s - token lacks %s", codes, orUnknown(r.Permission))
	case probeForbidden:
		return fmt.Sprintf("HTTP 403%s - not available to this token/account", codes)
	case probeUnreachable:
		return "no response: " + r.Err.Error()
	}
	if r.Status > 0 {
		return fmt.Sprintf("HTTP %d%s", r.Status, codes)
	}
	if r.Err != nil {
		return r.Err.Error()
	}
	return "unknown failure"
}

func orUnknown(permission string) string {
	if permission == "" {
		return "the required permission"
	}
	return "`" + permission + "`"
}

// accountIDFromProbes extracts the account id from the /v1/account probe.
// Only the id is logged: names and contact details stay out of stderr (and
// therefore out of --debug's recent_logs).
func accountIDFromProbes(results []probeResult) string {
	for _, r := range results {
		if r.Outcome != probeOK || !strings.HasPrefix(r.Probe.Endpoint, "/v1/account") {
			continue
		}
		var p PaginatedResponse[Account]
		if json.Unmarshal(r.body, &p) == nil && len(p.Data) > 0 {
			return p.Data[0].AccountID
		}
	}
	return ""
}

// tokenRejectedHint is the remediation for a token that every probe
// rejected with 401.
func tokenRejectedHint() string {
	return strings.TrimSpace(`
Your Slide API token was rejected by the Slide API (HTTP 401 on every probe).
It is invalid, revoked, or expired: permission-scoped tokens expire after
90 days by default.

To fix:
  1. Open https://console.slide.tech and sign in.
  2. Go to My Settings -> API Tokens and create a new token. Tokens can be
     limited to specific permissions; choose permissions that match the
     tools mode (read permissions for read-only; add the create/write
     permissions for the operations you use in safe/full mode).
  3. In Claude Desktop: Settings -> Extensions -> Slide Backup -> paste
     the new token and restart the extension.
  4. Claude Code, Codex, Cursor, VS Code or Windsurf: run
     slide-mcp-server setup and paste the new token.
  5. From a shell: re-run with --api-key <NEW_TOKEN> or set SLIDE_API_KEY.

The token is stored by Claude Desktop and only forwarded to
slide-mcp-server at launch.`) + "\n"
}

// missingPermissionsHint explains how to fix a scoped token.
func missingPermissionsHint(missing []string) string {
	return fmt.Sprintf(`This API token works but was not granted: %s.
Tools that need those permissions will fail with HTTP 403 err_insufficient_permissions
(or 401 when the token's user role lacks them). If that is intended, nothing to do.
Otherwise create a token with the needed permissions in Slide Console -> My Settings ->
API Tokens, matching the tools mode (read-only needs only :read permissions).`, strings.Join(missing, ", "))
}

// networkErrorHint detects "no internet / firewall" style failures so
// the operator gets useful guidance rather than a Go stack-trace-style
// "dial tcp: i/o timeout" line.
func networkErrorHint(err error) string {
	if err == nil {
		return ""
	}
	s := err.Error()
	if strings.Contains(s, "no such host") ||
		strings.Contains(s, "connection refused") ||
		strings.Contains(s, "i/o timeout") ||
		strings.Contains(s, "no route to host") ||
		strings.Contains(s, "TLS handshake") ||
		strings.Contains(s, "Client.Timeout") {
		return strings.TrimSpace(`
Could not reach the Slide API. The slide-mcp-server tried to call it and
the connection failed before any HTTPS response. Likely causes:

  - No internet on the machine running Claude Desktop.
  - A corporate firewall / zero-trust agent is blocking outbound HTTPS
    to api.slide.tech. Ask your network admin to allow that host.
  - A captive portal is intercepting requests (hotel/airport wifi).
  - DNS isn't resolving api.slide.tech.

You can verify connectivity with:
  curl -sSI https://api.slide.tech/v1/account -H "Authorization: Bearer $SLIDE_API_KEY"`) + "\n"
	}
	return ""
}

// startupProbeTimeout bounds the whole startup probe run.
const startupProbeTimeout = 60 * time.Second

// runStartupValidation is the lightweight check that runs alongside
// runStdioServer(). It NEVER crashes the process on ANY failure - that
// would kill the MCP transport from Claude Desktop's perspective, which
// manifests as "Failed to call tool" with no useful diagnostic.
//
// Instead it logs a clear summary to stderr (which surfaces in Claude
// Desktop's extension log panel) and lets the server come up. Each tool
// call surfaces the same guidance via the per-status APIError hints, and
// slide_help operation=troubleshoot remains callable.
func runStartupValidation() {
	ctx, cancel := context.WithTimeout(context.Background(), startupProbeTimeout)
	defer cancel()
	for _, line := range startupValidationReport(runProbes(ctx, startupProbes)) {
		stderrLogger.Println(line)
	}
}

// startupValidationReport turns probe results into stderr log lines.
func startupValidationReport(results []probeResult) []string {
	a := assessProbes(results)
	switch {
	case a.AllUnreached:
		lines := []string{"", "slide-mcp-server: WARNING - could not reach the Slide API at startup."}
		if len(results) > 0 {
			lines = append(lines, networkErrorHint(results[0].Err))
		}
		return append(lines, "The server will start anyway; slide_help operation=troubleshoot remains callable. Restart once connectivity is restored.")
	case a.AllRejected:
		return []string{
			"",
			"slide-mcp-server: WARNING - the Slide API rejected the API token at startup (HTTP 401).",
			tokenRejectedHint(),
			"The server is still running so slide_help remains callable, but every API-backed tool will return an auth error until the token is fixed.",
			"Run `slide_help operation=debug` from a chat (or `slide-mcp-server --doctor` from a shell) for per-permission results.",
		}
	}

	var lines []string
	if a.AnyOK {
		who := "connected to Slide"
		if id := accountIDFromProbes(results); id != "" {
			who += " (account " + id + ")"
		}
		lines = append(lines, "slide-mcp-server: "+who+".")
	} else {
		lines = append(lines, "slide-mcp-server: WARNING - the API token was accepted but none of the startup probes succeeded.")
	}
	if len(a.Missing) > 0 {
		lines = append(lines, "slide-mcp-server: NOTE - "+missingPermissionsHint(a.Missing))
	}
	for _, r := range a.OtherFailures {
		lines = append(lines, fmt.Sprintf("slide-mcp-server: WARNING - startup probe %s (%s) failed: %s", r.Probe.Name, r.Probe.Endpoint, probeDetail(r)))
	}
	return lines
}

// doctorCheck is one row in the doctor checklist.
type doctorCheck struct {
	Name   string
	Status string // "OK" | "FAIL" | "WARN"
	Detail string
}

// doctorHTTPTimeout bounds the unauthenticated reachability check.
const doctorHTTPTimeout = 10 * time.Second

// runDoctor is the --doctor subcommand.
func runDoctor() {
	os.Exit(runDoctorChecks(os.Stdout))
}

// runDoctorChecks probes everything that matters, prints a checklist to w
// and returns the process exit code: non-zero when no token is
// configured, the API is unreachable, the token is rejected, or no probe
// succeeds. Missing permissions are warnings: scoped tokens are a valid
// configuration.
func runDoctorChecks(w io.Writer) int {
	fmt.Fprintf(w, "slide-mcp-server v%s -- doctor\n", Version)
	fmt.Fprintf(w, "Base URL: %s\n", APIBaseURL)
	fmt.Fprintf(w, "Tools mode: %s\n", config.ToolsMode)
	fmt.Fprintln(w, strings.Repeat("-", 72))

	checks := []doctorCheck{}
	addCheck := func(name, status, detail string) {
		checks = append(checks, doctorCheck{Name: name, Status: status, Detail: detail})
	}

	if apiKey == "" {
		addCheck("API token configured", "FAIL", "no token provided via --api-key or SLIDE_API_KEY")
	} else {
		addCheck("API token configured", "OK", "token="+maskedAPIKey())
	}

	// Connectivity probe (DNS + TLS). Unauthenticated; any HTTP response
	// proves reachability.
	netStart := time.Now()
	netCheck := doctorCheck{Name: "Network reachability"}
	netClient := &http.Client{Timeout: doctorHTTPTimeout}
	resp, netErr := netClient.Get(APIBaseURL + "/")
	if netErr != nil {
		netCheck.Status = "FAIL"
		netCheck.Detail = netErr.Error()
	} else {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		netCheck.Status = "OK"
		netCheck.Detail = fmt.Sprintf("HTTP %d in %s", resp.StatusCode, time.Since(netStart).Round(time.Millisecond))
	}
	checks = append(checks, netCheck)

	var assessment probeAssessment
	probed := apiKey != "" && netErr == nil
	if probed {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		results := runProbes(ctx, doctorProbes)
		cancel()
		assessment = assessProbes(results)
		for _, r := range results {
			status := "OK"
			switch r.Outcome {
			case probeOK:
			case probeMissingPermission, probeForbidden:
				status = "WARN"
			case probeTokenRejected:
				status = "WARN"
				if assessment.AllRejected {
					status = "FAIL"
				}
			default:
				status = "FAIL"
			}
			name := r.Probe.Name
			if r.Permission != "" {
				name = fmt.Sprintf("%s (%s)", r.Probe.Name, r.Permission)
			}
			addCheck(name, status, probeDetail(r))
		}
		switch {
		case assessment.AllRejected:
			addCheck("Authentication", "FAIL", "every probe answered 401 - token invalid, revoked, or expired")
		case assessment.AnyOK:
			addCheck("Authentication", "OK", "token accepted")
		default:
			addCheck("Authentication", "FAIL", "token accepted, but it cannot read any probed endpoint")
		}
	}

	failed, warned := 0, 0
	for _, c := range checks {
		mark := "OK   "
		switch c.Status {
		case "FAIL":
			mark = "FAIL "
			failed++
		case "WARN":
			mark = "WARN "
			warned++
		}
		if c.Detail != "" {
			fmt.Fprintf(w, "[%s] %-44s %s\n", mark, c.Name, c.Detail)
		} else {
			fmt.Fprintf(w, "[%s] %s\n", mark, c.Name)
		}
	}
	fmt.Fprintln(w, strings.Repeat("-", 72))

	switch {
	case netErr != nil:
		fmt.Fprintln(w, "")
		fmt.Fprintln(w, strings.TrimSpace(`
Network probe failed. Check internet connectivity, then verify that
outbound HTTPS to api.slide.tech is allowed by any firewall or
zero-trust agent on this machine.`))
	case probed && assessment.AllRejected:
		fmt.Fprintln(w, "")
		fmt.Fprint(w, tokenRejectedHint())
	case probed && len(assessment.Missing) > 0:
		fmt.Fprintln(w, "")
		fmt.Fprintln(w, missingPermissionsHint(assessment.Missing))
	}

	if failed == 0 {
		if warned > 0 {
			fmt.Fprintf(w, "\nAll required checks passed (%d warning(s)).\n", warned)
		} else {
			fmt.Fprintln(w, "All checks passed.")
		}
		return 0
	}
	fmt.Fprintf(w, "\n%d check(s) failed.\n", failed)
	return 1
}
