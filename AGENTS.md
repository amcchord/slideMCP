# AGENTS.md

Repository instructions for AI coding assistants (Claude Code, Cursor,
Codex, etc). Humans, see [README.md](README.md) for the regular intro.

## What this repo is

`slide-mcp-server` is a Go binary that exposes the [Slide
API](https://api.slide.tech/openapi.json) as a Model Context Protocol
server. The headline distribution artifact is
`build/slide-mcp-server.mcpb` - a single signed + notarized Claude
Desktop Extension bundle that contains platform binaries for macOS
(universal Apple Silicon + Intel), Linux (amd64 + arm64), and
Windows (amd64).

## Critical conventions

### 1. Drag-and-drop is the headline install path

The `.mcpb` is the front door for users. `make pack-dxt-signed`
produces it; `make verify-dxt` confirms it works. Before suggesting
any other install flow (CLI wizard, separate installer app, etc.),
make sure your suggestion makes the drag-drop experience better, not
worse. The retired Fyne installer in the deleted `Installer/` dir
is the cautionary tale.

### 2. macOS signing + notarization is non-trivial - read the doc

**[docs/SIGNING.md](docs/SIGNING.md) is required reading** before you
touch anything in:

- [`Makefile`](Makefile) (signing / pack-dxt / release targets)
- [`scripts/setup-signing.sh`](scripts/setup-signing.sh) (gitignored
  per-machine setup script)
- [`scripts/verify-dxt.sh`](scripts/verify-dxt.sh)
- [`scripts/release-all-in-one.sh`](scripts/release-all-in-one.sh)
- [`dxt/manifest.json`](dxt/manifest.json)

That doc is the canonical source of truth for the 10+ macOS-specific
quirks we hit getting the pipeline working. Do **not** try the
"obvious" approach (`.p12` imports, `spctl --type execute` checks,
`add-trusted-cert -r trustAsRoot`, etc.) without first reading why
those don't work. Every quirk listed is something we burned hours on.

The 30-second sniff test for "is the bundle release-grade?":

```bash
source scripts/release-env.sh
make pack-dxt-signed
make verify-dxt
```

`make verify-dxt` should print:

```
codesign:     signed and verified
chain:        Developer ID Application: ... (TEAMID)
notarization: notarized by Apple (verified online)
stapled:      no (Apple can't staple raw Mach-O; online verification works)
```

`stapled: no` is **expected and correct** for raw Mach-O - see
SIGNING.md section 3.6. Do not "fix" it.

### 3. Tool architecture: task-oriented meta-tools, not one-tool-per-endpoint

The server exposes 12 task-oriented meta-tools + 1 discovery tool
(`slide_help`) designed around real MSP workflows (not raw API
endpoints). Each takes an `operation` parameter that selects the
action.

The surface (v5.0.0, extended for Slide API v1.53.0):

- **`slide_help`** (v5) - discovery, onboarding, glossary,
 troubleshooting. Read-only, always available, never blocked by tools
 mode, never disable-able. Intended as the LLM's first call when the
 user is vague. Content lives in `docs/help/*.md` and is embedded via
 `//go:embed` (no network).
- **`slide_overview`** - inventory + health + per-client/per-device summaries
- **`slide_files`** - file search + restore + push (the headline v4 capability)
- **`slide_recovery`** - boot VMs, export images, manage DR networks
- **`slide_audit`** - account audit log queries
- **`slide_saas`** - Slide SaaS Backup (Microsoft 365): tenants,
 resources, applications, backups, discovery, recovery-point browse +
 search, download links, cloud restores. The one product-family tool:
 SaaS is a separate product with its own lifecycle.
- **`slide_clients`** - clients + per-client scheduled reports
- **`slide_admin`** - users, account settings, read-only billing
 (invoices / credit memos / quotes as local PDFs, subscriptions)
- **`slide_devices`** / **`slide_agents`** / **`slide_snapshots`** /
 **`slide_backups`** / **`slide_alerts`** - lower-level CRUD with v4
 task-oriented additions (`triage`, `status_for_client`, `recent_for_agent`).
 `slide_agents` also owns Hyper-V hypervisors (agentless `protect_vm`),
 NAS agents (`create_nas`), and `reset_services`; `slide_alerts` owns
 the alert-type catalog.

Plus `list_all_clients_devices_and_agents` as a backward-compat shim.

Do not add new top-level tools when you can add a new operation to an
existing meta-tool. `slide_help` (discovery is a different shape than
the MSP-workflow surface) and `slide_saas` (a separate product) are the
deliberate exceptions. See
[registry.go](registry.go) and the `tools_*.go` files for the
pattern. Conditional `allOf` / `if` / `then` / `required` blocks in
each tool's schema enforce per-operation parameter requirements.

The server also ships **MCP Prompts** (in [`prompts.go`](prompts.go))
and URI-templated **Resources** (in [`resources.go`](resources.go)) -
prefer adding a Prompt or Resource over a tool when the workflow is
template-driven or read-only context that should be cheap to load.

### 3a. Trigger vocabulary - the discoverability contract

**The first sentence of [`serverInstructions()`](server.go) is the
single most important piece of LLM-facing prose in this repository.**
It is the literal "use slide-mcp-server when the user mentions ..."
list, and every tool's `Description` field repeats a 2-3 phrase subset
of the same vocabulary so tool-relevance scoring lights up on the
first relevant utterance.

The canonical list (Slide / BCDR / backup / snapshot / restore /
recovery / alert / agent / protected system / file recovery / DR /
RPO / RTO / image export / DR network / audit log / etc.) is enforced
by [`TestTriggerVocabularyCoverage`](server_test.go) - if you remove or
reword tool descriptions, run `go test` to make sure the regression
check still passes. Add new phrases to that test AND to a description
in lockstep.

### 3b. name_hint - server-side fuzzy resolution

Operators don't memorise `a_xxxxxxxxxxxx` IDs. v5 added `name_hint` as
a sibling parameter to every `*_id` on user-facing operations. The
resolver ([`name_resolver.go`](name_resolver.go)) runs at the
dispatcher layer ([`base_handler.go`](base_handler.go)) BEFORE the
operation handler executes, so individual handlers continue to call
`requireString(args, "agent_id")` unchanged.

When you add a new operation that takes a `*_id`, also:

1. Add `name_hint` to that operation's `allOf` via `reqEither(idKey,
   "name_hint")` instead of `req(idKey)` so the schema accepts either.
2. Add a `ResolutionSpec` for the operation in the tool's
   `CreateToolConfigWithResolutions` call.
3. Make sure the tool's `Description` mentions that `name_hint` works
   for that op.

Matching is deterministic: exact (case-insens) > prefix > substring,
stop at the first non-empty tier, over the FULL paginated candidate
set, cache TTL 15 minutes. For any operation that is not a read
(`isReadOperation`), only an exact match resolves; prefix/substring
matches return candidates for confirmation instead of acting.
Ambiguous and zero-match cases return structured JSON payloads (NOT
errors) so the LLM can paraphrase candidates back to the user. IDs
are validated against the spec's ID patterns before they are placed
in any URL - never build URLs from unvalidated input.

### 3c. next_steps and _resolved response affordances

[`hints.go`](hints.go) curates a small `nextStepsFor(tool, op, args)`
table of follow-up suggestions; [`format.go`](format.go) appends
`next_steps` to every response unless `hints=off`. Same path appends
`_resolved` whenever `name_hint` produced a single match. Both
features piggyback on `args` so per-operation handlers don't need to
know about them. When adding a new operation, add a small `next_steps`
entry to `hints.go` if there's an obvious follow-up.

### 3d. Startup validation + --doctor + --debug

[`doctor.go`](doctor.go) + [`debug.go`](debug.go) ship three entry
points for self-diagnosis:

- `runStartupValidation()` runs in a goroutine alongside
  `runStdioServer()` (v5.0.1+; previously synchronous and fatal). All
  failure paths log to stderr via `stderrLogger` (which mirrors into
  the in-memory capture buffer) and let the server keep running.
  Never calls `os.Exit`. Suppressed with `--skip-startup-validation`.
- `runDoctor()` is `slide-mcp-server --doctor`. Idempotent, prints a
  checklist, exits non-zero on failure. Wire any new must-pass checks
  in here.
- `runDebug()` is `slide-mcp-server --debug`. Same payload as
  `slide_help operation=debug`. Idempotent, structured JSON to stdout,
  always exits 0. Safe to paste anywhere - the api_key is masked and no
  other secrets appear. Wire any new live probes via `endpointProbe`
  / `gatherDebugInfo` in [`debug.go`](debug.go) rather than spreading
  diagnostics across multiple files.

The capture buffer is a 200-line ring of stderr output (populated by
`log.SetOutput(stderrTee{})` plus the `stderrLogger.Print*` helpers).
When you add new stderr messages, prefer `stderrLogger.Println` over
`fmt.Fprintln(os.Stderr, ...)` so debug dumps include the same
context Claude Desktop shows in its extension log panel.

### 4. SDK migration is done, do not undo it

The server is built on
[`github.com/mark3labs/mcp-go`](https://pkg.go.dev/github.com/mark3labs/mcp-go).
The pre-v3.0.0 hand-rolled `bufio.Scanner` JSON-RPC loop is gone.
[`registry.go`](registry.go) converts the legacy `ToolInfo`
descriptors via `mcp.NewToolWithRawSchema` to preserve the rich JSON
schemas without rewriting them. Don't replace `mcp.NewToolWithRawSchema`
with structured `mcp.NewTool` builders unless you've checked that the
allOf/if/then conditional schemas survive.

### 5. Slide API version

We track Slide API v1.53.0 (refresh
[`docs/openapi.json`](docs/openapi.json) from
`https://api.slide.tech/openapi.json` when bumping, then run
`go test ./...` - the spec contract test flags every method/path/
query/enum that drifted). New API surfaces should be added under
existing meta-tools as new operations; client wrappers live in
per-family files (`api_saas.go`, `api_reports.go`, `api_billing.go`,
`api_v153_agents.go`, `api_v127.go`) or [`api.go`](api.go) for the
oldest endpoints.

