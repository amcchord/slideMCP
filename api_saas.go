package main

// API client wrappers for Slide SaaS Backup (Microsoft 365), the /v1/saas
// endpoint family added in Slide API v1.53.0.
//
// The SaaS API differs from the appliance API in three ways that matter here:
//   - List responses name their array after the entity (`tenants`,
//     `resources`, ...) and put `next_offset` at the top level instead of the
//     usual `{data, pagination}` envelope.
//   - Asset browse (GET /v1/saas/asset) pages by opaque cursor
//     (`cursor` -> `next_cursor`) and rejects `offset` with a 400.
//   - Free-form fields (`properties`, `metadata`, `model`) arrive as
//     JSON-encoded strings; embeddedJSON re-emits them as real JSON.
//
// Every request goes through saasRequest so SaaS-specific error codes
// (err_saas_tenant_restricted, err_saas_restore_volume_paused, ...) turn
// into actionable messages that name the token permission involved.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Token permissions named by the v1.53.0 spec for each SaaS endpoint group.
const (
	saasPermTenantRead      = "saas_tenant:read"
	saasPermTenantWrite     = "saas_tenant:write"
	saasPermResourceRead    = "saas_resource:read"
	saasPermResourceWrite   = "saas_resource:write"
	saasPermApplicationRead = "saas_application:read"
	saasPermRestoreRead     = "saas_restore:read"
	saasPermRestoreCreate   = "saas_restore:create"
	saasPermRestoreChange   = "saas_restore:change"
	saasPermRestoreRevoke   = "saas_restore:revoke"
	saasPermRestoreRevive   = "saas_restore:revive"
)

// -------------------------------------------------------------------------
// Types (mirroring docs/openapi.json v1.53.0 components)
// -------------------------------------------------------------------------

// embeddedJSON holds a field the Slide API sends as a JSON-encoded string
// (resource/application properties, asset metadata, selection models). It
// marshals back out as the decoded JSON object so responses don't carry
// double-escaped blobs; anything that isn't a JSON object/array is emitted as
// a plain string.
type embeddedJSON string

func (e embeddedJSON) MarshalJSON() ([]byte, error) {
	s := strings.TrimSpace(string(e))
	if s != "" && (s[0] == '{' || s[0] == '[') && json.Valid([]byte(s)) {
		return []byte(s), nil
	}
	return json.Marshal(string(e))
}

func (e *embeddedJSON) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err == nil {
		*e = embeddedJSON(s)
		return nil
	}
	if strings.TrimSpace(string(b)) == "null" {
		*e = ""
		return nil
	}
	// Tolerate the API sending the object inline instead of as a string.
	*e = embeddedJSON(b)
	return nil
}

// object decodes the embedded JSON as an object, or returns nil.
func (e embeddedJSON) object() map[string]interface{} {
	var m map[string]interface{}
	if err := json.Unmarshal([]byte(e), &m); err != nil {
		return nil
	}
	return m
}

// SaasJobAttempt is a tenant discovery attempt or an application backup
// attempt (DiscoveryAttempt / BackupAttempt share one shape).
type SaasJobAttempt struct {
	Status      string `json:"status"`
	Error       string `json:"error"`
	CreatedAt   string `json:"created_at,omitempty"`
	CompletedAt string `json:"completed_at,omitempty"`
}

// SaasTenant covers both Tenant (GET by id) and TenantListItem.
type SaasTenant struct {
	TenantID              string           `json:"tenant_id"`
	DisplayName           string           `json:"display_name"`
	PrimaryDomain         string           `json:"primary_domain"`
	Status                string           `json:"status"`
	Platform              string           `json:"platform"`
	ExternalID            string           `json:"external_id"`
	ClientID              string           `json:"client_id"`
	ManagedType           string           `json:"managed_type"`
	FlowType              string           `json:"flow_type"`
	AutoProtectionEnabled *bool            `json:"auto_protection_enabled,omitempty"`
	RetentionYears        *int             `json:"retention_years,omitempty"`
	BackupSchedule        string           `json:"backup_schedule,omitempty"`
	Timezone              string           `json:"timezone,omitempty"`
	LastDiscoveryAt       string           `json:"last_discovery_at,omitempty"`
	PausedUntil           string           `json:"paused_until,omitempty"`
	CreatedAt             string           `json:"created_at,omitempty"`
	DiscoveryAttempts     []SaasJobAttempt `json:"discovery_attempts"`
}

// SaasResource covers both Resource and ResourceListItem: a mailbox,
// OneDrive user, SharePoint site, group, Team or Entra directory.
type SaasResource struct {
	ResourceID              string       `json:"resource_id"`
	TenantID                string       `json:"tenant_id"`
	TenantDisplayName       string       `json:"tenant_display_name"`
	DisplayName             string       `json:"display_name"`
	ResourceType            string       `json:"resource_type"`
	Status                  string       `json:"status"`
	Platform                string       `json:"platform"`
	ExternalID              string       `json:"external_id"`
	Properties              embeddedJSON `json:"properties"`
	EffectiveBackupSchedule string       `json:"effective_backup_schedule"`
	EffectiveTimezone       string       `json:"effective_timezone"`
	EffectiveScheduleSource string       `json:"effective_schedule_source"`
	LastSeenAt              string       `json:"last_seen_at,omitempty"`
	PausedUntil             string       `json:"paused_until,omitempty"`
	CreatedAt               string       `json:"created_at,omitempty"`
	UpdatedAt               string       `json:"updated_at,omitempty"`
}

