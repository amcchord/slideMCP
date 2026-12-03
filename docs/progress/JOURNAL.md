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