Tokens can be permission-scoped and expire (90 days by default). Each
endpoint's spec description names its `Required permission`; a 403
`err_insufficient_permissions` should name that permission back to the
user, and diagnostics must never treat one 403 as "token rejected".

### 6. The `--api-key` flag, `$SLIDE_API_KEY` env, and `.mcpb`'s `user_config.api_key` all exist

The Slide API token can come from three places:

1. CLI: `slide-mcp-server --api-key tk_...` (highest precedence)
2. Env: `SLIDE_API_KEY=tk_... slide-mcp-server`
3. Claude Desktop's `user_config.api_key` UI (templated into env via
   the `.mcpb` manifest)

OS keychain support is **not** wired in (was a v3.2.0 stretch goal we
deferred because the `.mcpb` `user_config` UI handles secret storage
for the drag-drop audience, and CLI users have shell rc / CI vault /
Docker secret patterns already). Don't add it without first checking
whether the new use case is actually distinct from these three.

### 7. Permission tiers are real - respect them

`config.go` defines three `--tools` modes (collapsed from four in
v4.0.0): `read-only` (only list/get/search/browse), `safe` (default;
everything except deletes / poweroff / reboot), `full` (unrestricted).
Legacy aliases `reporting`/`restores`/`full-safe` are silently mapped
to the new names so existing CLI flags / Claude Desktop user configs
keep working. Every new tool operation must be classified in
`isReadOperation` / `isDestructiveOperation`. New destructive ops
(delete-style, poweroff, reboot) default to `full` only. Options that
irreversibly overwrite live data (`in_place_overwrite` on file pushes
and SaaS cloud restores) are also `full`-only even when the operation
itself is `safe`. Operations that create billable resources or contact
customers (`protect_vm`, `create_nas`, `send_report`) stay `safe` but
their descriptions must tell the LLM to confirm with the user.