// SaasResourceUpdate is the ResourceUpdateResponse body.
type SaasResourceUpdate struct {
	ResourceID        string `json:"resource_id"`
	TenantID          string `json:"tenant_id"`
	TenantDisplayName string `json:"tenant_display_name"`
	DisplayName       string `json:"display_name"`
	ResourceType      string `json:"resource_type"`
	Platform          string `json:"platform"`
	PreviousStatus    string `json:"previous_status"`
	NewStatus         string `json:"new_status"`
	PausedUntil       string `json:"paused_until,omitempty"`
}

// SaasApplication is one data type on a resource (Exchange mailbox,
// OneDrive, SharePoint, Teams, Entra).
type SaasApplication struct {
	ApplicationID           string           `json:"application_id"`
	Type                    string           `json:"type"`
	Status                  string           `json:"status"`
	ResourceID              string           `json:"resource_id"`
	ResourceDisplayName     string           `json:"resource_display_name"`
	ResourceType            string           `json:"resource_type"`
	TenantID                string           `json:"tenant_id"`
	TenantDisplayName       string           `json:"tenant_display_name"`
	Platform                string           `json:"platform"`
	Properties              embeddedJSON     `json:"properties"`
	RetentionYears          int              `json:"retention_years"`
	BackupAttempts          []SaasJobAttempt `json:"backup_attempts"`
	EffectiveBackupSchedule string           `json:"effective_backup_schedule"`
	EffectiveTimezone       string           `json:"effective_timezone"`
	EffectiveScheduleSource string           `json:"effective_schedule_source"`
	LastBackupAt            string           `json:"last_backup_at,omitempty"`
	NextBackupAt            string           `json:"next_backup_at,omitempty"`
	NotProvisionedReason    string           `json:"not_provisioned_reason,omitempty"`
	PausedUntil             string           `json:"paused_until,omitempty"`
	CreatedAt               string           `json:"created_at,omitempty"`
	UpdatedAt               string           `json:"updated_at,omitempty"`
}

// SaasBackup is one backup run of one application.
type SaasBackup struct {
	BackupID        string  `json:"backup_id"`
	TenantID        string  `json:"tenant_id"`
	ResourceID      string  `json:"resource_id"`
	ApplicationID   string  `json:"application_id"`
	ApplicationType string  `json:"application_type"`
	Status          string  `json:"status"`
	Progress        float64 `json:"progress"`
	Error           string  `json:"error"`
	AlreadyActive   bool    `json:"already_active"`
	Total           *int64  `json:"total,omitempty"`
	Successful      *int64  `json:"successful,omitempty"`
	Failed          *int64  `json:"failed,omitempty"`
	CreatedAt       string  `json:"created_at,omitempty"`
	CompletedAt     string  `json:"completed_at,omitempty"`
}

// SaasDiscovery is one scan of a tenant for added/removed resources.
type SaasDiscovery struct {
	DiscoveryID   string  `json:"discovery_id"`
	TenantID      string  `json:"tenant_id"`
	Status        string  `json:"status"`
	Progress      float64 `json:"progress"`
	Error         string  `json:"error"`
	AlreadyActive bool    `json:"already_active"`
	CreatedAt     string  `json:"created_at,omitempty"`
	CompletedAt   string  `json:"completed_at,omitempty"`
}

// SaasSnapshot is a SaaS recovery point.
type SaasSnapshot struct {
	SnapshotID    string `json:"snapshot_id"`
	ApplicationID string `json:"application_id,omitempty"`
	SnapshotTime  string `json:"snapshot_time,omitempty"`
}

// SaasAssetVersion covers AssetVersion and AssetVersionListItem.
type SaasAssetVersion struct {
	AssetVersionID        string       `json:"asset_version_id"`
	AssetType             string       `json:"asset_type"`
	Metadata              embeddedJSON `json:"metadata"`
	ParentCloudProviderID string       `json:"parent_cloud_provider_id,omitempty"`
	TextPreview           string       `json:"text_preview,omitempty"`
}

// SaasAssetHistoryEntry is one recovery point that holds a version of an asset.
type SaasAssetHistoryEntry struct {
	AssetVersionID string `json:"asset_version_id"`
	SnapshotID     string `json:"snapshot_id"`
	SnapshotTime   string `json:"snapshot_time,omitempty"`
}

// SaasBrowseLocation tells browse where a search hit lives.
type SaasBrowseLocation struct {
	TenantID             string       `json:"tenant_id"`
	ApplicationID        string       `json:"application_id"`
	Snapshot             SaasSnapshot `json:"snapshot"`
	ParentAssetVersionID string       `json:"parent_asset_version_id,omitempty"`
	AnchorAssetVersionID string       `json:"anchor_asset_version_id,omitempty"`
}

