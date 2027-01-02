// Package v1 defines the canonical Chaka IPC/FFI protocol contract ("1.0")
// shared across chaka-core and all five native client repositories.
package v1

import "encoding/json"

const (
	Version           = "1.0"
	MinMihomoVersion  = "1.19.13"
	DefaultProxyGroup = "PROXY"

	UpdateUnconfigured = "unconfigured"
	UpdateUpToDate     = "up_to_date"
	UpdateAvailable    = "update_available"
	UpdateRequired     = "update_required"
	UpdateError        = "error"

	HelperNotInstalled = "not_installed"
	HelperReady        = "ready"
	HelperOutdated     = "outdated"
	HelperIncompatible = "incompatible"
	HelperLegacy       = "legacy"
)

// TrayState maps directly to the 3-state monochrome Chakana tray icon system.
type TrayState string

const (
	TrayOff          TrayState = "off"
	TrayProxy        TrayState = "proxy"
	TrayProxyTailnet TrayState = "proxy_tailnet"
)

// ProxyMode controls rule-based vs global routing.
type ProxyMode string

const (
	ModeRule   ProxyMode = "rule"
	ModeGlobal ProxyMode = "global"
)

// TunnelMode controls desktop/mobile traffic capture mode.
type TunnelMode string

const (
	TunnelSystemProxy TunnelMode = "system_proxy"
	TunnelTUN         TunnelMode = "tun"
)

// TailnetDriver identifies how a Tailnet profile is executed.
type TailnetDriver string

const (
	DriverEmbedded TailnetDriver = "embedded"
	DriverSystem   TailnetDriver = "system"
)

