# Troubleshooting the Slide MCP extension

## "Slide isn't connected yet"

The server is running but has no Slide API token, so only `slide_help`
works. Create a token in <https://console.slide.tech> under
**My Settings -> API Tokens**, then:

- **Claude Desktop:** Settings -> Extensions -> Slide Backup ->
  Configure, paste the token, save, and toggle the extension off and on.
- **Claude Code, Codex, Cursor, VS Code, Windsurf:** run
  `slide-mcp-server setup` in a terminal, paste the token, and restart
  the app.
- **Any other app:** set `SLIDE_API_KEY` in the app's MCP server config.

## "Your Slide API token is invalid or expired" (HTTP 401)

Slide answers `401 err_unauthorized` when the token is invalid, revoked,
or expired. Tokens can be permission-scoped and expire after **90 days
by default**, so a token that worked last quarter may simply have run
out. A `401` on one endpoint while other tools work means something
else: the token's user role does not include that endpoint's permission.

To create a new token:

1. Open <https://console.slide.tech> and sign in.
2. Navigate to **My Settings -> API Tokens**.
3. Create a token. You can limit it to specific permissions and choose
   when it expires. Pick permissions that match the extension's
   **Tool permissions** mode (see below): read permissions only for
   `read-only`; add the create / write permissions for the operations you
   use in `safe`; add the delete permissions as well for `full`.
4. In Claude Desktop, open **Settings -> Extensions -> Slide Backup**
   and paste the new token, then restart the extension (toggle it off
   and on). In Claude Code, Codex, Cursor, VS Code, or Windsurf, run
   `slide-mcp-server setup` and paste the new token; it updates every
   app you pick.

The token is stored only in your AI app's own settings and forwarded
to the slide-mcp-server process at launch. It is never written into
any project file.

## "The API token ... was not granted the `x:y` permission" (HTTP 403)

The token is valid but was created without the permission that endpoint
needs (`403 err_insufficient_permissions`). The error names the
permission, for example `report:read` or `network:write`. Either create a
token that includes it (steps above), or keep the scoped token if the
restriction is intended - every other tool keeps working.

A `403` that also lists `err_saas_tenant_restricted` means the token's
user role cannot access that SaaS tenant's client; no token permission
fixes it. Use a token created by a user whose role can access that client.

`slide-mcp-server --doctor` probes one read per permission family and
lists exactly which permissions the token has.

## "Could not reach api.slide.tech"

slide-mcp-server reached out to <https://api.slide.tech> and got a
network-level error before any HTTPS handshake completed. Common
causes:

- No internet on the machine running Claude Desktop.
- A corporate firewall or zero-trust agent is blocking outbound HTTPS
  to api.slide.tech. Ask your network admin to allow the host.
- A captive portal is intercepting requests (hotel / airport wifi).
- DNS isn't resolving api.slide.tech.

You can verify connectivity from the same machine with:

```
curl -sSI https://api.slide.tech/v1/account -H "Authorization: Bearer YOUR_TOKEN"
```

Any HTTP status (`200`, `401`, `403`) confirms reachability. A timeout
or "connection refused" confirms a network-level block.

## "Operation 'X' not available in 'read-only' mode"

The extension is currently in `read-only` mode (or `safe` mode, which
blocks deletes / device poweroff / reboot). Two ways to fix:

- Recommended: keep the safer mode and reword your request so it
  doesn't need the blocked operation.
- Otherwise: open **Settings -> Extensions -> Slide Backup** and set
  **Tool permissions** to `safe` or `full`.

Permission tiers:

- `read-only` - only list/get/search/browse/triage. No mutation at all.
- `safe` (default) - everything in read-only PLUS restores, backup
  launch, agent/device/network settings, alert resolution. Deletes and
  device poweroff/reboot are still blocked.
- `full` - everything, including deletes and remote power-cycle.

## "No match for name_hint='X'"

You passed a `name_hint` that didn't fuzzy-match any agent / device /
client visible to the current API token. Options:

- Call `slide_overview operation=inventory` to see the full list of
  clients, devices, and agents the token can see.
- Try a different substring of the hostname or display name.
- Confirm the entity is still in this Slide account (it may have been
  decommissioned).

## "Ambiguous name_hint - multiple matches"

The hint matched more than one entity. The response includes a
`candidates` array with each match's id, name, and kind. Pick one and
re-call the tool with the explicit `*_id` instead of `name_hint`.

## "confirmation_required" from name_hint

Operations that change something (start, pause, reboot, restore,
delete, update, ...) act only on an exact name match. The hint matched
one entity only partially (for example `sql` matched `SQL-PROD-01`),
so nothing was changed. Confirm the `candidate` with the user, then
re-call with its explicit `*_id`. Read operations still accept partial
names.

## "Rate limited" or "Slide paused this until ..." (HTTP 429)

Each token gets bursts of 50 requests, refilling at 10 per second. The
server waits and retries that ordinary limit (`err_rate_limit_exceeded`)
automatically. A few operations have longer limits with their own error
codes (for example `err_report_send_limit_reached` or
`err_saas_restore_volume_paused`); those are not retried, and the error
says when Slide will accept the request again.

## "Payment required" (HTTP 402)

`err_payment_required` means the account has unpaid invoices, so Slide
has paused changes. Reads keep working. Pay them in Slide Console under
**Billing -> Invoices**.

## "Slide API server-side error"

A `5xx` response from api.slide.tech. The MCP server retries transient
errors on read requests once, honouring Slide's `Retry-After`. If you
keep hitting these, check <https://status.slide.tech> for an active
incident.

## "I don't know where to start"

Call `slide_help operation=getting_started`. Or open the slash-command
menu in Claude Desktop and run `/slide.welcome`.

## Verifying your install end-to-end

Outside Claude Desktop, run:

```
slide-mcp-server --doctor
```

This checks network reachability, then probes one read-only endpoint
per permission family (accounts, clients, devices, agents, backups,
snapshots, alerts, users, audit log, restores, VMs, networks,
hypervisors, reports, billing, SaaS) independently, so a scoped token
shows exactly which permissions it has. Exits 0 when the token works
(missing permissions are warnings), non-zero when no token is set, the
API is unreachable, or the token is rejected.