// SaasSearchHit is one AssetVersionSearchHit.
type SaasSearchHit struct {
	ApplicationID string              `json:"application_id"`
	AssetVersion  SaasAssetVersion    `json:"asset_version"`
	Snapshot      *SaasSnapshot       `json:"snapshot,omitempty"`
	Location      *SaasBrowseLocation `json:"location,omitempty"`
}

// SaasAssetSearchRequest is the AssetVersionSearchRequest body.
type SaasAssetSearchRequest struct {
	TenantID         string                 `json:"tenant_id"`
	Query            string                 `json:"query,omitempty"`
	SnapshotID       string                 `json:"snapshot_id,omitempty"`
	SnapshotAfter    string                 `json:"snapshot_after,omitempty"`
	SnapshotBefore   string                 `json:"snapshot_before,omitempty"`
	ApplicationIDs   []string               `json:"application_ids,omitempty"`
	ApplicationTypes []string               `json:"application_types,omitempty"`
	AssetTypes       []string               `json:"asset_types,omitempty"`
	Pagination       *SaasPaginationRequest `json:"pagination,omitempty"`
}

// SaasPaginationRequest is the in-body pagination used by asset search.
type SaasPaginationRequest struct {
	Limit  *int `json:"limit,omitempty"`
	Offset *int `json:"offset,omitempty"`
}

// SaasRestoreSelectionGroup selects items from one application's recovery
// point. Exactly one of AssetVersionIDs (non-empty) or EntireSnapshot=true.
type SaasRestoreSelectionGroup struct {
	ResourceID      string   `json:"resource_id"`
	ApplicationID   string   `json:"application_id"`
	SnapshotID      string   `json:"snapshot_id"`
	AssetVersionIDs []string `json:"asset_version_ids,omitempty"`
	EntireSnapshot  bool     `json:"entire_snapshot,omitempty"`
}

// SaasRestoreLinkGroup is a selection group as echoed on a listed restore.
type SaasRestoreLinkGroup struct {
	ResourceID          string   `json:"resource_id"`
	ResourceDisplayName string   `json:"resource_display_name"`
	ResourceType        string   `json:"resource_type"`
	ApplicationID       string   `json:"application_id"`
	ApplicationType     string   `json:"application_type"`
	SnapshotID          string   `json:"snapshot_id"`
	SnapshotTakenAt     string   `json:"snapshot_taken_at,omitempty"`
	AssetVersionIDs     []string `json:"asset_version_ids"`
	EntireSnapshot      bool     `json:"entire_snapshot"`
}

// SaasRestore is a SaasRestoreLink: a download link (direct/share) or a
// cloud write-back restore.
type SaasRestore struct {
	RestoreID         string                 `json:"restore_id"`
	Mode              string                 `json:"mode"`
	Format            string                 `json:"format"`
	Status            string                 `json:"status,omitempty"`
	URL               string                 `json:"url"`
	TenantID          string                 `json:"tenant_id"`
	TenantDisplayName string                 `json:"tenant_display_name"`
	ClientID          string                 `json:"client_id"`
	Platform          string                 `json:"platform"`
	CustomMessage     string                 `json:"custom_message"`
	CreatedBy         string                 `json:"created_by"`
	CreatedByEmail    string                 `json:"created_by_email"`
	RedemptionCount   int64                  `json:"redemption_count"`
	MaxRedemptions    *int64                 `json:"max_redemptions,omitempty"`
	Selection         []SaasRestoreLinkGroup `json:"selection"`
	TargetResourceID  string                 `json:"target_resource_id,omitempty"`
	JobID             string                 `json:"job_id,omitempty"`
	CreatedAt         string                 `json:"created_at,omitempty"`
	ExpiresAt         string                 `json:"expires_at,omitempty"`
	RevokedAt         string                 `json:"revoked_at,omitempty"`
	CompletedAt       string                 `json:"completed_at,omitempty"`
}

// SaasCloudRestorePayload is SaasRestoreCloudPayload.
type SaasCloudRestorePayload struct {
	TenantID         string                      `json:"tenant_id"`
	TargetResourceID string                      `json:"target_resource_id"`
	RestoreLocation  string                      `json:"restore_location"`
	Selection        []SaasRestoreSelectionGroup `json:"selection"`
}

// SaasCloudRestoreResult is SaasRestoreCloudCreateResponse.
type SaasCloudRestoreResult struct {
	RestoreID string   `json:"restore_id"`
	JobIDs    []string `json:"job_ids"`
}

// SaasRestoreLinkRequest is SaasRestoreLinkCreateRequest.
type SaasRestoreLinkRequest struct {
	Mode           string                 `json:"mode"`
	TTLSeconds     int64                  `json:"ttl_seconds"`
	CustomMessage  string                 `json:"custom_message,omitempty"`
	MaxRedemptions *int64                 `json:"max_redemptions,omitempty"`
	Payload        SaasRestoreLinkPayload `json:"payload"`
}

// SaasRestoreLinkPayload is the payload of a download-link request.
type SaasRestoreLinkPayload struct {
	TenantID  string                      `json:"tenant_id"`
	Format    string                      `json:"format"`
	Selection []SaasRestoreSelectionGroup `json:"selection"`
}