// Request is the JSON-RPC v1 request envelope.
type Request struct {
	ID      string          `json:"id"`
	Version string          `json:"version"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// Response is the JSON-RPC v1 response envelope.
type Response struct {
	ID      string    `json:"id"`
	Version string    `json:"version"`
	Result  any       `json:"result,omitempty"`
	Error   *RPCError `json:"error,omitempty"`
}

// RPCError carries structured failure codes across IPC/FFI.
type RPCError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// VersionInfo is returned by core.version.
type VersionInfo struct {
	CoreVersion      string `json:"coreVersion"`
	ProtocolVersion  string `json:"protocolVersion"`
	MinMihomoVersion string `json:"minMihomoVersion"`
	KernelMode       string `json:"kernelMode"`
	BinarySHA256     string `json:"binarySha256,omitempty"`
	PID              int    `json:"pid,omitempty"`
}

// HelperInfo reports the state of the decoupled privileged TUN kernel helper.
type HelperInfo struct {
	Status         string `json:"status"`
	Installed      bool   `json:"installed"`
	UpToDate       bool   `json:"upToDate"`
	LegacyDetected bool   `json:"legacyDetected,omitempty"`
	HelperVersion  string `json:"helperVersion,omitempty"`
	MihomoVersion  string `json:"mihomoVersion,omitempty"`
	ExpectedMihomo string `json:"expectedMihomo,omitempty"`
	BinarySHA256   string `json:"binarySha256,omitempty"`
	ExpectedSHA256 string `json:"expectedSha256,omitempty"`
}

// DailyTrafficPoint represents one UTC day of upload/download bytes.
type DailyTrafficPoint struct {
	Day           string `json:"day"`
	UploadBytes   int64  `json:"uploadBytes"`
	DownloadBytes int64  `json:"downloadBytes"`
}

// AccountInfo holds non-secret account metadata returned by the Chaka backend.
type AccountInfo struct {
	Bound              bool                `json:"bound"`
	Code               string              `json:"code,omitempty"`
	ExpiresAt          string              `json:"expiresAt,omitempty"`
	BaseURL            string              `json:"baseUrl,omitempty"`
	Service            string              `json:"service,omitempty"`
	PortalURL          string              `json:"portalUrl,omitempty"`
	DelayTestURL       string              `json:"delayTestUrl,omitempty"`
	Title              string              `json:"title,omitempty"`
	ConfigETag         string              `json:"configEtag,omitempty"`
	UpdateIntervalSecs int                 `json:"updateIntervalSecs,omitempty"`
	LastRefreshUnix    int64               `json:"lastRefreshUnix,omitempty"`
	Quota              Quota               `json:"quota"`
	DailyTraffic       []DailyTrafficPoint `json:"dailyTraffic"`
}

// Quota represents parsed UTC monthly usage / soft quota / expiry.
type Quota struct {
	UploadBytes   int64 `json:"uploadBytes"`
	DownloadBytes int64 `json:"downloadBytes"`
	TotalBytes    int64 `json:"totalBytes"` // 0 = unlimited
	ExpireUnix    int64 `json:"expireUnix"` // 0 = no expiry
}

// NodeItem describes a single structured proxy line.
type NodeItem struct {
	Name       string `json:"name"`
	Title      string `json:"title,omitempty"`
	Subtitle   string `json:"subtitle,omitempty"`
	Region     string `json:"region,omitempty"`
	RegionFlag string `json:"regionFlag,omitempty"`
	Tier       string `json:"tier,omitempty"` // direct | residential | cdn
	Protocol   string `json:"protocol,omitempty"`
	Encrypted  bool   `json:"encrypted,omitempty"`
	DelayMs    int    `json:"delayMs,omitempty"` // 0 = untested, -1 = unreachable
}

// NodeGroup groups catalog nodes for the minimal main screen.
type NodeGroup struct {
	ID    string     `json:"id"` // us_direct | jp_direct | jp_residential | cf_relay | other
	Label string     `json:"label"`
	Nodes []NodeItem `json:"nodes"`
}

// TailnetProfile represents a single switchable Tailnet (embedded or system).
type TailnetProfile struct {
	ID                     string        `json:"id"`
	Name                   string        `json:"name"`
	Driver                 TailnetDriver `json:"driver"`
	Hostname               string        `json:"hostname,omitempty"`
	ControlURL             string        `json:"controlUrl,omitempty"`
	AcceptRoutes           bool          `json:"acceptRoutes"`
	ExitNode               string        `json:"exitNode,omitempty"`
	ExitNodeAllowLanAccess bool          `json:"exitNodeAllowLanAccess,omitempty"`
	SubnetRoutes           []string      `json:"subnetRoutes,omitempty"`
	IPs                    []string      `json:"ips,omitempty"`
	Active                 bool          `json:"active"`
	AuthURL                string        `json:"authUrl,omitempty"`
	Status                 string        `json:"status,omitempty"` // idle | starting | needs_auth | connected | error
	Error                  string        `json:"error,omitempty"`
}

// UpdateInfo describes the current software update state and optional minimum version gate.
type UpdateInfo struct {
	Status         string `json:"status"`
	CurrentVersion string `json:"currentVersion"`
	LatestVersion  string `json:"latestVersion,omitempty"`
	MinVersion     string `json:"minVersion,omitempty"`
	DownloadURL    string `json:"downloadUrl,omitempty"`
	NotesURL       string `json:"notesUrl,omitempty"`
	ReleaseNotes   string `json:"releaseNotes,omitempty"`
	SHA256         string `json:"sha256,omitempty"`
	FeedURL        string `json:"feedUrl,omitempty"`
	Source         string `json:"source,omitempty"` // backend | inline | none
	AutoCheck      bool   `json:"autoCheck"`
	CheckedAtUnix  int64  `json:"checkedAtUnix,omitempty"`
	Error          string `json:"error,omitempty"`
}

// AnnouncementInfo describes an optional backend-pushed H5 notice popup.
type AnnouncementInfo struct {
	ID          string `json:"id"`
	Title       string `json:"title,omitempty"`
	URL         string `json:"url"`
	Dismissible bool   `json:"dismissible"`
	Once        bool   `json:"once"`
	Width       int    `json:"width,omitempty"`
	Height      int    `json:"height,omitempty"`
	ExpiresAt   string `json:"expiresAt,omitempty"`
}

// StateSnapshot is the single source of truth rendered by all UI clients.
type StateSnapshot struct {
	Connected       bool              `json:"connected"`
	TrayState       TrayState         `json:"trayState"`
	Mode            ProxyMode         `json:"mode"`
	TunnelMode      TunnelMode        `json:"tunnelMode"`
	TunPrivileged   bool              `json:"tunPrivileged"`
	SelectedNode    string            `json:"selectedNode"`
	Account         AccountInfo       `json:"account"`
	Groups          []NodeGroup       `json:"groups"`
	Tailnets        []TailnetProfile  `json:"tailnets"`
	ActiveTailnetID string            `json:"activeTailnetId,omitempty"`
	SystemTSAvail   bool              `json:"systemTailscaleAvailable"`
	Update          *UpdateInfo       `json:"update,omitempty"`
	Announcement    *AnnouncementInfo `json:"announcement,omitempty"`
	Helper          *HelperInfo       `json:"helper,omitempty"`
	LastError       string            `json:"lastError,omitempty"`
	UpdatedAtUnix   int64             `json:"updatedAtUnix"`
}

// --- Request parameter structs ---

type BindAccountParams struct {
	Input string `json:"input"` // chaka://auth?token=..., /sub/<token>, or raw access pass
}

type SetModeParams struct {
	Mode       ProxyMode  `json:"mode,omitempty"`
	TunnelMode TunnelMode `json:"tunnelMode,omitempty"`
}

type SelectNodeParams struct {
	Group string `json:"group,omitempty"` // defaults to PROXY
	Node  string `json:"node"`
}

type TestDelaysParams struct {
	URL   string   `json:"url,omitempty"`
	Nodes []string `json:"nodes,omitempty"`
}

type DelayReport struct {
	Delays map[string]int `json:"delays"`
}

type TailnetListResult struct {
	SystemAvailable bool             `json:"systemAvailable"`
	ActiveID        string           `json:"activeId,omitempty"`
	Profiles        []TailnetProfile `json:"profiles"`
}

type StartTailnetLoginParams struct {
	Name                   string   `json:"name,omitempty"`
	Hostname               string   `json:"hostname,omitempty"`
	AcceptRoutes           bool     `json:"acceptRoutes"`
	ExitNode               string   `json:"exitNode,omitempty"`
	ExitNodeAllowLanAccess bool     `json:"exitNodeAllowLanAccess,omitempty"`
	SubnetRoutes           []string `json:"subnetRoutes,omitempty"`
}

type AddEmbeddedTailnetParams struct {
	Name                   string   `json:"name"`
	Hostname               string   `json:"hostname,omitempty"`
	AuthKey                string   `json:"authKey,omitempty"`
	ControlURL             string   `json:"controlUrl,omitempty"`
	AcceptRoutes           bool     `json:"acceptRoutes"`
	ExitNode               string   `json:"exitNode,omitempty"`
	ExitNodeAllowLanAccess bool     `json:"exitNodeAllowLanAccess,omitempty"`
	SubnetRoutes           []string `json:"subnetRoutes,omitempty"`
}

type TailnetIDParams struct {
	ID string `json:"id"`
}

type TailnetOptionsParams struct {
	ID                     string   `json:"id"`
	AcceptRoutes           *bool    `json:"acceptRoutes,omitempty"`
	ExitNode               *string  `json:"exitNode,omitempty"`
	ExitNodeAllowLanAccess *bool    `json:"exitNodeAllowLanAccess,omitempty"`
	SubnetRoutes           []string `json:"subnetRoutes,omitempty"`
}

type CheckUpdateParams struct {
	CurrentVersion string `json:"currentVersion,omitempty"`
	Platform       string `json:"platform,omitempty"`
	Force          bool   `json:"force,omitempty"`
}

type SetUpdateConfigParams struct {
	AutoCheck *bool `json:"autoCheck,omitempty"`
}

type DiagResult struct {
	OK           bool   `json:"ok"`
	RTTMs        int64  `json:"rttMs"`
	ClientIP     string `json:"clientIp,omitempty"`
	IPFamily     string `json:"ipFamily,omitempty"`
	Geo          string `json:"geo,omitempty"`
	IsExitIP     bool   `json:"isExitIp"`
	ServerTime   string `json:"serverTimeIso,omitempty"`
	ErrorMessage string `json:"errorMessage,omitempty"`
}

// LogEntry represents one structured, redacted entry in the diagnostic log ring buffer.
type LogEntry struct {
	Seq     uint64 `json:"seq"`
	Time    string `json:"time"`
	Level   string `json:"level"`  // debug | info | warn | error
	Source  string `json:"source"` // core | mihomo | sub | tailscale | sysproxy | helper | updater | ipc
	Message string `json:"message"`
}

type LogsTailParams struct {
	AfterSeq uint64 `json:"afterSeq,omitempty"`
	Limit    int    `json:"limit,omitempty"`
	Level    string `json:"level,omitempty"`
	Source   string `json:"source,omitempty"`
}

type LogsSetLevelParams struct {
	Level string `json:"level"`
}

type RuntimeStats struct {
	CoreVersion    string `json:"coreVersion"`
	GOOS           string `json:"goos"`
	GOARCH         string `json:"goarch"`
	PID            int    `json:"pid"`
	UptimeSeconds  int64  `json:"uptimeSeconds"`
	HeapAllocBytes int64  `json:"heapAllocBytes"`
	HeapSysBytes   int64  `json:"heapSysBytes"`
	NumGC          int64  `json:"numGC"`
	Goroutines     int64  `json:"goroutines"`
	GOMAXPROCS     int64  `json:"gomaxprocs"`
	UploadBytes    int64  `json:"uploadBytes"`
	DownloadBytes  int64  `json:"downloadBytes"`
	Connections    int64  `json:"connections"`
	MobileMode     bool   `json:"mobileMode"`
}

type LogsResult struct {
	Entries  []LogEntry    `json:"entries"`
	NextSeq  uint64        `json:"nextSeq"`
	Dropped  uint64        `json:"dropped,omitempty"`
	LogLevel string        `json:"logLevel"`
	Stats    *RuntimeStats `json:"stats,omitempty"`
}
