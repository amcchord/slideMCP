# Journal

Append-only session history. Newest entries at the bottom.

## 2026-12-03 - v5.2.0 refresh: Slide API v1.53.0 + full audit

- **Scope:** end-to-end audit, Slide API v1.27.0 -> v1.53.0, dependency
  and protocol modernization, security/correctness fixes.
- **Branches** (all merged into `claude/api-1.53-refresh`, local only):
  `claude/mcp-go-v1`, `claude/saas-tool`, `claude/reports-billing-alerts`,
  `claude/agents-recovery`, `claude/fix-rollups`, `claude/fix-spec`,
  `claude/fix-security`. Linked worktrees under `worktrees/`.
- **What changed:** see CHANGELOG v5.2.0. Highlights: new `slide_saas`;
  hypervisor/NAS/report/billing/alert-type operations; spec contract test
  over all 172 operations; slide.recipes egress off by default; secret
  redaction; ID validation; exact-match name_hint for writes; paginated,
  error-reporting rollups; boot_vm network_type and delete_wg_peer fixed;
  stdio drains in-flight calls on stdin EOF.
- **Audit inputs:** 28 findings (read-only audit), docs.slide.tech review
  (Slide's FAQ lists this server as a community project; tokens are
  scoped and expire after 90 days by default per the API spec).
- **Verification:** gofmt, vet, staticcheck, govulncheck clean;
  `go test -race -shuffle=on` passes; `make build-all`; live read-only
  smoke 47/48 (skip: `/v1/report` 401 for the demo key); `--doctor`
  17/18 OK; live stdio session exercising new operations.
- **Production actions:** none. Live API use was read-only GETs with the
  demo key. Nothing pushed, no release cut.
- **Next:** owner review -> PR -> CI -> signed release.

## 2026-12-03 - Easy install: one-line installers + setup wizard

- **Scope:** make installation and first use effortless for non-developers.
- **Branches** (merged into `claude/api-1.53-refresh`, PR #2):
  `claude/setup-wizard`, `claude/install-scripts`.
- **What changed:** `install.sh` / `install.ps1` (checksum-verified,
  no admin, upgrade in place, `--uninstall`); `slide-mcp-server setup`
  wizard (hidden token prompt, live validation, detects Claude Code /
  Codex / Cursor / VS Code / Windsurf, backs up and merges JSON configs,
  points Claude Desktop at the `.mcpb`, `--yes/--hosts/--dry-run/--remove`);
  no-token "setup needed" mode instead of a startup crash; README quick
  start rewritten around three paths.
- **Verification:** `go test -race`, lint, vulncheck, shellcheck,
  `scripts/test-install.sh` 198/198 under sh and dash; live install of
  the real v5.1.0 release into a temp dir (checksum verified, manual
  fallback because v5.1.0 has no `setup`). Real host configs were never
  touched (temp HOME + fake CLIs only). install.ps1 is verified only by
  the new windows-latest CI job.
- **Found:** Apple's /usr/bin/curl 8.14.1 exits 0 on HTTP 404 when
  `--fail` is combined with `--retry`; install.sh checks the status code.
- **Production actions:** none.