// SaasRestoreLinkResult is SaasRestoreLinkCreateResponse.
type SaasRestoreLinkResult struct {
	RestoreID string `json:"restore_id"`
	URL       string `json:"url"`
	ExpiresAt string `json:"expires_at,omitempty"`
}

// SaasRestoreSelectionCrumb is one ancestor folder of a selected item.
type SaasRestoreSelectionCrumb struct {
	AssetVersionID string       `json:"asset_version_id"`
	Model          embeddedJSON `json:"model"`
}

// SaasRestoreSelectionItem is one selected item with its folder path.
type SaasRestoreSelectionItem struct {
	AssetVersionID string                      `json:"asset_version_id"`
	IsDir          bool                        `json:"is_dir"`
	Model          embeddedJSON                `json:"model"`
	Crumbs         []SaasRestoreSelectionCrumb `json:"crumbs"`
}

// SaasRestoreSelectionDetailGroup is one group of GET .../selection.
type SaasRestoreSelectionDetailGroup struct {
	ResourceID          string                     `json:"resource_id"`
	ResourceDisplayName string                     `json:"resource_display_name"`
	ResourceType        string                     `json:"resource_type"`
	ApplicationID       string                     `json:"application_id"`
	ApplicationType     string                     `json:"application_type"`
	SnapshotID          string                     `json:"snapshot_id"`
	SnapshotTakenAt     string                     `json:"snapshot_taken_at,omitempty"`
	EntireSnapshot      bool                       `json:"entire_snapshot"`
	Items               []SaasRestoreSelectionItem `json:"items"`
}

// saasExpiry is the {expires_at} body returned by expiry/revive.
type saasExpiry struct {
	ExpiresAt string `json:"expires_at,omitempty"`
}

// -------------------------------------------------------------------------
// Request + error plumbing
// -------------------------------------------------------------------------

// saasErrorHints maps SaaS error codes (from the v1.53.0 spec's error table)
// to the action an operator should take.
var saasErrorHints = map[string]string{
	"err_saas_not_enabled":                   "SaaS Backup isn't enabled for this Slide account. Contact Slide support to turn it on, along with the SaaS API.",
	"err_saas_api_not_enabled":               "The account has SaaS Backup, but the SaaS API isn't enabled for it. Contact Slide support to turn it on.",
	"err_saas_client_not_allowed":            "This API token can't use that client: a client-scoped token can only name its own client.",
	"err_saas_tenant_not_protected":          "The SaaS tenant isn't protected (it's created, connected, paused, disconnected or suspended), so it can't be backed up or discovered. A paused tenant resumes with slide_saas operation=update_tenant status=protected.",
	"err_saas_nothing_to_back_up":            "None of this resource's applications could be backed up now, so nothing started. Only applications whose status is `protected` are backed up; check them with slide_saas operation=list_applications resource_id=<id>.",
	"err_saas_not_active":                    "That backup, discovery or restore already finished (or is too old to cancel), so it can't be cancelled.",
	"err_saas_restore_not_cancelable":        "That restore is a download link, which has nothing to cancel. Use revoke_restore to stop a link working.",
	"err_saas_restore_not_modifiable":        "Only a share link that hasn't expired can be changed or revived. Create a new link with create_download_link instead.",
	"err_saas_restore_overwrite_not_enabled": "Overwriting restores (restore_location=in_place_overwrite) aren't enabled for this account. An account admin can enable 'Allow replacing live files and directory users' in Slide Console; otherwise use recovery_folder or in_place_append.",
	"err_saas_restore_write_app_disabled":    "The tenant's write-access app isn't set up, so data can't be restored into it. Re-authorize the tenant in Slide Console (this disconnects it until the new Microsoft consent completes), or download the data with create_download_link instead.",
	"err_saas_restore_volume_paused":         "Restores for this SaaS tenant are paused because of unusually high restore volume in the last 24 hours. Do NOT retry in a loop: new download links and cloud restores are refused until the time Slide names below, and existing download links stop downloading until then. Backups keep running. Contact Slide support if a restore is needed sooner.",
	"err_saas_backup_schedule_not_supported": "That backup schedule isn't one Slide Console offers, the timezone isn't an IANA name, or only one of backup_schedule/timezone was sent (they must be set together).",
	"err_saas_browse_position_invalid":       "The browse cursor or anchor is no longer valid for this listing. Restart browse from the first page (drop cursor and anchor_asset_version_id).",
	"err_saas_browse_offset_not_supported":   "SaaS browse pages by cursor, not offset. Pass the previous page's next_cursor as cursor.",
	"err_saas_browse_unavailable":            "SaaS browse is temporarily unavailable while Slide upgrades it. Retry in a little while; contact Slide support if it persists.",
	"err_saas_site_unavailable":              "SaaS Backup is temporarily unavailable because the Slide site serving this account can't be reached. Retry later.",
	"err_saas_region_unavailable":            "SaaS Backup is not available in this account's billing region yet.",
	"err_saas_own_organization_has_tenant":   "The account's own-organization client already holds a SaaS tenant.",
}

