# Decisions

## 2026-12-03 - Tool placement for Slide API v1.53.0

- **Decision:** add one new top-level tool, `slide_saas`, for SaaS Backup
  (Microsoft 365). Put hypervisors, NAS agents, and `reset_services` on
  `slide_agents`; client reports on `slide_clients`; billing on
  `slide_admin`; the alert-type catalog on `slide_alerts`.
- **Why:** AGENTS.md prefers operations on existing meta-tools. SaaS is a
  separate product with its own entities and lifecycle; the others map to
  existing MSP mental models (reports are per client, protected systems
  are agents).
- **Revisit if:** tools/list size (~94 KB) hurts tool selection, or
  `slide_agents` grows enough to warrant splitting hypervisors out.

## 2026-12-03 - Safety defaults

- **External helpers off by default.** slide.recipes RDP upload and the
  VNC viewer link (which carried the VNC password in a query string) are
  opt-in via `--external-helpers`; not exposed in the `.mcpb` UI.
- **Secrets redacted by default**, opt-in per call with `include_secrets`.
- **name_hint for writes requires an exact match**; partial matches
  return `confirmation_required`. Reads stay fuzzy.
- **`in_place_overwrite`** (file push, SaaS cloud restore) is `full`-only;
  billable or customer-contacting ops (`protect_vm`, `create_nas`,
  `send_report`) stay `safe` with "confirm with the user" descriptions.
- **Revisit if:** users need the slide.recipes links on by default, or
  MCP elicitation makes per-call confirmation available in common hosts
  (then gate hard-to-reverse `safe` ops behind it).

## 2026-12-03 - Toolchain and manifest

- `go 1.26.0` with `toolchain go1.27.4`: older toolchains have reachable
  stdlib vulnerabilities per govulncheck. Reverse by deleting the
  `toolchain` line and pinning CI to the latest 1.26.x.
- MCPB manifest stays on 0.3 (0.4 only adds `uv` server type; older
  Claude Desktop builds may reject it).
