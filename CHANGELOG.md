# Slide MCP Changes

## 2026-12-03 - v5.2.0 - Slide API v1.53.0, Microsoft 365 SaaS Backup, and a security/correctness audit

### Headline

v5.2.0 brings the server from Slide API v1.27.0 to v1.53.0 (59 new
endpoints), makes installation a one-line command with a guided setup,
and fixes the results of a full end-to-end audit. The new
`slide_saas` tool covers Slide SaaS Backup for Microsoft 365;
hypervisors, NAS agents, client reports, billing, and the alert-type
catalog land as operations on existing tools. A spec contract test now
drives all 172 operations through the MCP server and checks every
request against `docs/openapi.json`.

### Easy install and first run

- **One-line installers.** `curl -fsSL https://raw.githubusercontent.com/amcchord/slideMCP/main/install.sh | sh`
  (macOS/Linux) and `irm https://raw.githubusercontent.com/amcchord/slideMCP/main/install.ps1 | iex`
  (Windows) download the right release build, verify its SHA-256 against
  `checksums.sha256`, install without admin rights, and start setup.
  Re-running upgrades in place; `--uninstall` removes everything.
- **`slide-mcp-server setup` wizard.** Asks for the token with hidden
  input, checks it live (and says which areas it can't see), finds
  Claude Code, Codex, Cursor, VS Code, and Windsurf, and connects the
  ones you pick. JSON configs are backed up and merged without touching
  other servers. Claude Desktop is pointed at the one-click `.mcpb`
  rather than edited. `--yes`, `--hosts`, `--tools`, `--dry-run`, and
  `--remove` support unattended installs and clean removal. Running the
  binary with no token from a terminal (for example by double-clicking
  it) opens the wizard.
- **No-token first run no longer crashes.** Without a token the server
  starts in setup-needed mode: `slide_help` explains how to connect and
  every other tool replies with the exact steps for the user's app.
- `make install-claude-code` / `install-codex` now run `setup`;
  `make install-claude-desktop` no longer edits Claude Desktop's config
  (use the `.mcpb`).

### New Slide API coverage (v1.27.0 -> v1.53.0)

- **`slide_saas` (new tool)** - Microsoft 365 SaaS Backup: tenants,
  resources (mailboxes, OneDrive, SharePoint sites, groups/Teams),
  applications, backups and Discovery (start/cancel), recovery-point
  browse (cursor paging) and search, asset history, Share Link download
  links (expiry, redemption limits, revoke/revive), and cloud restores.
  `name_hint` resolves tenants and resources (including by email).
  `in_place_overwrite` restores require `full` mode.
- **`slide_agents`** - Hyper-V agentless protection
  (`list_hypervisor_capable_agents`, `connect_hypervisor`,
  `list/get/update_hypervisor`, `list/get_hypervisor_vm`, `protect_vm`),
  NAS backup of SMB shares (`create_nas`), `reset_services`, the
  `agent_type` filter, agent mode, backup interval, alert thresholds,
  and moving agents between clients. SMB passwords and passphrases are
  never echoed.
- **`slide_clients`** - per-client reports: create/update/delete,
  schedules (get/set/update/delete), and `send_report` (requires an
  explicit `report_id`; the assistant is told to confirm first).
- **`slide_admin`** - read-only billing: invoices, credit memos, quotes,
  subscriptions/licenses. PDFs are saved locally to `$SLIDE_DOWNLOAD_DIR`
  (default `<user cache dir>/slide-mcp-server/downloads`, owner-only
  permissions); the tool returns the path and SHA-256, never the bytes.
- **`slide_alerts`** - `list_types` / `get_type` alert catalog; new
  filters (client, hypervisor, tenant, type, category, priority, date
  range); triage ranks by the API's priority.
- **`slide_devices`** `multi_tenant`; **`slide_recovery`** `update_image`
  (NFS/iSCSI exposure), `boot_mods: enable_slide_agent`, `disk_bus: ide`,
  VM `purpose` / `vnc_enabled` / `force_boot_menu` / `passphrase`;
  **`slide_files`** push `restore_location` (`in_place_overwrite`
  requires `full`) and restore `passphrase`; snapshots report
  `verify_boot_duration_seconds` and `verify_service_status`.
- 403 errors name the token permission that is missing (Slide API
  tokens can now be permission-scoped and expire after 90 days by
  default).

### Security and privacy (behaviour changes)

- **No third-party egress by default.** `get_rdp_bookmark` returns the
  `.rdp` content inline instead of uploading it to slide.recipes, and VM
  responses no longer include a slide.recipes VNC viewer link carrying
  the VNC password. Both helpers return only with `--external-helpers`
  / `SLIDE_EXTERNAL_HELPERS=1` (the VNC link also needs
  `include_secrets=true`). The unreferenced `scripts/slide-mcp-bridge.js`,
  which sent the API key to slide.recipes, is deleted.
- **Secrets are redacted** from tool output unless a call passes
  `include_secrets=true`: VM `vnc_password`, image-export SMB
  `password`, WireGuard private keys and `.conf` bodies, IPsec PSKs.
  Creating or updating a WireGuard peer or IPsec connection still
  returns its own credential.
- **Every ID is validated** before it is placed in an API URL, and the
  request layer refuses dot-segments, `//`, and control characters.
  Previously an ID such as `../../device/<id>/shutdown/reboot?` was sent
  verbatim, and query parameters could be injected through IDs.
- **Nothing is written to stdout from tool handlers** (a failed RDP
  upload used to print a warning into the JSON-RPC stream).
- **Permission-aware errors and diagnostics.** 401 is explained as an
  invalid/expired token or a role without the permission; 403
  `err_insufficient_permissions` names the exact permission (from
  `permissions_gen.go`, generated from the spec); `err_saas_tenant_restricted`
  and 402 have their own guidance. Startup validation and `--doctor`
  check each permission separately instead of declaring the token
  rejected on one 403. `--debug` no longer includes API response bodies,
  the hostname, or full paths.
- **Rate limits:** ordinary 429s are retried for every method after the
  full `Retry-After`; long Slide pauses are reported with their resume
  time instead of being retried; 503 honours `Retry-After` for reads.
- **Cancellation:** each tool call has one 120-second deadline, and a
  host's `notifications/cancelled` stops its Slide requests. Calls the
  host already sent still finish if it simply closes stdin.
- `tools_mode` is case/space-insensitive (a value like `Safe` used to
  stop the extension from starting) and the API key is trimmed.

### Fixed (from the audit)

- **`boot_vm` NAT networking was impossible**: the `network_type` enum
  (`network`, `network-isolated`) did not match the API
  (`network-none`, `network-nat-shared`, `network-nat-isolated`,
  `network-hostonly`, `bridge`, `network-id`), and the guided prompt
  sent an invalid value. Present since v4.0.0.
- **`delete_wg_peer` always returned 404** (wrong `wg_peer` path).
- **`name_hint` only looked at the first 50 agents/devices/clients** and
  could pick a substring match on page 1 over an exact match on page 2.
  It now searches every page, and operations that change something act
  only on an exact name match (partial matches return
  `confirmation_required` with the candidate). Every response reports
  what a hint resolved to in `_resolved`.
- Rollups (`slide_overview`, `slide_backups status_for_*`,
  `slide_snapshots recent_for_agent`, `slide_alerts triage`) page through
  all results, use the API's server-side time and client filters, and
  return `partial` + `errors[]` instead of silently reporting zeros when
  a sub-request fails. `status_for_client` no longer mixes in other
  clients' agents from multi-tenant boxes; `recent_for_agent` honours
  `days`; backup status separates `canceled` from in-progress.
- Delete operations return JSON (plain text made Claude.ai report
  "Tool execution failed" for successful deletes).
- WireGuard peer create/update no longer loses the one-time private key
  when the follow-up network read fails.
- The client-name cache requested an invalid page size and could fire
  one failing request per list item; it now pages, backs off, and never
  holds its lock across HTTP.
- Enum and limit drift against the API (`sort_by`, `limit`, retention
  1 month, `image_type` `vhdx-dynamic` / `vmdk-flat`, DR-network
  parameters missing from schemas, `update_network` sending an
  unsupported field), tool annotations derived from each tool's real
  operations, wrong ID prefixes in LLM-facing text (VMs are `virt_`),
  and descriptions advertising operations that did not exist.

### MCP and dependencies

- `github.com/mark3labs/mcp-go` v0.56.0 -> v1.7.0. Stateless MCP
  `2026-07-28` clients are served via `server/discover`; the initialize
  handshake still negotiates up to `2025-11-25`. Tools advertise a
  top-level `title`; serverInfo has `title`/`websiteUrl`; `--debug`
  reports SDK and protocol versions.
- Go 1.26 minimum with `toolchain go1.27.4` (govulncheck reported
  reachable standard-library vulnerabilities on older toolchains);
  dependencies refreshed; release builds use `-trimpath`.
- CI adds staticcheck and govulncheck; `make lint vulncheck` runs the
  same pinned versions locally.
- `fields` / `format` / `hints` now work on the recovery, file, device,
  agent, admin, and client operations that build their own JSON.

### Repository hygiene

- Removed `test_scripts/` (scripts for tools retired in v3, a hard-coded
  demo API token, and captured account report output) and stopped
  tracking compiled binaries (`slide-mcp-server`, `release/`).
- Refreshed `docs/openapi.json` to v1.53.0; removed the v2-era
  `docs/TODO.md`; fixed stale paths in scripts and the docs index.
- The smoke test no longer fails its handshake check once `tools/list`
  exceeds the 64 KiB pipe buffer.

## 2026-07-18 - v5.1.0 - Reliability, cross-host contracts, and safe distribution

### Headline

v5.1.0 turns the existing feature-rich server into a release we can verify as a
system. It adds failure-injection tests around the Slide HTTP client, protocol
profiles for Anthropic and OpenAI hosts, a real production-binary stdio test,
distribution contracts, cross-platform CI, and a single fail-closed release
pipeline. There are no intentional tool or configuration breaking changes.

### API reliability and performance

- Every API operation has a 45-second hard deadline; individual HTTP requests
  also use a 20-second client timeout and response bodies are capped at 16 MiB.
- Rate limits use capped `Retry-After` backoff. Transient network/502/503/504
  retries apply only to idempotent GET/HEAD/OPTIONS requests, preventing a
  timed-out create/update call from being submitted twice.
- API error bodies redact the configured token before reaching logs or an LLM.
- Custom base URLs are normalized and must use HTTPS, except for loopback HTTP
  used by the deterministic test harness.
- Account inventory no longer performs an N+1 request tree. Clients, devices,
  and agents are fetched concurrently in three fully paginated streams, then
  joined deterministically without dropping unassigned devices, missing-client
  devices, or orphan agents. Health checks now paginate the complete account.

### MCP and permission contracts

- Upgraded `github.com/mark3labs/mcp-go` from v0.52.0 to v0.56.0.
- Enabled server-side input and output JSON Schema validation.
- Added compatibility profiles for Claude Desktop's established 2025-06-18
  MCP path and OpenAI Codex/current MCP 2025-11-25 behavior.
- Added a black-box test that builds the production executable, drives raw
  JSONL over stdio, verifies stdout stays protocol-clean, and requires clean
  shutdown when the host closes stdin.
- Added registry/schema/annotation/permission contracts for every operation.
  The new contract found and fixed `slide_agents/delete_passphrase`, which was
  incorrectly available in `safe` mode and advertised as non-destructive.

### Packaging and upgrades

- Corrected repository and stable-download links from the nonexistent
  `austinmcchord/slideMCP` path to `amcchord/slideMCP`.
- MCPB manifest remains on the current stable 0.3 spec and now declares the
  fixed tool catalog while marking MCP Prompts as runtime-generated.
- Added an architecture-selecting Linux launcher so one MCPB correctly runs on
  both amd64 and arm64 despite MCPB platform overrides selecting by OS.
- Restored the exact `macos-x64`, `macos-arm64`, `linux-x64`, `linux-arm64`, and
  `windows-x64` release names used by the retired installer. All macOS aliases
  contain the same signed and notarized universal executable.
- The stable unversioned `slide-mcp-server.mcpb` asset is preserved. Private
  sideloaded MCPBs still require reinstall because Claude only auto-updates
  official-directory extensions; the manifest is ready for directory review.

### Test and release harness

- Added deterministic tests for retry safety, rate-limit caps, cancellation,
  oversized responses, token redaction, pagination loops, inventory joining,
  base-URL policy, tool contracts, and bundle/version consistency.
- The live smoke test now always builds fresh, applies per-command timeouts,
  and covers tools, help, name resolution, handshake, Prompts, Resources,
  `--doctor`, and the secret-masked debug bundle.
- Added GitHub Actions jobs for race tests, `go vet`, cross-compilation,
  ShellCheck, full release-package verification, and Anthropic's official MCPB
  manifest validator.
- Replaced several stale v3-era signing/release scripts with one production
  pipeline. It requires a clean committed `main`, verifies all version
  declarations, signs/notarizes, validates checksums and legacy aliases, and
  refuses to tag or publish unless the embedded Mac executable satisfies
  Apple's notarization requirement.

## 2026-05-15 - v5.0.3 - Hotfix: include structuredContent in tool responses

### Symptom

Every API-backed tool returned a generic `<error>Tool execution failed</error>`
to the LLM, while the underlying MCP traffic logged by Claude Desktop
(at `~/Library/Logs/Claude/mcp-server-Slide Backup.log`) showed the
server returning clean JSON-RPC results. Only `slide_help` operations
worked correctly. The contrast made the bug nearly invisible without a
transport-level capture.

### Root cause

Every tool except `slide_help` declares an `outputSchema` via
[`output_schemas.go`](output_schemas.go). The MCP 2025-11-25 spec the
client negotiates makes `structuredContent` MANDATORY in the response
when a tool advertises `outputSchema`. We were using
`mcp.NewToolResultText(text)` which sets `content` only and omits
`structuredContent`, so Claude.ai's tool-execution layer rejected each
response as a schema violation and surfaced "Tool execution failed" to
the LLM. `slide_help` was unaffected because it has no `outputSchema`
declared, so the client didn't validate it.

### Fix

`adaptToolHandler` in [`registry.go`](registry.go) now parses every
successful text response into a JSON value and returns BOTH `content`
(unchanged text) and `structuredContent` (parsed value) on every tool
call. Schema-aware clients see structuredContent; legacy clients see
the same text content as before. Backwards-compatible.

If the response text isn't valid JSON (which should never happen for
our handlers, but guards against future regressions), the dispatcher
falls back to text-only - identical to pre-v5.0.3 behaviour.

