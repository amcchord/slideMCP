package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	APIBaseURL = "https://api.slide.tech" // Default base URL, can be overridden via CLI or env var
	httpClient = &http.Client{
		Timeout: 20 * time.Second,
	}
	apiKey string

	// Client cache to avoid redundant API calls
	clientCache = struct {
		sync.RWMutex
		clients    map[string]Client
		lastUpdate time.Time
	}{
		clients: make(map[string]Client),
	}
	clientCacheExpiry = 5 * time.Minute // Cache clients for 5 minutes
)

const (
	apiOperationTimeout  = 45 * time.Second
	maxRetryAfter        = 5 * time.Second
	maxAPIResponseBytes  = 16 << 20 // 16 MiB prevents a bad upstream from exhausting memory.
	maxPaginatedEntities = 5000
)

// retrySleep is a variable so tests can exercise retry policy without waiting.
// Production uses a context-aware timer so the operation deadline remains a
// hard upper bound even when Slide sends a large Retry-After value.
var retrySleep = sleepWithContext

// Data structures
type Device struct {
	DeviceID                          string   `json:"device_id"`
	DisplayName                       string   `json:"display_name"`
	LastSeenAt                        string   `json:"last_seen_at"`
	Hostname                          string   `json:"hostname"`
	IPAddresses                       []string `json:"ip_addresses"`
	Addresses                         []any    `json:"addresses"`
	PublicIPAddress                   string   `json:"public_ip_address"`
	ImageVersion                      string   `json:"image_version"`
	PackageVersion                    string   `json:"package_version"`
	StorageUsedBytes                  int64    `json:"storage_used_bytes"`
	StorageTotalBytes                 int64    `json:"storage_total_bytes"`
	TotalAgentIncludedVolumeUsedBytes int64    `json:"total_agent_included_volume_used_bytes"`
	SerialNumber                      string   `json:"serial_number"`
	HardwareModelName                 string   `json:"hardware_model_name"`
	ServiceModelName                  string   `json:"service_model_name"`
	ServiceModelNameShort             string   `json:"service_model_name_short"`
	ServiceStatus                     string   `json:"service_status"`
	NFR                               bool     `json:"nfr"`
	ClientID                          *string  `json:"client_id,omitempty"`
	BootedAt                          *string  `json:"booted_at,omitempty"`
	// Added in Slide API v1.27.0
	DeviceWarrantyExpirationDate *string `json:"device_warranty_expiration_date,omitempty"`
	NetworkUpdatePending         *bool   `json:"network_update_pending,omitempty"`
	// Added in Slide API v1.53.0 - provider-only Box mode that can host
	// agents from multiple clients.
	MultiTenant *bool `json:"multi_tenant,omitempty"`
}

type AgentPassphrase struct {
	AgentPassphraseID string  `json:"agent_passphrase_id"`
	Name              string  `json:"name"`
	Passphrase        *string `json:"passphrase,omitempty"`
}

type AgentVSSWriterConfig struct {
	WriterID   string `json:"writer_id"`
	WriterName string `json:"writer_name"`
	Excluded   bool   `json:"excluded"`
}

type Agent struct {
	AgentID             string                 `json:"agent_id"`
	DeviceID            string                 `json:"device_id"`
	DisplayName         string                 `json:"display_name"`
	LastSeenAt          string                 `json:"last_seen_at"`
	Hostname            string                 `json:"hostname"`
	IPAddresses         []string               `json:"ip_addresses"`
	Addresses           []any                  `json:"addresses"`
	PublicIPAddress     string                 `json:"public_ip_address"`
	AgentVersion        string                 `json:"agent_version"`
	Platform            string                 `json:"platform"`
	OS                  string                 `json:"os"`
	OSVersion           string                 `json:"os_version"`
	FirmwareType        string                 `json:"firmware_type"`
	EncryptionAlgorithm *string                `json:"encryption_algorithm,omitempty"`
	Manufacturer        *string                `json:"manufacturer,omitempty"`
	ClientID            *string                `json:"client_id,omitempty"`
	BootedAt            *string                `json:"booted_at,omitempty"`
	Passphrases         []AgentPassphrase      `json:"passphrases"`
	Sealed              bool                   `json:"sealed"`
	VSSWriterConfigs    []AgentVSSWriterConfig `json:"vss_writer_configs"`

	// Added in Slide API v1.27.0
	AlertConfigs           []AlertConfig           `json:"alert_configs,omitempty"`
	BackupPausedIndefinite *bool                   `json:"backup_paused_indefinite,omitempty"`
	BackupPausedUntil      *string                 `json:"backup_paused_until,omitempty"`
	BackupSchedule         *BackupSchedule         `json:"backup_schedule,omitempty"`
	BackupScheduleActive   *bool                   `json:"backup_schedule_active,omitempty"`
	Comments               *string                 `json:"comments,omitempty"`
	DefaultRestoreSettings *DefaultRestoreSettings `json:"default_restore_settings,omitempty"`
	FileIndexEnabled       *bool                   `json:"file_index_enabled,omitempty"`
	LocalRetentionPolicy   *LocalRetentionPolicy   `json:"local_retention_policy,omitempty"`
	Timezone               *string                 `json:"timezone,omitempty"`
	Volumes                []VolumeSetting         `json:"volumes,omitempty"`
	VolumesIncludeDefault  *bool                   `json:"volumes_include_default,omitempty"`

	// Added in Slide API v1.53.0. Pointers so a meaningful zero (e.g.
	// alert_not_backing_up_minutes=0 = "mode default") is still surfaced.
	AgentMode                 *string            `json:"agent_mode,omitempty"`
	AgentModeSource           *string            `json:"agent_mode_source,omitempty"`
	AgentType                 *string            `json:"agent_type,omitempty"`
	AlertNotBackingUpMinutes  *int               `json:"alert_not_backing_up_minutes,omitempty"`
	AlertNotCheckingInMinutes *int               `json:"alert_not_checking_in_minutes,omitempty"`
	BackupIntervalMinutes     *int               `json:"backup_interval_minutes,omitempty"`
	Disks                     []AgentDiskSetting `json:"disks,omitempty"`
	Hypervisor                *string            `json:"hypervisor,omitempty"`
	NASSMBUsername            *string            `json:"nas_smb_username,omitempty"`
	NASUNCPath                *string            `json:"nas_unc_path,omitempty"`
}

// AgentService is a Windows service tracked by service verification on an agent.
type AgentService struct {
	ServiceID    string `json:"service_id"`
	Name         string `json:"name"`
	DisplayName  string `json:"display_name"`
	Description  string `json:"description"`
	Startup      string `json:"startup"`
	State        string `json:"state"`
	VerifyOnBoot bool   `json:"verify_on_boot"`
}

// AgentServiceUpdateItem is a single PATCH entry for /v1/agent/{id}/service.
type AgentServiceUpdateItem struct {
	ServiceID    string `json:"service_id"`
	VerifyOnBoot bool   `json:"verify_on_boot"`
}

// AlertConfig is per-agent alert pause/resume configuration.
type AlertConfig struct {
	AlertType             string  `json:"alert_type"`
	AlertActive           *bool   `json:"alert_active,omitempty"`
	PausedUntil           *string `json:"paused_until,omitempty"`
	AlertPausedIndefinite *bool   `json:"alert_paused_indefinite,omitempty"`
	AlertResume           *bool   `json:"alert_resume,omitempty"`
	PauseForMinutes       *int    `json:"pause_for_minutes,omitempty"`
}

// BackupSchedule controls when backups are allowed to run for an agent.
type BackupSchedule struct {
	IntervalInMinutes int   `json:"interval_in_minutes"`
	StartHour         int   `json:"start_hour"`
	EndHour           int   `json:"end_hour"`
	Days              []int `json:"days"`
}

// DefaultRestoreSettings is the agent-level default for VM restores.
type DefaultRestoreSettings struct {
	CPUCount     *int    `json:"cpu_count,omitempty"`
	MemoryMB     *int    `json:"memory_mb,omitempty"`
	DiskBus      *string `json:"disk_bus,omitempty"`
	NetworkModel *string `json:"network_model,omitempty"`
}

// LocalRetentionPolicy controls how snapshots are retained locally on a Slide.
type LocalRetentionPolicy struct {
	RetentionPolicyName         string `json:"retention_policy_name"`
	RetentionPolicyMaxAgeMonths int    `json:"retention_policy_max_age_months"`
}

// VolumeSetting controls whether a specific volume on the protected system is
// included in backups.
type VolumeSetting struct {
	VolumeID    string   `json:"volume_id"`
	Include     bool     `json:"include"`
	MountPoints []string `json:"mount_points,omitempty"`
	// Response-only (v1.53.0): Windows dynamic (LDM) volume layout and the
	// member disks carrying its extents.
	Layout        *string  `json:"layout,omitempty"`
	MemberDiskIDs []string `json:"member_disk_ids,omitempty"`
}

// Pagination mirrors the spec's Pagination schema, which only has
// next_offset (absent on the last page). There is no total count.
type Pagination struct {
	NextOffset *int `json:"next_offset,omitempty"`
}

type PaginatedResponse[T any] struct {
	Pagination Pagination `json:"pagination"`
	Data       []T        `json:"data"`
}

type AgentPairCode struct {
	AgentID     string `json:"agent_id"`
	DisplayName string `json:"display_name"`
	PairCode    string `json:"pair_code"`
}

type Backup struct {
	BackupID     string  `json:"backup_id"`
	AgentID      string  `json:"agent_id"`
	StartedAt    string  `json:"started_at"`
	EndedAt      *string `json:"ended_at,omitempty"`
	Status       string  `json:"status"`
	ErrorCode    *int    `json:"error_code,omitempty"`
	ErrorMessage *string `json:"error_message,omitempty"`
	SnapshotID   *string `json:"snapshot_id,omitempty"`
}

type Location struct {
	Type     string `json:"type"`
	DeviceID string `json:"device_id"`
}

type Deletion struct {
	Type             string  `json:"type"`
	Deleted          string  `json:"deleted"`
	DeletedBy        string  `json:"deleted_by"`
	FirstAndLastName *string `json:"first_and_last_name,omitempty"`
}

type Snapshot struct {
	SnapshotID              string     `json:"snapshot_id"`
	AgentID                 string     `json:"agent_id"`
	Locations               []Location `json:"locations"`
	BackupStartedAt         string     `json:"backup_started_at"`
	BackupEndedAt           string     `json:"backup_ended_at"`
	Deleted                 *string    `json:"deleted,omitempty"`
	Deletions               []Deletion `json:"deletions,omitempty"`
	VerifyBootStatus        *string    `json:"verify_boot_status,omitempty"`
	VerifyFsStatus          *string    `json:"verify_fs_status,omitempty"`
	VerifyBootScreenshotURL *string    `json:"verify_boot_screenshot_url,omitempty"`
	// Added in Slide API v1.27.0 - status of service verification (success/failed/etc).
	VerifyServiceStatus *string `json:"verify_service_status,omitempty"`
	// Added in Slide API v1.53.0 - seconds from VM power-on to a successful
	// boot; only present when verify_boot_status is success.
	VerifyBootDurationSeconds *int64 `json:"verify_boot_duration_seconds,omitempty"`
}

// ServiceVerificationResult is one entry returned by
// GET /v1/snapshot/{id}/service-verification.
type ServiceVerificationResult struct {
	ServiceID string `json:"service_id"`
	Name      string `json:"name"`
	State     string `json:"state"`
}

type FileRestore struct {
	FileRestoreID string  `json:"file_restore_id"`
	DeviceID      string  `json:"device_id"`
	AgentID       string  `json:"agent_id"`
	SnapshotID    string  `json:"snapshot_id"`
	CreatedAt     string  `json:"created_at"`
	ExpiresAt     *string `json:"expires_at,omitempty"`
	// Added in Slide API v1.53.0 - "test" or "disaster".
	Purpose string `json:"purpose,omitempty"`
}

type DownloadURI struct {
	Type string `json:"type"`
	URI  string `json:"uri"`
}

type FileRestoreEntry struct {
	Name              string        `json:"name"`
	Path              string        `json:"path"`
	Size              int64         `json:"size"`
	Type              string        `json:"type"`
	ModifiedAt        string        `json:"modified_at"`
	DownloadURIs      []DownloadURI `json:"download_uris"`
	SymlinkTargetPath *string       `json:"symlink_target_path,omitempty"`
}

type FileRestorePush struct {
	FileRestorePushID string  `json:"file_restore_push_id"`
	FileRestoreID     string  `json:"file_restore_id"`
	StartTime         string  `json:"start_time"`
	EndTime           *string `json:"end_time,omitempty"`
	State             string  `json:"state"`
	SourceFilePath    string  `json:"source_file_path"`
	DestinationFolder string  `json:"destination_folder"`
	Size              *int64  `json:"size,omitempty"`
	// Added in Slide API v1.53.0.
	RestoreLocation     string  `json:"restore_location,omitempty"`
	DestinationFilePath *string `json:"destination_file_path,omitempty"`
	Warning             *string `json:"warning,omitempty"`
}

type ImageExport struct {
	ImageExportID string `json:"image_export_id"`
	DeviceID      string `json:"device_id"`
	AgentID       string `json:"agent_id"`
	SnapshotID    string `json:"snapshot_id"`
	ImageType     string `json:"image_type"`
	CreatedAt     string `json:"created_at"`
	// Sharing options. NFS/NFSClients/Password predate v1.27 but were not
	// modelled; ISCSI was added in v1.53.0. Password is the Samba share
	// password the API returns so the operator can mount the export.
	NFS        *bool    `json:"nfs,omitempty"`
	NFSClients []string `json:"nfs_clients,omitempty"`
	ISCSI      *bool    `json:"iscsi,omitempty"`
	Password   *string  `json:"password,omitempty"`
}

type ImageExportEntry struct {
	DiskID       string        `json:"disk_id"`
	Name         string        `json:"name"`
	Size         int64         `json:"size"`
	DownloadURIs []DownloadURI `json:"download_uris"`
}

type VNC struct {
	Type         string  `json:"type"`
	Host         *string `json:"host,omitempty"`
	Port         *int    `json:"port,omitempty"`
	WebsocketURI *string `json:"websocket_uri,omitempty"`
}

type VirtualMachine struct {
	VirtID        string  `json:"virt_id"`
	DeviceID      string  `json:"device_id"`
	AgentID       string  `json:"agent_id"`
	SnapshotID    string  `json:"snapshot_id"`
	State         string  `json:"state"`
	CreatedAt     string  `json:"created_at"`
	ExpiresAt     *string `json:"expires_at,omitempty"`
	CPUCount      int     `json:"cpu_count"`
	MemoryInMB    int     `json:"memory_in_mb"`
	DiskBus       string  `json:"disk_bus"`
	NetworkModel  string  `json:"network_model"`
	NetworkType   *string `json:"network_type,omitempty"`
	NetworkSource *string `json:"network_source,omitempty"`
	IPAddress     *string `json:"ip_address,omitempty"`
	MACAddress    *string `json:"mac_address,omitempty"`
	RDPEndpoint   *string `json:"rdp_endpoint,omitempty"`
	VNC           []VNC   `json:"vnc"`
	VNCPassword   string  `json:"vnc_password"`
	// Present in the spec since before v1.27 but previously dropped.
	Purpose       *string `json:"purpose,omitempty"`
	VNCEnabled    *bool   `json:"vnc_enabled,omitempty"`
	ForceBootMenu *bool   `json:"force_boot_menu,omitempty"`
}

type User struct {
	UserID      string `json:"user_id"`
	FirstName   string `json:"first_name"`
	LastName    string `json:"last_name"`
	DisplayName string `json:"display_name"`
	Email       string `json:"email"`
	RoleID      string `json:"role_id"`
}

type Alert struct {
	AlertID     string  `json:"alert_id"`
	AlertType   string  `json:"alert_type"`
	AlertFields string  `json:"alert_fields"`
	CreatedAt   string  `json:"created_at"`
	Resolved    bool    `json:"resolved"`
	ResolvedAt  *string `json:"resolved_at,omitempty"`
	ResolvedBy  *string `json:"resolved_by,omitempty"`
	DeviceID    *string `json:"device_id,omitempty"`
	AgentID     *string `json:"agent_id,omitempty"`

	// v1.53.0 additions. priority/category are the API's own triage
	// classification (see GET /v1/alert-type for the catalog).
	Priority          string  `json:"priority,omitempty"`
	Category          string  `json:"category,omitempty"`
	ClientID          *string `json:"client_id,omitempty"`
	HypervisorID      *string `json:"hypervisor_id,omitempty"`
	TenantID          *string `json:"tenant_id,omitempty"`
	TenantDisplayName *string `json:"tenant_display_name,omitempty"`
	DeliveryPaused    *bool   `json:"delivery_paused,omitempty"`
	OccurrenceCount   *int    `json:"occurrence_count,omitempty"`
	LastOccurredAt    *string `json:"last_occurred_at,omitempty"`
}

type BillingAddress struct {
	Line1      string  `json:"Line1"`
	Line2      *string `json:"Line2,omitempty"`
	City       string  `json:"City"`
	State      string  `json:"State"`
	PostalCode string  `json:"PostalCode"`
	Country    string  `json:"Country"`
}

type Account struct {
	AccountID      string         `json:"account_id"`
	AccountName    string         `json:"account_name"`
	PrimaryContact string         `json:"primary_contact"`
	PrimaryEmail   string         `json:"primary_email"`
	PrimaryPhone   string         `json:"primary_phone"`
	BillingAddress BillingAddress `json:"billing_address"`
	AlertEmails    []string       `json:"alert_emails"`
}

type Client struct {
	ClientID string `json:"client_id"`
	Name     string `json:"name"`
	Comments string `json:"comments"`
}