type saasErrorBody struct {
	Codes   []string `json:"codes"`
	Message string   `json:"message"`
	Details []string `json:"details"`
}

// saasError turns a typed APIError into an actionable message for the LLM
// when the body carries a SaaS-specific (or permission) error code. The
// original error stays wrapped so errors.As keeps working.
func saasError(err error, permission string) error {
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return err
	}
	var body saasErrorBody
	_ = json.Unmarshal([]byte(apiErr.Body), &body)
	has := func(code string) bool {
		for _, c := range body.Codes {
			if c == code {
				return true
			}
		}
		return false
	}

	hint := ""
	switch {
	case has("err_saas_tenant_restricted"):
		hint = "This SaaS tenant belongs to a client your API token's role can't access (err_saas_tenant_restricted). " +
			"No token permission fixes this: use an API token created by a user whose role can access that client " +
			"(the account's own-organization client is limited to the Account Owner and Account Admin roles)."
	case has("err_insufficient_permissions"):
		hint = "Your Slide API token was not granted the permission this operation needs (err_insufficient_permissions)."
		if permission != "" {
			hint = fmt.Sprintf("Your Slide API token was not granted the `%s` permission this operation needs (err_insufficient_permissions). "+
				"Create a token with that permission in Slide Console (My Settings -> API Tokens).", permission)
		}
	default:
		for _, c := range body.Codes {
			if h, ok := saasErrorHints[c]; ok {
				hint = h
				break
			}
		}
	}
	if hint == "" {
		return err
	}
	if len(body.Details) > 0 {
		hint += " Slide says: " + strings.Join(body.Details, "; ")
	}
	return fmt.Errorf("%s\n%w", hint, err)
}

// saasRequest is makeAPIRequest plus SaaS error mapping.
func saasRequest(method, endpoint string, body interface{}, permission string) ([]byte, error) {
	var payload []byte
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("failed to marshal request body: %w", err)
		}
		payload = b
	}
	resp, err := makeAPIRequest(method, endpoint, payload)
	if err != nil {
		return nil, saasError(err, permission)
	}
	return resp, nil
}

// saasPath joins /v1/saas with path segments, escaping each one so an ID
// supplied by the model can never traverse to a different endpoint.
func saasPath(segments ...string) string {
	escaped := make([]string, 0, len(segments))
	for _, s := range segments {
		escaped = append(escaped, url.PathEscape(s))
	}
	return "/v1/saas/" + strings.Join(escaped, "/")
}

func withQuery(endpoint string, q url.Values) string {
	if len(q) == 0 {
		return endpoint
	}
	return endpoint + "?" + q.Encode()
}

// saasListPage fetches one offset-paginated SaaS list page. `key` is the
// entity-named array in the response (e.g. "tenants").
func saasListPage[T any](endpoint, key, permission string) ([]T, *int, error) {
	body, err := saasRequest("GET", endpoint, nil, permission)
	if err != nil {
		return nil, nil, err
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, nil, fmt.Errorf("failed to parse %s response: %w", key, err)
	}
	items := []T{}
	if r, ok := raw[key]; ok && string(r) != "null" {
		if err := json.Unmarshal(r, &items); err != nil {
			return nil, nil, fmt.Errorf("failed to parse %s response: %w", key, err)
		}
	}
	var next *int
	if r, ok := raw["next_offset"]; ok && string(r) != "null" {
		var n int
		if err := json.Unmarshal(r, &n); err == nil {
			next = &n
		}
	}
	return items, next, nil
}

func saasGetInto(endpoint, permission string, out interface{}) error {
	body, err := saasRequest("GET", endpoint, nil, permission)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("failed to parse response from %s: %w", endpoint, err)
	}
	return nil
}

func saasSendInto(method, endpoint string, reqBody interface{}, permission string, out interface{}) error {
	body, err := saasRequest(method, endpoint, reqBody, permission)
	if err != nil {
		return err
	}
	if out == nil || len(strings.TrimSpace(string(body))) == 0 {
		return nil
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("failed to parse response from %s: %w", endpoint, err)
	}
	return nil
}

func requireID(kind, id string) error {
	if strings.TrimSpace(id) == "" {
		return fmt.Errorf("%s is required", kind)
	}
	return nil
}

// -------------------------------------------------------------------------
// Tenants
// -------------------------------------------------------------------------

func listSaasTenants(q url.Values) ([]SaasTenant, *int, error) {
	return saasListPage[SaasTenant](withQuery(saasPath("tenant"), q), "tenants", saasPermTenantRead)
}