### How to confirm

After upgrade, the JSON-RPC result for any tool call carries a top-level
`structuredContent` field matching the same JSON that's in the `text`
content. From a shell:

```
slide-mcp-server --tool slide_devices --args '{"operation":"list"}' | jq .
```

In Claude Desktop, tools like `slide_devices list`, `slide_overview
health`, `slide_overview inventory`, and
`list_all_clients_devices_and_agents` now return real data instead of
"Tool execution failed".

## 2026-05-15 - v5.0.2 - Add debug surface for diagnosing tool-call failures

### Headline

When a tool call fails in Claude Desktop, the LLM often only sees a
generic `<error>Tool execution failed</error>` with no useful detail.
v5.0.2 ships a comprehensive debug command accessible TWO ways:

- **From a chat**: `slide_help operation=debug` returns a structured
  JSON payload the LLM can paraphrase to the user. The LLM is now
  instructed (in the slide_help tool description) to call this
  immediately whenever a tool returns `isError=true` or the LLM
  observes a generic execution failure.
- **From a shell**: `slide-mcp-server --debug` prints the same payload
  as pretty JSON and exits 0. Works even without an API token set.

Both surfaces emit:

- Server info: version, Go version, OS/arch, hostname, pid, executable path.
- Runtime: uptime, goroutine count, heap/sys memory, CPU count.
- Config: tools_mode, base_url, disabled_tools, api_key shape
  (`tk_xxxx...XX (len=48)` - safe to paste; never the full token).