type Network struct {
	NetworkID        string               `json:"network_id"`
	Type             string               `json:"type"`
	Name             string               `json:"name"`
	Comments         string               `json:"comments"`
	BridgeDeviceID   string               `json:"bridge_device_id"`
	RouterPrefix     string               `json:"router_prefix"`
	DHCP             bool                 `json:"dhcp"`
	DHCPRangeStart   string               `json:"dhcp_range_start"`
	DHCPRangeEnd     string               `json:"dhcp_range_end"`
	Nameservers      []string             `json:"nameservers"`
	Internet         bool                 `json:"internet"`
	ConnectedVirtIDs []string             `json:"connected_virt_ids"`
	IPSecConns       []NetworkIPSecConn   `json:"ipsec_conns"`
	PortForwards     []NetworkPortForward `json:"port_forwards"`
	WGPeers          []NetworkWGPeer      `json:"wg_peers"`
	WG               bool                 `json:"wg"`
	WGPrefix         string               `json:"wg_prefix"`
	WGPublicKey      string               `json:"wg_public_key"`
	ClientID         *string              `json:"client_id,omitempty"`
	// Added in Slide API v1.27.0 - VLAN tag this software-defined network is bound to on the bridge device.
	VlanTag *int `json:"vlan_tag,omitempty"`
}

// DeviceNetwork is the device-level network configuration returned by
// GET /v1/device/{id}/network.
type DeviceNetwork struct {
	NetworkMode          string  `json:"network_mode"`
	NetworkAddress       *string `json:"network_address,omitempty"`
	NetworkGateway       *string `json:"network_gateway,omitempty"`
	DNSServerPrimary     *string `json:"dns_server_primary,omitempty"`
	DNSServerSecondary   *string `json:"dns_server_secondary,omitempty"`
	NetworkUpdatePending *bool   `json:"network_update_pending,omitempty"`
}

// DeviceVLAN is one virtual interface configured on a Slide device.
type DeviceVLAN struct {
	VlanID               string  `json:"vlan_id"`
	Name                 string  `json:"name"`
	VlanTag              int     `json:"vlan_tag"`
	NetworkMode          string  `json:"network_mode"`
	IPAddress            *string `json:"ip_address,omitempty"`
	Gateway              *string `json:"gateway,omitempty"`
	NetworkUpdatePending *bool   `json:"network_update_pending,omitempty"`
}

// Avatar is the structured payload returned by GET /v1/user/{id}/avatar.
// `Avatar` is a data URL (e.g. data:image/png;base64,...).
type Avatar struct {
	Avatar string `json:"avatar"`
}

type NetworkIPSecConn struct {
	IPSecID        string   `json:"ipsec_id"`
	Name           string   `json:"name"`
	PSK            string   `json:"psk"`
	LocalID        string   `json:"local_id"`
	LocalAddrs     []string `json:"local_addrs"`
	LocalNetworks  []string `json:"local_networks"`
	RemoteID       string   `json:"remote_id"`
	RemoteAddrs    []string `json:"remote_addrs"`
	RemoteNetworks []string `json:"remote_networks"`
}

type NetworkPortForward struct {
	PortForwardID string `json:"port_forward_id"`
	Proto         string `json:"proto"`
	Port          int    `json:"port"`
	Dest          string `json:"dest"`
	Endpoint      string `json:"endpoint"`
}

type NetworkWGPeer struct {
	WGPeerID       string   `json:"wg_peer_id"`
	PeerName       string   `json:"peer_name"`
	WGPublicKey    string   `json:"wg_public_key"`
	WGPrivateKey   string   `json:"wg_private_key"`
	WGAddress      string   `json:"wg_address"`
	WGEndpoint     string   `json:"wg_endpoint"`
	RemoteNetworks []string `json:"remote_networks"`
}

// Helper function to generate WireGuard config file
func generateWireGuardConfig(peer NetworkWGPeer, serverPublicKey, networkPrefix string) string {
	config := fmt.Sprintf(`[Interface]
PrivateKey = %s
Address = %s

[Peer]
PublicKey = %s
Endpoint = %s
AllowedIPs = %s
PersistentKeepalive = 25
`,
		peer.WGPrivateKey,
		peer.WGAddress,
		serverPublicKey,
		peer.WGEndpoint,
		joinNetworks(peer.RemoteNetworks, networkPrefix))

	return config
}

// Helper function to join networks with commas for WireGuard config
func joinNetworks(networks []string, defaultNetwork string) string {
	if len(networks) == 0 {
		if defaultNetwork != "" {
			return defaultNetwork // Default to the network scope if no specific networks
		}
		return "0.0.0.0/0, ::/0" // Fallback to all traffic if no network prefix available
	}
	result := ""
	for i, network := range networks {
		if i > 0 {
			result += ", "
		}
		result += network
	}
	return result
}

// Client cache helper functions.
//
// clientCache (declared at the top of this file) holds every client the
// token can see, refreshed at most every clientCacheExpiry. Refreshes walk
// every page (limit 50, the API maximum), never hold clientCache's lock
// across HTTP, and are single-flight. A failed refresh is remembered for
// clientCacheFailureBackoff so enriching a 25-device list costs one failing
// /v1/client request, not 25.

const (
	clientCacheFailureBackoff = 60 * time.Second
	clientCacheMaxClients     = maxPaginatedEntities
)

var (
	// clientCacheRefreshMu serialises refreshes (single-flight). It is held
	// across the HTTP fetch; clientCache's RWMutex never is.
	clientCacheRefreshMu sync.Mutex
	// clientCacheFailure records the last failed refresh (guarded by
	// clientCache's RWMutex).
	clientCacheFailure struct {
		at  time.Time
		err error
	}
)

// clientCacheState reports, under the read lock, whether the cache is fresh
// and whether a recent failure is still inside its backoff window.
func clientCacheState() (fresh, hasData bool, backoffErr error) {
	clientCache.RLock()
	defer clientCache.RUnlock()
	fresh = !clientCache.lastUpdate.IsZero() && time.Since(clientCache.lastUpdate) < clientCacheExpiry
	hasData = !clientCache.lastUpdate.IsZero()
	if !clientCacheFailure.at.IsZero() && time.Since(clientCacheFailure.at) < clientCacheFailureBackoff {
		backoffErr = clientCacheFailure.err
	}
	return fresh, hasData, backoffErr
}

// refreshClientCacheContext refreshes the cache under ctx (normally the
// tool-call context). A refresh aborted because ctx was cancelled is not
// recorded as a failure, so one cancelled call cannot start the backoff.
func refreshClientCacheContext(ctx context.Context) error {
	fresh, hasData, backoffErr := clientCacheState()
	if fresh {
		return nil
	}
	if backoffErr != nil {
		return backoffErr
	}

	if !clientCacheRefreshMu.TryLock() {
		if hasData {
			// Another goroutine is refreshing; stale names beat waiting.
			return nil
		}
		clientCacheRefreshMu.Lock()
	}
	defer clientCacheRefreshMu.Unlock()

	// Re-check: the refresh we waited on may have filled or failed it.
	fresh, _, backoffErr = clientCacheState()
	if fresh {
		return nil
	}
	if backoffErr != nil {
		return backoffErr
	}

	clients, _, err := fetchPaginatedUpTo[Client](ctx, "/v1/client", clientCacheMaxClients)
	if err != nil {
		err = fmt.Errorf("failed to fetch clients for cache: %w", err)
		if ctx.Err() != nil {
			return err
		}
		clientCache.Lock()
		clientCacheFailure.at = time.Now()
		clientCacheFailure.err = err
		clientCache.Unlock()
		return err
	}

	byID := make(map[string]Client, len(clients))
	for _, client := range clients {
		byID[client.ClientID] = client
	}
	clientCache.Lock()
	clientCache.clients = byID
	clientCache.lastUpdate = time.Now()
	clientCacheFailure.at = time.Time{}
	clientCacheFailure.err = nil
	clientCache.Unlock()
	return nil
}

// resetClientCache clears the client-name cache and its failure backoff
// (used by tests to isolate scenarios).
func resetClientCache() {
	clientCache.Lock()
	defer clientCache.Unlock()
	clientCache.clients = make(map[string]Client)
	clientCache.lastUpdate = time.Time{}
	clientCacheFailure.at = time.Time{}
	clientCacheFailure.err = nil
}

func getClientName(clientID string) string {
	return getClientNameContext(context.Background(), clientID)
}

func getClientNameContext(ctx context.Context, clientID string) string {
	if clientID == "" {
		return ""
	}

	// Refresh if needed. On failure keep serving whatever names we have
	// (possibly stale) rather than breaking the response.
	_ = refreshClientCacheContext(ctx)

	clientCache.RLock()
	defer clientCache.RUnlock()
	if client, exists := clientCache.clients[clientID]; exists {
		return client.Name
	}
	return ""
}

func enrichWithClientName(data interface{}) interface{} {
	return enrichWithClientNameContext(context.Background(), data)
}

// enrichWithClientNameContext adds client_name next to every client_id,
// refreshing the client cache under ctx (normally requestContext(args)).
func enrichWithClientNameContext(ctx context.Context, data interface{}) interface{} {
	switch v := data.(type) {
	case map[string]interface{}:
		// Create a new map to avoid modifying the original
		enriched := make(map[string]interface{})
		for key, value := range v {
			enriched[key] = enrichWithClientNameContext(ctx, value)
		}

		// Add client_name if client_id exists, without clobbering a name
		// the API already returned when the cache can't supply one.
		if clientID, exists := enriched["client_id"]; exists {
			if clientIDStr, ok := clientID.(string); ok && clientIDStr != "" {
				name := getClientNameContext(ctx, clientIDStr)
				if existing, has := enriched["client_name"].(string); !has || existing == "" || name != "" {
					enriched["client_name"] = name
				}
			}
		}

		return enriched

	case []interface{}:
		// Process each item in the array
		enriched := make([]interface{}, len(v))
		for i, item := range v {
			enriched[i] = enrichWithClientNameContext(ctx, item)
		}
		return enriched

	case string, int, int64, float64, bool, nil:
		// For primitive types, return as-is (no enrichment needed)
		return v

	default:
		// For structs and other types, convert to JSON and back to get map[string]interface{}
		jsonData, err := json.Marshal(data)
		if err != nil {
			return v // If marshaling fails, return original data
		}

		var interfaceData interface{}
		if err := json.Unmarshal(jsonData, &interfaceData); err != nil {
			return v // If unmarshaling fails, return original data
		}

		// Check if the converted data is the same as original to prevent infinite recursion
		// This happens when the data is already a primitive type
		if interfaceData == data {
			return v
		}

		// Now recursively enrich the converted data
		return enrichWithClientNameContext(ctx, interfaceData)
	}
}

// makeAPIRequest is the shared Slide API helper for call sites that have no
// tool-call context (startup probes, caches). Inside a tool handler prefer
// makeAPIRequestContext(requestContext(args), ...) so host cancellation and
// the per-tool deadline apply. Both paths handle:
//   - Retry-After-aware 429 backoff for Slide's ordinary rate limit only.
//   - Single retry on transient 5xx (502, 503 honouring Retry-After, 504)
//     for idempotent methods.
//   - A structured APIError carrying status, error codes, and the token
//     permission the endpoint needs, so the LLM can reason about the failure.
func makeAPIRequest(method, endpoint string, body []byte) ([]byte, error) {
	return makeAPIRequestContext(context.Background(), method, endpoint, body)
}

// makeAPIRequestContext is makeAPIRequest bounded by ctx as well as the
// per-request apiOperationTimeout.
func makeAPIRequestContext(ctx context.Context, method, endpoint string, body []byte) ([]byte, error) {
	responseBody, _, err := makeAPIRequestAcceptContext(ctx, method, endpoint, body, jsonAccept)
	return responseBody, err
}

// jsonAccept is the Accept header for ordinary JSON endpoints.
const jsonAccept = "application/json"

// maxAPIRetries bounds 429 retries; transient 5xx get at most one retry.
const maxAPIRetries = 3

// makeAPIRequestAcceptContext is the shared retry loop behind every Slide
// API call. It also serves non-JSON endpoints (billing PDFs) through the
// same auth / retry / User-Agent path: pass the desired Accept header and
// it returns the raw response bytes plus the response Content-Type.
func makeAPIRequestAcceptContext(ctx context.Context, method, endpoint string, body []byte, accept string) ([]byte, string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := validateEndpointPath(endpoint); err != nil {
		return nil, "", err
	}
	// Each request keeps its own upper bound, nested inside any tool-call
	// deadline the caller passed in.
	ctx, cancel := context.WithTimeout(ctx, apiOperationTimeout)
	defer cancel()

	idempotent := isIdempotentHTTPMethod(method)
	for attempt := 0; ; attempt++ {
		responseBody, contentType, statusCode, _, err := performAPIRequestOnce(ctx, method, endpoint, body, accept)
		if err == nil {
			return responseBody, contentType, nil
		}
		var apiErr *APIError
		if errors.As(err, &apiErr) {
			apiErr.Attempts = attempt + 1
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, "", fmt.Errorf("Slide API %s %s canceled: %w", method, endpoint, ctxErr)
		}

		wait, retry := retryDelay(statusCode, apiErr, idempotent, attempt)
		if !retry {
			return nil, "", err
		}
		// Sleeping past the deadline only converts a useful API error into a
		// generic "context deadline exceeded"; surface the real error instead.
		if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < wait {
			return nil, "", err
		}
		if sleepErr := retrySleep(ctx, wait); sleepErr != nil {
			return nil, "", fmt.Errorf("Slide API %s %s retry canceled: %w", method, endpoint, sleepErr)
		}
	}
}

// retryDelay decides whether a failed attempt is retried and how long to
// wait first. Policy (see the "Rate limiting" section of docs/openapi.json):
//
//   - 429 err_rate_limit_exceeded is Slide's ordinary per-token rate limit.
//     The request was not processed, so it is retried for every method
//     (POST/PATCH included) after the full Retry-After.
//   - Any other 429 (err_report_send_limit_reached,
//     err_saas_restore_volume_paused, ...) is a long limit whose
//     Retry-After can be hours. It is retried only when Retry-After is
//     within maxRetryAfter; otherwise the error surfaces with the wait.
//   - 503 honours Retry-After (within maxRetryAfter) for idempotent methods;
//     502/504 and transport failures get one short retry, idempotent only.
func retryDelay(statusCode int, apiErr *APIError, idempotent bool, attempt int) (time.Duration, bool) {
	if apiErr == nil {
		// Transport failure before any HTTP status (connection reset, DNS).
		return 500 * time.Millisecond, statusCode == 0 && idempotent && attempt < 1
	}
	switch apiErr.StatusCode {
	case http.StatusTooManyRequests:
		if attempt >= maxAPIRetries {
			return 0, false
		}
		ra := apiErr.RetryAfter
		switch {
		case apiErr.HasCode(codeRateLimitExceeded):
			if ra <= 0 {
				ra = backoffDelay(attempt)
			}
			return ra, true
		case ra > 0:
			return ra, ra <= maxRetryAfter
		case len(apiErr.Codes) == 0:
			// No code and no Retry-After: treat as the ordinary limit.
			return backoffDelay(attempt), true
		}
		return 0, false
	case http.StatusServiceUnavailable:
		if !idempotent || attempt >= 1 {
			return 0, false
		}
		if ra := apiErr.RetryAfter; ra > 0 {
			return ra, ra <= maxRetryAfter
		}
		return 500 * time.Millisecond, true
	case http.StatusBadGateway, http.StatusGatewayTimeout:
		return 500 * time.Millisecond, idempotent && attempt < 1
	}
	return 0, false
}

// backoffDelay is the exponential fallback when Slide sends no Retry-After.
func backoffDelay(attempt int) time.Duration {
	d := time.Duration(1<<attempt) * time.Second
	if d > maxRetryAfter {
		d = maxRetryAfter
	}
	return d
}

func isIdempotentHTTPMethod(method string) bool {
	switch strings.ToUpper(method) {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	default:
		return false
	}
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// Slide API error codes the request layer and diagnostics act on.
const (
	codeRateLimitExceeded       = "err_rate_limit_exceeded"
	codeUnauthorized            = "err_unauthorized"
	codeInsufficientPermissions = "err_insufficient_permissions"
	codeSaasTenantRestricted    = "err_saas_tenant_restricted"
	codePaymentRequired         = "err_payment_required"
)

// APIError is the typed error returned for every non-2xx Slide response.
// It carries enough structured detail that handlers can decide whether to
// surface "your token expired" vs "the token lacks a permission" vs "Slide
// is having a bad day" to the LLM.
type APIError struct {
	Method     string
	Endpoint   string
	StatusCode int
	Body       string

	// Parsed from the Slide error envelope {"codes":[],"message":"","details":[]}.
	// Empty when the body is not that JSON shape (proxies, HTML pages).
	Codes   []string
	Message string
	Details []string

	// RetryAfter is the parsed Retry-After header; ReceivedAt anchors it so
	// a long wait can be reported as a wall-clock time.
	RetryAfter time.Duration
	ReceivedAt time.Time
	// Attempts is how many times the request was sent (set by the retry loop).
	Attempts int
}

// newAPIError builds an APIError and parses Slide's error envelope.
func newAPIError(method, endpoint string, status int, body []byte, retryAfter time.Duration) *APIError {
	e := &APIError{
		Method:     method,
		Endpoint:   endpoint,
		StatusCode: status,
		Body:       string(body),
		RetryAfter: retryAfter,
		ReceivedAt: time.Now(),
		Attempts:   1,
	}
	var envelope struct {
		Codes   []string `json:"codes"`
		Message string   `json:"message"`
		Details []string `json:"details"`
	}
	if json.Unmarshal(body, &envelope) == nil {
		e.Codes, e.Message, e.Details = envelope.Codes, envelope.Message, envelope.Details
	}
	return e
}

// HasCode reports whether Slide's error envelope lists code.
func (e *APIError) HasCode(code string) bool {
	for _, c := range e.Codes {
		if c == code {
			return true
		}
	}
	return false
}

// Permission is the scoped-token permission the endpoint requires according
// to docs/openapi.json ("" when unknown).
func (e *APIError) Permission() string {
	return requiredPermission(e.Method, e.Endpoint)
}

func (e *APIError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "Slide API %s %s -> %d", e.Method, e.Endpoint, e.StatusCode)
	if len(e.Codes) > 0 {
		b.WriteString(" " + strings.Join(e.Codes, ", "))
	}
	if summary := e.summary(); summary != "" {
		b.WriteString(": " + summary)
	}
	if hint := e.hint(); hint != "" {
		b.WriteString(" (" + hint + ")")
	}
	return b.String()
}