func getSaasTenant(tenantID string) (*SaasTenant, error) {
	if err := requireID("tenant_id", tenantID); err != nil {
		return nil, err
	}
	var out SaasTenant
	if err := saasGetInto(saasPath("tenant", tenantID), saasPermTenantRead, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func updateSaasTenant(tenantID string, payload map[string]interface{}) (*SaasTenant, error) {
	if err := requireID("tenant_id", tenantID); err != nil {
		return nil, err
	}
	var out SaasTenant
	if err := saasSendInto("PATCH", saasPath("tenant", tenantID), payload, saasPermTenantWrite, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// -------------------------------------------------------------------------
// Resources
// -------------------------------------------------------------------------

func listSaasResources(q url.Values) ([]SaasResource, *int, error) {
	return saasListPage[SaasResource](withQuery(saasPath("resource"), q), "resources", saasPermResourceRead)
}

func getSaasResource(resourceID string) (*SaasResource, error) {
	if err := requireID("resource_id", resourceID); err != nil {
		return nil, err
	}
	var out SaasResource
	if err := saasGetInto(saasPath("resource", resourceID), saasPermResourceRead, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func updateSaasResource(resourceID string, payload map[string]interface{}) (*SaasResourceUpdate, error) {
	if err := requireID("resource_id", resourceID); err != nil {
		return nil, err
	}
	var out SaasResourceUpdate
	if err := saasSendInto("PATCH", saasPath("resource", resourceID), payload, saasPermResourceWrite, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// -------------------------------------------------------------------------
// Applications
// -------------------------------------------------------------------------

func listSaasApplications(q url.Values) ([]SaasApplication, *int, error) {
	return saasListPage[SaasApplication](withQuery(saasPath("application"), q), "applications", saasPermApplicationRead)
}

func getSaasApplication(applicationID string) (*SaasApplication, error) {
	if err := requireID("application_id", applicationID); err != nil {
		return nil, err
	}
	var out struct {
		Application SaasApplication `json:"application"`
	}
	if err := saasGetInto(saasPath("application", applicationID), saasPermApplicationRead, &out); err != nil {
		return nil, err
	}
	return &out.Application, nil
}

// -------------------------------------------------------------------------
// Backups
// -------------------------------------------------------------------------

func listSaasBackups(q url.Values) ([]SaasBackup, *int, error) {
	return saasListPage[SaasBackup](withQuery(saasPath("backup"), q), "backups", saasPermResourceRead)
}

func getSaasBackup(backupID string) (*SaasBackup, error) {
	if err := requireID("backup_id", backupID); err != nil {
		return nil, err
	}
	var out SaasBackup
	if err := saasGetInto(saasPath("backup", backupID), saasPermResourceRead, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func startSaasBackup(resourceID string) ([]SaasBackup, error) {
	if err := requireID("resource_id", resourceID); err != nil {
		return nil, err
	}
	var out struct {
		Backups []SaasBackup `json:"backups"`
	}
	req := map[string]string{"resource_id": resourceID}
	if err := saasSendInto("POST", saasPath("backup"), req, saasPermResourceWrite, &out); err != nil {
		return nil, err
	}
	return out.Backups, nil
}

func cancelSaasBackup(backupID string) (*SaasBackup, error) {
	if err := requireID("backup_id", backupID); err != nil {
		return nil, err
	}
	var out SaasBackup
	if err := saasSendInto("POST", saasPath("backup", backupID, "cancel"), nil, saasPermResourceWrite, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// -------------------------------------------------------------------------
// Discovery
// -------------------------------------------------------------------------

func listSaasDiscoveries(q url.Values) ([]SaasDiscovery, *int, error) {
	return saasListPage[SaasDiscovery](withQuery(saasPath("discovery"), q), "discoveries", saasPermTenantRead)
}

func getSaasDiscovery(discoveryID string) (*SaasDiscovery, error) {
	if err := requireID("discovery_id", discoveryID); err != nil {
		return nil, err
	}
	var out SaasDiscovery
	if err := saasGetInto(saasPath("discovery", discoveryID), saasPermTenantRead, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func startSaasDiscovery(tenantID string) (*SaasDiscovery, error) {
	if err := requireID("tenant_id", tenantID); err != nil {
		return nil, err
	}
	var out SaasDiscovery
	req := map[string]string{"tenant_id": tenantID}
	if err := saasSendInto("POST", saasPath("discovery"), req, saasPermTenantWrite, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func cancelSaasDiscovery(discoveryID string) (*SaasDiscovery, error) {
	if err := requireID("discovery_id", discoveryID); err != nil {
		return nil, err
	}
	var out SaasDiscovery
	if err := saasSendInto("POST", saasPath("discovery", discoveryID, "cancel"), nil, saasPermTenantWrite, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// -------------------------------------------------------------------------
// Browse: recovery points, assets, search, history
// -------------------------------------------------------------------------

func listSaasSnapshots(q url.Values) ([]SaasSnapshot, *int, error) {
	return saasListPage[SaasSnapshot](withQuery(saasPath("snapshot"), q), "snapshots", saasPermApplicationRead)
}

// browseSaasAssets lists one level of assets. Cursor-paginated: never send
// `offset` (the API answers 400 err_saas_browse_offset_not_supported).
func browseSaasAssets(q url.Values) ([]SaasAssetVersion, string, error) {
	q.Del("offset")
	body, err := saasRequest("GET", withQuery(saasPath("asset"), q), nil, saasPermApplicationRead)
	if err != nil {
		return nil, "", err
	}
	var out struct {
		AssetVersions []SaasAssetVersion `json:"asset_versions"`
		NextCursor    string             `json:"next_cursor"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, "", fmt.Errorf("failed to parse asset browse response: %w", err)
	}
	if out.AssetVersions == nil {
		out.AssetVersions = []SaasAssetVersion{}
	}
	return out.AssetVersions, out.NextCursor, nil
}

func searchSaasAssets(req SaasAssetSearchRequest) ([]SaasSearchHit, *int, error) {
	if err := requireID("tenant_id", req.TenantID); err != nil {
		return nil, nil, err
	}
	var out struct {
		Hits       []SaasSearchHit `json:"hits"`
		NextOffset *int            `json:"next_offset"`
	}
	if err := saasSendInto("POST", saasPath("asset", "search"), req, saasPermApplicationRead, &out); err != nil {
		return nil, nil, err
	}
	if out.Hits == nil {
		out.Hits = []SaasSearchHit{}
	}
	return out.Hits, out.NextOffset, nil
}

func getSaasAsset(assetVersionID, tenantID string) (*SaasAssetVersion, error) {
	if err := requireID("asset_version_id", assetVersionID); err != nil {
		return nil, err
	}
	if err := requireID("tenant_id", tenantID); err != nil {
		return nil, err
	}
	q := url.Values{"tenant_id": {tenantID}}
	var out struct {
		AssetVersion SaasAssetVersion `json:"asset_version"`
	}
	if err := saasGetInto(withQuery(saasPath("asset", assetVersionID), q), saasPermApplicationRead, &out); err != nil {
		return nil, err
	}
	return &out.AssetVersion, nil
}

func listSaasAssetHistory(assetVersionID string, q url.Values) ([]SaasAssetHistoryEntry, *int, error) {
	if err := requireID("asset_version_id", assetVersionID); err != nil {
		return nil, nil, err
	}
	if err := requireID("tenant_id", q.Get("tenant_id")); err != nil {
		return nil, nil, err
	}
	return saasListPage[SaasAssetHistoryEntry](withQuery(saasPath("asset", assetVersionID, "history"), q), "history", saasPermApplicationRead)
}

// -------------------------------------------------------------------------
// Restores
// -------------------------------------------------------------------------

func listSaasRestores(q url.Values) ([]SaasRestore, *int, error) {
	return saasListPage[SaasRestore](withQuery(saasPath("restore"), q), "restores", saasPermRestoreRead)
}

func createSaasCloudRestore(payload SaasCloudRestorePayload) (*SaasCloudRestoreResult, error) {
	var out SaasCloudRestoreResult
	req := map[string]interface{}{"payload": payload}
	if err := saasSendInto("POST", saasPath("restore", "cloud"), req, saasPermRestoreCreate, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func createSaasRestoreLink(req SaasRestoreLinkRequest) (*SaasRestoreLinkResult, error) {
	var out SaasRestoreLinkResult
	if err := saasSendInto("POST", saasPath("restore", "link"), req, saasPermRestoreCreate, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func cancelSaasRestore(restoreID string) error {
	if err := requireID("restore_id", restoreID); err != nil {
		return err
	}
	return saasSendInto("POST", saasPath("restore", restoreID, "cancel"), nil, saasPermRestoreChange, nil)
}

func setSaasRestoreExpiry(restoreID string, ttlSeconds int64) (*saasExpiry, error) {
	if err := requireID("restore_id", restoreID); err != nil {
		return nil, err
	}
	var out saasExpiry
	req := map[string]int64{"new_ttl_seconds": ttlSeconds}
	if err := saasSendInto("PATCH", saasPath("restore", restoreID, "expiry"), req, saasPermRestoreChange, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// setSaasRestoreLimit sets max redemptions, or removes the limit when
// maxRedemptions is nil.
func setSaasRestoreLimit(restoreID string, maxRedemptions *int64) error {
	if err := requireID("restore_id", restoreID); err != nil {
		return err
	}
	req := map[string]interface{}{}
	if maxRedemptions != nil {
		req["max_redemptions"] = *maxRedemptions
	}
	return saasSendInto("PATCH", saasPath("restore", restoreID, "limit"), req, saasPermRestoreChange, nil)
}

func reviveSaasRestore(restoreID string) (*saasExpiry, error) {
	if err := requireID("restore_id", restoreID); err != nil {
		return nil, err
	}
	var out saasExpiry
	if err := saasSendInto("POST", saasPath("restore", restoreID, "revive"), nil, saasPermRestoreRevive, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func revokeSaasRestore(restoreID string) error {
	if err := requireID("restore_id", restoreID); err != nil {
		return err
	}
	return saasSendInto("POST", saasPath("restore", restoreID, "revoke"), nil, saasPermRestoreRevoke, nil)
}

func getSaasRestoreSelection(restoreID string) ([]SaasRestoreSelectionDetailGroup, error) {
	if err := requireID("restore_id", restoreID); err != nil {
		return nil, err
	}
	var out struct {
		Groups []SaasRestoreSelectionDetailGroup `json:"groups"`
	}
	if err := saasGetInto(saasPath("restore", restoreID, "selection"), saasPermRestoreRead, &out); err != nil {
		return nil, err
	}
	if out.Groups == nil {
		out.Groups = []SaasRestoreSelectionDetailGroup{}
	}
	return out.Groups, nil
}

// -------------------------------------------------------------------------
// name_hint resolution (wired from name_resolver.go fetchCandidates)
// -------------------------------------------------------------------------

// SaaS IDs use multi-letter prefixes (tnt_, res_, app_, job_, snp_, av_,
// rst_) that the appliance-ID pattern doesn't cover.
var saasIDPattern = regexp.MustCompile(`^(tnt|res|app|job|snp|av|rst)_[A-Za-z0-9]+$`)

const (
	saasKindTenant   = "saas_tenant"
	saasKindResource = "saas_resource"
	// saasResolverMaxPages caps name_hint scans at 50*N entities so a large
	// MSP doesn't burn its rate-limit pool resolving one name.
	saasResolverMaxPages = 10
)

// saasResourceKind returns the resolution kind for resources, scoped to a
// tenant when one is known so the scan uses the API's tenant_id filter and
// the cache is per-tenant.
func saasResourceKind(tenantID string) string {
	if strings.TrimSpace(tenantID) == "" {
		return saasKindResource
	}
	return saasKindResource + "@" + strings.TrimSpace(tenantID)
}

// fetchSaasCandidates builds name_hint candidates for SaaS tenants (display
// name + primary domain) and resources (display name + any email address in
// the resource properties).
func fetchSaasCandidates(kind string) ([]nameCandidate, error) {
	base, scope, _ := strings.Cut(kind, "@")
	switch base {
	case saasKindTenant:
		tenants, err := collectSaasPages(func(q url.Values) ([]SaasTenant, *int, error) {
			return listSaasTenants(q)
		}, url.Values{"sort_by": {"display_name"}, "sort_asc": {"true"}})
		if err != nil {
			return nil, err
		}
		out := make([]nameCandidate, 0, len(tenants)*2)
		for _, t := range tenants {
			detail := strings.TrimSpace(fmt.Sprintf("%s tenant, status %s", t.Platform, t.Status))
			if t.DisplayName != "" {
				out = append(out, nameCandidate{ID: t.TenantID, Name: t.DisplayName, Kind: saasKindTenant, Detail: detail})
			}
			if t.PrimaryDomain != "" && !strings.EqualFold(t.PrimaryDomain, t.DisplayName) {
				out = append(out, nameCandidate{ID: t.TenantID, Name: t.PrimaryDomain, Kind: saasKindTenant, Detail: detail})
			}
		}
		return out, nil
	case saasKindResource:
		q := url.Values{"sort_by": {"display_name"}, "sort_asc": {"true"}}
		if scope != "" {
			q.Set("tenant_id", scope)
		}
		resources, err := collectSaasPages(func(q url.Values) ([]SaasResource, *int, error) {
			return listSaasResources(q)
		}, q)
		if err != nil {
			return nil, err
		}
		out := make([]nameCandidate, 0, len(resources)*2)
		for _, r := range resources {
			detail := fmt.Sprintf("%s in %s (%s), status %s", r.ResourceType, r.TenantDisplayName, r.TenantID, r.Status)
			if r.DisplayName != "" {
				out = append(out, nameCandidate{ID: r.ResourceID, Name: r.DisplayName, Kind: saasKindResource, Detail: detail})
			}
			for _, email := range saasResourceEmails(r.Properties) {
				if !strings.EqualFold(email, r.DisplayName) {
					out = append(out, nameCandidate{ID: r.ResourceID, Name: email, Kind: saasKindResource, Detail: detail})
				}
			}
		}
		return out, nil
	}
	return nil, fmt.Errorf("unknown resolution kind: %s", kind)
}

// collectSaasPages walks offset pagination up to saasResolverMaxPages.
func collectSaasPages[T any](fetch func(url.Values) ([]T, *int, error), q url.Values) ([]T, error) {
	all := []T{}
	offset := 0
	for page := 0; page < saasResolverMaxPages; page++ {
		pq := url.Values{}
		for k, v := range q {
			pq[k] = v
		}
		pq.Set("limit", "50")
		pq.Set("offset", strconv.Itoa(offset))
		items, next, err := fetch(pq)
		if err != nil {
			return nil, err
		}
		all = append(all, items...)
		if next == nil || *next <= offset {
			break
		}
		offset = *next
	}
	return all, nil
}

var saasEmailPattern = regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[^@\s]+$`)

// saasResourceEmails pulls email-looking values (mail, UPN, ...) out of a
// resource's properties JSON. The properties shape varies by resource type,
// so this only looks at top-level string values whose key mentions mail,
// principal or upn.
func saasResourceEmails(props embeddedJSON) []string {
	m := props.object()
	if m == nil {
		return nil
	}
	seen := map[string]bool{}
	out := []string{}
	for k, v := range m {
		s, ok := v.(string)
		if !ok {
			continue
		}
		lk := strings.ToLower(k)
		if !strings.Contains(lk, "mail") && !strings.Contains(lk, "principal") && !strings.Contains(lk, "upn") {
			continue
		}
		s = strings.TrimSpace(s)
		if saasEmailPattern.MatchString(s) && !seen[strings.ToLower(s)] {
			seen[strings.ToLower(s)] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}