Never send data to a host other than the configured Slide API base URL
unless the user opted in (`--external-helpers`). Never write to stdout
from handler code - stdout is the stdio JSON-RPC stream.

### 8. Tests + smoke

Before any meaningful change, run:

```bash
go test ./...
./smoke_test.sh        # needs a working SLIDE_API_KEY in .env
make verify-dxt        # if you touched anything build/manifest related
```

The smoke test distinguishes pure-code paths from live API paths and
skips per-endpoint 401/403 responses with the reason (scoped token,
expired token, or a feature the account lacks) rather than failing.
`make lint vulncheck` runs the same staticcheck/govulncheck versions as
CI; `make generate` refreshes `permissions_gen.go` after a spec bump.

## What lives where

| Path | Purpose |
|---|---|
| [`main.go`](main.go), [`server.go`](server.go), [`registry.go`](registry.go), [`mcp.go`](mcp.go), [`base_handler.go`](base_handler.go) | SDK wiring, tool registration, request dispatch |
| [`tools_*.go`](.) | Per-tool descriptors + operation handlers |
| [`tools_help.go`](tools_help.go) | v5 `slide_help` discovery tool (embeds docs/help/*.md) |
| [`name_resolver.go`](name_resolver.go) | v5 fuzzy name_hint -> *_id resolver, with cache |
| [`hints.go`](hints.go) | v5 `next_steps` + `_resolved` response affordances |
| [`doctor.go`](doctor.go) | v5 startup validation + `--doctor` self-diagnostic |
| [`docs/help/*.md`](docs/help/) | v5 markdown content for slide_help + slide:// resources |
| [`api.go`](api.go), `api_*.go` | HTTP client wrappers for the Slide API (per API family) |
| `spec_contract_test.go` | Every operation's requests/enums checked against `docs/openapi.json` |
| [`config.go`](config.go) | Server config + permission tier logic |
| [`server_test.go`](server_test.go) | In-process tests via SDK's `HandleMessage` |
| [`smoke_test.sh`](smoke_test.sh) | Live-API smoke covering tools + handshake |
| [`Makefile`](Makefile) | Build / pack-dxt / sign / release targets |
| [`dxt/`](dxt/) | `.mcpb` manifest, icons, packaging assets |
| [`docs/SIGNING.md`](docs/SIGNING.md) | **Required reading for any signing/release work** |
| [`docs/MODERNIZATION_NOTES.md`](docs/MODERNIZATION_NOTES.md) | Per-release migration writeups |
| [`docs/openapi.json`](docs/openapi.json) | Cached Slide API spec (refresh from upstream when bumping) |
| [`scripts/setup-signing.sh`](scripts/setup-signing.sh) | Personal, gitignored, per-machine signing setup |
| [`scripts/release-env.sh`](scripts/release-env.sh) | Personal, gitignored, sourced before signed builds |
| [`scripts/verify-dxt.sh`](scripts/verify-dxt.sh) | `.mcpb` validation (called by `make verify-dxt`) |
| [`scripts/release-all-in-one.sh`](scripts/release-all-in-one.sh) | Production release pipeline (sign + notarize + upload) |
| [`CHANGELOG.md`](CHANGELOG.md) | What changed between releases |

## Common tasks - don't reinvent

- **"How do I add a Slide API endpoint that's new in v1.28?"**
  Refresh `docs/openapi.json`, add a struct + client method to the
  matching `api_*.go` file, add an operation + handler to the relevant
  `tools_*.go` file, classify in `config.go`, add an entry to the
  operation enum + `allOf` conditional schema, add the operation to
  the spec contract test table, add a smoke test line, add a CHANGELOG
  entry.
- **"How do I cut a release?"**
  `./scripts/release-all-in-one.sh vX.Y.Z` (needs Apple credentials;
  see SIGNING.md). It signs, notarizes, packs the `.mcpb`, generates
  release notes, and uploads to GitHub Releases. The unversioned
  `slide-mcp-server.mcpb` URL stays stable across releases.
- **"How do I add macOS keychain support for the API key?"**
  See conventions item 6 above. Probably don't, but if you do: add
  `github.com/zalando/go-keyring`, resolve key in order
  flag > env > keychain, never write the key to disk yourself.
- **"How do I sign + notarize on a fresh Mac?"**
  `./scripts/setup-signing.sh`. Read [docs/SIGNING.md](docs/SIGNING.md)
  before touching the script.