// summary is Slide's message + details when the body is the documented
// error envelope (codes present), otherwise a bounded excerpt of the raw body.
func (e *APIError) summary() string {
	var s string
	if len(e.Codes) > 0 {
		parts := make([]string, 0, 1+len(e.Details))
		if e.Message != "" {
			parts = append(parts, e.Message)
		}
		parts = append(parts, e.Details...)
		s = strings.Join(parts, "; ")
	} else {
		// Not the documented envelope: keep the raw body so nothing is lost.
		s = strings.TrimSpace(e.Body)
	}
	s = redactSensitive(s)
	if len(s) > 300 {
		s = s[:300] + "..."
	}
	return s
}

// hint turns the status + error codes into the next action for the user.
func (e *APIError) hint() string {
	perm := e.Permission()
	needs := ""
	if perm != "" {
		needs = fmt.Sprintf(" `%s`", perm)
	}
	switch e.StatusCode {
	case http.StatusUnauthorized:
		return "Slide rejected the API token: it is invalid, revoked or expired (permission-scoped tokens expire after 90 days by default), " +
			"or the token's user role does not include the permission this endpoint needs" + needs + ". " +
			"If other Slide tools work with this token, the role is the cause; otherwise create a new token in Slide Console -> My Settings -> API Tokens " +
			"and paste it into Claude Desktop -> Settings -> Extensions -> Slide Backup, or, for Claude Code, Codex, Cursor, VS Code or Windsurf, " +
			"run `slide-mcp-server setup` again (or update --api-key / SLIDE_API_KEY)."
	case http.StatusForbidden:
		switch {
		case e.HasCode(codeSaasTenantRestricted):
			return "the API token's user role cannot access this SaaS tenant's client; no token permission fixes this - use a token created by a user whose role can access that client"
		case e.HasCode(codeInsufficientPermissions):
			if perm == "" {
				return "the API token is valid but was not granted the permission this request needs; create a token that includes it in Slide Console -> My Settings -> API Tokens"
			}
			return fmt.Sprintf("the API token is valid but was not granted the `%s` permission this request needs; create a token that includes it in Slide Console -> My Settings -> API Tokens, choosing permissions that match the server's tools mode", perm)
		}
		return "Slide refused this request: the token or its user role cannot access this resource" + permissionClause(perm)
	case http.StatusPaymentRequired:
		return "the account has unpaid invoices, so Slide has paused changes; reads keep working. Pay them in Slide Console -> Billing -> Invoices"
	case http.StatusNotFound:
		return strings.TrimSpace(e.idPrefixHint() + " the referenced ID does not exist, has been deleted, or is not visible to the current token")
	case http.StatusTooManyRequests:
		if e.HasCode(codeRateLimitExceeded) || (len(e.Codes) == 0 && e.RetryAfter <= maxRetryAfter) {
			retried := ""
			if e.Attempts > 1 {
				retried = fmt.Sprintf(" after %d attempts", e.Attempts)
			}
			wait := "a few seconds"
			if e.RetryAfter > 0 {
				wait = humanDuration(e.RetryAfter)
			}
			return fmt.Sprintf("rate limited by Slide%s; each token gets bursts of 50 requests refilling at 10 per second - wait %s and try again", retried, wait)
		}
		if e.RetryAfter > 0 {
			until := e.ReceivedAt.Add(e.RetryAfter).UTC().Format("2006-01-02 15:04 MST")
			return fmt.Sprintf("Slide paused this until %s (about %s from when it answered); do not retry before then", until, humanDuration(e.RetryAfter))
		}
		return "Slide is limiting this operation; check the error code before retrying"
	case http.StatusServiceUnavailable:
		if e.RetryAfter > 0 {
			until := e.ReceivedAt.Add(e.RetryAfter).UTC().Format("2006-01-02 15:04:05 MST")
			return fmt.Sprintf("Slide is temporarily unavailable for this request and asked to retry after %s (in about %s)", until, humanDuration(e.RetryAfter))
		}
		return "Slide API server-side error; check https://status.slide.tech for an active incident, otherwise retry"
	case http.StatusInternalServerError, http.StatusBadGateway, http.StatusGatewayTimeout:
		return "Slide API server-side error; check https://status.slide.tech for an active incident, otherwise retry"
	}
	return ""
}

func permissionClause(perm string) string {
	if perm == "" {
		return ""
	}
	return fmt.Sprintf(" (this endpoint needs the token permission `%s`)", perm)
}

// humanDuration renders a wait such as "45 seconds", "12 minutes" or
// "3 hours 5 minutes".
func humanDuration(d time.Duration) string {
	plural := func(n int, unit string) string {
		if n == 1 {
			return "1 " + unit
		}
		return fmt.Sprintf("%d %ss", n, unit)
	}
	switch {
	case d < time.Minute:
		secs := int(d.Round(time.Second) / time.Second)
		if secs < 1 {
			secs = 1
		}
		return plural(secs, "second")
	case d < time.Hour:
		return plural(int(d.Round(time.Minute)/time.Minute), "minute")
	default:
		h := int(d / time.Hour)
		m := int((d % time.Hour).Round(time.Minute) / time.Minute)
		if m == 0 {
			return plural(h, "hour")
		}
		return plural(h, "hour") + " " + plural(m, "minute")
	}
}

func redactSensitive(value string) string {
	if apiKey != "" {
		value = strings.ReplaceAll(value, apiKey, "[REDACTED]")
	}
	return value
}

// idPrefixKinds maps Slide ID prefixes (docs/openapi.json *ID schemas) to a
// human description used in 404 hints.
var idPrefixKinds = map[string]string{
	"a":     "an agent_id",
	"act":   "an account_id",
	"al":    "an alert_id",
	"ape":   "an agent_passphrase_id",
	"app":   "a SaaS application_id",
	"aud":   "an audit_id",
	"av":    "a SaaS asset_version_id",
	"b":     "a backup_id",
	"c":     "a client_id",
	"d":     "a device_id",
	"fr":    "a file_restore_id",
	"frp":   "a file_restore_push_id",
	"hv":    "a hypervisor_id",
	"ie":    "an image_export_id",
	"ipsec": "an ipsec_id",
	"job":   "a SaaS backup_id or discovery_id",
	"net":   "a network_id",
	"pfw":   "a port_forward_id",
	"rep":   "a report_id",
	"res":   "a SaaS resource_id",
	"rst":   "a SaaS restore_id",
	"s":     "a snapshot_id",
	"snp":   "a SaaS snapshot_id (recovery point)",
	"tnt":   "a SaaS tenant_id",
	"u":     "a user_id",
	"v":     "a volume_id",
	"virt":  "a virtual machine virt_id",
	"vlan":  "a vlan_id",
	"wgp":   "a wg_peer_id",
}

// idPrefixHint names the kind of the last ID in the endpoint path for 404
// hints. Cheap to compute, surprisingly helpful for novices ("you passed an
// `a_` ID to a device endpoint").
func (e *APIError) idPrefixHint() string {
	path := e.Endpoint
	if i := strings.IndexByte(path, '?'); i >= 0 {
		path = path[:i]
	}
	parts := strings.Split(strings.Trim(path, "/"), "/")
	for i := len(parts) - 1; i >= 0; i-- {
		seg := parts[i]
		us := strings.IndexByte(seg, '_')
		if us <= 0 || us == len(seg)-1 {
			continue
		}
		if kind, ok := idPrefixKinds[seg[:us]]; ok {
			return fmt.Sprintf("a `%s_` prefix is %s -", seg[:us], kind)
		}
	}
	return ""
}

// performAPIRequestOnce is the single-attempt transport shared by JSON and
// raw (PDF) requests. Returns (body, contentType, statusCode, retryAfter, err).
func performAPIRequestOnce(ctx context.Context, method, endpoint string, body []byte, accept string) ([]byte, string, int, time.Duration, error) {
	url := APIBaseURL + endpoint

	var req *http.Request
	var err error

	if body != nil {
		req, err = http.NewRequestWithContext(ctx, method, url, bytes.NewReader(body))
	} else {
		req, err = http.NewRequestWithContext(ctx, method, url, nil)
	}

	if err != nil {
		return nil, "", -1, 0, fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", accept)
	req.Header.Set("User-Agent", ServerName+"/"+Version)

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, "", 0, 0, fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()

	responseBody, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponseBytes+1))
	if err != nil {
		return nil, "", resp.StatusCode, 0, fmt.Errorf("failed to read response: %w", err)
	}
	if len(responseBody) > maxAPIResponseBytes {
		return nil, "", resp.StatusCode, 0, fmt.Errorf("Slide API %s %s response exceeded %d bytes", method, endpoint, maxAPIResponseBytes)
	}

	retryAfter := parseRetryAfter(resp.Header.Get("Retry-After"))

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, "", resp.StatusCode, retryAfter, newAPIError(method, endpoint, resp.StatusCode, responseBody, retryAfter)
	}

	return responseBody, resp.Header.Get("Content-Type"), resp.StatusCode, retryAfter, nil
}