- Environment: which SLIDE_* env vars are set (api_key masked too).
- DNS: live resolution of `api.slide.tech` with latency.
- TLS: live HEAD against base_url with certificate subject / issuer /
  expiry and connect latency.
- Live API probes: GET /v1/account, /v1/client, /v1/device, /v1/agent
  with HTTP status, latency, and a 300-char body excerpt. This is the
  killer feature - the user can see EXACTLY what the Slide API is
  returning right now, not a guess.
- name_resolver cache: per-kind count and age, so resolution misses
  can be diagnosed.
- recent_logs: last 200 stderr lines captured in a ring buffer
  (startup messages, auth warnings, anything log.Printf'd).
- generated_at timestamp.

### Implementation notes

- New [`debug.go`](debug.go) holds the capture buffer, the stderr tee
  writer, and `gatherDebugInfo()`. log.SetOutput is wired through the
  tee from `init()`, so every `log.Printf` call ends up in the buffer
  in addition to stderr.
- [`doctor.go`](doctor.go)'s startup validation now writes through
  `stderrLogger` (also tee'd into the capture buffer) instead of raw
  `fmt.Fprintln(os.Stderr, ...)` so the recent-logs section of a debug
  dump includes both the "connected to Slide as ..." success message
  and the multi-line auth-failure remediation.
- The api_key field is masked everywhere: only `<first4>...<last2> (len=<n>)`
  is emitted. No other secrets appear in the payload. Safe to paste
  into any support thread or GitHub issue.
- `--debug` is allowed without an API key configured (so users can
  diagnose "why isn't my key being picked up?"). The startup-validation
  check that previously blocked missing-key invocations now only
  applies when neither `--doctor` nor `--debug` is passed.
- Permission tier respected: `slide_help operation=debug` works in
  every tier including `read-only`. Cannot be disabled via
  `--disabled-tools` (same special-case as the rest of slide_help).

### How to use it

If a tool call fails in Claude Desktop, ask Claude:

> "Run slide_help debug and show me the output."

Claude will call `slide_help operation=debug`, get back the full
structured payload, and either paste it verbatim or summarise the
broken pieces. Copy the payload into a GitHub issue or support
thread - it's already masked.

For CI / scripted health checks:

```
slide-mcp-server --debug | jq '.api_probes.account.status'
```

## 2026-05-14 - v5.0.1 - Hotfix: don't kill stdio server on startup token probe

### Symptom

Every tool call from Claude Desktop returned "Failed to call tool"
when the user-config-stored API token didn't validate immediately at
startup. The v5.0.0 startup validation called `os.Exit(2)` on a 401
from `/v1/account`, which killed the MCP stdio transport before
Claude Desktop could send `initialize` - so the host saw cached tool
metadata, tried to call tools, and got transport errors with no
useful diagnostic.

### Fix

- `runStartupValidation` no longer calls `os.Exit` on any path. Auth
  failures, network failures, and unknown errors all log a clear
  remediation message to stderr (which Claude Desktop surfaces in its
  extension log panel) and let the server keep running. Each
  subsequent tool call returns the same friendly per-status `APIError`
  hint, and `slide_help operation=troubleshoot` stays callable so the
  LLM can guide the user to a fix.
- The startup probe now runs in a background goroutine so it never
  blocks the MCP `initialize` handshake on a network round-trip to
  Slide. The stdio server comes up immediately.
- Fixed misleading "0 account(s) visible" log when `/v1/account`
  responds without a `pagination.total` field (it usually does);
  the success log now reads `connected to Slide as <account_name>`.
- `.mcpb` manifest copy refresh: the API-token field title now shows
  a literal `tk_xxxxxxxxxxxx_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxx` example
  so users see what shape to paste; the tool-permissions field title
  spells out the three valid values. Native dropdown / placeholder
  support is blocked on
  [modelcontextprotocol/mcpb#165](https://github.com/modelcontextprotocol/mcpb/issues/165)
  which is not yet merged.

### What's unchanged

- Same v5.0.0 tool surface, same signing pipeline, same `.mcpb` shape.
- API key handling is unchanged; the same token that worked in
  `slide-mcp-server --doctor` from the CLI now also works from the
  Claude Desktop extension. Tokens that DON'T work just surface the
  error visibly instead of crashing the server.

## 2026-05-14 - v5.0.0 - Novice-first pass: discoverability + fuzzy names + doctor

### Headline

v5.0.0 makes slide-mcp-server reach for itself. The LLM now picks this
extension automatically whenever the user mentions Slide, BCDR,
backups, snapshots, restores, recovery VMs, file recovery, disaster
recovery, alerts, or any MSP workflow - no "use the Slide MCP"
prompting required. Operators never have to memorise `a_xxxxxxxxxxxx`
IDs: every tool that wants an `agent_id` / `device_id` / `client_id`
also accepts `name_hint` and the server fuzzy-resolves it. First-run
errors carry novice-friendly remediation steps; `slide-mcp-server
--doctor` self-diagnoses token / network / endpoint problems.

### Headline new surfaces

- **`slide_help`** - new top-level tool with operations
  `getting_started`, `examples`, `glossary`, `troubleshoot`,
  `list_prompts`, `list_resources`, `what_can_you_do`. Read-only and
  always available, even in `read-only` mode; cannot be disabled via
  `--disabled-tools`. Content lives in [`docs/help/*.md`](docs/help/)
  and is embedded via `//go:embed` (no network).
- **`/slide.welcome`** - new slash-command prompt that seeds Claude
  with a one-message intro listing the trigger vocabulary, active
  permission tier, and 5 example questions to try.
- **`slide://welcome`**, **`slide://help/glossary`**,
  **`slide://help/troubleshoot`** resources serve the same markdown
  primer / glossary / troubleshooting FAQ at conversation start, no
  API calls required.

### Discoverability ("when should the LLM reach for me?")

- **Rewritten `serverInstructions()`** ([server.go](server.go)). The
  first sentence is now the literal "use slide-mcp-server whenever the
  user mentions ..." trigger-vocabulary list (Slide / BCDR /
  business continuity / disaster recovery / backup / snapshot / restore
  / recovery VM / image export / DR network / Slide alert / unresolved
  alert / audit log / MSP client / Slide agent / protected system /
  ...). Also adds an inline glossary, an active-permission-tier note,
  6 worked example user prompts mapped to their canonical first tool
  call, and an explicit "call slide_help getting_started if you don't
  know where to start" fallback.
- **Every tool's `Description` now leads with a
  "REACH FOR THIS whenever the user mentions ..." sentence** so the
  trigger vocabulary appears in tool-relevance scoring too. Reworded
  consistently across `slide_overview`, `slide_files`,
  `slide_recovery`, `slide_audit`, `slide_clients`, `slide_admin`,
  `slide_agents`, `slide_devices`, `slide_snapshots`, `slide_backups`,
  `slide_alerts`, and `list_all_clients_devices_and_agents`.
- **`TestTriggerVocabularyCoverage`** in
  [`server_test.go`](server_test.go) is a regression check that asserts
  every canonical phrase still appears in at least one description or
  the server instructions. Catches accidental deletions during future
  refactors.

### Server-side fuzzy name resolution (`name_hint`)

- **New [`name_resolver.go`](name_resolver.go)**. Resolves a free-form
  `name_hint` (hostname, display name, client name, or any substring,
  case-insensitive) to the canonical `agent_id` / `device_id` /
  `client_id` server-side. 15-minute cache, automatic refresh on a
  miss. Match precedence: exact > prefix > substring, stop at first
  non-empty tier (deterministic; no Levenshtein for predictability).
- **0 matches** -> structured `{"name_hint_error":"no_match",...}`
  response with a suggestion to call `slide_overview inventory`.
- **1 match** -> the resolved ID is written into args, the operation
  proceeds normally, and the response carries a top-level `_resolved`
  block describing what got picked so the LLM can confirm to the user.
- **2+ matches** -> structured
  `{"name_hint_error":"ambiguous","candidates":[...]}` response with
  up to 10 candidates so the LLM can ask the user to pick one.
- **Wired into** `slide_overview` (for_client / for_device),
  `slide_files` (search / versions), `slide_backups` (start /
  status_for_client / status_for_device / recent_for_agent),
  `slide_snapshots` (recent_for_agent), `slide_clients`
  (get/update/delete), `slide_devices` (every single-device op), and
  `slide_agents` (every single-agent op plus create/pair which
  resolve a device).
- Schema updates: every affected tool's properties include a
  `name_hint` field; conditional `allOf` blocks use a new `reqEither`
  helper so either `*_id` OR `name_hint` satisfies the requirement.
- Dispatcher-level: [`base_handler.go`](base_handler.go) consumes
  per-operation `ResolutionSpec` entries from each tool's
  `CreateToolConfigWithResolutions` call. Individual operation
  handlers continue to `requireString(args, "agent_id")` unchanged -
  the resolver populates args before dispatch.

### Response affordances

- **`next_steps`** array appended to every response with 1-3
  curated follow-up suggestions, e.g. after `slide_files search` the
  caller gets a hint to call `slide_files versions agent_id=... path=...`
  next. Suppressed with the new cross-cutting `hints=off` argument.
- **`_resolved`** block (see name_hint above) carries
  `{"id","name","kind","detail"}` so the LLM can show the user which
  entity it auto-resolved when name_hint was used.
- Both fields are spliced into the JSON envelope by
  [`format.go`](format.go) via [`hints.go`](hints.go); per-handler
  code does not change.

### Startup validation + `--doctor`

- **Token validation on startup** ([`doctor.go`](doctor.go)). Before
  the stdio server comes up, a single `GET /v1/account?limit=1` probe
  confirms the token is accepted. On 401/403 the server exits with a
  multi-line, novice-friendly remediation message pointing at
  console.slide.tech. On network errors it logs a warning and stays
  alive so `slide_help operation=troubleshoot` remains callable. Skip
  with `--skip-startup-validation`.
- **`slide-mcp-server --doctor`** - new self-check subcommand that
  probes token + connectivity + a sample read against each major
  endpoint family (`/v1/account`, `/v1/client`, `/v1/device`,
  `/v1/agent`), prints an `OK / FAIL` checklist, and exits non-zero on
  any failure. Idempotent; safe to wire into CI.

### Error message polish

- **`APIError.Error()`** ([`api.go`](api.go)) now carries novice-
  friendly per-status hints:
  - 401: "your Slide API token was rejected. Generate a fresh one at
    https://console.slide.tech under My Settings -> API Tokens ..."
  - 403: "your token doesn't have access to this resource, or your
    user role lacks the required permission ..."
  - 404: detects `a_` / `d_` / `c_` / `s_` / `v_` prefixes in the
    endpoint and explains what kind of ID was 404'd.
  - 429 / 5xx: pointer at status.slide.tech for incident lookup.
- **Unknown operation errors** ([`base_handler.go`](base_handler.go))
  now include a Levenshtein-based did-you-mean (`unknown operation
  "searh" ... did you mean "search"?`) plus the full list of valid
  operations for the tool.

### Cross-cutting parameter additions

- New `hints=on|off` on every list/single response shape. Default
  `on`; `off` suppresses the `next_steps` array described above.
- New `name_hint=<string>` on every tool that takes an `agent_id`,
  `device_id`, or `client_id` (see fuzzy resolution section above).

### Manifest + README

- [`dxt/manifest.json`](dxt/manifest.json): punchier `description`,
  rewritten `long_description` highlighting trigger vocabulary,
  example questions, and `name_hint`; `user_config.tools_mode` now
  has an `enum` constraint + friendlier copy.
- [`README.md`](README.md): new "What to ask first" section near the
  top with 7 copy-paste example questions, plus a dedicated
  "name_hint: no IDs to memorise" subsection. `slide_help` listed in
  the meta-tools table; `--doctor` and `--skip-startup-validation`
  documented in the CLI argument table.

### Things that did NOT change

- All 11 v4 meta-tools' operation enums are preserved (additive only).
- Permission tier semantics, signing pipeline, `.mcpb` build/release
  flow, Slide API endpoint coverage (still v1.27.0).
- All v4 prompts and resources keep their URIs; v3
  `slide://context/clients-devices-agents` is still an alias for
  `slide://overview/inventory`.

### Migration table

| If you were doing this in v4...           | In v5...                                          |
|--------------------------------------------|---------------------------------------------------|
| Resolving hostnames via `slide_overview inventory` then matching | Just pass `name_hint=<hostname>` directly         |
| Parsing the bare response JSON                | Same shape - now with optional `next_steps` and `_resolved` siblings. `hints=off` to suppress |
| Manually testing the token after install     | `slide-mcp-server --doctor` (or wait for startup validation to fail loudly) |
| Telling Claude "use the Slide MCP for this"  | Not needed - the trigger vocabulary covers it     |

---

## 2026-05-11 - v4.0.0 - Ground-up overhaul for Claude Desktop end users

### Headline

v4.0.0 reshapes the entire tool surface around the actual questions
an MSP technician asks Claude Desktop ("did backups run last night for
ACME?", "find Q4-budget.xlsx on Bob's laptop and restore it",
"are all my Slide boxes healthy?"), adopts modern MCP primitives
(Prompts, URI-templated Resources, structured outputs, tool
annotations), plugs the highest-value Slide API gaps (file search and
audit logs were not exposed in v3), and trims ~3,000 LoC of legacy
docs/reports/presentation tooling that the LLM can compose from raw
data anyway.

### New capabilities

- **`slide_files`** - the headline new tool. Search filenames across
  every snapshot for an agent (Slide API v1.27.0 `FileSearch`), list
  snapshot versions of a path (`PathVersion`), then create a restore,
  browse it, or push files back to the protected system. Single tool
  covers the entire "find and recover X" workflow.
- **`slide_audit`** - account audit log queries (Slide API v1.27.0
  `Audits` / `AuditByID` / `AuditActions` / `AuditResources`). Includes
  a `recent` convenience op for "what changed in the last N hours?".
- **`slide_overview`** - inventory + per-account health summary, plus
  `for_client` and `for_device` deep views that join devices, agents,
  and open alerts in one call. Replaces the v3
  `list_all_clients_devices_and_agents` top-level tool (the old name
  still works as a backward-compat alias).
- **`slide_recovery`** - consolidates v3's `slide_vms`, image-export
  surface from `slide_restores`, and `slide_networks` into one
  task-oriented tool. `boot_vm`, `export_image`, `create_network`,
  `create_wg_peer`, and friends.
- **`slide_clients`** + **`slide_admin`** - splits the v3
  `slide_user_management` mega-tool into the two halves an MSP
  actually thinks about: client CRUD vs user/account admin.
- **`slide_backups status_for_client` / `status_for_device` /
  `recent_for_agent`** - one-call answers to "did backups run for X?".
- **`slide_alerts triage`** - groups unresolved alerts by severity hint
  and returns the worst-first list for prioritised remediation.
- **`slide_snapshots recent_for_agent`** - one-call "what restore
  points do I have for X?".

### Modern MCP primitives

- **5 MCP Prompts** wired via `srv.AddPrompt`. Surface in Claude
  Desktop's slash-command UI:
  - `/slide.daily-status [client] [hours]` - daily ops summary
  - `/slide.triage-alerts` - prioritised unresolved alert review
  - `/slide.restore-file [filename] [agent]` - guided file recovery
  - `/slide.boot-recovery-vm [agent]` - guided VM recovery
  - `/slide.dr-runbook [device]` - generates a tailored DR runbook
    grounded in the device's real agents and snapshots.
- **9 MCP Resources** (up from 1), including URI-templated
  `slide://client/{client_id}`, `slide://device/{device_id}`,
  `slide://agent/{agent_id}`, plus static `slide://overview`,
  `slide://overview/health`, `slide://alerts/unresolved`,
  `slide://audit/recent`, and a live-cached `slide://docs/openapi`.
  The legacy `slide://context/clients-devices-agents` URI keeps
  working as an alias.
- **Tool annotations** on every tool: `readOnlyHint`,
  `destructiveHint`, `idempotentHint`, `openWorldHint`. Claude Desktop
  uses these to skip confirmation prompts on safe reads.
- **Output schemas** on every tool. Permissive but signal "structured
  object response" to clients that render `outputSchema`.
- **Token-conscious response shape**. Every list/get op accepts:
  - `format=summary|compact|detailed` - default `summary` for lists
    (one-line entries) and `compact` for single-object responses.
    `detailed` is the v3 `MarshalIndent` behaviour.
  - `fields=a,b,c` - JSON projection. Drops everything else from each
    entry / from the response object.
  - Lists always include `pagination.next_offset` and `count`.

### Reliability

- Reworked HTTP client (in [`api.go`](api.go)):
  - Honours `Retry-After` header on 429s (header preferred,
    exponential backoff fallback).
  - Single retry on transient 5xx (502 / 503 / 504).
  - Sets `User-Agent: slide-mcp-server/4.0.0` and `Accept:
    application/json` on every request.
  - Errors return a structured `*APIError` with `method`, `endpoint`,
    `status`, body, and a per-status hint (e.g. "check that
    SLIDE_API_KEY is valid" on 401/403).

### Permission tiers

Collapsed from four (`reporting`/`restores`/`full-safe`/`full`) to
three (`read-only`/`safe`/`full`). Legacy mode names are silently
mapped:

  - `reporting` -> `read-only`
  - `restores` -> `safe`
  - `full-safe` -> `safe`
  - `full` -> unchanged

`safe` is the new default. `slide-mcp-server --tools <legacy-name>`
keeps working unchanged.

### Retired (~3,000 LoC removed)

- **`slide_docs`** ([`tools_docs.go`](tools_docs.go), 911 LoC) was a
  hardcoded fake doc index. Replaced by the live-cached
  `slide://docs/openapi` resource.
- **`slide_presentation`** ([`tools_presentation.go`](tools_presentation.go),
  333 LoC) - GitHub-fetched runbook templates. Replaced by the
  `/slide.dr-runbook` and `/slide.daily-status` prompts that ground in
  the user's own data.
- **`slide_reports`** ([`tools_reports.go`](tools_reports.go), 1033
  LoC) - power-user pre-baked reports. The LLM composes these from
  `slide_overview` + `slide_backups status_for_*` now.
- **`slide_meta`** ([`tools_meta.go`](tools_meta.go), 746 LoC) -
  fully absorbed into `slide_overview` + Resources. The old
  `listAllClientsDevicesAndAgents` helper is preserved in
  [`overview_helpers.go`](overview_helpers.go) and reachable via the
  backward-compat `list_all_clients_devices_and_agents` tool name.
- **`slide_vms`**, **`slide_restores`** (image export bits),
  **`slide_networks`** - merged into `slide_recovery`.
- **`slide_user_management`** - split into `slide_clients` +
  `slide_admin`.
- The `--enable-reports` and `--enable-presentation` CLI flags +
  `SLIDE_ENABLE_REPORTS` / `SLIDE_ENABLE_PRESENTATION` env vars are
  gone (the tools they gated are gone). The flags being absent
  silently no-ops; nobody's `claude_desktop_config.json` will fail to
  start because of it.

### Migration table (old -> new)

| v3 tool / op                                  | v4 equivalent                                               |
|-----------------------------------------------|-------------------------------------------------------------|
| `list_all_clients_devices_and_agents`         | `slide_overview operation=inventory` (legacy name still works) |
| `slide_meta operation=get_snapshot_changes`   | compose via `slide_snapshots recent_for_agent`              |
| `slide_meta operation=get_reporting_data`     | compose via `slide_backups status_for_client`               |
| `slide_user_management list_clients/...`      | `slide_clients list/...`                                    |
| `slide_user_management list_users/get_account/...` | `slide_admin list_users/get_account/...`               |
| `slide_vms ...`                               | `slide_recovery list_vms/boot_vm/...`                       |
| `slide_restores list_images/create_image/...` | `slide_recovery list_images/export_image/...`               |
| `slide_restores list_files/create_file/...`   | `slide_files list_restores/create_restore/...` *(new file-search ops added on top)* |
| `slide_networks ...`                          | `slide_recovery list_networks/create_network/...`           |
| `slide_docs ...`                              | resource read of `slide://docs/openapi` (or just ask)       |
| `slide_presentation get_runbook_template`     | `/slide.dr-runbook` MCP prompt                              |
| `slide_reports get_daily_report`              | `/slide.daily-status` MCP prompt                            |

### Tests

- New [`server_test.go`](server_test.go) covers: every v4 tool +
  operation is registered, prompts/list and resources/list advertise
  the v4 surface, legacy permission-tier names are aliased correctly,
  `slide_files search` end-to-end against an httptest server,
  `slide_audit recent` end-to-end against an httptest server,
  `parseRetryAfter` handles delta-seconds and HTTP-date forms,
  one-shot CLI rejects disabled and unknown tools.

### Files touched

- Added: [`tools_overview.go`](tools_overview.go),
  [`tools_files.go`](tools_files.go),
  [`tools_recovery.go`](tools_recovery.go),
  [`tools_audit.go`](tools_audit.go),
  [`tools_clients.go`](tools_clients.go),
  [`tools_admin.go`](tools_admin.go),
  [`api_files.go`](api_files.go), [`api_audit.go`](api_audit.go),
  [`format.go`](format.go), [`annotations.go`](annotations.go),
  [`output_schemas.go`](output_schemas.go),
  [`prompts.go`](prompts.go), [`resources.go`](resources.go),
  [`overview_helpers.go`](overview_helpers.go).
- Rewritten: [`registry.go`](registry.go), [`server.go`](server.go),
  [`config.go`](config.go), [`main.go`](main.go),
  [`tools_alerts.go`](tools_alerts.go),
  [`tools_backups.go`](tools_backups.go),
  [`tools_snapshots.go`](tools_snapshots.go),
  [`server_test.go`](server_test.go).
- Updated HTTP client: [`api.go`](api.go) (Retry-After + 5xx retry +
  structured `APIError`).
- Bumped: [`Makefile`](Makefile) `VERSION = v4.0.0`,
  [`dxt/manifest.json`](dxt/manifest.json) version + long_description
  + tools_mode default + description, [`config.go`](config.go)
  `Version = "4.0.0"`.
- Deleted: `tools_docs.go`, `tools_presentation.go`,
  `tools_reports.go`, `tools_meta.go`, `tools_restores.go`,
  `tools_vms.go`, `tools_networks.go`, `tools_user_management.go`.

---

## 2026-05-10 - v3.1.0 - Drag-and-drop install + retire Fyne installer

### Headline

The recommended install path for Claude Desktop is now a single
`slide-mcp-server.mcpb` file you drag onto Claude Desktop's Extensions
screen. The bundle is signed and notarized; Claude Desktop prompts for
your Slide API token, stores it in its own per-user state, and selects
the right binary for your OS at runtime.

### Build

- One universal `.mcpb` ([dxt/manifest.json](dxt/manifest.json),
  manifest_version `0.3`) that contains:
  - macOS universal binary (lipo'd Apple Silicon + Intel)
  - Linux amd64 + arm64
  - Windows amd64
  Selected at runtime via the manifest's `platform_overrides`. ~17 MB.
- New [`Makefile`](Makefile) targets:
  - `build-universal-darwin` - lipo'd Mac binary
  - `pack-dxt` - unsigned bundle for dev iteration
  - `pack-dxt-signed` - signed + notarized bundle for release
    (requires `DEVELOPER_ID` + `KEYCHAIN_PROFILE`)
  - `verify-dxt` - validates the manifest and runs the host binary
  - `notarize-darwin-universal` - signs + notarizes + staples the
    universal binary that ships inside the .mcpb
- File targets for every per-platform binary so `make` only rebuilds
  what's stale.
- Polished `.mcpb` metadata: 4-size + light/dark icon set
  ([dxt/icons/](dxt/icons/)), repository / license / privacy URLs,
  long_description covering the v1.27.0 feature surface, softer
  `api_key` prompt explaining what the token authorizes.

### API key handling

- The `.mcpb` flow uses Claude Desktop's `user_config.api_key` UI
  (`sensitive: true, required: true`). Claude Desktop owns the secret;
  the MCP never writes the API key to `claude_desktop_config.json` itself.
- The `--api-key` flag and `SLIDE_API_KEY` env var continue to work for
  Claude Code, Cursor, CI, and Docker. Modern hosts (Claude Code, Cursor)
  also support `${SLIDE_API_KEY}` expansion in their JSON configs so the
  literal token doesn't have to live in the file.
- Native OS keychain support is queued as a v3.2.0 stretch goal; not
  needed for the drag-drop UX so it's deferred.

### Distribution

- `scripts/release-all-in-one.sh` now signs + notarizes the universal
  binary, builds the .mcpb, and uploads it as the headline release asset.
  The README links to the unversioned
  `releases/latest/download/slide-mcp-server.mcpb` URL so the link never
  has to change per release.
- Per-platform tarballs (including a new `darwin-universal.tar.gz`) are
  still published for `claude mcp add` / Cursor / CI users.

### Retired

- The entire `Installer/` directory (Fyne GUI app, ~660 LOC, separate
  `go.mod`, CGO/OpenGL build deps, MCP-Installer.png + icon.go, separate
  signing scripts, `releases/`). Its only differentiator was Claude
  Desktop install, which the .mcpb does better and with no extra app to
  ship. The icon source lives at `dxt/icon-source-1024.png` for posterity.
- `Makefile` targets `build-installer`, `build-installer-all`, and
  `build-complete` are gone.
- README "GUI Installer (Recommended)" section + screenshots replaced by
  the new "⚡ Install" section at the top.

### Documentation

- New [`AGENTS.md`](AGENTS.md) at the repo root. Repository-level
  instructions for AI coding assistants (Claude Code, Cursor, Codex,
  etc.) using the universal `AGENTS.md` convention. Documents the
  meta-tools architecture, drag-drop install philosophy, permission
  tiers, and links to the canonical reference docs.
- New [`docs/SIGNING.md`](docs/SIGNING.md) - the canonical reference for
  the macOS sign + notarize + verify pipeline. Documents all 10+
  macOS quirks that bit us (Apple's DER `.cer` vs PEM, OpenSSL 3.x
  PKCS#8 vs `security`'s PKCS#1, `.p12` rejection on modern macOS,
  the `add-trusted-cert -r trustAsRoot` chain-validation trap, the
  stapler Error 73 limitation on raw Mach-O, the misleading
  `spctl --type execute` rejection, app-specific password expiry,
  Make subshell env-var inheritance, Makefile quoting). Includes a
  troubleshooting matrix and a known-good cert-rotation procedure.
- [`docs/CODE_SIGNING.md`](docs/CODE_SIGNING.md) is now a thin redirect
  to `SIGNING.md`.

### Code signing helper

- New `scripts/setup-signing.sh` (personal, gitignored automatically by
  the existing `**/setup-signing.sh` rule). Idempotent walkthrough that:
  - Detects any existing `Developer ID Application` identity and skips
    the cert flow if present.
  - Otherwise generates a 2048-bit RSA key + CSR locally, opens the
    Apple Developer portal in the browser, waits for the resulting
    `.cer` to land in `~/Downloads/`, and imports both into the login
    keychain via a temporary password-less `.p12`.
  - Reads `APPLE_ID` + `APP_SPECIFIC_PASSWORD` from
    `scripts/release-env.sh` if it exists; otherwise prompts (with
    masked input for the password).
  - Auto-detects the Team ID from the installed identity.
  - Creates a `slide-mcp-release` notarytool keychain profile.
  - Atomically rewrites `scripts/release-env.sh` (mode 600, gitignored)
    with `DEVELOPER_ID`, `KEYCHAIN_PROFILE`, `APPLE_TEAM_ID`,
    `APPLE_ID`, `APP_SPECIFIC_PASSWORD`.
  - Smoke-signs a throwaway binary as proof, then offers to run
    `make pack-dxt-signed` immediately.
- Flags: `--check` (read-only sanity check), `--force` (re-create
  notarytool profile), `--cleanup` (escape hatch).
- New `make doctor-signing` target that runs `setup-signing.sh --check`.
  Also called as a non-fatal section of `make doctor`.
- `make sign-macos` and `make notarize-darwin-universal` errors now
  point at `source scripts/release-env.sh` and
  `./scripts/setup-signing.sh` instead of just printing CLI args.

### Files touched

- Edited: [`Makefile`](Makefile) (rewritten as drag-drop centric;
  doctor-signing target; friendlier signing-prereq errors),
  [`dxt/manifest.json`](dxt/manifest.json) (multi-platform overrides +
  metadata polish), [`dxt/README.md`](dxt/README.md),
  [`scripts/release-all-in-one.sh`](scripts/release-all-in-one.sh)
  (signs+notarizes the universal binary, packs and uploads .mcpb),
  [`README.md`](README.md) (rewritten install section, retired GUI
  installer, new code-signing setup subsection),
  [`config.go`](config.go) (`Version = 3.1.0`).
- New: `dxt/icons/icon-{16,32,128,256}-{light,dark}.png`,
  `dxt/icon.png` (256), `dxt/icon-source-1024.png` (preserved from the
  retired Installer), [`scripts/verify-dxt.sh`](scripts/verify-dxt.sh),
  `scripts/setup-signing.sh` (gitignored).
- Deleted: `Installer/` (entire directory).

## 2026-05-10 - v3.0.0 - SDK migration + Slide API v1.27.0 coverage

### Architecture

- **Migrated to the official Go MCP SDK** ([`github.com/mark3labs/mcp-go v0.52.0`](https://pkg.go.dev/github.com/mark3labs/mcp-go)).
  - The hand-rolled `bufio.Scanner` JSON-RPC loop in the previous `server.go`
    is gone; we now wire tools via `server.NewMCPServer` + `server.ServeStdio`.
  - Each `getXxxToolInfo()` descriptor is converted to an `mcp.Tool` via
    `mcp.NewToolWithRawSchema` so the existing rich JSON schemas (with
    `allOf` / `if` / `then` / `required`) are preserved untouched.
  - Tool handlers continue to use the same `func(map[string]interface{}) (string, error)`
    signature; they are wrapped by `adaptToolHandler` for the SDK.
  - The mode-aware permission filter is now an `mcp.ToolFilterFunc` so
    `tools/list` always reflects the live `--tools` configuration.
- **Initial context is now an MCP resource** at
  `slide://context/clients-devices-agents`. The non-spec `initialContext`
  field we used to stuff into the `initialize` response is removed.
- Latest MCP protocol version (`2025-06-18`+) is advertised by the SDK.
- The `--tool` / `--args` one-shot CLI mode is preserved (calls handlers
  directly without going through the SDK transport), so existing
  `scripts/show_mcp_context.sh` style integrations keep working.

### Slide API v1.27.0 surface coverage

New operations added without growing the tool count:

- `slide_agents`: `list_services`, `update_services`, `set_schedule`,
  `clear_schedule`, `pause_backups`, `resume_backups`, `set_retention`,
  `set_restore_defaults`, `set_volumes`, `set_file_index_enabled`,
  `set_timezone`, `set_comments`, `update_alert_config`.
- `slide_devices`: `get_network`, `update_network`, `list_vlans`, `get_vlan`,
  `create_vlan`, `update_vlan`, `delete_vlan` (plus list/get responses now
  expose `device_warranty_expiration_date` and `network_update_pending`).
- `slide_snapshots`: `get_service_verification` (and list/get responses now
  expose `verify_service_status`).
- `slide_user_management`: `get_user_avatar`.
- `slide_networks`: new `vlan_tag` parameter on `create` / `update` for
  bridge-lan networks bound to a specific VLAN tag on the bridge device.

The `Agent` and `Device` Go structs now decode every new field from
v1.27.0 (`backup_schedule`, `local_retention_policy`, `default_restore_settings`,
`volumes`, `volumes_include_default`, `alert_configs`, `comments`, `timezone`,
`file_index_enabled`, `backup_paused_indefinite`, `backup_paused_until`,
`network_update_pending`, etc).

### Permissions

`config.go` now classifies the new operations:

- Read-only (always allowed): `list_services`, `get_network`, `list_vlans`,
  `get_vlan`, `get_service_verification`, `get_user_avatar`.
- Restores-mode safe writes: schedule, retention, restore defaults, alert
  config, agent service updates, device network update, VLAN create/update.
- Reserved for `--tools full`: `delete_vlan` (can break VPN/port-forward
  routes that reference VLAN IPs).

### Distribution & install ergonomics

- `scripts/install-claude-code.sh` and `make install-claude-code` register
  the server with Claude Code via `claude mcp add` (idempotent).
- `scripts/install-claude-desktop.sh` and `make install-claude-desktop`
  merge a `slide` entry into Claude Desktop's `claude_desktop_config.json`
  with a one-time backup; safe to re-run.
- New `dxt/manifest.json` (MCPB spec 0.3) plus `make pack-dxt` produces a
  Claude Desktop Extension bundle (`build/slide-mcp-server-v3.0.0.mcpb`)
  with `api_key`, `tools_mode`, and `base_url` user-config fields.
- `scripts/setup-dev.sh` and `make setup-dev` idempotently install Go,
  jq, and gh via Homebrew on a fresh dev box. `make doctor` runs the same
  setup, then `go vet`, then a build smoke.
- Version bumped to `v3.0.0` everywhere (`Makefile`, `Installer/Makefile`,
  `scripts/build-and-sign.sh`, `config.go`, `dxt/manifest.json`).

### Tests

- `server_test.go` adds in-process tests using the SDK's `HandleMessage`:
  - `TestToolsListContents` asserts every expected tool name and v1.27.0
    operation is registered.
  - `TestToolFilterRespectsMode` confirms the mode filter hides tools that
    require explicit enable.
  - `TestOneShotPermissionDenied` exercises tool-level disablement and
    unknown-tool dispatch through the one-shot CLI mode.
- `smoke_test.sh` rewritten to drive the SDK server via the `--tool` mode
  plus a real stdio handshake. Live API failures from a stale token are
  reported as SKIP rather than FAIL.

### Breaking changes

- The `initialize` response no longer contains a non-standard
  `initialContext` field. Read the `slide://context/clients-devices-agents`
  resource (or call `slide_meta` with `list_all_clients_devices_and_agents`).
- The `--exit-after-first` flag is removed; `--tool` / `--args` is the
  supported way to run a single tool and exit.

## 2025-01-17 - v2.6.0 - Push Restore Support

### Added
- **Push Restore Functionality**: New operations to restore files directly to protected systems
  - `list_pushes` - List push operations for a file restore
  - `create_push` - Create a push operation to restore files to protected system
  - `update_push` - Update push operation state (cancel operations)
- Push restore destination folder validation (must be `X:\SlideRestore` where X is drive letter)
- Enhanced metadata and guidance for push restore operations
- State tracking for push operations (created, in_progress, completed, failed, canceled)

### Changed
- **Snapshot Location Default**: Updated default snapshot listing to use `location_any` filter
  - Now shows snapshots from all locations (local, cloud, and deleted) by default
  - Added `location_any` to the `snapshot_location` enum in tool definitions
- Updated `slide_restores` tool description to include push restore functionality
- Updated permissions in config.go to include push restore operations

### Technical Details
- Added `FileRestorePush` struct with fields: file_restore_push_id, file_restore_id, start_time, end_time, state, source_file_path, destination_folder, size
- Implemented API functions: `listFileRestorePushes()`, `createFileRestorePush()`, `updateFileRestorePush()`
- Added strict validation for destination folder format with helpful error messages
- Updated tools_restores.go with push operations and parameter definitions
- Updated tools_snapshots.go to include location_any in enum

## 2025-01-10 - Documentation Access Tool

### Added
- New `slide_docs` tool for accessing Slide documentation
  - `list_sections` - Browse available documentation categories
  - `get_topics` - View topics within a specific section
  - `search_docs` - Search across all documentation
  - `get_content` - Get detailed content for a specific topic
  - `get_api_reference` - Quick access to API reference information
- Added `tools_docs.go` implementing documentation access functionality
- Created `DOCS_TOOL_README.md` explaining the new tool usage

### Purpose
The slide_docs tool allows LLMs to reference official Slide documentation from docs.slide.tech when answering questions about Slide backup and recovery features. This provides contextual help, best practices, troubleshooting guidance, and API reference information directly within the MCP agent.

## 2025-01-09 - Meta Tool Performance Improvements
