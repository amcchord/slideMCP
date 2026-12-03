package main

// slide_saas: Slide SaaS Backup (Microsoft 365) - tenants, resources,
// applications, backups, discovery, recovery-point browse/search and
// restores (download links + write-back into a live tenant).
//
// This is a deliberate exception to "no new top-level tools": SaaS Backup
// is a separate product surface (no Slide box, no agents) with its own ID
// space (tnt_/res_/app_/job_/snp_/av_/rst_), so folding it into the
// appliance-oriented meta-tools would muddy both.

import (
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

var saasApplicationTypes = []string{"exchange", "onedrive", "sharepoint", "team", "entra"}

var saasOperationEnums = []string{
	"list_tenants", "get_tenant", "update_tenant",
	"list_resources", "get_resource", "set_resource_protection",
	"list_applications", "get_application",
	"list_backups", "get_backup", "start_backup", "cancel_backup",
	"list_discoveries", "get_discovery", "start_discovery", "cancel_discovery",
	"list_snapshots", "browse", "search", "get_asset", "asset_history",
	"list_restores", "get_restore_selection", "create_download_link", "restore_to_cloud",
	"cancel_restore", "set_restore_expiry", "set_restore_limit", "revoke_restore", "revive_restore",
}

// isSaasReadOperation classifies slide_saas operations for read-only mode.
// Everything else is a reversible write (safe tier); the family has no
// deletes. restore_to_cloud's in_place_overwrite location is additionally
// gated to full mode inside its handler.
func isSaasReadOperation(op string) bool {
	switch op {
	case "list_tenants", "get_tenant",
		"list_resources", "get_resource",
		"list_applications", "get_application",
		"list_backups", "get_backup",
		"list_discoveries", "get_discovery",
		"list_snapshots", "browse", "search", "get_asset", "asset_history",
		"list_restores", "get_restore_selection":
		return true
	}
	return false
}

func handleSaasTool(args map[string]interface{}) (string, error) {
	tenantID, _ := args["tenant_id"].(string)
	tenantRes := ResolutionSpec{IDKey: "tenant_id", Kind: saasKindTenant}
	resourceRes := ResolutionSpec{IDKey: "resource_id", Kind: saasResourceKind(tenantID)}
	targetRes := ResolutionSpec{IDKey: "target_resource_id", Kind: saasResourceKind(tenantID)}

	return HandleToolWithOperations(CreateToolConfigWithResolutions("slide_saas", ToolOperations{
		"list_tenants":            handleSaasListTenants,
		"get_tenant":              handleSaasGetTenant,
		"update_tenant":           handleSaasUpdateTenant,
		"list_resources":          handleSaasListResources,
		"get_resource":            handleSaasGetResource,
		"set_resource_protection": handleSaasSetResourceProtection,
		"list_applications":       handleSaasListApplications,
		"get_application":         handleSaasGetApplication,
		"list_backups":            handleSaasListBackups,
		"get_backup":              handleSaasGetBackup,
		"start_backup":            handleSaasStartBackup,
		"cancel_backup":           handleSaasCancelBackup,
		"list_discoveries":        handleSaasListDiscoveries,
		"get_discovery":           handleSaasGetDiscovery,
		"start_discovery":         handleSaasStartDiscovery,
		"cancel_discovery":        handleSaasCancelDiscovery,
		"list_snapshots":          handleSaasListSnapshots,
		"browse":                  handleSaasBrowse,
		"search":                  handleSaasSearch,
		"get_asset":               handleSaasGetAsset,
		"asset_history":           handleSaasAssetHistory,
		"list_restores":           handleSaasListRestores,
		"get_restore_selection":   handleSaasGetRestoreSelection,
		"create_download_link":    handleSaasCreateDownloadLink,
		"restore_to_cloud":        handleSaasRestoreToCloud,
		"cancel_restore":          handleSaasCancelRestore,
		"set_restore_expiry":      handleSaasSetRestoreExpiry,
		"set_restore_limit":       handleSaasSetRestoreLimit,
		"revoke_restore":          handleSaasRevokeRestore,
		"revive_restore":          handleSaasReviveRestore,
	}, map[string]ResolutionSpec{
		// name_hint -> tenant (display name or primary domain)
		"get_tenant":       tenantRes,
		"update_tenant":    tenantRes,
		"start_discovery":  tenantRes,
		"list_resources":   tenantRes,
		"list_discoveries": tenantRes,
		"list_restores":    tenantRes,
		"get_asset":        tenantRes,
		"asset_history":    tenantRes,
		// name_hint -> resource (display name or email), scoped by tenant_id
		"get_resource":            resourceRes,
		"set_resource_protection": resourceRes,
		"start_backup":            resourceRes,
		"list_applications":       resourceRes,
		"list_backups":            resourceRes,
		"list_snapshots":          resourceRes,
		"search":                  resourceRes,
		// name_hint -> the resource restore_to_cloud writes into
		"restore_to_cloud": targetRes,
	}), args)
}

func getSaasToolInfo() ToolInfo {
	str := func(desc string) map[string]interface{} {
		return map[string]interface{}{"type": "string", "description": desc}
	}
	strArray := func(desc string) map[string]interface{} {
		return map[string]interface{}{"type": "array", "description": desc, "items": map[string]interface{}{"type": "string"}}
	}

	props := map[string]interface{}{
		"operation": map[string]interface{}{
			"type":        "string",
			"description": "The operation to perform.",
			"enum":        saasOperationEnums,
		},
		"name_hint": str("Alternative to an ID (case-insensitive). Reads accept a prefix/substring; operations that change something need an exact name or an explicit *_id. Resolves a SaaS TENANT by display name or primary domain for get_tenant, update_tenant, start_discovery, list_resources, list_discoveries, list_restores, get_asset, asset_history. " +
			"Resolves a RESOURCE (user/shared mailbox, group, site, team) by display name or email for get_resource, set_resource_protection, start_backup, list_applications, list_backups, list_snapshots and search (pass tenant_id to narrow), and the TARGET resource for restore_to_cloud."),
		"tenant_id":        str("SaaS tenant ID (tnt_...), a customer's Microsoft 365 organisation. Required for get_tenant/update_tenant/start_discovery/get_asset/asset_history (or name_hint). Optional filter for list operations. Looked up automatically from resource_id/application_id for list_snapshots, browse, search and restores when omitted."),
		"resource_id":      str("SaaS resource ID (res_...): a user or shared mailbox, group, SharePoint site, Team or Entra directory. Required for get_resource/set_resource_protection/start_backup (or name_hint). Filter for list_applications/list_backups/list_snapshots; for search it narrows to that resource's applications. In a restore without `selection` it is the source resource (looked up from application_id when omitted)."),
		"application_id":   str("SaaS application ID (app_...): one data type on a resource (exchange mailbox, onedrive, sharepoint, team, entra). Required for get_application and browse; filter for list_backups/list_snapshots/search; identifies the source in a restore without `selection`."),
		"backup_id":        str("SaaS backup ID (job_...). Required for get_backup and cancel_backup."),
		"discovery_id":     str("SaaS discovery ID (job_...). Required for get_discovery and cancel_discovery."),
		"snapshot_id":      str("SaaS recovery point (snapshot) ID (snp_...). Required for browse; optional for search (search one recovery point); identifies the source recovery point in a restore without `selection`."),
		"asset_version_id": str("Asset version ID (av_...) of an item in a recovery point (mail folder, message, file, folder, site item, directory object...). Required for get_asset and asset_history; a single-item shorthand for asset_version_ids in restores."),
		"restore_id":       str("SaaS restore ID (rst_...). Required for get_restore_selection, cancel_restore, set_restore_expiry, set_restore_limit, revoke_restore, revive_restore."),
		"client_id":        str("Slide client ID (c_...). Filter for list_tenants/list_restores; for update_tenant, moves the tenant to this client."),
		"status": map[string]interface{}{
			"type": "string",
			"description": "For update_tenant / set_resource_protection: `paused` pauses scheduled backups (tenant: also discovery), `protected` resumes them (on an unprotected resource it starts protecting it). Unprotecting is Console-only. " +
				"As a list filter: tenants created|connected|protected|paused|disconnected|suspended; resources protected|unprotected|paused|archived; applications add not_provisioned.",
			"enum": []string{"protected", "paused", "unprotected", "archived", "not_provisioned", "created", "connected", "disconnected", "suspended"},
		},
		"paused_until":            str("RFC3339 time a pause ends; only with status=paused (update_tenant, set_resource_protection). Omit to pause until resumed."),
		"display_name":            str("New tenant display name (update_tenant)."),
		"auto_protection_enabled": map[string]interface{}{"type": "boolean", "description": "Auto-Protect: automatically protect resources discovered in the tenant (update_tenant)."},
		"backup_schedule":         str("Tenant backup schedule as a cron expression at minute 0, one of the schedules Console offers, e.g. `0 0,3,6,9,12,15,18,21 * * *` or `0 9,12,15,18 * * 1,2,3,4,5` (update_tenant). Must be sent together with timezone."),
		"timezone":                str("IANA timezone for the tenant backup schedule, e.g. America/New_York (update_tenant). Must be sent together with backup_schedule."),
		"platform": map[string]interface{}{
			"type": "string", "description": "Tenant platform filter for list_tenants.", "enum": []string{"m365"},
		},
		"resource_type": map[string]interface{}{
			"type": "string", "description": "Resource type filter for list_resources.",
			"enum": []string{"user", "shared_mailbox", "group", "site", "team", "entra"},
		},
		"application_type": map[string]interface{}{
			"type": "string", "description": "Application type: filter for list_applications; for search, the single type to search (see also application_types).",
			"enum": saasApplicationTypes,
		},
		"sort_by": map[string]interface{}{
			"type": "string",
			"description": "Sort field for list_tenants (created_at, display_name, tenant_id), list_resources (created_at, display_name, last_seen_at, resource_type, status, tenant_display_name, resource_id) " +
				"or list_applications (created_at, type, status, resource_display_name, tenant_display_name, last_backup_at, application_id). Default created_at, newest first.",
			"enum": []string{"created_at", "display_name", "tenant_id", "last_seen_at", "resource_type", "status", "tenant_display_name", "resource_id", "type", "resource_display_name", "last_backup_at", "application_id"},
		},
		"cursor":                  str("browse only: the next_cursor from the previous browse page of the same listing. Not with anchor_asset_version_id."),
		"anchor_asset_version_id": str("browse only: start the listing at this row (e.g. a search hit's location.anchor_asset_version_id). Rows before it are not returned. Not with cursor."),
		"parent_asset_version_id": str("browse only: the folder/container to list (an asset_version_id from a previous browse). Omit for the application's root."),
		"asset_types":             strArray("Only these asset types (e.g. `mail_folder`, `event`, `entra_user`), as reported in each item's asset_type. browse: top level only; search: at any depth."),
		"query":                   str("search: text to look for (names, subjects, content)."),
		"snapshot_after":          str("search: RFC3339 start of the recovery-point time range. With snapshot_before; defaults to 30 days ago when neither snapshot_id nor a range is given."),
		"snapshot_before":         str("search: RFC3339 end of the recovery-point time range. Defaults to now."),
		"application_ids":         strArray("search: restrict to these applications (app_...)."),
		"application_types": map[string]interface{}{
			"type":        "array",
			"description": "search: application types to search. Defaults to the types of the selected applications, else all types.",
			"items":       map[string]interface{}{"type": "string", "enum": saasApplicationTypes},
		},
		"selection": map[string]interface{}{
			"type": "array",
			"description": "Restore selection groups (create_download_link, restore_to_cloud). Each group is one application's recovery point: {resource_id, application_id, snapshot_id, asset_version_ids:[...]} or {..., entire_snapshot:true} (exactly one of the two). " +
				"resource_id is looked up from application_id when omitted. Shorthand for a single group: pass application_id + snapshot_id + asset_version_ids (or asset_version_id, or entire_snapshot) at the top level instead.",
			"items": map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"resource_id":       map[string]interface{}{"type": "string"},
					"application_id":    map[string]interface{}{"type": "string"},
					"snapshot_id":       map[string]interface{}{"type": "string"},
					"asset_version_ids": map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}},
					"entire_snapshot":   map[string]interface{}{"type": "boolean"},
				},
				"required": []string{"application_id", "snapshot_id"},
			},
		},
		"asset_version_ids":  strArray("Restore shorthand: the asset versions to restore from application_id + snapshot_id."),
		"entire_snapshot":    map[string]interface{}{"type": "boolean", "description": "Restore shorthand: restore every root item of the recovery point instead of listing asset_version_ids."},
		"target_resource_id": str("restore_to_cloud: the live resource to write the selection into (alternative: name_hint). Often the original resource; can be another user/site in the same tenant."),
		"restore_location": map[string]interface{}{
			"type": "string",
			"description": "restore_to_cloud (required): `recovery_folder` writes under a new recovery folder (safest), `in_place_append` writes next to the originals stamped with the backup date (nothing replaced), " +
				"`new_library` writes each SharePoint library into a new library (SharePoint only), `in_place_overwrite` PERMANENTLY REPLACES live files and cannot be undone (full mode only, and must be enabled on the account).",
			"enum": []string{"recovery_folder", "in_place_append", "new_library", "in_place_overwrite"},
		},
		"download_format": map[string]interface{}{
			"type":        "string",
			"description": "create_download_link (required): `native` = one selected file/message in its own format, `zip` = everything selected, `pst` = Outlook data file of mail from one mailbox (one Exchange group; mail only).",
			"enum":        []string{"native", "zip", "pst"},
		},
		"link_mode": map[string]interface{}{
			"type":        "string",
			"description": "create_download_link: `direct` (default) = a URL that downloads immediately, for the operator's own use (expiry/limit can't be changed later); `share` = a Slide download page (a Share Link) showing custom_message, meant to be sent to someone else (expiry/limit can be changed later).",
			"enum":        []string{"direct", "share"},
		},
		"ttl_seconds":     map[string]interface{}{"type": "number", "minimum": 1, "description": "create_download_link: link lifetime in seconds (default 86400 = 24h). set_restore_expiry (required): new lifetime in seconds for a share link."},
		"custom_message":  str("create_download_link: message shown on a share link's download page."),
		"max_redemptions": map[string]interface{}{"type": "number", "minimum": 1, "description": "create_download_link / set_restore_limit: maximum number of downloads (share links). Omit for unlimited."},
		"remove_limit":    map[string]interface{}{"type": "boolean", "description": "set_restore_limit: set true to remove a share link's redemption limit."},
	}
	for k, v := range commonListProperties() {
		props[k] = v
	}

	anyOf := func(fields ...string) map[string]interface{} { return reqEither(fields...) }
	all := func(parts ...map[string]interface{}) map[string]interface{} {
		return map[string]interface{}{"allOf": parts}
	}

	return ToolInfo{
		Name: "slide_saas",
		Description: "Slide MCP - Slide SaaS Backup for Microsoft 365 (M365 / Office 365): cloud-to-cloud backup of Exchange Online mailboxes (mail, calendar, contacts, tasks), " +
			"OneDrive, SharePoint sites, Microsoft Teams and Entra ID - no Slide box needed. " +
			"REACH FOR THIS whenever the user mentions Microsoft 365 or M365 backup, SaaS backup, a tenant, a mailbox restore, 'recover a deleted email', " +
			"a OneDrive or SharePoint file restore, Teams backup, Entra ID users, recovery points for a mailbox or site, Explorer, Discovery, Auto-Protect, or a Share Link / download link. " +
			"Hierarchy: tenant (tnt_, a customer's M365 org) -> resource (res_, user/shared mailbox, group, site, team) -> application (app_, data type exchange/onedrive/sharepoint/team/entra) " +
			"-> recovery point (the API calls it a snapshot, snp_) -> assets (av_). " +
			"Operations: list_tenants, get_tenant, update_tenant (rename, pause/resume, schedule, Auto-Protect); list_resources, get_resource, set_resource_protection (protect/pause/resume); " +
			"list_applications, get_application; list_backups, get_backup, start_backup, cancel_backup; list_discoveries, get_discovery, start_discovery, cancel_discovery; " +
			"list_snapshots (recovery points), browse (cursor-paged: pass next_cursor back as cursor), search, get_asset, asset_history; " +
			"list_restores, get_restore_selection, create_download_link (direct link or Share Link; native/zip/pst), restore_to_cloud, cancel_restore, set_restore_expiry, set_restore_limit, revoke_restore, revive_restore. " +
			"name_hint resolves a tenant (display name or domain) or a resource (display name or email) depending on the operation. " +
			"restore_to_cloud WRITES backup data into a live Microsoft 365 resource: confirm the target resource, the selection and restore_location with the user before calling it; " +
			"restore_location=in_place_overwrite permanently replaces live files (full mode only).",
		InputSchema: map[string]interface{}{
			"type":       "object",
			"properties": props,
			"required":   []string{"operation"},
			"allOf": []map[string]interface{}{
				{"if": ifOp("get_tenant"), "then": anyOf("tenant_id", "name_hint")},
				{"if": ifOp("update_tenant"), "then": anyOf("tenant_id", "name_hint")},
				{"if": ifOp("get_resource"), "then": anyOf("resource_id", "name_hint")},
				{"if": ifOp("set_resource_protection"), "then": all(anyOf("resource_id", "name_hint"), req("status"))},
				{"if": ifOp("get_application"), "then": req("application_id")},
				{"if": ifOp("get_backup"), "then": req("backup_id")},
				{"if": ifOp("start_backup"), "then": anyOf("resource_id", "name_hint")},
				{"if": ifOp("cancel_backup"), "then": req("backup_id")},
				{"if": ifOp("get_discovery"), "then": req("discovery_id")},
				{"if": ifOp("start_discovery"), "then": anyOf("tenant_id", "name_hint")},
				{"if": ifOp("cancel_discovery"), "then": req("discovery_id")},
				{"if": ifOp("list_snapshots"), "then": anyOf("application_id", "resource_id", "name_hint")},
				{"if": ifOp("browse"), "then": req("application_id", "snapshot_id")},
				{"if": ifOp("search"), "then": anyOf("tenant_id", "resource_id", "name_hint", "application_id", "application_ids")},
				{"if": ifOp("get_asset"), "then": all(req("asset_version_id"), anyOf("tenant_id", "name_hint"))},
				{"if": ifOp("asset_history"), "then": all(req("asset_version_id"), anyOf("tenant_id", "name_hint"))},
				{"if": ifOp("get_restore_selection"), "then": req("restore_id")},
				{"if": ifOp("create_download_link"), "then": all(req("download_format"), anyOf("selection", "snapshot_id"))},
				{"if": ifOp("restore_to_cloud"), "then": all(anyOf("target_resource_id", "name_hint"), req("restore_location"), anyOf("selection", "snapshot_id"))},
				{"if": ifOp("cancel_restore"), "then": req("restore_id")},
				{"if": ifOp("set_restore_expiry"), "then": req("restore_id", "ttl_seconds")},
				{"if": ifOp("set_restore_limit"), "then": all(req("restore_id"), anyOf("max_redemptions", "remove_limit"))},
				{"if": ifOp("revoke_restore"), "then": req("restore_id")},
				{"if": ifOp("revive_restore"), "then": req("restore_id")},
			},
		},
	}
}