// parseRetryAfter accepts either a delta-seconds integer or an HTTP-date and
// returns a duration. Returns 0 on parse failure (caller falls back to
// exponential backoff).
func parseRetryAfter(h string) time.Duration {
	if h == "" {
		return 0
	}
	if secs, err := strconv.Atoi(strings.TrimSpace(h)); err == nil && secs >= 0 {
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(h); err == nil {
		d := time.Until(t)
		if d < 0 {
			return 0
		}
		return d
	}
	return 0
}

// API implementations
func listDevices(args map[string]interface{}) (string, error) {
	params := url.Values{}

	if limit, ok := args["limit"]; ok {
		if l, ok := limit.(float64); ok {
			params.Set("limit", strconv.Itoa(int(l)))
		}
	}
	if offset, ok := args["offset"]; ok {
		if o, ok := offset.(float64); ok {
			params.Set("offset", strconv.Itoa(int(o)))
		}
	}
	if clientID, ok := args["client_id"]; ok {
		if cid, ok := clientID.(string); ok {
			params.Set("client_id", cid)
		}
	}
	if sortAsc, ok := args["sort_asc"]; ok {
		if sa, ok := sortAsc.(bool); ok {
			params.Set("sort_asc", strconv.FormatBool(sa))
		}
	}
	if sortBy, ok := args["sort_by"]; ok {
		if sb, ok := sortBy.(string); ok {
			params.Set("sort_by", sb)
		}
	} else {
		// Set default sort_by as per API spec
		params.Set("sort_by", "hostname")
	}

	endpoint := "/v1/device"
	if len(params) > 0 {
		endpoint += "?" + params.Encode()
	}

	data, err := makeAPIRequest("GET", endpoint, nil)
	if err != nil {
		return "", err
	}

	var result PaginatedResponse[Device]
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	// Add metadata for better LLM interaction and enrich with client names
	enhancedResult := map[string]interface{}{
		"pagination": result.Pagination,
		"data":       enrichWithClientNameContext(requestContext(args), result.Data),
		"_metadata": map[string]interface{}{
			"primary_identifier":    "hostname",
			"presentation_guidance": "When referring to devices, use the hostname as the primary identifier. Device IDs are internal identifiers not commonly used by humans.",
			"workflow_guidance":     "Devices are the physical machines running the Slide appliance. Agents are the backup software installed on computers that get backed up to these devices.",
		},
	}

	jsonData, err := json.MarshalIndent(enhancedResult, "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}

	return string(jsonData), nil
}

func getDevice(args map[string]interface{}) (string, error) {
	deviceID, ok := args["device_id"].(string)
	if !ok {
		return "", fmt.Errorf("device_id is required")
	}

	endpoint := fmt.Sprintf("/v1/device/%s", deviceID)
	data, err := makeAPIRequest("GET", endpoint, nil)
	if err != nil {
		return "", err
	}

	var result Device
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	// Enrich with client name
	enriched := enrichWithClientNameContext(requestContext(args), result)

	jsonData, err := json.MarshalIndent(enriched, "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}

	return string(jsonData), nil
}

func updateDevice(args map[string]interface{}) (string, error) {
	deviceID, ok := args["device_id"].(string)
	if !ok {
		return "", fmt.Errorf("device_id is required")
	}

	payload := make(map[string]interface{})

	if displayName, ok := args["display_name"]; ok {
		payload["display_name"] = displayName
	}
	if hostname, ok := args["hostname"]; ok {
		payload["hostname"] = hostname
	}
	if clientID, ok := args["client_id"]; ok {
		payload["client_id"] = clientID
	}
	// v1.53.0: provider-only multi-tenant Box mode.
	if multiTenant, ok := args["multi_tenant"].(bool); ok {
		payload["multi_tenant"] = multiTenant
	}
	if len(payload) == 0 {
		return "", fmt.Errorf("provide at least one of: display_name, hostname, client_id, multi_tenant")
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("failed to marshal request: %w", err)
	}

	endpoint := fmt.Sprintf("/v1/device/%s", deviceID)
	data, err := makeAPIRequest("PATCH", endpoint, body)
	if err != nil {
		return "", err
	}

	var result Device
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	// Enrich with client name
	enriched := enrichWithClientNameContext(requestContext(args), result)

	jsonData, err := json.MarshalIndent(enriched, "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}

	return string(jsonData), nil
}

func powerOffDevice(args map[string]interface{}) (string, error) {
	deviceID, ok := args["device_id"].(string)
	if !ok {
		return "", fmt.Errorf("device_id is required")
	}

	endpoint := fmt.Sprintf("/v1/device/%s/shutdown/poweroff", deviceID)
	data, err := makeAPIRequest("POST", endpoint, nil)
	if err != nil {
		return "", err
	}

	var result Device
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	// Enrich with client name
	enriched := enrichWithClientNameContext(requestContext(args), result)

	jsonData, err := json.MarshalIndent(enriched, "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}

	return string(jsonData), nil
}

func rebootDevice(args map[string]interface{}) (string, error) {
	deviceID, ok := args["device_id"].(string)
	if !ok {
		return "", fmt.Errorf("device_id is required")
	}

	endpoint := fmt.Sprintf("/v1/device/%s/shutdown/reboot", deviceID)
	data, err := makeAPIRequest("POST", endpoint, nil)
	if err != nil {
		return "", err
	}

	var result Device
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	// Enrich with client name
	enriched := enrichWithClientNameContext(requestContext(args), result)

	jsonData, err := json.MarshalIndent(enriched, "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}

	return string(jsonData), nil
}

func listAgents(args map[string]interface{}) (string, error) {
	params := url.Values{}

	if limit, ok := args["limit"]; ok {
		if l, ok := limit.(float64); ok {
			params.Set("limit", strconv.Itoa(int(l)))
		}
	}
	if offset, ok := args["offset"]; ok {
		if o, ok := offset.(float64); ok {
			params.Set("offset", strconv.Itoa(int(o)))
		}
	}
	if deviceID, ok := args["device_id"]; ok {
		if did, ok := deviceID.(string); ok {
			params.Set("device_id", did)
		}
	}
	if clientID, ok := args["client_id"]; ok {
		if cid, ok := clientID.(string); ok {
			params.Set("client_id", cid)
		}
	}
	if sortAsc, ok := args["sort_asc"]; ok {
		if sa, ok := sortAsc.(bool); ok {
			params.Set("sort_asc", strconv.FormatBool(sa))
		}
	}
	if sortBy, ok := args["sort_by"]; ok {
		if sb, ok := sortBy.(string); ok {
			params.Set("sort_by", sb)
		}
	}
	// v1.53.0 agent_type filter, plus the long-standing pairing-time filters.
	if agentType, ok := args["agent_type"].(string); ok && agentType != "" {
		if err := requireEnum("agent_type", agentType, agentTypeValues); err != nil {
			return "", err
		}
		params.Set("agent_type", agentType)
	}
	for _, key := range []string{"paired_before", "paired_after"} {
		if v, ok := args[key].(string); ok && v != "" {
			params.Set(key, v)
		}
	}

	endpoint := "/v1/agent"
	if len(params) > 0 {
		endpoint += "?" + params.Encode()
	}

	data, err := makeAPIRequest("GET", endpoint, nil)
	if err != nil {
		return "", err
	}

	var result PaginatedResponse[Agent]
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	// Add metadata for better LLM interaction and enrich with client names
	enhancedResult := map[string]interface{}{
		"pagination": result.Pagination,
		"data":       enrichWithClientNameContext(requestContext(args), result.Data),
		"_metadata": map[string]interface{}{
			"primary_identifier":    "display_name",
			"presentation_guidance": "When referring to agents, use the display name as the primary identifier. If display name is blank, use hostname instead. Agent IDs are internal identifiers not commonly used by humans.",
			"workflow_guidance":     "Agents are backup software installed on computers. They connect to devices (Slide appliances) to store backups.",
		},
	}

	jsonData, err := json.MarshalIndent(enhancedResult, "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}

	return string(jsonData), nil
}

// Agent API functions
func getAgent(args map[string]interface{}) (string, error) {
	agentID, ok := args["agent_id"].(string)
	if !ok {
		return "", fmt.Errorf("agent_id is required")
	}

	endpoint := fmt.Sprintf("/v1/agent/%s", agentID)
	data, err := makeAPIRequest("GET", endpoint, nil)
	if err != nil {
		return "", err
	}

	var result Agent
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	// Enrich with client name
	enriched := enrichWithClientNameContext(requestContext(args), result)

	jsonData, err := json.MarshalIndent(enriched, "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}

	return string(jsonData), nil
}

func createAgent(args map[string]interface{}) (string, error) {
	displayName, ok := args["display_name"].(string)
	if !ok {
		return "", fmt.Errorf("display_name is required")
	}
	deviceID, ok := args["device_id"].(string)
	if !ok {
		return "", fmt.Errorf("device_id is required")
	}

	payload := map[string]interface{}{
		"display_name": displayName,
		"device_id":    deviceID,
	}
	if clientID, ok := args["client_id"].(string); ok {
		payload["client_id"] = clientID
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("failed to marshal request: %w", err)
	}

	data, err := makeAPIRequest("POST", "/v1/agent", body)
	if err != nil {
		return "", err
	}

	var result AgentPairCode
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	jsonData, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}

	return string(jsonData), nil
}

func pairAgent(args map[string]interface{}) (string, error) {
	pairCode, ok := args["pair_code"].(string)
	if !ok {
		return "", fmt.Errorf("pair_code is required")
	}
	deviceID, ok := args["device_id"].(string)
	if !ok {
		return "", fmt.Errorf("device_id is required")
	}

	payload := map[string]interface{}{
		"pair_code": pairCode,
		"device_id": deviceID,
	}
	if clientID, ok := args["client_id"].(string); ok {
		payload["client_id"] = clientID
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("failed to marshal request: %w", err)
	}

	data, err := makeAPIRequest("POST", "/v1/agent/pair", body)
	if err != nil {
		return "", err
	}

	var result Agent
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	// Enrich with client name
	enriched := enrichWithClientNameContext(requestContext(args), result)

	jsonData, err := json.MarshalIndent(enriched, "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}

	return string(jsonData), nil
}

func updateAgent(args map[string]interface{}) (string, error) {
	agentID, ok := args["agent_id"].(string)
	if !ok {
		return "", fmt.Errorf("agent_id is required")
	}

	// Optional parameters - only those provided are sent (see
	// agentUpdatePayload for the v1.53.0 fields and their validation).
	payload, secrets, err := agentUpdatePayload(args)
	if err != nil {
		return "", err
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("failed to marshal request: %w", err)
	}

	endpoint := fmt.Sprintf("/v1/agent/%s", agentID)
	data, err := makeAPIRequest("PATCH", endpoint, body)
	if err != nil {
		return "", redactSecrets(err, secrets...)
	}

	var result Agent
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	// Enrich with client name
	enriched := enrichWithClientNameContext(requestContext(args), result)

	jsonData, err := json.MarshalIndent(enriched, "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}

	return string(jsonData), nil
}

func addAgentPassphrase(args map[string]interface{}) (string, error) {
	agentID, ok := args["agent_id"].(string)
	if !ok {
		return "", fmt.Errorf("agent_id is required")
	}
	passphraseName, ok := args["passphrase_name"].(string)
	if !ok {
		return "", fmt.Errorf("passphrase_name is required")
	}
	passphrase, ok := args["passphrase"].(string)
	if !ok {
		return "", fmt.Errorf("passphrase is required")
	}

	payload := map[string]interface{}{
		"name":       passphraseName,
		"passphrase": passphrase,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("failed to marshal request: %w", err)
	}

	endpoint := fmt.Sprintf("/v1/agent/%s/passphrase", agentID)
	data, err := makeAPIRequest("POST", endpoint, body)
	if err != nil {
		return "", err
	}

	var result AgentPassphrase
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	jsonData, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}

	return string(jsonData), nil
}

func deleteAgentPassphrase(args map[string]interface{}) (string, error) {
	agentID, ok := args["agent_id"].(string)
	if !ok {
		return "", fmt.Errorf("agent_id is required")
	}
	agentPassphraseID, ok := args["agent_passphrase_id"].(string)
	if !ok {
		return "", fmt.Errorf("agent_passphrase_id is required")
	}
	passphrase, ok := args["passphrase"].(string)
	if !ok {
		return "", fmt.Errorf("passphrase is required")
	}

	payload := map[string]interface{}{
		"passphrase": passphrase,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("failed to marshal request: %w", err)
	}

	endpoint := fmt.Sprintf("/v1/agent/%s/passphrase/%s", agentID, agentPassphraseID)
	_, err = makeAPIRequest("DELETE", endpoint, body)
	if err != nil {
		return "", err
	}

	return deletedResponse(args, "agent_id", "agent_passphrase_id")
}

// Backup API functions
func listBackups(args map[string]interface{}) (string, error) {
	params := url.Values{}

	if limit, ok := args["limit"]; ok {
		if l, ok := limit.(float64); ok {
			params.Set("limit", strconv.Itoa(int(l)))
		}
	}
	if offset, ok := args["offset"]; ok {
		if o, ok := offset.(float64); ok {
			params.Set("offset", strconv.Itoa(int(o)))
		}
	}
	if agentID, ok := args["agent_id"]; ok {
		if aid, ok := agentID.(string); ok {
			params.Set("agent_id", aid)
		}
	}
	if deviceID, ok := args["device_id"]; ok {
		if did, ok := deviceID.(string); ok {
			params.Set("device_id", did)
		}
	}
	if snapshotID, ok := args["snapshot_id"]; ok {
		if sid, ok := snapshotID.(string); ok {
			params.Set("snapshot_id", sid)
		}
	}
	if sortAsc, ok := args["sort_asc"]; ok {
		if sa, ok := sortAsc.(bool); ok {
			params.Set("sort_asc", strconv.FormatBool(sa))
		}
	}
	if sortBy, ok := args["sort_by"]; ok {
		if sb, ok := sortBy.(string); ok {
			params.Set("sort_by", sb)
		}
	} else {
		params.Set("sort_by", "start_time")
	}

	endpoint := "/v1/backup"
	if len(params) > 0 {
		endpoint += "?" + params.Encode()
	}

	data, err := makeAPIRequest("GET", endpoint, nil)
	if err != nil {
		return "", err
	}

	var result PaginatedResponse[Backup]
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	enhancedResult := map[string]interface{}{
		"pagination": result.Pagination,
		"data":       result.Data,
		"_metadata": map[string]interface{}{
			"primary_identifier":    "backup_id",
			"presentation_guidance": "Backups represent backup jobs. Status indicates success/failure. If successful, snapshot_id will be present.",
			"workflow_guidance":     "Backups create snapshots when successful. Failed backups will have error_code and error_message.",
		},
	}

	jsonData, err := json.MarshalIndent(enhancedResult, "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}

	return string(jsonData), nil
}

func getBackup(args map[string]interface{}) (string, error) {
	backupID, ok := args["backup_id"].(string)
	if !ok {
		return "", fmt.Errorf("backup_id is required")
	}

	endpoint := fmt.Sprintf("/v1/backup/%s", backupID)
	data, err := makeAPIRequest("GET", endpoint, nil)
	if err != nil {
		return "", err
	}

	var result Backup
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	jsonData, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}

	return string(jsonData), nil
}

func startBackup(args map[string]interface{}) (string, error) {
	agentID, ok := args["agent_id"].(string)
	if !ok {
		return "", fmt.Errorf("agent_id is required")
	}

	payload := map[string]interface{}{
		"agent_id": agentID,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("failed to marshal request: %w", err)
	}

	data, err := makeAPIRequest("POST", "/v1/backup", body)
	if err != nil {
		return "", err
	}

	var result map[string]string
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	jsonData, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}

	return string(jsonData), nil
}

// Snapshot API functions
func listSnapshots(args map[string]interface{}) (string, error) {
	params := url.Values{}

	if limit, ok := args["limit"]; ok {
		if l, ok := limit.(float64); ok {
			params.Set("limit", strconv.Itoa(int(l)))
		}
	}
	if offset, ok := args["offset"]; ok {
		if o, ok := offset.(float64); ok {
			params.Set("offset", strconv.Itoa(int(o)))
		}
	}
	if agentID, ok := args["agent_id"]; ok {
		if aid, ok := agentID.(string); ok {
			params.Set("agent_id", aid)
		}
	}
	// Default to location_any if not specified
	if snapshotLocation, ok := args["snapshot_location"]; ok {
		if sl, ok := snapshotLocation.(string); ok {
			params.Set("snapshot_location", sl)
		}
	} else {
		params.Set("snapshot_location", "location_any")
	}
	if sortAsc, ok := args["sort_asc"]; ok {
		if sa, ok := sortAsc.(bool); ok {
			params.Set("sort_asc", strconv.FormatBool(sa))
		}
	}
	if sortBy, ok := args["sort_by"]; ok {
		if sb, ok := sortBy.(string); ok {
			params.Set("sort_by", sb)
		}
	} else {
		params.Set("sort_by", "created")
	}

	endpoint := "/v1/snapshot"
	if len(params) > 0 {
		endpoint += "?" + params.Encode()
	}

	data, err := makeAPIRequest("GET", endpoint, nil)
	if err != nil {
		return "", err
	}

	var result PaginatedResponse[Snapshot]
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	enhancedResult := map[string]interface{}{
		"pagination": result.Pagination,
		"data":       result.Data,
		"_metadata": map[string]interface{}{
			"primary_identifier":              "snapshot_id",
			"presentation_guidance":           "Snapshots are point-in-time backups that can be used for restores. Check locations to see where stored.",
			"workflow_guidance":               "Snapshots can be restored as files, images, or virtual machines. Verify status shows boot/filesystem verification results.",
			"location_guidance":               "Each snapshot has a locations array showing where it's stored. If a location's device_id matches the agent's device_id, it's stored locally on that device. If the device_id is different, it's likely stored in the cloud. This is important for choosing where to deploy virtual machines.",
			"virtualization_device_selection": "When creating virtual machines from this snapshot, you can choose any device_id from the locations array. If you use the agent's original device_id, the VM will run locally on that device. If you use a different device_id from locations (cloud device), the VM will run in the cloud. Always inform the user whether their VM will be local or cloud-based.",
		},
	}

	jsonData, err := json.MarshalIndent(enhancedResult, "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}

	return string(jsonData), nil
}

func getSnapshot(args map[string]interface{}) (string, error) {
	snapshotID, ok := args["snapshot_id"].(string)
	if !ok {
		return "", fmt.Errorf("snapshot_id is required")
	}

	endpoint := fmt.Sprintf("/v1/snapshot/%s", snapshotID)
	data, err := makeAPIRequest("GET", endpoint, nil)
	if err != nil {
		return "", err
	}

	var result Snapshot
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	// Add metadata for better LLM interaction
	enhancedResult := map[string]interface{}{
		"snapshot_id":                  result.SnapshotID,
		"agent_id":                     result.AgentID,
		"locations":                    result.Locations,
		"backup_started_at":            result.BackupStartedAt,
		"backup_ended_at":              result.BackupEndedAt,
		"deleted":                      result.Deleted,
		"deletions":                    result.Deletions,
		"verify_boot_status":           result.VerifyBootStatus,
		"verify_fs_status":             result.VerifyFsStatus,
		"verify_boot_screenshot_url":   result.VerifyBootScreenshotURL,
		"verify_service_status":        result.VerifyServiceStatus,
		"verify_boot_duration_seconds": result.VerifyBootDurationSeconds,
		"_metadata": map[string]interface{}{
			"primary_identifier":              "snapshot_id",
			"presentation_guidance":           "This snapshot can be restored as files, images, or virtual machines.",
			"location_guidance":               "The locations array shows where this snapshot is stored. If a location's device_id matches the agent_id's device, it's stored locally. If different, it's likely in the cloud.",
			"virtualization_device_selection": "When creating VMs from this snapshot, choose device_id from locations. Agent's original device = local VM, different device = cloud VM. Always tell the user if their VM will be local or cloud-based.",
			"restore_options":                 "This snapshot can be used for file restores, image exports, or virtual machine creation depending on your recovery needs.",
		},
	}

	jsonData, err := json.MarshalIndent(enhancedResult, "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}

	return string(jsonData), nil
}

// File restore API functions
func listFileRestores(args map[string]interface{}) (string, error) {
	params := url.Values{}

	if limit, ok := args["limit"]; ok {
		if l, ok := limit.(float64); ok {
			params.Set("limit", strconv.Itoa(int(l)))
		}
	}
	if offset, ok := args["offset"]; ok {
		if o, ok := offset.(float64); ok {
			params.Set("offset", strconv.Itoa(int(o)))
		}
	}
	if sortAsc, ok := args["sort_asc"]; ok {
		if sa, ok := sortAsc.(bool); ok {
			params.Set("sort_asc", strconv.FormatBool(sa))
		}
	}
	if sortBy, ok := args["sort_by"]; ok {
		if sb, ok := sortBy.(string); ok {
			params.Set("sort_by", sb)
		}
	} else {
		params.Set("sort_by", "id")
	}

	endpoint := "/v1/restore/file"
	if len(params) > 0 {
		endpoint += "?" + params.Encode()
	}

	data, err := makeAPIRequest("GET", endpoint, nil)
	if err != nil {
		return "", err
	}

	var result PaginatedResponse[FileRestore]
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	enhancedResult := map[string]interface{}{
		"pagination": result.Pagination,
		"data":       result.Data,
		"_metadata": map[string]interface{}{
			"primary_identifier":    "file_restore_id",
			"presentation_guidance": "File restores allow browsing and downloading files from snapshots.",
			"workflow_guidance":     "Create file restores from snapshots, then browse to find and download specific files.",
		},
	}

	jsonData, err := json.MarshalIndent(enhancedResult, "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}

	return string(jsonData), nil
}

func getFileRestore(args map[string]interface{}) (string, error) {
	fileRestoreID, ok := args["file_restore_id"].(string)
	if !ok {
		return "", fmt.Errorf("file_restore_id is required")
	}

	endpoint := fmt.Sprintf("/v1/restore/file/%s", fileRestoreID)
	data, err := makeAPIRequest("GET", endpoint, nil)
	if err != nil {
		return "", err
	}

	var result FileRestore
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	jsonData, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}

	return string(jsonData), nil
}

func createFileRestore(args map[string]interface{}) (string, error) {
	snapshotID, ok := args["snapshot_id"].(string)
	if !ok {
		return "", fmt.Errorf("snapshot_id is required")
	}
	deviceID, ok := args["device_id"].(string)
	if !ok {
		return "", fmt.Errorf("device_id is required")
	}

	payload := map[string]interface{}{
		"snapshot_id": snapshotID,
		"device_id":   deviceID,
	}
	// Required only for agents with a user-managed passphrase.
	passphrase, _ := args["passphrase"].(string)
	if passphrase != "" {
		payload["passphrase"] = passphrase
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("failed to marshal request: %w", err)
	}

	data, err := makeAPIRequest("POST", "/v1/restore/file", body)
	if err != nil {
		return "", redactSecrets(err, passphrase)
	}

	var result FileRestore
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	jsonData, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}

	return string(jsonData), nil
}

func deleteFileRestore(args map[string]interface{}) (string, error) {
	fileRestoreID, ok := args["file_restore_id"].(string)
	if !ok {
		return "", fmt.Errorf("file_restore_id is required")
	}

	endpoint := fmt.Sprintf("/v1/restore/file/%s", fileRestoreID)
	_, err := makeAPIRequest("DELETE", endpoint, nil)
	if err != nil {
		return "", err
	}

	return deletedResponse(args, "file_restore_id")
}

func browseFileRestore(args map[string]interface{}) (string, error) {
	fileRestoreID, ok := args["file_restore_id"].(string)
	if !ok {
		return "", fmt.Errorf("file_restore_id is required")
	}
	path, ok := args["path"].(string)
	if !ok {
		return "", fmt.Errorf("path is required")
	}

	params := url.Values{}
	params.Set("path", path)

	if limit, ok := args["limit"]; ok {
		if l, ok := limit.(float64); ok {
			params.Set("limit", strconv.Itoa(int(l)))
		}
	}
	if offset, ok := args["offset"]; ok {
		if o, ok := offset.(float64); ok {
			params.Set("offset", strconv.Itoa(int(o)))
		}
	}

	endpoint := fmt.Sprintf("/v1/restore/file/%s/browse?%s", fileRestoreID, params.Encode())
	data, err := makeAPIRequest("GET", endpoint, nil)
	if err != nil {
		return "", err
	}

	var result PaginatedResponse[FileRestoreEntry]
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	enhancedResult := map[string]interface{}{
		"pagination": result.Pagination,
		"data":       result.Data,
		"_metadata": map[string]interface{}{
			"primary_identifier":    "path",
			"presentation_guidance": "File listing from the restored snapshot. Use download_uris to download files.",
			"workflow_guidance":     "Navigate directories by changing the path parameter. Files have download URIs for retrieval.",
		},
	}

	jsonData, err := json.MarshalIndent(enhancedResult, "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}

	return string(jsonData), nil
}

// File restore push API functions
func listFileRestorePushes(args map[string]interface{}) (string, error) {
	fileRestoreID, ok := args["file_restore_id"].(string)
	if !ok {
		return "", fmt.Errorf("file_restore_id is required")
	}

	params := url.Values{}

	if limit, ok := args["limit"]; ok {
		if l, ok := limit.(float64); ok {
			params.Set("limit", strconv.Itoa(int(l)))
		}
	}
	if offset, ok := args["offset"]; ok {
		if o, ok := offset.(float64); ok {
			params.Set("offset", strconv.Itoa(int(o)))
		}
	}
	if sortAsc, ok := args["sort_asc"]; ok {
		if sa, ok := sortAsc.(bool); ok {
			params.Set("sort_asc", strconv.FormatBool(sa))
		}
	}
	if sortBy, ok := args["sort_by"]; ok {
		if sb, ok := sortBy.(string); ok {
			params.Set("sort_by", sb)
		}
	} else {
		params.Set("sort_by", "start_time")
	}

	endpoint := fmt.Sprintf("/v1/restore/file/%s/push", fileRestoreID)
	if len(params) > 0 {
		endpoint += "?" + params.Encode()
	}

	data, err := makeAPIRequest("GET", endpoint, nil)
	if err != nil {
		return "", err
	}

	var result PaginatedResponse[FileRestorePush]
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	enhancedResult := map[string]interface{}{
		"pagination": result.Pagination,
		"data":       result.Data,
		"_metadata": map[string]interface{}{
			"primary_identifier":    "file_restore_push_id",
			"presentation_guidance": "Push operations restore files directly to the protected system.",
			"workflow_guidance":     "Create push operations to restore files to C:\\SlideRestore (or other drive letter). Monitor state for progress.",
		},
	}

	jsonData, err := json.MarshalIndent(enhancedResult, "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}

	return string(jsonData), nil
}

func createFileRestorePush(args map[string]interface{}) (string, error) {
	fileRestoreID, ok := args["file_restore_id"].(string)
	if !ok {
		return "", fmt.Errorf("file_restore_id is required")
	}
	sourceFilePath, ok := args["source_file_path"].(string)
	if !ok || sourceFilePath == "" {
		return "", fmt.Errorf("source_file_path is required")
	}

	// v1.53.0: restore_location selects a SlideRestore folder (default) or
	// the file's original folder; validation lives in pushRestorePayload.
	payload, err := pushRestorePayload(args, sourceFilePath)
	if err != nil {
		return "", err
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("failed to marshal request: %w", err)
	}

	endpoint := fmt.Sprintf("/v1/restore/file/%s/push", fileRestoreID)
	data, err := makeAPIRequest("POST", endpoint, body)
	if err != nil {
		return "", err
	}

	var result FileRestorePush
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	// Add helpful metadata to response
	enhancedResult := map[string]interface{}{
		"file_restore_push_id": result.FileRestorePushID,
		"file_restore_id":      result.FileRestoreID,
		"start_time":           result.StartTime,
		"end_time":             result.EndTime,
		"state":                result.State,
		"source_file_path":     result.SourceFilePath,
		"destination_folder":   result.DestinationFolder,
		"restore_location":     result.RestoreLocation,
		"size":                 result.Size,
		"_metadata": map[string]interface{}{
			"primary_identifier":    "file_restore_push_id",
			"presentation_guidance": "Push operation created successfully. File will be restored to the protected system.",
			"state_guidance":        "Monitor the 'state' field: created -> in_progress -> completed or failed. You can cancel with update operation. Once completed, destination_file_path is the restored file's path and warning (if set) explains permission/attribute differences.",
		},
	}

	jsonData, err := json.MarshalIndent(enhancedResult, "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}

	return string(jsonData), nil
}

func updateFileRestorePush(args map[string]interface{}) (string, error) {
	fileRestoreID, ok := args["file_restore_id"].(string)
	if !ok {
		return "", fmt.Errorf("file_restore_id is required")
	}
	fileRestorePushID, ok := args["file_restore_push_id"].(string)
	if !ok {
		return "", fmt.Errorf("file_restore_push_id is required")
	}
	state, ok := args["state"].(string)
	if !ok {
		return "", fmt.Errorf("state is required")
	}

	if state != "canceled" {
		return "", fmt.Errorf("state can only be updated to 'canceled'")
	}

	payload := map[string]interface{}{
		"state": state,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("failed to marshal request: %w", err)
	}

	endpoint := fmt.Sprintf("/v1/restore/file/%s/push/%s", fileRestoreID, fileRestorePushID)
	data, err := makeAPIRequest("PATCH", endpoint, body)
	if err != nil {
		return "", err
	}

	var result FileRestorePush
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	jsonData, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}

	return string(jsonData), nil
}

// Image export API functions
func listImageExports(args map[string]interface{}) (string, error) {
	params := url.Values{}

	if limit, ok := args["limit"]; ok {
		if l, ok := limit.(float64); ok {
			params.Set("limit", strconv.Itoa(int(l)))
		}
	}
	if offset, ok := args["offset"]; ok {
		if o, ok := offset.(float64); ok {
			params.Set("offset", strconv.Itoa(int(o)))
		}
	}
	if sortAsc, ok := args["sort_asc"]; ok {
		if sa, ok := sortAsc.(bool); ok {
			params.Set("sort_asc", strconv.FormatBool(sa))
		}
	}
	if sortBy, ok := args["sort_by"]; ok {
		if sb, ok := sortBy.(string); ok {
			params.Set("sort_by", sb)
		}
	} else {
		params.Set("sort_by", "id")
	}

	endpoint := "/v1/restore/image"
	if len(params) > 0 {
		endpoint += "?" + params.Encode()
	}

	data, err := makeAPIRequestContext(requestContext(args), "GET", endpoint, nil)
	if err != nil {
		return "", err
	}

	var result PaginatedResponse[ImageExport]
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	for i := range result.Data {
		redactImageExportSecrets(&result.Data[i], args)
	}
	enhancedResult := map[string]interface{}{
		"pagination": result.Pagination,
		"data":       result.Data,
		"_metadata": map[string]interface{}{
			"primary_identifier":    "image_export_id",
			"presentation_guidance": "Image exports create downloadable disk images from snapshots.",
			"workflow_guidance":     "Create image exports to get VHDX, VHD, or RAW disk images for importing into other systems.",
		},
	}

	jsonData, err := json.MarshalIndent(enhancedResult, "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}

	return string(jsonData), nil
}

func getImageExport(args map[string]interface{}) (string, error) {
	imageExportID, ok := args["image_export_id"].(string)
	if !ok {
		return "", fmt.Errorf("image_export_id is required")
	}

	endpoint := fmt.Sprintf("/v1/restore/image/%s", imageExportID)
	data, err := makeAPIRequest("GET", endpoint, nil)
	if err != nil {
		return "", err
	}

	var result ImageExport
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	redactImageExportSecrets(&result, args)
	jsonData, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}

	return string(jsonData), nil
}

func createImageExport(args map[string]interface{}) (string, error) {
	snapshotID, ok := args["snapshot_id"].(string)
	if !ok {
		return "", fmt.Errorf("snapshot_id is required")
	}
	deviceID, ok := args["device_id"].(string)
	if !ok {
		return "", fmt.Errorf("device_id is required")
	}
	imageType, ok := args["image_type"].(string)
	if !ok {
		return "", fmt.Errorf("image_type is required")
	}

	payload := map[string]interface{}{
		"snapshot_id": snapshotID,
		"device_id":   deviceID,
		"image_type":  imageType,
	}

	if bootMods, ok := args["boot_mods"]; ok {
		payload["boot_mods"] = bootMods
	}
	// Sharing options: nfs / nfs_clients (pre-v1.27, previously dropped)
	// and iscsi (v1.53.0).
	sharing, err := imageExportSharingPayload(args)
	if err != nil {
		return "", err
	}
	for k, v := range sharing {
		payload[k] = v
	}
	passphrase, _ := args["passphrase"].(string)
	if passphrase != "" {
		payload["passphrase"] = passphrase
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("failed to marshal request: %w", err)
	}

	data, err := makeAPIRequest("POST", "/v1/restore/image", body)
	if err != nil {
		return "", redactSecrets(err, passphrase)
	}

	var result ImageExport
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	redactImageExportSecrets(&result, args)
	jsonData, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}

	return string(jsonData), nil
}

func deleteImageExport(args map[string]interface{}) (string, error) {
	imageExportID, ok := args["image_export_id"].(string)
	if !ok {
		return "", fmt.Errorf("image_export_id is required")
	}

	endpoint := fmt.Sprintf("/v1/restore/image/%s", imageExportID)
	_, err := makeAPIRequest("DELETE", endpoint, nil)
	if err != nil {
		return "", err
	}

	return deletedResponse(args, "image_export_id")
}

func browseImageExport(args map[string]interface{}) (string, error) {
	imageExportID, ok := args["image_export_id"].(string)
	if !ok {
		return "", fmt.Errorf("image_export_id is required")
	}

	params := url.Values{}

	if limit, ok := args["limit"]; ok {
		if l, ok := limit.(float64); ok {
			params.Set("limit", strconv.Itoa(int(l)))
		}
	}
	if offset, ok := args["offset"]; ok {
		if o, ok := offset.(float64); ok {
			params.Set("offset", strconv.Itoa(int(o)))
		}
	}

	endpoint := fmt.Sprintf("/v1/restore/image/%s/browse", imageExportID)
	if len(params) > 0 {
		endpoint += "?" + params.Encode()
	}

	data, err := makeAPIRequest("GET", endpoint, nil)
	if err != nil {
		return "", err
	}

	var result PaginatedResponse[ImageExportEntry]
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	enhancedResult := map[string]interface{}{
		"pagination": result.Pagination,
		"data":       result.Data,
		"_metadata": map[string]interface{}{
			"primary_identifier":    "disk_id",
			"presentation_guidance": "Available disk images from the export. Use download_uris to download image files.",
			"workflow_guidance":     "Each disk from the original system becomes a separate downloadable image file.",
		},
	}

	jsonData, err := json.MarshalIndent(enhancedResult, "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}

	return string(jsonData), nil
}

// Virtual machine API functions
func listVirtualMachines(args map[string]interface{}) (string, error) {
	params := url.Values{}

	if limit, ok := args["limit"]; ok {
		if l, ok := limit.(float64); ok {
			params.Set("limit", strconv.Itoa(int(l)))
		}
	}
	if offset, ok := args["offset"]; ok {
		if o, ok := offset.(float64); ok {
			params.Set("offset", strconv.Itoa(int(o)))
		}
	}
	if sortAsc, ok := args["sort_asc"]; ok {
		if sa, ok := sortAsc.(bool); ok {
			params.Set("sort_asc", strconv.FormatBool(sa))
		}
	}
	if sortBy, ok := args["sort_by"]; ok {
		if sb, ok := sortBy.(string); ok {
			params.Set("sort_by", sb)
		}
	} else {
		params.Set("sort_by", "created")
	}

	endpoint := "/v1/restore/virt"
	if len(params) > 0 {
		endpoint += "?" + params.Encode()
	}

	data, err := makeAPIRequestContext(requestContext(args), "GET", endpoint, nil)
	if err != nil {
		return "", err
	}

	var result PaginatedResponse[VirtualMachine]
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	// Process each VM to add VNC viewer URLs
	enhancedVMs := make([]map[string]interface{}, len(result.Data))
	for i, vm := range result.Data {
		vmMap := map[string]interface{}{
			"virt_id":        vm.VirtID,
			"device_id":      vm.DeviceID,
			"agent_id":       vm.AgentID,
			"snapshot_id":    vm.SnapshotID,
			"state":          vm.State,
			"created_at":     vm.CreatedAt,
			"expires_at":     vm.ExpiresAt,
			"cpu_count":      vm.CPUCount,
			"memory_in_mb":   vm.MemoryInMB,
			"disk_bus":       vm.DiskBus,
			"network_model":  vm.NetworkModel,
			"network_type":   vm.NetworkType,
			"network_source": vm.NetworkSource,
			"ip_address":     vm.IPAddress,
			"mac_address":    vm.MACAddress,
			"rdp_endpoint":   vm.RDPEndpoint,
			"purpose":        vm.Purpose,
			"vnc_enabled":    vm.VNCEnabled,
			"vnc":            vm.VNC,
			"vnc_password":   vm.VNCPassword,
		}

		// Optional slide.recipes viewer link (--external-helpers + include_secrets).
		attachVNCViewerURL(vmMap, vm, args)

		enhancedVMs[i] = vmMap
	}

	enhancedResult := map[string]interface{}{
		"pagination": result.Pagination,
		"data":       enhancedVMs,
		"_metadata": map[string]interface{}{
			"primary_identifier":     "virt_id",
			"presentation_guidance":  "Virtual machines created from snapshots for testing or disaster recovery.",
			"workflow_guidance":      "VMs can be started/stopped and accessed via VNC. Great for testing backups before full restore.",
			"console_access":         vncConsoleGuidance,
			"network_configuration":  "When creating new VMs (slide_recovery boot_vm), network_type 'network-nat-shared' (NAT with internet access) suits most cases.",
			"network_type_reference": "Valid network_type values: 'network-none', 'network-nat-shared' (recommended), 'network-nat-isolated', 'network-hostonly', 'bridge', 'network-id' (needs network_source).",
			"network_dependencies":   "IMPORTANT: For network_type 'network-id', create the DR network first (slide_recovery create_network) and pass its network_id as network_source. Built-in network types do not require pre-existing networks.",
			"network_clarification":  "IMPORTANT: If networks allready exist ask the user for clarification if they want the VM to be connected to the network. They don't specify at creation time okay to just go with network-nat-shared",
			"deployment_awareness":   "Each VM's device_id indicates where it's running. When referencing VMs to users, be aware that some may be running locally on their devices while others may be running in the cloud, depending on which device_id was used during creation.",
		},
	}

	jsonData, err := json.MarshalIndent(redactResponseSecrets(enhancedResult, args), "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}

	return string(jsonData), nil
}

func getVirtualMachine(args map[string]interface{}) (string, error) {
	virtID, ok := args["virt_id"].(string)
	if !ok {
		return "", fmt.Errorf("virt_id is required")
	}

	endpoint := fmt.Sprintf("/v1/restore/virt/%s", virtID)
	data, err := makeAPIRequestContext(requestContext(args), "GET", endpoint, nil)
	if err != nil {
		return "", err
	}

	var result VirtualMachine
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	// Generate VNC viewer URL if websocket URI is available
	enhancedResult := map[string]interface{}{
		"virt_id":         result.VirtID,
		"device_id":       result.DeviceID,
		"agent_id":        result.AgentID,
		"snapshot_id":     result.SnapshotID,
		"state":           result.State,
		"created_at":      result.CreatedAt,
		"expires_at":      result.ExpiresAt,
		"cpu_count":       result.CPUCount,
		"memory_in_mb":    result.MemoryInMB,
		"disk_bus":        result.DiskBus,
		"network_model":   result.NetworkModel,
		"network_type":    result.NetworkType,
		"network_source":  result.NetworkSource,
		"ip_address":      result.IPAddress,
		"mac_address":     result.MACAddress,
		"rdp_endpoint":    result.RDPEndpoint,
		"purpose":         result.Purpose,
		"vnc_enabled":     result.VNCEnabled,
		"force_boot_menu": result.ForceBootMenu,
		"vnc":             result.VNC,
		"vnc_password":    result.VNCPassword,
		"_metadata": map[string]interface{}{
			"primary_identifier":    "virt_id",
			"presentation_guidance": "When referring to the virtual machine, use the virt_id as the primary identifier. Virtual machine IDs are internal identifiers not commonly used by humans.",
			"console_access":        vncConsoleGuidance,
			"deployment_location":   "The device_id field indicates where this VM is running. If this matches the original agent's device_id, it's running locally. If different, it's likely running in the cloud.",
		},
	}

	attachVNCViewerURL(enhancedResult, result, args)

	jsonData, err := json.MarshalIndent(redactResponseSecrets(enhancedResult, args), "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}

	return string(jsonData), nil
}

func createVirtualMachine(args map[string]interface{}) (string, error) {
	snapshotID, ok := args["snapshot_id"].(string)
	if !ok {
		return "", fmt.Errorf("snapshot_id is required")
	}
	deviceID, ok := args["device_id"].(string)
	if !ok {
		return "", fmt.Errorf("device_id is required")
	}

	payload := map[string]interface{}{
		"snapshot_id": snapshotID,
		"device_id":   deviceID,
	}

	// Add optional parameters
	if cpuCount, ok := args["cpu_count"]; ok {
		payload["cpu_count"] = cpuCount
	}
	if memoryInMB, ok := args["memory_in_mb"]; ok {
		payload["memory_in_mb"] = memoryInMB
	}
	if diskBus, ok := args["disk_bus"]; ok {
		payload["disk_bus"] = diskBus
	}
	if networkModel, ok := args["network_model"]; ok {
		payload["network_model"] = networkModel
	}
	if networkType, ok := args["network_type"]; ok {
		payload["network_type"] = networkType
	}
	if networkSource, ok := args["network_source"]; ok {
		payload["network_source"] = networkSource
	}
	if bootMods, ok := args["boot_mods"]; ok {
		payload["boot_mods"] = bootMods
	}
	// Request fields present in the spec since before v1.27 that were
	// previously dropped: purpose, force_boot_menu, vnc_enabled, passphrase.
	if purpose, ok := args["purpose"].(string); ok && purpose != "" {
		payload["purpose"] = purpose
	}
	if v, ok := args["force_boot_menu"].(bool); ok {
		payload["force_boot_menu"] = v
	}
	if v, ok := args["vnc_enabled"].(bool); ok {
		payload["vnc_enabled"] = v
	}
	passphrase, _ := args["passphrase"].(string)
	if passphrase != "" {
		payload["passphrase"] = passphrase
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("failed to marshal request: %w", err)
	}

	data, err := makeAPIRequest("POST", "/v1/restore/virt", body)
	if err != nil {
		return "", redactSecrets(err, passphrase)
	}

	var result VirtualMachine
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	// Generate VNC viewer URL if websocket URI is available
	enhancedResult := map[string]interface{}{
		"virt_id":         result.VirtID,
		"device_id":       result.DeviceID,
		"agent_id":        result.AgentID,
		"snapshot_id":     result.SnapshotID,
		"state":           result.State,
		"created_at":      result.CreatedAt,
		"expires_at":      result.ExpiresAt,
		"cpu_count":       result.CPUCount,
		"memory_in_mb":    result.MemoryInMB,
		"disk_bus":        result.DiskBus,
		"network_model":   result.NetworkModel,
		"network_type":    result.NetworkType,
		"network_source":  result.NetworkSource,
		"ip_address":      result.IPAddress,
		"mac_address":     result.MACAddress,
		"rdp_endpoint":    result.RDPEndpoint,
		"purpose":         result.Purpose,
		"vnc_enabled":     result.VNCEnabled,
		"force_boot_menu": result.ForceBootMenu,
		"vnc":             result.VNC,
		"vnc_password":    result.VNCPassword,
		"_metadata": map[string]interface{}{
			"primary_identifier":       "virt_id",
			"presentation_guidance":    "When referring to the virtual machine, use the virt_id as the primary identifier. Virtual machine IDs are internal identifiers not commonly used by humans.",
			"vm_control":               "Control the VM with slide_recovery update_vm (state running/stopped/paused, cpu_count, memory_in_mb, network, expires_at).",
			"resource_guidance":        "For optimal performance, 8192MB of RAM is recommended for most VMs. Adjust it with slide_recovery update_vm.",
			"console_access":           vncConsoleGuidance,
			"network_configuration":    "network_type 'network-nat-shared' (NAT with internet access) suits most cases.",
			"network_type_options":     "Valid network_type values: 'network-none' (no networking), 'network-nat-shared' (recommended default), 'network-nat-isolated' (NAT, no internet), 'network-hostonly', 'bridge' (direct LAN access), 'network-id' (a DR network, passed as network_source)",
			"network_best_practices":   "Always specify network_type explicitly. Use 'network-nat-shared' unless you have specific requirements for isolation or LAN bridging. The network_model should typically be 'virtio' for best performance.",
			"network_dependencies":     "IMPORTANT: For network_type 'network-id', create the DR network first (slide_recovery create_network) and pass its network_id as network_source. Built-in network types do not require pre-existing networks.",
			"network_clarification":    "IMPORTANT: If the user hasn't specified their networking requirements clearly, ask for clarification about whether they need internet access, LAN connectivity, or custom network isolation before choosing network_type. Don't assume their networking needs.",
			"client_id_matching":       "CRITICAL: With network_type 'network-id', the DR network's client_id must match the client of the protected system being booted (a network with client_id '' only serves systems with no client). Verify this before booting into a DR network.",
			"deployment_location":      "IMPORTANT: Always inform the user whether this VM was deployed locally or in the cloud. Check if the device_id used matches the original agent's device (local) or is a different device from the snapshot locations (cloud). Users need to know where their VM is running.",
			"deployment_communication": "When presenting VM creation results to users, clearly state: 'Your virtual machine has been created and will run [locally on your device / in the cloud]' based on the device_id selection.",
		},
	}

	attachVNCViewerURL(enhancedResult, result, args)

	jsonData, err := json.MarshalIndent(redactResponseSecrets(enhancedResult, args), "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}

	return string(jsonData), nil
}

func updateVirtualMachine(args map[string]interface{}) (string, error) {
	virtID, ok := args["virt_id"].(string)
	if !ok {
		return "", fmt.Errorf("virt_id is required")
	}

	payload := make(map[string]interface{})

	if state, ok := args["state"]; ok {
		payload["state"] = state
	}
	if expiresAt, ok := args["expires_at"]; ok {
		payload["expires_at"] = expiresAt
	}
	if memoryInMB, ok := args["memory_in_mb"]; ok {
		payload["memory_in_mb"] = memoryInMB
	}
	if cpuCount, ok := args["cpu_count"]; ok {
		payload["cpu_count"] = cpuCount
	}
	for _, key := range []string{"network_model", "network_type", "network_source", "purpose"} {
		if v, ok := args[key].(string); ok && v != "" {
			payload[key] = v
		}
	}
	for _, key := range []string{"force_boot_menu", "vnc_enabled"} {
		if v, ok := args[key].(bool); ok {
			payload[key] = v
		}
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("failed to marshal request: %w", err)
	}

	endpoint := fmt.Sprintf("/v1/restore/virt/%s", virtID)
	data, err := makeAPIRequest("PATCH", endpoint, body)
	if err != nil {
		return "", err
	}

	var result VirtualMachine
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	// Generate VNC viewer URL if websocket URI is available
	enhancedResult := map[string]interface{}{
		"virt_id":         result.VirtID,
		"device_id":       result.DeviceID,
		"agent_id":        result.AgentID,
		"snapshot_id":     result.SnapshotID,
		"state":           result.State,
		"created_at":      result.CreatedAt,
		"expires_at":      result.ExpiresAt,
		"cpu_count":       result.CPUCount,
		"memory_in_mb":    result.MemoryInMB,
		"disk_bus":        result.DiskBus,
		"network_model":   result.NetworkModel,
		"network_type":    result.NetworkType,
		"network_source":  result.NetworkSource,
		"ip_address":      result.IPAddress,
		"mac_address":     result.MACAddress,
		"rdp_endpoint":    result.RDPEndpoint,
		"purpose":         result.Purpose,
		"vnc_enabled":     result.VNCEnabled,
		"force_boot_menu": result.ForceBootMenu,
		"vnc":             result.VNC,
		"vnc_password":    result.VNCPassword,
		"_metadata": map[string]interface{}{
			"primary_identifier":    "virt_id",
			"presentation_guidance": "When referring to the virtual machine, use the virt_id as the primary identifier. Virtual machine IDs are internal identifiers not commonly used by humans.",
			"console_access":        vncConsoleGuidance,
			"deployment_location":   "The device_id field indicates where this VM is running. If this matches the original agent's device_id, it's running locally. If different, it's likely running in the cloud.",
		},
	}

	attachVNCViewerURL(enhancedResult, result, args)

	jsonData, err := json.MarshalIndent(redactResponseSecrets(enhancedResult, args), "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}

	return string(jsonData), nil
}

func deleteVirtualMachine(args map[string]interface{}) (string, error) {
	virtID, ok := args["virt_id"].(string)
	if !ok {
		return "", fmt.Errorf("virt_id is required")
	}

	endpoint := fmt.Sprintf("/v1/restore/virt/%s", virtID)
	_, err := makeAPIRequest("DELETE", endpoint, nil)
	if err != nil {
		return "", err
	}

	return deletedResponse(args, "virt_id")
}

func generateRDPBookmark(args map[string]interface{}) (string, error) {
	virtID, ok := args["virt_id"].(string)
	if !ok {
		return "", fmt.Errorf("virt_id is required")
	}

	// Get VM details first
	endpoint := fmt.Sprintf("/v1/restore/virt/%s", virtID)
	data, err := makeAPIRequestContext(requestContext(args), "GET", endpoint, nil)
	if err != nil {
		return "", err
	}

	var vm VirtualMachine
	if err := json.Unmarshal(data, &vm); err != nil {
		return "", fmt.Errorf("failed to parse VM response: %w", err)
	}

	// Check if RDP endpoint is available
	if vm.RDPEndpoint == nil || *vm.RDPEndpoint == "" {
		return "", fmt.Errorf("RDP endpoint not available for this virtual machine")
	}

	// Generate RDP file content
	rdpContent := fmt.Sprintf(`screen mode id:i:2
use multimon:i:0
desktopwidth:i:1920
desktopheight:i:1080
session bpp:i:32
winposstr:s:0,3,0,0,800,600
compression:i:1
keyboardhook:i:2
audiocapturemode:i:0
videoplaybackmode:i:1
connection type:i:7
networkautodetect:i:1
bandwidthautodetect:i:1
displayconnectionbar:i:1
enableworkspacereconnect:i:0
disable wallpaper:i:0
allow font smoothing:i:0
allow desktop composition:i:0
disable full window drag:i:1
disable menu anims:i:1
disable themes:i:0
disable cursor setting:i:0
bitmapcachepersistenable:i:1
full address:s:%s
audiomode:i:0
redirectprinters:i:1
redirectcomports:i:0
redirectsmartcards:i:1
redirectclipboard:i:1
redirectposdevices:i:0
autoreconnection enabled:i:1
authentication level:i:2
prompt for credentials:i:1
negotiate security layer:i:1
remoteapplicationmode:i:0
alternate shell:s:
shell working directory:s:
gatewayhostname:s:
gatewayusagemethod:i:4
gatewaycredentialssource:i:4
gatewayprofileusagemethod:i:0
promptcredentialonce:i:0
gatewaybrokeringtype:i:0
use redirection server name:i:0
rdgiskdcproxy:i:0
kdcproxyname:s:
`, *vm.RDPEndpoint)

	// The .rdp content is always returned inline. Uploading it to the
	// third-party slide.recipes cache (public link, 1 hour) happens only
	// when the operator opted in with --external-helpers.
	metadata := map[string]interface{}{
		"usage_instructions": "Save the 'content' field to a file with the suggested 'filename', then double-click the .rdp file to connect to the virtual machine.",
		"file_format":        "This generates a standard Windows Remote Desktop Connection (.rdp) file that can be used with any RDP client.",
		"connection_info":    fmt.Sprintf("This bookmark will connect to: %s", *vm.RDPEndpoint),
		"security_note":      "You will be prompted for credentials when connecting. Use the Windows account credentials from the original system.",
	}
	result := map[string]interface{}{
		"virt_id":      vm.VirtID,
		"rdp_endpoint": *vm.RDPEndpoint,
		"filename":     fmt.Sprintf("slide-vm-%s.rdp", vm.VirtID),
		"content":      rdpContent,
		"content_type": "application/rdp",
		"_metadata":    metadata,
	}

	if externalHelpersEnabled() {
		rdpID, cacheErr := storeRDPInCache(requestContext(args), rdpContent)
		if cacheErr != nil {
			// Never write to stdout here: it is the MCP JSON-RPC stream.
			stderrLogger.Printf("slide-mcp-server: external helper: could not upload RDP bookmark to slide.recipes: %v\n", cacheErr)
			metadata["download_note"] = "The optional slide.recipes download link could not be created; use the inline content instead."
		} else {
			downloadURL := rdpCacheDownloadURL(rdpID)
			result["download_url"] = downloadURL
			result["rdp_cache_id"] = rdpID
			metadata["download_instructions"] = fmt.Sprintf("Third-party link on slide.recipes (enabled with --external-helpers): %s. Anyone with the link can download this .rdp file for 1 hour.", downloadURL)
			metadata["alternative_usage"] = "Either save the 'content' field manually or use the 'download_url' for direct download."
		}
	}

	jsonData, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}

	return string(jsonData), nil
}

// User API functions
func listUsers(args map[string]interface{}) (string, error) {
	params := url.Values{}

	if limit, ok := args["limit"]; ok {
		if l, ok := limit.(float64); ok {
			params.Set("limit", strconv.Itoa(int(l)))
		}
	}
	if offset, ok := args["offset"]; ok {
		if o, ok := offset.(float64); ok {
			params.Set("offset", strconv.Itoa(int(o)))
		}
	}
	if sortAsc, ok := args["sort_asc"]; ok {
		if sa, ok := sortAsc.(bool); ok {
			params.Set("sort_asc", strconv.FormatBool(sa))
		}
	}
	if sortBy, ok := args["sort_by"]; ok {
		if sb, ok := sortBy.(string); ok {
			params.Set("sort_by", sb)
		}
	} else {
		params.Set("sort_by", "id")
	}

	endpoint := "/v1/user"
	if len(params) > 0 {
		endpoint += "?" + params.Encode()
	}

	data, err := makeAPIRequest("GET", endpoint, nil)
	if err != nil {
		return "", err
	}

	var result PaginatedResponse[User]
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	enhancedResult := map[string]interface{}{
		"pagination": result.Pagination,
		"data":       result.Data,
		"_metadata": map[string]interface{}{
			"primary_identifier":    "display_name",
			"presentation_guidance": "Users with access to the Slide system. Check role_id for permissions level.",
			"workflow_guidance":     "Users can be account owners, admins, technicians, or read-only. Email is used for notifications.",
		},
	}

	jsonData, err := json.MarshalIndent(enhancedResult, "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}

	return string(jsonData), nil
}

func getUser(args map[string]interface{}) (string, error) {
	userID, ok := args["user_id"].(string)
	if !ok {
		return "", fmt.Errorf("user_id is required")
	}

	endpoint := fmt.Sprintf("/v1/user/%s", userID)
	data, err := makeAPIRequest("GET", endpoint, nil)
	if err != nil {
		return "", err
	}

	var result User
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	jsonData, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}

	return string(jsonData), nil
}

// Alert API functions
func listAlerts(args map[string]interface{}) (string, error) {
	params := url.Values{}

	if limit, ok := args["limit"]; ok {
		if l, ok := limit.(float64); ok {
			params.Set("limit", strconv.Itoa(int(l)))
		}
	}
	if offset, ok := args["offset"]; ok {
		if o, ok := offset.(float64); ok {
			params.Set("offset", strconv.Itoa(int(o)))
		}
	}
	if deviceID, ok := args["device_id"]; ok {
		if did, ok := deviceID.(string); ok {
			params.Set("device_id", did)
		}
	}
	if agentID, ok := args["agent_id"]; ok {
		if aid, ok := agentID.(string); ok {
			params.Set("agent_id", aid)
		}
	}
	// v1.53.0 filters (client/hypervisor/tenant, alert_type, category,
	// priority, created_after/before) live in tools_alerts.go.
	addAlertFilterParams(params, args)
	if resolved, ok := args["resolved"]; ok {
		if r, ok := resolved.(bool); ok {
			params.Set("resolved", strconv.FormatBool(r))
		}
	}
	if sortAsc, ok := args["sort_asc"]; ok {
		if sa, ok := sortAsc.(bool); ok {
			params.Set("sort_asc", strconv.FormatBool(sa))
		}
	}
	if sortBy, ok := args["sort_by"]; ok {
		if sb, ok := sortBy.(string); ok {
			params.Set("sort_by", sb)
		}
	} else {
		params.Set("sort_by", "created")
	}

	endpoint := "/v1/alert"
	if len(params) > 0 {
		endpoint += "?" + params.Encode()
	}

	data, err := makeAPIRequest("GET", endpoint, nil)
	if err != nil {
		return "", err
	}

	var result PaginatedResponse[Alert]
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	enhancedResult := map[string]interface{}{
		"pagination": result.Pagination,
		"data":       result.Data,
		"_metadata": map[string]interface{}{
			"primary_identifier":    "alert_id",
			"presentation_guidance": "System alerts for devices not checking in, failed backups, storage issues, etc.",
			"workflow_guidance":     "Alerts can be resolved manually. Check alert_type for the specific issue and alert_fields for details.",
		},
	}

	jsonData, err := json.MarshalIndent(enhancedResult, "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}

	return string(jsonData), nil
}

func getAlert(args map[string]interface{}) (string, error) {
	alertID, ok := args["alert_id"].(string)
	if !ok {
		return "", fmt.Errorf("alert_id is required")
	}

	endpoint := fmt.Sprintf("/v1/alert/%s", alertID)
	data, err := makeAPIRequest("GET", endpoint, nil)
	if err != nil {
		return "", err
	}

	var result Alert
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	jsonData, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}

	return string(jsonData), nil
}

func updateAlert(args map[string]interface{}) (string, error) {
	alertID, ok := args["alert_id"].(string)
	if !ok {
		return "", fmt.Errorf("alert_id is required")
	}
	resolved, ok := args["resolved"].(bool)
	if !ok {
		return "", fmt.Errorf("resolved is required")
	}

	payload := map[string]interface{}{
		"resolved": resolved,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("failed to marshal request: %w", err)
	}

	endpoint := fmt.Sprintf("/v1/alert/%s", alertID)
	data, err := makeAPIRequest("PATCH", endpoint, body)
	if err != nil {
		return "", err
	}

	var result Alert
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	jsonData, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}

	return string(jsonData), nil
}

// Account API functions
func listAccounts(args map[string]interface{}) (string, error) {
	params := url.Values{}

	if limit, ok := args["limit"]; ok {
		if l, ok := limit.(float64); ok {
			params.Set("limit", strconv.Itoa(int(l)))
		}
	}
	if offset, ok := args["offset"]; ok {
		if o, ok := offset.(float64); ok {
			params.Set("offset", strconv.Itoa(int(o)))
		}
	}
	if sortAsc, ok := args["sort_asc"]; ok {
		if sa, ok := sortAsc.(bool); ok {
			params.Set("sort_asc", strconv.FormatBool(sa))
		}
	}
	if sortBy, ok := args["sort_by"]; ok {
		if sb, ok := sortBy.(string); ok {
			params.Set("sort_by", sb)
		}
	} else {
		params.Set("sort_by", "name")
	}

	endpoint := "/v1/account"
	if len(params) > 0 {
		endpoint += "?" + params.Encode()
	}

	data, err := makeAPIRequest("GET", endpoint, nil)
	if err != nil {
		return "", err
	}

	var result PaginatedResponse[Account]
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	enhancedResult := map[string]interface{}{
		"pagination": result.Pagination,
		"data":       result.Data,
		"_metadata": map[string]interface{}{
			"primary_identifier":    "account_name",
			"presentation_guidance": "Billing accounts that contain devices and users. Each account has contact info and alert settings.",
			"workflow_guidance":     "Accounts are the top-level organization unit. Devices and users belong to accounts.",
		},
	}

	jsonData, err := json.MarshalIndent(enhancedResult, "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}

	return string(jsonData), nil
}

func getAccount(args map[string]interface{}) (string, error) {
	accountID, ok := args["account_id"].(string)
	if !ok {
		return "", fmt.Errorf("account_id is required")
	}

	endpoint := fmt.Sprintf("/v1/account/%s", accountID)
	data, err := makeAPIRequest("GET", endpoint, nil)
	if err != nil {
		return "", err
	}

	var result Account
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	jsonData, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}

	return string(jsonData), nil
}

func updateAccount(args map[string]interface{}) (string, error) {
	accountID, ok := args["account_id"].(string)
	if !ok {
		return "", fmt.Errorf("account_id is required")
	}
	alertEmails, ok := args["alert_emails"].([]interface{})
	if !ok {
		return "", fmt.Errorf("alert_emails is required")
	}

	// Convert []interface{} to []string
	emailStrings := make([]string, len(alertEmails))
	for i, email := range alertEmails {
		if emailStr, ok := email.(string); ok {
			emailStrings[i] = emailStr
		} else {
			return "", fmt.Errorf("alert_emails must be an array of strings")
		}
	}

	payload := map[string]interface{}{
		"alert_emails": emailStrings,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("failed to marshal request: %w", err)
	}

	endpoint := fmt.Sprintf("/v1/account/%s", accountID)
	data, err := makeAPIRequest("PATCH", endpoint, body)
	if err != nil {
		return "", err
	}

	var result Account
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	jsonData, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}

	return string(jsonData), nil
}

// Client API functions
func listClients(args map[string]interface{}) (string, error) {
	params := url.Values{}

	if limit, ok := args["limit"]; ok {
		if l, ok := limit.(float64); ok {
			params.Set("limit", strconv.Itoa(int(l)))
		}
	}
	if offset, ok := args["offset"]; ok {
		if o, ok := offset.(float64); ok {
			params.Set("offset", strconv.Itoa(int(o)))
		}
	}
	if sortAsc, ok := args["sort_asc"]; ok {
		if sa, ok := sortAsc.(bool); ok {
			params.Set("sort_asc", strconv.FormatBool(sa))
		}
	}
	if sortBy, ok := args["sort_by"]; ok {
		if sb, ok := sortBy.(string); ok {
			params.Set("sort_by", sb)
		}
	} else {
		params.Set("sort_by", "id")
	}

	endpoint := "/v1/client"
	if len(params) > 0 {
		endpoint += "?" + params.Encode()
	}

	data, err := makeAPIRequest("GET", endpoint, nil)
	if err != nil {
		return "", err
	}

	var result PaginatedResponse[Client]
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	enhancedResult := map[string]interface{}{
		"pagination": result.Pagination,
		"data":       result.Data,
		"_metadata": map[string]interface{}{
			"primary_identifier":    "name",
			"presentation_guidance": "Clients represent end customers or organizational units within an MSP environment.",
			"workflow_guidance":     "Clients group devices and agents for easier management. Useful for MSPs managing multiple customers.",
		},
	}

	jsonData, err := json.MarshalIndent(enhancedResult, "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}

	return string(jsonData), nil
}

func getClient(args map[string]interface{}) (string, error) {
	clientID, ok := args["client_id"].(string)
	if !ok {
		return "", fmt.Errorf("client_id is required")
	}

	endpoint := fmt.Sprintf("/v1/client/%s", clientID)
	data, err := makeAPIRequest("GET", endpoint, nil)
	if err != nil {
		return "", err
	}

	var result Client
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	jsonData, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}

	return string(jsonData), nil
}

func createClient(args map[string]interface{}) (string, error) {
	name, ok := args["name"].(string)
	if !ok {
		return "", fmt.Errorf("name is required")
	}

	payload := map[string]interface{}{
		"name": name,
	}

	if comments, ok := args["comments"]; ok {
		payload["comments"] = comments
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("failed to marshal request: %w", err)
	}

	data, err := makeAPIRequest("POST", "/v1/client", body)
	if err != nil {
		return "", err
	}

	var result Client
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	jsonData, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}

	return string(jsonData), nil
}

func updateClient(args map[string]interface{}) (string, error) {
	clientID, ok := args["client_id"].(string)
	if !ok {
		return "", fmt.Errorf("client_id is required")
	}

	payload := make(map[string]interface{})

	if name, ok := args["name"]; ok {
		payload["name"] = name
	}
	if comments, ok := args["comments"]; ok {
		payload["comments"] = comments
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("failed to marshal request: %w", err)
	}

	endpoint := fmt.Sprintf("/v1/client/%s", clientID)
	data, err := makeAPIRequest("PATCH", endpoint, body)
	if err != nil {
		return "", err
	}

	var result Client
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	jsonData, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}

	return string(jsonData), nil
}

func deleteClient(args map[string]interface{}) (string, error) {
	clientID, ok := args["client_id"].(string)
	if !ok {
		return "", fmt.Errorf("client_id is required")
	}

	endpoint := fmt.Sprintf("/v1/client/%s", clientID)
	_, err := makeAPIRequest("DELETE", endpoint, nil)
	if err != nil {
		return "", err
	}

	return deletedResponse(args, "client_id")
}

// Network API functions
func listNetworks(args map[string]interface{}) (string, error) {
	params := url.Values{}

	if limit, ok := args["limit"]; ok {
		if l, ok := limit.(float64); ok {
			params.Set("limit", strconv.Itoa(int(l)))
		}
	}
	if offset, ok := args["offset"]; ok {
		if o, ok := offset.(float64); ok {
			params.Set("offset", strconv.Itoa(int(o)))
		}
	}
	if sortAsc, ok := args["sort_asc"]; ok {
		if sa, ok := sortAsc.(bool); ok {
			params.Set("sort_asc", strconv.FormatBool(sa))
		}
	}
	if sortBy, ok := args["sort_by"]; ok {
		if sb, ok := sortBy.(string); ok {
			params.Set("sort_by", sb)
		}
	} else {
		params.Set("sort_by", "id")
	}

	endpoint := "/v1/network"
	if len(params) > 0 {
		endpoint += "?" + params.Encode()
	}

	data, err := makeAPIRequestContext(requestContext(args), "GET", endpoint, nil)
	if err != nil {
		return "", err
	}

	var result PaginatedResponse[Network]
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	// Process networks to include WireGuard configs for peers
	enhancedNetworks := make([]map[string]interface{}, len(result.Data))
	for i, network := range result.Data {
		enhancedNetwork := map[string]interface{}{
			"network_id":         network.NetworkID,
			"type":               network.Type,
			"name":               network.Name,
			"comments":           network.Comments,
			"bridge_device_id":   network.BridgeDeviceID,
			"router_prefix":      network.RouterPrefix,
			"dhcp":               network.DHCP,
			"dhcp_range_start":   network.DHCPRangeStart,
			"dhcp_range_end":     network.DHCPRangeEnd,
			"nameservers":        network.Nameservers,
			"internet":           network.Internet,
			"connected_virt_ids": network.ConnectedVirtIDs,
			"ipsec_conns":        network.IPSecConns,
			"port_forwards":      network.PortForwards,
			"wg":                 network.WG,
			"wg_prefix":          network.WGPrefix,
			"wg_public_key":      network.WGPublicKey,
			"client_id":          network.ClientID,
		}

		// Process WireGuard peers to include config files
		if len(network.WGPeers) > 0 {
			enhancedWGPeers := make([]map[string]interface{}, len(network.WGPeers))

			for j, peer := range network.WGPeers {
				enhancedPeer := map[string]interface{}{
					"wg_peer_id":        peer.WGPeerID,
					"peer_name":         peer.PeerName,
					"wg_public_key":     peer.WGPublicKey,
					"wg_private_key":    peer.WGPrivateKey,
					"wg_address":        peer.WGAddress,
					"wg_endpoint":       peer.WGEndpoint,
					"remote_networks":   peer.RemoteNetworks,
					"_wireguard_config": generateWireGuardConfig(peer, network.WGPublicKey, network.WGPrefix),
				}
				enhancedWGPeers[j] = enhancedPeer
			}
			enhancedNetwork["wg_peers"] = enhancedWGPeers
		} else {
			enhancedNetwork["wg_peers"] = network.WGPeers
		}

		enhancedNetworks[i] = enhancedNetwork
	}

	enhancedResult := map[string]interface{}{
		"pagination": result.Pagination,
		"data":       enrichWithClientNameContext(requestContext(args), enhancedNetworks),
		"_metadata": map[string]interface{}{
			"primary_identifier":     "name",
			"presentation_guidance":  "Networks enable disaster recovery and isolated networking for virtual machines.",
			"workflow_guidance":      "Networks can be standard (isolated) or bridge-lan (connected to device LAN). Virtual machines can be connected to networks.",
			"wireguard_guidance":     "Networks with WireGuard enabled will have WG peers that include ready-to-use configuration files in the _wireguard_config field.",
			"creation_guidance":      "When creating new networks with slide_recovery create_network, ask users for clarification about configuration details rather than guessing. Key areas that often need clarification: network type (standard vs bridge-lan), bridge device selection, IP address ranges, DHCP configuration, internet access requirements, and WireGuard VPN needs.",
			"clarification_guidance": "IMPORTANT: Network configuration errors can cause serious connectivity issues. Always ask users to specify their requirements clearly before creating networks. Don't assume default values for critical settings like network type, IP addressing, or bridge device selection.",
			"client_id_matching":     "CRITICAL: When working with networks, agents and VMs assigned to the network MUST be part of the same client as the network. A network with client_id '' (empty string) can only be used with VMs that also have client_id ''. A network with a specific client_id can only be used with VMs that have the same client_id. Mismatched client IDs will cause network assignment failures.",
		},
	}

	jsonData, err := json.MarshalIndent(redactResponseSecrets(enhancedResult, args), "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}

	return string(jsonData), nil
}

func getNetwork(args map[string]interface{}) (string, error) {
	networkID, ok := args["network_id"].(string)
	if !ok {
		return "", fmt.Errorf("network_id is required")
	}

	endpoint := fmt.Sprintf("/v1/network/%s", networkID)
	data, err := makeAPIRequestContext(requestContext(args), "GET", endpoint, nil)
	if err != nil {
		return "", err
	}

	var result Network
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	// Enhanced result with WireGuard configs for peers
	enhancedResult := map[string]interface{}{
		"network_id":         result.NetworkID,
		"type":               result.Type,
		"name":               result.Name,
		"comments":           result.Comments,
		"bridge_device_id":   result.BridgeDeviceID,
		"router_prefix":      result.RouterPrefix,
		"dhcp":               result.DHCP,
		"dhcp_range_start":   result.DHCPRangeStart,
		"dhcp_range_end":     result.DHCPRangeEnd,
		"nameservers":        result.Nameservers,
		"internet":           result.Internet,
		"connected_virt_ids": result.ConnectedVirtIDs,
		"ipsec_conns":        result.IPSecConns,
		"port_forwards":      result.PortForwards,
		"wg":                 result.WG,
		"wg_prefix":          result.WGPrefix,
		"wg_public_key":      result.WGPublicKey,
		"client_id":          result.ClientID,
		"_metadata": map[string]interface{}{
			"primary_identifier":    "network_id",
			"presentation_guidance": "Network configuration with associated services and peers.",
			"wireguard_guidance":    "If this network has WireGuard enabled, WG peers will include ready-to-use configuration files in the _wireguard_config field.",
		},
	}

	// Process WireGuard peers to include config files
	if len(result.WGPeers) > 0 {
		enhancedWGPeers := make([]map[string]interface{}, len(result.WGPeers))

		for i, peer := range result.WGPeers {
			enhancedPeer := map[string]interface{}{
				"wg_peer_id":        peer.WGPeerID,
				"peer_name":         peer.PeerName,
				"wg_public_key":     peer.WGPublicKey,
				"wg_private_key":    peer.WGPrivateKey,
				"wg_address":        peer.WGAddress,
				"wg_endpoint":       peer.WGEndpoint,
				"remote_networks":   peer.RemoteNetworks,
				"_wireguard_config": generateWireGuardConfig(peer, result.WGPublicKey, result.WGPrefix),
			}
			enhancedWGPeers[i] = enhancedPeer
		}
		enhancedResult["wg_peers"] = enhancedWGPeers
	} else {
		enhancedResult["wg_peers"] = result.WGPeers
	}

	// Enrich with client name
	enrichedWithClient := enrichWithClientNameContext(requestContext(args), enhancedResult)

	jsonData, err := json.MarshalIndent(redactResponseSecrets(enrichedWithClient, args), "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}

	return string(jsonData), nil
}

func createNetwork(args map[string]interface{}) (string, error) {
	name, ok := args["name"].(string)
	if !ok {
		return "", fmt.Errorf("name is required")
	}
	networkType, ok := args["type"].(string)
	if !ok {
		return "", fmt.Errorf("type is required")
	}

	payload := map[string]interface{}{
		"name": name,
		"type": networkType,
	}

	// Add optional parameters
	if bridgeDeviceID, ok := args["bridge_device_id"]; ok {
		payload["bridge_device_id"] = bridgeDeviceID
	}
	if clientID, ok := args["client_id"]; ok {
		payload["client_id"] = clientID
	}
	if comments, ok := args["comments"]; ok {
		payload["comments"] = comments
	}
	if dhcp, ok := args["dhcp"]; ok {
		payload["dhcp"] = dhcp
	}
	if dhcpRangeStart, ok := args["dhcp_range_start"]; ok {
		payload["dhcp_range_start"] = dhcpRangeStart
	}
	if dhcpRangeEnd, ok := args["dhcp_range_end"]; ok {
		payload["dhcp_range_end"] = dhcpRangeEnd
	}
	if internet, ok := args["internet"]; ok {
		payload["internet"] = internet
	}
	if nameservers, ok := args["nameservers"]; ok {
		payload["nameservers"] = nameservers
	}
	if routerPrefix, ok := args["router_prefix"]; ok {
		if prefixStr, ok := routerPrefix.(string); ok {
			// Ensure router_prefix includes CIDR notation
			if prefixStr != "" && !strings.Contains(prefixStr, "/") {
				return "", fmt.Errorf("router_prefix is expecting CIDR notation for the routers IP address (e.g., '192.168.1.1/24')")
			}
			// Validate that router_prefix is not the network address
			if prefixStr != "" && strings.Contains(prefixStr, "/") {
				parts := strings.Split(prefixStr, "/")
				if len(parts) == 2 {
					ip := parts[0]
					// Check if the IP ends with .0, which would indicate a network address
					if strings.HasSuffix(ip, ".0") {
						return "", fmt.Errorf("router_prefix cannot be the network address (e.g., use '192.168.1.1/24' not '192.168.1.0/24')")
					}
				}
			}
		}
		payload["router_prefix"] = routerPrefix
	}
	if wg, ok := args["wg"]; ok {
		payload["wg"] = wg
	}
	if wgPrefix, ok := args["wg_prefix"]; ok {
		if prefixStr, ok := wgPrefix.(string); ok {
			// Ensure wg_prefix includes CIDR notation
			if prefixStr != "" && !strings.Contains(prefixStr, "/") {
				return "", fmt.Errorf("wg_prefix is expecting CIDR notation for the WireGuard IP address (e.g., '10.0.0.1/24')")
			}
		}
		payload["wg_prefix"] = wgPrefix
	}
	// Slide API v1.27.0: bridge-lan networks can be bound to a specific VLAN
	// tag on the bridge device.
	if vlanTag, ok := args["vlan_tag"]; ok {
		payload["vlan_tag"] = vlanTag
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("failed to marshal request: %w", err)
	}

	data, err := makeAPIRequest("POST", "/v1/network", body)
	if err != nil {
		return "", err
	}

	var result Network
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	// Enhanced result with WireGuard configs for peers
	enhancedResult := map[string]interface{}{
		"network_id":         result.NetworkID,
		"type":               result.Type,
		"name":               result.Name,
		"comments":           result.Comments,
		"bridge_device_id":   result.BridgeDeviceID,
		"router_prefix":      result.RouterPrefix,
		"dhcp":               result.DHCP,
		"dhcp_range_start":   result.DHCPRangeStart,
		"dhcp_range_end":     result.DHCPRangeEnd,
		"nameservers":        result.Nameservers,
		"internet":           result.Internet,
		"connected_virt_ids": result.ConnectedVirtIDs,
		"ipsec_conns":        result.IPSecConns,
		"port_forwards":      result.PortForwards,
		"wg":                 result.WG,
		"wg_prefix":          result.WGPrefix,
		"wg_public_key":      result.WGPublicKey,
		"client_id":          result.ClientID,
		"_metadata": map[string]interface{}{
			"primary_identifier":     "network_id",
			"presentation_guidance":  "Network created successfully. You can now connect virtual machines to this network or configure additional services.",
			"next_steps":             "You can now create virtual machines using this network_id with network_type: 'network-id' and network_source: '" + result.NetworkID + "'",
			"router_prefix_guidance": "The router_prefix is the IP address of the router that will be used to connect to the network. It should NOT be the same as the network address (the first IP in the subnet). For example, use '192.168.1.1/24' not '192.168.1.0/24'.",
			"wireguard_guidance":     "If WireGuard is enabled, add VPN peers with slide_recovery create_wg_peer network_id=" + result.NetworkID + ".",
			"client_id_constraint":   "CRITICAL: This network can only be used with VMs and agents that have the same client_id. If this network has client_id '" + fmt.Sprintf("%v", result.ClientID) + "', then any VMs using network_type: 'network-id' with this network MUST also have the same client_id. Empty string client_id can only work with other empty string client_ids.",
			"clarification_guidance": "IMPORTANT: When creating networks, if you are unsure about any configuration details (network type, bridge device selection, DHCP settings, IP addressing, WireGuard configuration, etc.), it is always better to ask the user for clarification rather than guessing. Network configuration mistakes can cause connectivity issues that are difficult to troubleshoot.",
		},
	}

	// Process WireGuard peers to include config files (if any returned)
	if len(result.WGPeers) > 0 {
		enhancedWGPeers := make([]map[string]interface{}, len(result.WGPeers))

		for i, peer := range result.WGPeers {
			enhancedPeer := map[string]interface{}{
				"wg_peer_id":        peer.WGPeerID,
				"peer_name":         peer.PeerName,
				"wg_public_key":     peer.WGPublicKey,
				"wg_private_key":    peer.WGPrivateKey,
				"wg_address":        peer.WGAddress,
				"wg_endpoint":       peer.WGEndpoint,
				"remote_networks":   peer.RemoteNetworks,
				"_wireguard_config": generateWireGuardConfig(peer, result.WGPublicKey, result.WGPrefix),
			}
			enhancedWGPeers[i] = enhancedPeer
		}
		enhancedResult["wg_peers"] = enhancedWGPeers
	} else {
		enhancedResult["wg_peers"] = result.WGPeers
	}

	// Enrich with client name
	enrichedWithClient := enrichWithClientNameContext(requestContext(args), enhancedResult)

	jsonData, err := json.MarshalIndent(redactResponseSecrets(enrichedWithClient, args), "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}

	return string(jsonData), nil
}

func updateNetwork(args map[string]interface{}) (string, error) {
	networkID, ok := args["network_id"].(string)
	if !ok {
		return "", fmt.Errorf("network_id is required")
	}

	payload := make(map[string]interface{})

	// The bridged device is fixed at creation (PATCH /v1/network has no
	// bridge_device_id); refuse rather than silently dropping it.
	if v, ok := args["bridge_device_id"].(string); ok && v != "" {
		return "", fmt.Errorf("bridge_device_id cannot be changed on an existing DR network; create a new bridge-lan network with create_network instead")
	}
	if clientID, ok := args["client_id"]; ok {
		payload["client_id"] = clientID
	}
	if comments, ok := args["comments"]; ok {
		payload["comments"] = comments
	}
	if dhcp, ok := args["dhcp"]; ok {
		payload["dhcp"] = dhcp
	}
	if dhcpRangeStart, ok := args["dhcp_range_start"]; ok {
		payload["dhcp_range_start"] = dhcpRangeStart
	}
	if dhcpRangeEnd, ok := args["dhcp_range_end"]; ok {
		payload["dhcp_range_end"] = dhcpRangeEnd
	}
	if internet, ok := args["internet"]; ok {
		payload["internet"] = internet
	}
	if name, ok := args["name"]; ok {
		payload["name"] = name
	}
	if nameservers, ok := args["nameservers"]; ok {
		payload["nameservers"] = nameservers
	}
	if routerPrefix, ok := args["router_prefix"]; ok {
		if prefixStr, ok := routerPrefix.(string); ok {
			// Ensure router_prefix includes CIDR notation
			if prefixStr != "" && !strings.Contains(prefixStr, "/") {
				return "", fmt.Errorf("router_prefix must include subnet mask (e.g., '192.168.1.1/24')")
			}
			// Validate that router_prefix is not the network address
			if prefixStr != "" && strings.Contains(prefixStr, "/") {
				parts := strings.Split(prefixStr, "/")
				if len(parts) == 2 {
					ip := parts[0]
					// Check if the IP ends with .0, which would indicate a network address
					if strings.HasSuffix(ip, ".0") {
						return "", fmt.Errorf("router_prefix cannot be the network address (e.g., use '192.168.1.1/24' not '192.168.1.0/24')")
					}
				}
			}
		}
		payload["router_prefix"] = routerPrefix
	}
	if wg, ok := args["wg"]; ok {
		payload["wg"] = wg
	}
	if wgPrefix, ok := args["wg_prefix"]; ok {
		if prefixStr, ok := wgPrefix.(string); ok {
			// Ensure wg_prefix includes CIDR notation
			if prefixStr != "" && !strings.Contains(prefixStr, "/") {
				return "", fmt.Errorf("wg_prefix must include subnet mask (e.g., '10.0.0.1/24')")
			}
		}
		payload["wg_prefix"] = wgPrefix
	}
	// Slide API v1.27.0: bridge-lan networks can be re-bound to a specific
	// VLAN tag on the bridge device.
	if vlanTag, ok := args["vlan_tag"]; ok {
		payload["vlan_tag"] = vlanTag
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("failed to marshal request: %w", err)
	}

	endpoint := fmt.Sprintf("/v1/network/%s", networkID)
	data, err := makeAPIRequest("PATCH", endpoint, body)
	if err != nil {
		return "", err
	}

	var result Network
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	// Enhanced result with WireGuard configs for peers
	enhancedResult := map[string]interface{}{
		"network_id":         result.NetworkID,
		"type":               result.Type,
		"name":               result.Name,
		"comments":           result.Comments,
		"bridge_device_id":   result.BridgeDeviceID,
		"router_prefix":      result.RouterPrefix,
		"dhcp":               result.DHCP,
		"dhcp_range_start":   result.DHCPRangeStart,
		"dhcp_range_end":     result.DHCPRangeEnd,
		"nameservers":        result.Nameservers,
		"internet":           result.Internet,
		"connected_virt_ids": result.ConnectedVirtIDs,
		"ipsec_conns":        result.IPSecConns,
		"port_forwards":      result.PortForwards,
		"wg":                 result.WG,
		"wg_prefix":          result.WGPrefix,
		"wg_public_key":      result.WGPublicKey,
		"client_id":          result.ClientID,
		"_metadata": map[string]interface{}{
			"primary_identifier":    "network_id",
			"presentation_guidance": "Network updated successfully.",
			"wireguard_guidance":    "If WireGuard is enabled, existing WG peers will include ready-to-use configuration files in the _wireguard_config field.",
		},
	}

	// Process WireGuard peers to include config files (if any returned)
	if len(result.WGPeers) > 0 {
		enhancedWGPeers := make([]map[string]interface{}, len(result.WGPeers))

		for i, peer := range result.WGPeers {
			enhancedPeer := map[string]interface{}{
				"wg_peer_id":        peer.WGPeerID,
				"peer_name":         peer.PeerName,
				"wg_public_key":     peer.WGPublicKey,
				"wg_private_key":    peer.WGPrivateKey,
				"wg_address":        peer.WGAddress,
				"wg_endpoint":       peer.WGEndpoint,
				"remote_networks":   peer.RemoteNetworks,
				"_wireguard_config": generateWireGuardConfig(peer, result.WGPublicKey, result.WGPrefix),
			}
			enhancedWGPeers[i] = enhancedPeer
		}
		enhancedResult["wg_peers"] = enhancedWGPeers
	} else {
		enhancedResult["wg_peers"] = result.WGPeers
	}

	// Enrich with client name
	enrichedWithClient := enrichWithClientNameContext(requestContext(args), enhancedResult)

	jsonData, err := json.MarshalIndent(redactResponseSecrets(enrichedWithClient, args), "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}

	return string(jsonData), nil
}

func deleteNetwork(args map[string]interface{}) (string, error) {
	networkID, ok := args["network_id"].(string)
	if !ok {
		return "", fmt.Errorf("network_id is required")
	}

	endpoint := fmt.Sprintf("/v1/network/%s", networkID)
	_, err := makeAPIRequest("DELETE", endpoint, nil)
	if err != nil {
		return "", err
	}

	return deletedResponse(args, "network_id")
}

// Network IPsec Connection functions
func createNetworkIPSecConn(args map[string]interface{}) (string, error) {
	networkID, ok := args["network_id"].(string)
	if !ok {
		return "", fmt.Errorf("network_id is required")
	}
	name, ok := args["name"].(string)
	if !ok {
		return "", fmt.Errorf("name is required")
	}
	remoteAddrs, ok := args["remote_addrs"].([]interface{})
	if !ok {
		return "", fmt.Errorf("remote_addrs is required")
	}
	remoteNetworks, ok := args["remote_networks"].([]interface{})
	if !ok {
		return "", fmt.Errorf("remote_networks is required")
	}

	// Convert []interface{} to []string
	remoteAddrStrings := make([]string, len(remoteAddrs))
	for i, addr := range remoteAddrs {
		if addrStr, ok := addr.(string); ok {
			remoteAddrStrings[i] = addrStr
		} else {
			return "", fmt.Errorf("remote_addrs must be an array of strings")
		}
	}

	remoteNetworkStrings := make([]string, len(remoteNetworks))
	for i, network := range remoteNetworks {
		if networkStr, ok := network.(string); ok {
			remoteNetworkStrings[i] = networkStr
		} else {
			return "", fmt.Errorf("remote_networks must be an array of strings")
		}
	}

	payload := map[string]interface{}{
		"name":            name,
		"remote_addrs":    remoteAddrStrings,
		"remote_networks": remoteNetworkStrings,
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("failed to marshal request: %w", err)
	}

	endpoint := fmt.Sprintf("/v1/network/%s/ipsec", networkID)
	data, err := makeAPIRequest("POST", endpoint, body)
	if err != nil {
		return "", err
	}

	var result NetworkIPSecConn
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	jsonData, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}

	return string(jsonData), nil
}

func updateNetworkIPSecConn(args map[string]interface{}) (string, error) {
	networkID, ok := args["network_id"].(string)
	if !ok {
		return "", fmt.Errorf("network_id is required")
	}
	ipsecID, ok := args["ipsec_id"].(string)
	if !ok {
		return "", fmt.Errorf("ipsec_id is required")
	}

	payload := make(map[string]interface{})

	if name, ok := args["name"]; ok {
		payload["name"] = name
	}
	if remoteAddrs, ok := args["remote_addrs"]; ok {
		if addrs, ok := remoteAddrs.([]interface{}); ok {
			// Convert []interface{} to []string
			remoteAddrStrings := make([]string, len(addrs))
			for i, addr := range addrs {
				if addrStr, ok := addr.(string); ok {
					remoteAddrStrings[i] = addrStr
				} else {
					return "", fmt.Errorf("remote_addrs must be an array of strings")
				}
			}
			payload["remote_addrs"] = remoteAddrStrings
		}
	}
	if remoteNetworks, ok := args["remote_networks"]; ok {
		if networks, ok := remoteNetworks.([]interface{}); ok {
			// Convert []interface{} to []string
			remoteNetworkStrings := make([]string, len(networks))
			for i, network := range networks {
				if networkStr, ok := network.(string); ok {
					remoteNetworkStrings[i] = networkStr
				} else {
					return "", fmt.Errorf("remote_networks must be an array of strings")
				}
			}
			payload["remote_networks"] = remoteNetworkStrings
		}
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("failed to marshal request: %w", err)
	}

	endpoint := fmt.Sprintf("/v1/network/%s/ipsec/%s", networkID, ipsecID)
	data, err := makeAPIRequest("PATCH", endpoint, body)
	if err != nil {
		return "", err
	}

	var result NetworkIPSecConn
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	jsonData, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}

	return string(jsonData), nil
}

func deleteNetworkIPSecConn(args map[string]interface{}) (string, error) {
	networkID, ok := args["network_id"].(string)
	if !ok {
		return "", fmt.Errorf("network_id is required")
	}
	ipsecID, ok := args["ipsec_id"].(string)
	if !ok {
		return "", fmt.Errorf("ipsec_id is required")
	}

	endpoint := fmt.Sprintf("/v1/network/%s/ipsec/%s", networkID, ipsecID)
	_, err := makeAPIRequest("DELETE", endpoint, nil)
	if err != nil {
		return "", err
	}

	return deletedResponse(args, "network_id", "ipsec_id")
}

// Network Port Forward functions
func createNetworkPortForward(args map[string]interface{}) (string, error) {
	networkID, ok := args["network_id"].(string)
	if !ok {
		return "", fmt.Errorf("network_id is required")
	}
	proto, ok := args["proto"].(string)
	if !ok {
		return "", fmt.Errorf("proto is required")
	}
	dest, ok := args["dest"].(string)
	if !ok {
		return "", fmt.Errorf("dest is required")
	}

	payload := map[string]interface{}{
		"proto": proto,
		"dest":  dest,
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("failed to marshal request: %w", err)
	}

	endpoint := fmt.Sprintf("/v1/network/%s/port-forward", networkID)
	data, err := makeAPIRequest("POST", endpoint, body)
	if err != nil {
		return "", err
	}

	var result NetworkPortForward
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	jsonData, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}

	return string(jsonData), nil
}

func updateNetworkPortForward(args map[string]interface{}) (string, error) {
	networkID, ok := args["network_id"].(string)
	if !ok {
		return "", fmt.Errorf("network_id is required")
	}
	portForwardID, ok := args["port_forward_id"].(string)
	if !ok {
		return "", fmt.Errorf("port_forward_id is required")
	}

	payload := make(map[string]interface{})

	if proto, ok := args["proto"]; ok {
		payload["proto"] = proto
	}
	if dest, ok := args["dest"]; ok {
		payload["dest"] = dest
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("failed to marshal request: %w", err)
	}

	endpoint := fmt.Sprintf("/v1/network/%s/port-forward/%s", networkID, portForwardID)
	data, err := makeAPIRequest("PATCH", endpoint, body)
	if err != nil {
		return "", err
	}

	var result NetworkPortForward
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	jsonData, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}

	return string(jsonData), nil
}

func deleteNetworkPortForward(args map[string]interface{}) (string, error) {
	networkID, ok := args["network_id"].(string)
	if !ok {
		return "", fmt.Errorf("network_id is required")
	}
	portForwardID, ok := args["port_forward_id"].(string)
	if !ok {
		return "", fmt.Errorf("port_forward_id is required")
	}

	endpoint := fmt.Sprintf("/v1/network/%s/port-forward/%s", networkID, portForwardID)
	_, err := makeAPIRequest("DELETE", endpoint, nil)
	if err != nil {
		return "", err
	}

	return deletedResponse(args, "network_id", "port_forward_id")
}

// Network WireGuard Peer functions
func createNetworkWGPeer(args map[string]interface{}) (string, error) {
	networkID, ok := args["network_id"].(string)
	if !ok {
		return "", fmt.Errorf("network_id is required")
	}
	peerName, ok := args["peer_name"].(string)
	if !ok {
		return "", fmt.Errorf("peer_name is required")
	}

	payload := map[string]interface{}{
		"peer_name": peerName,
	}

	if remoteNetworks, ok := args["remote_networks"]; ok {
		if networks, ok := remoteNetworks.([]interface{}); ok {
			// Convert []interface{} to []string
			remoteNetworkStrings := make([]string, len(networks))
			for i, network := range networks {
				if networkStr, ok := network.(string); ok {
					remoteNetworkStrings[i] = networkStr
				} else {
					return "", fmt.Errorf("remote_networks must be an array of strings")
				}
			}
			payload["remote_networks"] = remoteNetworkStrings
		}
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("failed to marshal request: %w", err)
	}

	endpoint := fmt.Sprintf("/v1/network/%s/wg-peer", networkID)
	data, err := makeAPIRequest("POST", endpoint, body)
	if err != nil {
		return "", err
	}

	var result NetworkWGPeer
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	// Enhanced result with WireGuard config
	enhancedResult := map[string]interface{}{
		"wg_peer_id":      result.WGPeerID,
		"peer_name":       result.PeerName,
		"wg_public_key":   result.WGPublicKey,
		"wg_private_key":  result.WGPrivateKey,
		"wg_address":      result.WGAddress,
		"wg_endpoint":     result.WGEndpoint,
		"remote_networks": result.RemoteNetworks,
		"_metadata": map[string]interface{}{
			"primary_identifier":    "wg_peer_id",
			"presentation_guidance": "WireGuard peer configuration for VPN access to the network.",
			"config_file_guidance":  "Use the _wireguard_config field to get a ready-to-use WireGuard configuration file. Save this as a .conf file and import it into your WireGuard client.",
			"usage_instructions":    "1. Save the _wireguard_config as a .conf file, 2. Import into WireGuard client, 3. Connect to access the specified remote networks.",
		},
	}

	attachWireGuardConfig(enhancedResult, result, networkID)

	jsonData, err := json.MarshalIndent(enhancedResult, "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}

	return string(jsonData), nil
}

func updateNetworkWGPeer(args map[string]interface{}) (string, error) {
	networkID, ok := args["network_id"].(string)
	if !ok {
		return "", fmt.Errorf("network_id is required")
	}
	wgPeerID, ok := args["wg_peer_id"].(string)
	if !ok {
		return "", fmt.Errorf("wg_peer_id is required")
	}

	payload := make(map[string]interface{})

	if peerName, ok := args["peer_name"]; ok {
		payload["peer_name"] = peerName
	}
	if remoteNetworks, ok := args["remote_networks"]; ok {
		if networks, ok := remoteNetworks.([]interface{}); ok {
			// Convert []interface{} to []string
			remoteNetworkStrings := make([]string, len(networks))
			for i, network := range networks {
				if networkStr, ok := network.(string); ok {
					remoteNetworkStrings[i] = networkStr
				} else {
					return "", fmt.Errorf("remote_networks must be an array of strings")
				}
			}
			payload["remote_networks"] = remoteNetworkStrings
		}
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("failed to marshal request: %w", err)
	}

	endpoint := fmt.Sprintf("/v1/network/%s/wg-peer/%s", networkID, wgPeerID)
	data, err := makeAPIRequest("PATCH", endpoint, body)
	if err != nil {
		return "", err
	}

	var result NetworkWGPeer
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	// Enhanced result with WireGuard config
	enhancedResult := map[string]interface{}{
		"wg_peer_id":      result.WGPeerID,
		"peer_name":       result.PeerName,
		"wg_public_key":   result.WGPublicKey,
		"wg_private_key":  result.WGPrivateKey,
		"wg_address":      result.WGAddress,
		"wg_endpoint":     result.WGEndpoint,
		"remote_networks": result.RemoteNetworks,
		"_metadata": map[string]interface{}{
			"primary_identifier":    "wg_peer_id",
			"presentation_guidance": "Updated WireGuard peer configuration for VPN access to the network.",
			"config_file_guidance":  "Use the _wireguard_config field to get a ready-to-use WireGuard configuration file. Save this as a .conf file and import it into your WireGuard client.",
			"usage_instructions":    "1. Save the _wireguard_config as a .conf file, 2. Import into WireGuard client, 3. Connect to access the specified remote networks.",
		},
	}

	attachWireGuardConfig(enhancedResult, result, networkID)

	jsonData, err := json.MarshalIndent(enhancedResult, "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal result: %w", err)
	}

	return string(jsonData), nil
}

// attachWireGuardConfig adds a ready-to-use `_wireguard_config` to a WG
// peer create/update response. It needs the network's server public key, so
// it re-reads the network; the peer write has already succeeded at that
// point (and a create's wg_private_key is shown only once), so a failed
// follow-up read becomes a `warning` on the response instead of an error
// that would hide the peer and invite a duplicate retry.
func attachWireGuardConfig(enhancedResult map[string]interface{}, peer NetworkWGPeer, networkID string) {
	networkData, err := makeAPIRequest("GET", fmt.Sprintf("/v1/network/%s", networkID), nil)
	var network Network
	if err == nil {
		err = json.Unmarshal(networkData, &network)
	}
	if err != nil {
		enhancedResult["warning"] = "The WireGuard peer was saved, but reading the DR network to build _wireguard_config failed (" + err.Error() + "). " +
			"Do not retry the peer operation. Keep wg_private_key from this response (Slide shows it only once), then call " +
			"slide_recovery operation=get_network network_id=" + networkID + " for the server's wg_public_key and wg_prefix to assemble the config."
		return
	}
	enhancedResult["_wireguard_config"] = generateWireGuardConfig(peer, network.WGPublicKey, network.WGPrefix)
}

func deleteNetworkWGPeer(args map[string]interface{}) (string, error) {
	networkID, ok := args["network_id"].(string)
	if !ok {
		return "", fmt.Errorf("network_id is required")
	}
	wgPeerID, ok := args["wg_peer_id"].(string)
	if !ok {
		return "", fmt.Errorf("wg_peer_id is required")
	}

	endpoint := fmt.Sprintf("/v1/network/%s/wg-peer/%s", networkID, wgPeerID)
	_, err := makeAPIRequest("DELETE", endpoint, nil)
	if err != nil {
		return "", err
	}

	return deletedResponse(args, "network_id", "wg_peer_id")
}
