# Current state

_Last updated: 2026-12-03_

## Baseline

- Integration branch `claude/api-1.53-refresh` (local only, not pushed):
  v5.2.0, Slide API v1.53.0, mcp-go v1.7.0, Go 1.26 / toolchain go1.27.4.
- `main` / `origin/main` are still v5.1.0 (`af384f4`).
- Verified on the integration branch: gofmt, go vet, staticcheck,
  govulncheck (no findings), `go test -race -shuffle=on ./...`,
  `make build-all`, live read-only `./smoke_test.sh` (47 pass / 1 skip),
  `--doctor` (17/18 permissions OK), live MCP stdio session.

## Blockers / owner decisions

- The one-line installers fetch `install.sh` / `install.ps1` from `main`
  and the binary from the latest release, so they only reach their full
  experience after PR #2 merges AND v5.2.0 is published (until then,
  v5.1.0 installs with printed manual next steps).

- Review and push/PR `claude/api-1.53-refresh` (owner).
- Signed release (`./scripts/release-all-in-one.sh v5.2.0`) has not run;
  it needs Apple credentials and explicit authorization.
- The demo key returns 401 on `/v1/report`, so report operations are
  verified only against the fake API.
- No live SaaS tenants, hypervisors, or NAS agents exist in the demo
  account; those paths are verified only against the fake API.
- The demo token that used to live in `test_scripts/` remains in public
  git history; rotate it if it should not stay valid.

## Next safe action

Open a PR from `claude/api-1.53-refresh` to `main`, let CI run (staticcheck,
govulncheck, MCPB validation), then cut the signed v5.2.0 release.

## Known follow-ups

- Exercise `install.ps1` and `setup` on a real Windows machine (CI covers
  the installer against a fake release only).
- Codex `mcp remove` syntax and VS Code `--add-mcp` replacement behaviour
  were taken from docs, not run against real CLIs.

- Thread the per-call context into the remaining CRUD wrappers (SaaS,
  reports, billing, `api_v127.go`, `api_audit.go`, `api_files.go`, most of
  `api.go`); they are still bounded by the 45 s per-request limit.
- `slide_snapshots` / `slide_backups` / `slide_alerts` CRUD operations do
  not declare or honour `fields` / `format`.
- Consider `full` tier (or elicitation) for hard-to-reverse `safe` ops:
  `set_retention` shortening, `update_network` static IP, `pause_backups`
  indefinitely, `send_report`, SaaS protection pauses.
- MCP features worth adopting: elicitation for destructive confirmations,
  tasks for long-running restores/exports, completions for prompt args.