// ---------------------------------------------------------------------------
// Arg + response helpers
// ---------------------------------------------------------------------------

func saasArg(args map[string]interface{}, key string) string {
	v, _ := args[key].(string)
	return strings.TrimSpace(v)
}

// saasQuery copies the listed args into query parameters, skipping blanks.
func saasQuery(args map[string]interface{}, keys ...string) url.Values {
	q := url.Values{}
	for _, k := range keys {
		switch v := args[k].(type) {
		case string:
			if s := strings.TrimSpace(v); s != "" {
				q.Set(k, s)
			}
		case bool:
			q.Set(k, strconv.FormatBool(v))
		default:
			if n, ok := optionalInt(args, k); ok {
				q.Set(k, strconv.Itoa(n))
			}
		}
	}
	return q
}

// saasStringList reads a string-array arg, also accepting a single string.
func saasStringList(args map[string]interface{}, key string) []string {
	out := []string{}
	switch v := args[key].(type) {
	case []interface{}:
		for _, item := range v {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
	case []string:
		for _, s := range v {
			if strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
	case string:
		if strings.TrimSpace(v) != "" {
			out = append(out, strings.TrimSpace(v))
		}
	}
	return out
}

// saasFormatList renders a SaaS list in the shared {data, count, pagination}
// envelope. SaaS lists report only next_offset (no total), so pagination is
// {"next_offset": n} or {} on the last page. extra keys (e.g. next_cursor)
// are merged at the top level.
func saasFormatList[T any](items []T, nextOffset *int, args map[string]interface{}, summarize func(T) map[string]interface{}, extra map[string]interface{}) (string, error) {
	format := extractFormat(args, formatSummary)
	fields := extractFields(args)

	var data interface{}
	if format == formatSummary {
		out := make([]map[string]interface{}, 0, len(items))
		for _, it := range items {
			out = append(out, projectMap(summarize(it), fields))
		}
		data = out
	} else if fields != nil {
		out := make([]map[string]interface{}, 0, len(items))
		for _, it := range items {
			m, err := projectStruct(it, fields)
			if err != nil {
				return "", err
			}
			out = append(out, m)
		}
		data = out
	} else {
		data = items
	}

	env := map[string]interface{}{
		"data":  data,
		"count": len(items),
	}
	if extra == nil || extra["next_cursor"] == nil {
		pg := map[string]interface{}{}
		if nextOffset != nil {
			pg["next_offset"] = *nextOffset
		}
		env["pagination"] = pg
	}
	for k, v := range extra {
		if v != nil {
			env[k] = v
		}
	}
	body, err := formatJSON(env, format)
	if err != nil {
		return "", err
	}
	return augmentJSONResponse(body, args), nil
}

func saasSingle(v interface{}, args map[string]interface{}) (string, error) {
	return formatSingle(v, args, formatCompact)
}

// putIf adds non-empty values to a summary map.
func putIf(m map[string]interface{}, key string, v interface{}) {
	switch t := v.(type) {
	case string:
		if t != "" {
			m[key] = t
		}
	case *int64:
		if t != nil {
			m[key] = *t
		}
	case *int:
		if t != nil {
			m[key] = *t
		}
	case bool:
		if t {
			m[key] = t
		}
	default:
		if v != nil {
			m[key] = v
		}
	}
}

func latestAttempt(attempts []SaasJobAttempt) *SaasJobAttempt {
	var best *SaasJobAttempt
	for i := range attempts {
		if best == nil || attempts[i].CreatedAt > best.CreatedAt {
			best = &attempts[i]
		}
	}
	return best
}

// saasDisplayNameKeys are metadata keys tried, in order, for a human label.
var saasDisplayNameKeys = []string{
	"name", "display_name", "displayname", "subject", "title", "file_name", "filename",
	"mail", "email", "user_principal_name", "userprincipalname", "path",
}

// saasMetadataName returns a best-effort label for an asset from its
// metadata (shape varies by asset_type).
func saasMetadataName(meta embeddedJSON) string {
	m := meta.object()
	if m == nil {
		return ""
	}
	lower := make(map[string]interface{}, len(m))
	for k, v := range m {
		lower[strings.ToLower(k)] = v
	}
	for _, k := range saasDisplayNameKeys {
		if s, ok := lower[k].(string); ok && strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

// saasMetadataDetails returns up to 12 scalar top-level metadata fields
// (strings truncated) so summaries stay small without knowing every
// asset_type's metadata shape.
func saasMetadataDetails(meta embeddedJSON) map[string]interface{} {
	m := meta.object()
	if m == nil {
		return nil
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := map[string]interface{}{}
	for _, k := range keys {
		if len(out) >= 12 {
			break
		}
		switch v := m[k].(type) {
		case string:
			if v == "" {
				continue
			}
			if len(v) > 120 {
				v = v[:120] + "..."
			}
			out[k] = v
		case float64, bool:
			out[k] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// ---------------------------------------------------------------------------
// Summaries (format=summary, the list default)
// ---------------------------------------------------------------------------

func saasTenantSummary(t SaasTenant) map[string]interface{} {
	m := map[string]interface{}{
		"tenant_id":    t.TenantID,
		"display_name": t.DisplayName,
		"status":       t.Status,
	}
	putIf(m, "primary_domain", t.PrimaryDomain)
	putIf(m, "platform", t.Platform)
	putIf(m, "client_id", t.ClientID)
	putIf(m, "last_discovery_at", t.LastDiscoveryAt)
	putIf(m, "paused_until", t.PausedUntil)
	if a := latestAttempt(t.DiscoveryAttempts); a != nil {
		m["last_discovery_status"] = a.Status
		putIf(m, "last_discovery_error", a.Error)
	}
	return m
}

func saasResourceSummary(r SaasResource) map[string]interface{} {
	m := map[string]interface{}{
		"resource_id":   r.ResourceID,
		"display_name":  r.DisplayName,
		"resource_type": r.ResourceType,
		"status":        r.Status,
		"tenant_id":     r.TenantID,
	}
	putIf(m, "tenant_display_name", r.TenantDisplayName)
	if emails := saasResourceEmails(r.Properties); len(emails) > 0 {
		m["email"] = emails[0]
	}
	putIf(m, "last_seen_at", r.LastSeenAt)
	putIf(m, "paused_until", r.PausedUntil)
	return m
}

func saasApplicationSummary(a SaasApplication) map[string]interface{} {
	m := map[string]interface{}{
		"application_id":        a.ApplicationID,
		"type":                  a.Type,
		"status":                a.Status,
		"resource_id":           a.ResourceID,
		"resource_display_name": a.ResourceDisplayName,
		"tenant_id":             a.TenantID,
	}
	putIf(m, "resource_type", a.ResourceType)
	putIf(m, "last_backup_at", a.LastBackupAt)
	putIf(m, "next_backup_at", a.NextBackupAt)
	putIf(m, "paused_until", a.PausedUntil)
	putIf(m, "not_provisioned_reason", a.NotProvisionedReason)
	if at := latestAttempt(a.BackupAttempts); at != nil {
		m["last_backup_status"] = at.Status
		putIf(m, "last_backup_error", at.Error)
	}
	return m
}

func saasBackupSummary(b SaasBackup) map[string]interface{} {
	m := map[string]interface{}{
		"backup_id":        b.BackupID,
		"application_type": b.ApplicationType,
		"status":           b.Status,
		"resource_id":      b.ResourceID,
		"application_id":   b.ApplicationID,
	}
	putIf(m, "created_at", b.CreatedAt)
	putIf(m, "completed_at", b.CompletedAt)
	putIf(m, "error", b.Error)
	putIf(m, "total", b.Total)
	putIf(m, "successful", b.Successful)
	putIf(m, "failed", b.Failed)
	putIf(m, "already_active", b.AlreadyActive)
	return m
}

func saasDiscoverySummary(d SaasDiscovery) map[string]interface{} {
	m := map[string]interface{}{
		"discovery_id": d.DiscoveryID,
		"tenant_id":    d.TenantID,
		"status":       d.Status,
	}
	putIf(m, "created_at", d.CreatedAt)
	putIf(m, "completed_at", d.CompletedAt)
	putIf(m, "error", d.Error)
	putIf(m, "already_active", d.AlreadyActive)
	return m
}

func saasSnapshotSummary(s SaasSnapshot) map[string]interface{} {
	m := map[string]interface{}{"snapshot_id": s.SnapshotID}
	putIf(m, "application_id", s.ApplicationID)
	if s.SnapshotTime != "" {
		m["snapshot_time"] = s.SnapshotTime
	} else {
		m["snapshot_time"] = "in progress"
	}
	return m
}

func saasAssetSummary(a SaasAssetVersion) map[string]interface{} {
	m := map[string]interface{}{
		"asset_version_id": a.AssetVersionID,
		"asset_type":       a.AssetType,
	}
	putIf(m, "name", saasMetadataName(a.Metadata))
	if d := saasMetadataDetails(a.Metadata); d != nil {
		m["details"] = d
	}
	return m
}

func saasHitSummary(h SaasSearchHit) map[string]interface{} {
	m := saasAssetSummary(h.AssetVersion)
	m["application_id"] = h.ApplicationID
	if h.Location != nil {
		m["snapshot_id"] = h.Location.Snapshot.SnapshotID
		putIf(m, "snapshot_time", h.Location.Snapshot.SnapshotTime)
		m["browse"] = h.Location
	} else if h.Snapshot != nil {
		m["snapshot_id"] = h.Snapshot.SnapshotID
		putIf(m, "snapshot_time", h.Snapshot.SnapshotTime)
	}
	return m
}

func saasHistorySummary(h SaasAssetHistoryEntry) map[string]interface{} {
	m := map[string]interface{}{
		"asset_version_id": h.AssetVersionID,
		"snapshot_id":      h.SnapshotID,
	}
	putIf(m, "snapshot_time", h.SnapshotTime)
	return m
}

func saasRestoreSummary(r SaasRestore) map[string]interface{} {
	m := map[string]interface{}{
		"restore_id": r.RestoreID,
		"mode":       r.Mode,
		"format":     r.Format,
		"tenant_id":  r.TenantID,
	}
	putIf(m, "status", r.Status)
	putIf(m, "tenant_display_name", r.TenantDisplayName)
	putIf(m, "url", r.URL)
	putIf(m, "target_resource_id", r.TargetResourceID)
	putIf(m, "created_at", r.CreatedAt)
	putIf(m, "created_by_email", r.CreatedByEmail)
	putIf(m, "expires_at", r.ExpiresAt)
	putIf(m, "revoked_at", r.RevokedAt)
	putIf(m, "completed_at", r.CompletedAt)
	if r.Mode != "cloud" {
		m["redemption_count"] = r.RedemptionCount
		putIf(m, "max_redemptions", r.MaxRedemptions)
	}
	names := []string{}
	seen := map[string]bool{}
	for _, g := range r.Selection {
		label := g.ResourceDisplayName + " (" + g.ApplicationType + ")"
		if !seen[label] {
			seen[label] = true
			names = append(names, label)
		}
	}
	if len(names) > 0 {
		m["sources"] = names
	}
	return m
}

// ---------------------------------------------------------------------------
// Tenant lookups shared by several handlers
// ---------------------------------------------------------------------------

// saasEnsureTenantID returns args["tenant_id"], looking it up from
// resource_id or application_id when omitted (and stashing it in args so
// next_steps can reference it).
func saasEnsureTenantID(args map[string]interface{}) (string, error) {
	if tid := saasArg(args, "tenant_id"); tid != "" {
		return tid, nil
	}
	if rid := saasArg(args, "resource_id"); rid != "" {
		r, err := getSaasResource(rid)
		if err != nil {
			return "", err
		}
		args["tenant_id"] = r.TenantID
		return r.TenantID, nil
	}
	if aid := saasArg(args, "application_id"); aid != "" {
		a, err := getSaasApplication(aid)
		if err != nil {
			return "", err
		}
		args["tenant_id"] = a.TenantID
		return a.TenantID, nil
	}
	return "", fmt.Errorf("tenant_id is required (or pass resource_id / application_id so it can be looked up, or name_hint)")
}

// ---------------------------------------------------------------------------
// Tenants
// ---------------------------------------------------------------------------

func handleSaasListTenants(args map[string]interface{}) (string, error) {
	q := saasQuery(args, "limit", "offset", "sort_by", "sort_asc", "status", "platform", "client_id")
	items, next, err := listSaasTenants(q)
	if err != nil {
		return "", err
	}
	return saasFormatList(items, next, args, saasTenantSummary, nil)
}

func handleSaasGetTenant(args map[string]interface{}) (string, error) {
	id, err := requireString(args, "tenant_id")
	if err != nil {
		return "", err
	}
	t, err := getSaasTenant(id)
	if err != nil {
		return "", err
	}
	return saasSingle(t, args)
}

func handleSaasUpdateTenant(args map[string]interface{}) (string, error) {
	id, err := requireString(args, "tenant_id")
	if err != nil {
		return "", err
	}
	payload := map[string]interface{}{}
	for _, k := range []string{"display_name", "client_id", "backup_schedule", "timezone"} {
		if v := saasArg(args, k); v != "" {
			payload[k] = v
		}
	}
	if v, ok := optionalBool(args, "auto_protection_enabled"); ok {
		payload["auto_protection_enabled"] = v
	}
	if err := saasApplyPauseFields(args, payload); err != nil {
		return "", err
	}
	_, hasSched := payload["backup_schedule"]
	_, hasTZ := payload["timezone"]
	if hasSched != hasTZ {
		return "", fmt.Errorf("backup_schedule and timezone must be set together")
	}
	if len(payload) == 0 {
		return "", fmt.Errorf("nothing to update: pass display_name, client_id, auto_protection_enabled, backup_schedule+timezone, or status (protected|paused)")
	}
	t, err := updateSaasTenant(id, payload)
	if err != nil {
		return "", err
	}
	return saasSingle(t, args)
}

// saasApplyPauseFields validates status/paused_until for tenant/resource
// updates: only protected|paused, and paused_until only with paused.
func saasApplyPauseFields(args map[string]interface{}, payload map[string]interface{}) error {
	status := saasArg(args, "status")
	until := saasArg(args, "paused_until")
	if status != "" {
		if status != "protected" && status != "paused" {
			return fmt.Errorf("status must be `protected` (resume/protect) or `paused`; unprotecting is Console-only (got %q)", status)
		}
		payload["status"] = status
	}
	if until != "" {
		if status != "paused" {
			return fmt.Errorf("paused_until is only valid with status=paused")
		}
		if _, err := time.Parse(time.RFC3339, until); err != nil {
			return fmt.Errorf("paused_until must be an RFC3339 timestamp, e.g. 2026-12-31T00:00:00Z (got %q)", until)
		}
		payload["paused_until"] = until
	}
	return nil
}

// ---------------------------------------------------------------------------
// Resources + applications
// ---------------------------------------------------------------------------

func handleSaasListResources(args map[string]interface{}) (string, error) {
	q := saasQuery(args, "limit", "offset", "sort_by", "sort_asc", "tenant_id", "resource_type", "status")
	items, next, err := listSaasResources(q)
	if err != nil {
		return "", err
	}
	return saasFormatList(items, next, args, saasResourceSummary, nil)
}

func handleSaasGetResource(args map[string]interface{}) (string, error) {
	id, err := requireString(args, "resource_id")
	if err != nil {
		return "", err
	}
	r, err := getSaasResource(id)
	if err != nil {
		return "", err
	}
	if saasArg(args, "tenant_id") == "" {
		args["tenant_id"] = r.TenantID
	}
	return saasSingle(r, args)
}

func handleSaasSetResourceProtection(args map[string]interface{}) (string, error) {
	id, err := requireString(args, "resource_id")
	if err != nil {
		return "", err
	}
	payload := map[string]interface{}{}
	if err := saasApplyPauseFields(args, payload); err != nil {
		return "", err
	}
	if _, ok := payload["status"]; !ok {
		return "", fmt.Errorf("status is required: `paused` to pause backups, `protected` to protect or resume")
	}
	r, err := updateSaasResource(id, payload)
	if err != nil {
		return "", err
	}
	return saasSingle(r, args)
}

func handleSaasListApplications(args map[string]interface{}) (string, error) {
	q := saasQuery(args, "limit", "offset", "sort_by", "sort_asc", "tenant_id", "resource_id", "application_type", "status")
	items, next, err := listSaasApplications(q)
	if err != nil {
		return "", err
	}
	return saasFormatList(items, next, args, saasApplicationSummary, nil)
}

func handleSaasGetApplication(args map[string]interface{}) (string, error) {
	id, err := requireString(args, "application_id")
	if err != nil {
		return "", err
	}
	a, err := getSaasApplication(id)
	if err != nil {
		return "", err
	}
	return saasSingle(a, args)
}

// ---------------------------------------------------------------------------
// Backups + discovery
// ---------------------------------------------------------------------------

func handleSaasListBackups(args map[string]interface{}) (string, error) {
	q := saasQuery(args, "limit", "offset", "tenant_id", "resource_id", "application_id")
	items, next, err := listSaasBackups(q)
	if err != nil {
		return "", err
	}
	return saasFormatList(items, next, args, saasBackupSummary, nil)
}

func handleSaasGetBackup(args map[string]interface{}) (string, error) {
	id, err := requireString(args, "backup_id")
	if err != nil {
		return "", err
	}
	b, err := getSaasBackup(id)
	if err != nil {
		return "", err
	}
	return saasSingle(b, args)
}

func handleSaasStartBackup(args map[string]interface{}) (string, error) {
	id, err := requireString(args, "resource_id")
	if err != nil {
		return "", err
	}
	backups, err := startSaasBackup(id)
	if err != nil {
		return "", err
	}
	if len(backups) > 0 {
		args["backup_id"] = backups[0].BackupID
	}
	return saasSingle(map[string]interface{}{
		"resource_id": id,
		"backups":     backups,
		"count":       len(backups),
	}, args)
}

func handleSaasCancelBackup(args map[string]interface{}) (string, error) {
	id, err := requireString(args, "backup_id")
	if err != nil {
		return "", err
	}
	b, err := cancelSaasBackup(id)
	if err != nil {
		return "", err
	}
	return saasSingle(b, args)
}

func handleSaasListDiscoveries(args map[string]interface{}) (string, error) {
	q := saasQuery(args, "limit", "offset", "tenant_id")
	items, next, err := listSaasDiscoveries(q)
	if err != nil {
		return "", err
	}
	return saasFormatList(items, next, args, saasDiscoverySummary, nil)
}

func handleSaasGetDiscovery(args map[string]interface{}) (string, error) {
	id, err := requireString(args, "discovery_id")
	if err != nil {
		return "", err
	}
	d, err := getSaasDiscovery(id)
	if err != nil {
		return "", err
	}
	return saasSingle(d, args)
}

func handleSaasStartDiscovery(args map[string]interface{}) (string, error) {
	id, err := requireString(args, "tenant_id")
	if err != nil {
		return "", err
	}
	d, err := startSaasDiscovery(id)
	if err != nil {
		return "", err
	}
	args["discovery_id"] = d.DiscoveryID
	return saasSingle(d, args)
}

func handleSaasCancelDiscovery(args map[string]interface{}) (string, error) {
	id, err := requireString(args, "discovery_id")
	if err != nil {
		return "", err
	}
	d, err := cancelSaasDiscovery(id)
	if err != nil {
		return "", err
	}
	return saasSingle(d, args)
}

// ---------------------------------------------------------------------------
// Browse: recovery points, Explorer listing, search, history
// ---------------------------------------------------------------------------

func handleSaasListSnapshots(args map[string]interface{}) (string, error) {
	if saasArg(args, "application_id") == "" && saasArg(args, "resource_id") == "" {
		return "", fmt.Errorf("application_id or resource_id (or name_hint for the resource) is required")
	}
	if _, err := saasEnsureTenantID(args); err != nil {
		return "", err
	}
	q := saasQuery(args, "limit", "offset", "tenant_id", "application_id", "resource_id")
	items, next, err := listSaasSnapshots(q)
	if err != nil {
		return "", err
	}
	return saasFormatList(items, next, args, saasSnapshotSummary, nil)
}

func handleSaasBrowse(args map[string]interface{}) (string, error) {
	appID, err := requireString(args, "application_id")
	if err != nil {
		return "", err
	}
	snapID, err := requireString(args, "snapshot_id")
	if err != nil {
		return "", err
	}
	if saasArg(args, "cursor") != "" && saasArg(args, "anchor_asset_version_id") != "" {
		return "", fmt.Errorf("cursor and anchor_asset_version_id are mutually exclusive: use cursor to continue a listing, anchor to open one at a specific row")
	}
	tenantID, err := saasEnsureTenantID(args)
	if err != nil {
		return "", err
	}
	// Browse pages by cursor only; never forward offset.
	q := saasQuery(args, "limit", "tenant_id", "application_id", "snapshot_id", "cursor", "anchor_asset_version_id", "parent_asset_version_id")
	for _, t := range saasStringList(args, "asset_types") {
		q.Add("asset_types", t)
	}
	items, nextCursor, err := browseSaasAssets(q)
	if err != nil {
		return "", err
	}
	location := map[string]interface{}{
		"tenant_id":      tenantID,
		"application_id": appID,
		"snapshot_id":    snapID,
	}
	if p := saasArg(args, "parent_asset_version_id"); p != "" {
		location["parent_asset_version_id"] = p
	}
	extra := map[string]interface{}{"location": location}
	if nextCursor != "" {
		extra["next_cursor"] = nextCursor
		args["_next_cursor"] = nextCursor
	} else {
		extra["last_page"] = true
	}
	return saasFormatList(items, nil, args, saasAssetSummary, extra)
}

const saasDefaultSearchWindow = 30 * 24 * time.Hour

func handleSaasSearch(args map[string]interface{}) (string, error) {
	appIDs := saasStringList(args, "application_ids")
	if id := saasArg(args, "application_id"); id != "" && !containsString(appIDs, id) {
		appIDs = append(appIDs, id)
	}
	appTypes := saasStringList(args, "application_types")
	if t := saasArg(args, "application_type"); t != "" && !containsString(appTypes, t) {
		appTypes = append(appTypes, t)
	}

	// A resource narrows the search to its applications (e.g. Bob's
	// mailbox -> his exchange application).
	if rid := saasArg(args, "resource_id"); rid != "" && len(appIDs) == 0 {
		q := url.Values{"resource_id": {rid}, "limit": {"50"}}
		if len(appTypes) == 1 {
			q.Set("application_type", appTypes[0])
		}
		apps, _, err := listSaasApplications(q)
		if err != nil {
			return "", err
		}
		for _, a := range apps {
			if len(appTypes) > 0 && !containsString(appTypes, a.Type) {
				continue
			}
			appIDs = append(appIDs, a.ApplicationID)
			if saasArg(args, "tenant_id") == "" {
				args["tenant_id"] = a.TenantID
			}
		}
		if len(appIDs) == 0 {
			return "", fmt.Errorf("resource %s has no applications matching %v to search; check slide_saas operation=list_applications resource_id=%s", rid, appTypes, rid)
		}
	}
	if saasArg(args, "tenant_id") == "" && saasArg(args, "resource_id") == "" && len(appIDs) > 0 {
		app, err := getSaasApplication(appIDs[0])
		if err != nil {
			return "", err
		}
		args["tenant_id"] = app.TenantID
	}
	tenantID, err := saasEnsureTenantID(args)
	if err != nil {
		return "", err
	}

	req := SaasAssetSearchRequest{
		TenantID:   tenantID,
		Query:      saasArg(args, "query"),
		AssetTypes: saasStringList(args, "asset_types"),
	}
	snapID := saasArg(args, "snapshot_id")
	if snapID != "" {
		// One recovery point: exactly one application id + type.
		if len(appIDs) != 1 {
			return "", fmt.Errorf("searching one recovery point (snapshot_id) needs exactly one application_id (the application the recovery point belongs to); got %d", len(appIDs))
		}
		if len(appTypes) != 1 {
			app, err := getSaasApplication(appIDs[0])
			if err != nil {
				return "", err
			}
			appTypes = []string{app.Type}
		}
		req.SnapshotID = snapID
	} else {
		after, before := saasArg(args, "snapshot_after"), saasArg(args, "snapshot_before")
		now := time.Now().UTC()
		if before == "" {
			before = now.Format(time.RFC3339)
		}
		if after == "" {
			after = now.Add(-saasDefaultSearchWindow).Format(time.RFC3339)
		}
		for _, ts := range []string{after, before} {
			if _, err := time.Parse(time.RFC3339, ts); err != nil {
				return "", fmt.Errorf("snapshot_after/snapshot_before must be RFC3339 timestamps (got %q)", ts)
			}
		}
		req.SnapshotAfter, req.SnapshotBefore = after, before
		if len(appTypes) == 0 {
			appTypes = saasTypesForApplications(appIDs)
		}
	}
	req.ApplicationIDs = appIDs
	req.ApplicationTypes = appTypes

	limit, hasLimit := optionalInt(args, "limit")
	offset, hasOffset := optionalInt(args, "offset")
	if hasLimit || hasOffset {
		req.Pagination = &SaasPaginationRequest{}
		if hasLimit {
			req.Pagination.Limit = &limit
		}
		if hasOffset {
			req.Pagination.Offset = &offset
		}
	}

	hits, next, err := searchSaasAssets(req)
	if err != nil {
		return "", err
	}
	scope := map[string]interface{}{"tenant_id": tenantID, "application_types": appTypes}
	if len(appIDs) > 0 {
		scope["application_ids"] = appIDs
	}
	if snapID != "" {
		scope["snapshot_id"] = snapID
	} else {
		scope["snapshot_after"], scope["snapshot_before"] = req.SnapshotAfter, req.SnapshotBefore
	}
	return saasFormatList(hits, next, args, saasHitSummary, map[string]interface{}{"search_scope": scope})
}

// saasTypesForApplications looks up the types of up to 10 applications;
// with none (or on lookup failure) it falls back to every type.
func saasTypesForApplications(appIDs []string) []string {
	if len(appIDs) == 0 || len(appIDs) > 10 {
		return append([]string(nil), saasApplicationTypes...)
	}
	types := []string{}
	for _, id := range appIDs {
		app, err := getSaasApplication(id)
		if err != nil {
			return append([]string(nil), saasApplicationTypes...)
		}
		if !containsString(types, app.Type) {
			types = append(types, app.Type)
		}
	}
	return types
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func handleSaasGetAsset(args map[string]interface{}) (string, error) {
	id, err := requireString(args, "asset_version_id")
	if err != nil {
		return "", err
	}
	tenantID, err := requireString(args, "tenant_id")
	if err != nil {
		return "", err
	}
	a, err := getSaasAsset(id, tenantID)
	if err != nil {
		return "", err
	}
	return saasSingle(a, args)
}

func handleSaasAssetHistory(args map[string]interface{}) (string, error) {
	id, err := requireString(args, "asset_version_id")
	if err != nil {
		return "", err
	}
	if _, err := requireString(args, "tenant_id"); err != nil {
		return "", err
	}
	q := saasQuery(args, "limit", "offset", "tenant_id")
	items, next, err := listSaasAssetHistory(id, q)
	if err != nil {
		return "", err
	}
	return saasFormatList(items, next, args, saasHistorySummary, nil)
}

// ---------------------------------------------------------------------------
// Restores
// ---------------------------------------------------------------------------

func handleSaasListRestores(args map[string]interface{}) (string, error) {
	q := saasQuery(args, "limit", "offset", "tenant_id", "client_id")
	items, next, err := listSaasRestores(q)
	if err != nil {
		return "", err
	}
	return saasFormatList(items, next, args, saasRestoreSummary, nil)
}

func handleSaasGetRestoreSelection(args map[string]interface{}) (string, error) {
	id, err := requireString(args, "restore_id")
	if err != nil {
		return "", err
	}
	groups, err := getSaasRestoreSelection(id)
	if err != nil {
		return "", err
	}
	return saasSingle(map[string]interface{}{"restore_id": id, "groups": groups}, args)
}

// saasSelectionFromArgs builds and validates restore selection groups from
// `selection`, or from the top-level shorthand (application_id +
// snapshot_id + asset_version_ids|asset_version_id|entire_snapshot).
// Missing resource_ids are looked up from the application; the returned
// tenant is whatever those lookups revealed ("" if none ran).
func saasSelectionFromArgs(args map[string]interface{}) ([]SaasRestoreSelectionGroup, string, error) {
	groups := []SaasRestoreSelectionGroup{}
	if raw, ok := args["selection"].([]interface{}); ok && len(raw) > 0 {
		for i, entry := range raw {
			m, ok := entry.(map[string]interface{})
			if !ok {
				return nil, "", fmt.Errorf("selection[%d] must be an object with application_id, snapshot_id and asset_version_ids or entire_snapshot", i)
			}
			g := SaasRestoreSelectionGroup{
				ResourceID:      saasArg(m, "resource_id"),
				ApplicationID:   saasArg(m, "application_id"),
				SnapshotID:      saasArg(m, "snapshot_id"),
				AssetVersionIDs: saasStringList(m, "asset_version_ids"),
			}
			g.EntireSnapshot, _ = optionalBool(m, "entire_snapshot")
			groups = append(groups, g)
		}
	} else {
		g := SaasRestoreSelectionGroup{
			ResourceID:      saasArg(args, "resource_id"),
			ApplicationID:   saasArg(args, "application_id"),
			SnapshotID:      saasArg(args, "snapshot_id"),
			AssetVersionIDs: saasStringList(args, "asset_version_ids"),
		}
		if single := saasArg(args, "asset_version_id"); single != "" && !containsString(g.AssetVersionIDs, single) {
			g.AssetVersionIDs = append(g.AssetVersionIDs, single)
		}
		g.EntireSnapshot, _ = optionalBool(args, "entire_snapshot")
		groups = append(groups, g)
	}

	tenantID := ""
	for i := range groups {
		g := &groups[i]
		if g.ApplicationID == "" || g.SnapshotID == "" {
			return nil, "", fmt.Errorf("selection group %d needs application_id and snapshot_id", i)
		}
		// Exactly one of asset_version_ids / entire_snapshot, so a lookup
		// that found nothing never restores a whole recovery point.
		if g.EntireSnapshot == (len(g.AssetVersionIDs) > 0) {
			return nil, "", fmt.Errorf("selection group %d must have either asset_version_ids (non-empty) or entire_snapshot=true, not both and not neither", i)
		}
		if g.ResourceID == "" {
			app, err := getSaasApplication(g.ApplicationID)
			if err != nil {
				return nil, "", fmt.Errorf("look up resource for application %s: %w", g.ApplicationID, err)
			}
			g.ResourceID = app.ResourceID
			if tenantID == "" {
				tenantID = app.TenantID
			}
		}
	}
	return groups, tenantID, nil
}

func handleSaasCreateDownloadLink(args map[string]interface{}) (string, error) {
	format, err := requireString(args, "download_format")
	if err != nil {
		return "", err
	}
	switch format {
	case "native", "zip", "pst":
	default:
		return "", fmt.Errorf("download_format must be native, zip or pst (got %q)", format)
	}
	mode := saasArg(args, "link_mode")
	if mode == "" {
		mode = "direct"
	}
	if mode != "direct" && mode != "share" {
		return "", fmt.Errorf("link_mode must be direct or share (got %q)", mode)
	}
	ttl := int64(86400)
	if v, ok := optionalInt(args, "ttl_seconds"); ok {
		if v <= 0 {
			return "", fmt.Errorf("ttl_seconds must be positive")
		}
		ttl = int64(v)
	}

	groups, lookedUpTenant, err := saasSelectionFromArgs(args)
	if err != nil {
		return "", err
	}
	tenantID := saasArg(args, "tenant_id")
	if tenantID == "" {
		tenantID = lookedUpTenant
	}
	if tenantID == "" {
		app, err := getSaasApplication(groups[0].ApplicationID)
		if err != nil {
			return "", err
		}
		tenantID = app.TenantID
	}
	args["tenant_id"] = tenantID

	req := SaasRestoreLinkRequest{
		Mode:          mode,
		TTLSeconds:    ttl,
		CustomMessage: saasArg(args, "custom_message"),
		Payload: SaasRestoreLinkPayload{
			TenantID:  tenantID,
			Format:    format,
			Selection: groups,
		},
	}
	if v, ok := optionalInt(args, "max_redemptions"); ok {
		n := int64(v)
		req.MaxRedemptions = &n
	}
	res, err := createSaasRestoreLink(req)
	if err != nil {
		return "", err
	}
	args["restore_id"] = res.RestoreID
	out := map[string]interface{}{
		"restore_id":      res.RestoreID,
		"url":             res.URL,
		"link_mode":       mode,
		"download_format": format,
		"tenant_id":       tenantID,
	}
	putIf(out, "expires_at", res.ExpiresAt)
	return saasSingle(out, args)
}

func handleSaasRestoreToCloud(args map[string]interface{}) (string, error) {
	targetID, err := requireString(args, "target_resource_id")
	if err != nil {
		return "", err
	}
	location, err := requireString(args, "restore_location")
	if err != nil {
		return "", err
	}
	switch location {
	case "recovery_folder", "in_place_append", "new_library":
	case "in_place_overwrite":
		// Irreversible: replaces live customer data. Treat like a delete.
		if config == nil || config.ToolsMode != ToolsFull {
			mode := ""
			if config != nil {
				mode = config.ToolsMode
			}
			return "", fmt.Errorf("restore_location=in_place_overwrite permanently replaces live Microsoft 365 data and is only allowed in 'full' mode (current mode: %s). Use recovery_folder or in_place_append instead", mode)
		}
	default:
		return "", fmt.Errorf("restore_location must be recovery_folder, in_place_append, new_library or in_place_overwrite (got %q)", location)
	}

	groups, _, err := saasSelectionFromArgs(args)
	if err != nil {
		return "", err
	}
	// Fetch the target so the response names what was written into, and so
	// a tenant mismatch fails before anything is enqueued.
	target, err := getSaasResource(targetID)
	if err != nil {
		return "", fmt.Errorf("look up target resource %s: %w", targetID, err)
	}
	tenantID := saasArg(args, "tenant_id")
	if tenantID != "" && tenantID != target.TenantID {
		return "", fmt.Errorf("target resource %s belongs to tenant %s, not %s; cloud restores write within one tenant", targetID, target.TenantID, tenantID)
	}
	tenantID = target.TenantID
	args["tenant_id"] = tenantID

	res, err := createSaasCloudRestore(SaasCloudRestorePayload{
		TenantID:         tenantID,
		TargetResourceID: targetID,
		RestoreLocation:  location,
		Selection:        groups,
	})
	if err != nil {
		return "", err
	}
	args["restore_id"] = res.RestoreID
	return saasSingle(map[string]interface{}{
		"restore_id":       res.RestoreID,
		"job_ids":          res.JobIDs,
		"restore_location": location,
		"tenant_id":        tenantID,
		"target": map[string]interface{}{
			"resource_id":   target.ResourceID,
			"display_name":  target.DisplayName,
			"resource_type": target.ResourceType,
		},
		"selection_groups": len(groups),
	}, args)
}

func handleSaasCancelRestore(args map[string]interface{}) (string, error) {
	id, err := requireString(args, "restore_id")
	if err != nil {
		return "", err
	}
	if err := cancelSaasRestore(id); err != nil {
		return "", err
	}
	return saasSingle(map[string]interface{}{
		"restore_id": id,
		"result":     "cancel requested",
		"note":       "The restore stops shortly. Data it already restored stays; files an in_place_overwrite restore already replaced are not put back.",
	}, args)
}

func handleSaasSetRestoreExpiry(args map[string]interface{}) (string, error) {
	id, err := requireString(args, "restore_id")
	if err != nil {
		return "", err
	}
	ttl, ok := optionalInt(args, "ttl_seconds")
	if !ok || ttl <= 0 {
		return "", fmt.Errorf("ttl_seconds is required and must be positive")
	}
	res, err := setSaasRestoreExpiry(id, int64(ttl))
	if err != nil {
		return "", err
	}
	out := map[string]interface{}{"restore_id": id}
	putIf(out, "expires_at", res.ExpiresAt)
	return saasSingle(out, args)
}

func handleSaasSetRestoreLimit(args map[string]interface{}) (string, error) {
	id, err := requireString(args, "restore_id")
	if err != nil {
		return "", err
	}
	out := map[string]interface{}{"restore_id": id}
	if v, ok := optionalInt(args, "max_redemptions"); ok {
		if v <= 0 {
			return "", fmt.Errorf("max_redemptions must be positive (use remove_limit=true for unlimited)")
		}
		n := int64(v)
		if err := setSaasRestoreLimit(id, &n); err != nil {
			return "", err
		}
		out["max_redemptions"] = n
	} else if remove, _ := optionalBool(args, "remove_limit"); remove {
		if err := setSaasRestoreLimit(id, nil); err != nil {
			return "", err
		}
		out["max_redemptions"] = "unlimited"
	} else {
		return "", fmt.Errorf("pass max_redemptions=<n>, or remove_limit=true to remove the limit")
	}
	return saasSingle(out, args)
}

func handleSaasRevokeRestore(args map[string]interface{}) (string, error) {
	id, err := requireString(args, "restore_id")
	if err != nil {
		return "", err
	}
	if err := revokeSaasRestore(id); err != nil {
		return "", err
	}
	return saasSingle(map[string]interface{}{
		"restore_id": id,
		"revoked":    true,
		"note":       "The link no longer works. revive_restore undoes this while the link hasn't expired.",
	}, args)
}

func handleSaasReviveRestore(args map[string]interface{}) (string, error) {
	id, err := requireString(args, "restore_id")
	if err != nil {
		return "", err
	}
	res, err := reviveSaasRestore(id)
	if err != nil {
		return "", err
	}
	out := map[string]interface{}{"restore_id": id, "revived": true}
	putIf(out, "expires_at", res.ExpiresAt)
	return saasSingle(out, args)
}

// ---------------------------------------------------------------------------
// next_steps (wired from hints.go)
// ---------------------------------------------------------------------------

func saasNextSteps(op string, args map[string]interface{}) []string {
	val := func(k, placeholder string) string {
		if v := saasArg(args, k); v != "" {
			return v
		}
		return placeholder
	}
	tenant := val("tenant_id", "<tenant_id>")
	resource := val("resource_id", "<resource_id>")
	switch op {
	case "list_tenants":
		return []string{
			"Call slide_saas operation=list_resources tenant_id=<tenant_id> (or name_hint=<tenant name>) to see its mailboxes, OneDrives, SharePoint sites and Teams.",
			"Or slide_saas operation=list_backups tenant_id=<tenant_id> to check recent backup runs.",
		}
	case "get_tenant":
		return []string{
			"Call slide_saas operation=list_resources tenant_id=" + tenant + " to see protected resources.",
			"slide_saas operation=list_discoveries tenant_id=" + tenant + " shows recent Discovery scans.",
		}
	case "list_resources":
		return []string{
			"Call slide_saas operation=list_snapshots resource_id=<resource_id> to list that resource's recovery points.",
			"Or slide_saas operation=list_applications resource_id=<resource_id> for per-application (Exchange/OneDrive/SharePoint/Teams) backup status.",
		}
	case "get_resource":
		return []string{
			"Call slide_saas operation=list_applications resource_id=" + resource + " for per-application backup status.",
			"slide_saas operation=list_snapshots resource_id=" + resource + " lists its recovery points.",
		}
	case "list_applications":
		return []string{
			"Call slide_saas operation=list_snapshots application_id=<application_id> to list recovery points for one application.",
		}
	case "list_snapshots":
		return []string{
			"Pick a recovery point and call slide_saas operation=browse application_id=<its application_id> snapshot_id=<snapshot_id> to explore it.",
			"Or slide_saas operation=search resource_id=" + resource + " query=<text> to find a specific email or file.",
		}
	case "browse":
		steps := []string{
			"Open a folder with the same application_id/snapshot_id plus parent_asset_version_id=<asset_version_id>.",
			"Restore items with slide_saas operation=create_download_link (download) or restore_to_cloud (write back - confirm the target and restore_location with the user first).",
		}
		if c, _ := args["_next_cursor"].(string); c != "" {
			steps = append([]string{"More rows: repeat the same browse call with cursor=<next_cursor>."}, steps...)
		}
		return steps
	case "search":
		return []string{
			"Download a hit: slide_saas operation=create_download_link application_id=<hit application_id> snapshot_id=<hit snapshot_id> asset_version_ids=[<asset_version_id>] download_format=native|zip|pst.",
			"Or write it back with slide_saas operation=restore_to_cloud (confirm target resource and restore_location with the user first).",
			"Older copies: slide_saas operation=asset_history asset_version_id=<id> tenant_id=" + tenant + ".",
		}
	case "get_asset":
		return []string{
			"Call slide_saas operation=asset_history asset_version_id=" + val("asset_version_id", "<id>") + " tenant_id=" + tenant + " to list every recovery point that holds a version of it.",
		}
	case "start_backup":
		return []string{
			"Backup started. Call slide_saas operation=get_backup backup_id=" + val("backup_id", "<backup_id>") + " to monitor progress.",
			"Or slide_saas operation=list_backups resource_id=" + resource + " to see every application's run.",
		}
	case "start_discovery":
		return []string{
			"Discovery started. Call slide_saas operation=get_discovery discovery_id=" + val("discovery_id", "<discovery_id>") + " to monitor it.",
		}
	case "restore_to_cloud":
		return []string{
			"Monitor with slide_saas operation=list_restores tenant_id=" + tenant + " (status pending/assigned -> completed/partial/failed).",
			"Stop it with slide_saas operation=cancel_restore restore_id=" + val("restore_id", "<restore_id>") + ".",
		}
	case "create_download_link":
		return []string{
			"Give the user the url. Share links can be adjusted with set_restore_expiry / set_restore_limit and stopped with revoke_restore restore_id=" + val("restore_id", "<restore_id>") + ".",
		}
	case "list_restores":
		return []string{
			"Call slide_saas operation=get_restore_selection restore_id=<restore_id> to see exactly what a restore contains.",
		}
	}
	return nil
}
