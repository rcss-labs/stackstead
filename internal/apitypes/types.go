// Package apitypes holds the JSON wire types of the Stackstead HTTP API. The
// server (internal/api) aliases its DTOs to these and the CLI client decodes
// into them, so both sides share one definition. It imports only the standard
// library and must stay free of server packages.
package apitypes

import (
	"bytes"
	"encoding/json"
	"strings"
	"time"
)

type StackSummary struct {
	Name         string `json:"name"`
	Path         string `json:"path"`
	Project      string `json:"project"`
	Origin       string `json:"origin"`
	Status       string `json:"status"`
	ServiceCount int    `json:"serviceCount"`
	Running      int    `json:"running"`
	// Health counts the stack's containers by healthcheck result; Failed counts
	// dead, restarting and non-zero-exit containers.
	Health HealthCounts `json:"health"`
	// Ports lists the host ports the compose file publishes, ranges as "a-b".
	Ports []string `json:"ports"`
	// LibraryUpdates counts services whose library image has a newer tag.
	LibraryUpdates int `json:"libraryUpdates"`
	// Warnings is set by import only: paths of the compose file that users
	// other than root, the service user and the docker group can modify.
	Warnings []string `json:"warnings,omitempty"`
}

type HealthCounts struct {
	Healthy   int `json:"healthy"`
	Unhealthy int `json:"unhealthy"`
	Starting  int `json:"starting"`
	None      int `json:"none"`
	Failed    int `json:"failed"`
}

type ContainerInfo struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Service string `json:"service"`
	State   string `json:"state"`
	Status  string `json:"status"`
	// Health is "healthy", "unhealthy", "starting" or "none".
	Health string `json:"health"`
}

type Build struct {
	Context    string `json:"context"`
	Dockerfile string `json:"dockerfile,omitempty"`
}

type EnvVar struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type NetworkAttachment struct {
	Name        string `json:"name"`
	IPv4Address string `json:"ipv4Address,omitempty"`
}

type Limits struct {
	CPUs   string `json:"cpus,omitempty"`
	Memory string `json:"memory,omitempty"`
}

type Healthcheck struct {
	Test        []string `json:"test,omitempty"`
	Interval    string   `json:"interval,omitempty"`
	Timeout     string   `json:"timeout,omitempty"`
	StartPeriod string   `json:"startPeriod,omitempty"`
	Retries     int      `json:"retries,omitempty"`
}

// ServiceConfig is the JSON form of one service's editable configuration.
type ServiceConfig struct {
	Image       string              `json:"image,omitempty"`
	Build       *Build              `json:"build,omitempty"`
	Ports       []string            `json:"ports,omitempty"`
	Volumes     []string            `json:"volumes,omitempty"`
	Environment []EnvVar            `json:"environment,omitempty"`
	Networks    []NetworkAttachment `json:"networks,omitempty"`
	NetworkMode string              `json:"networkMode,omitempty"`
	Limits      Limits              `json:"limits"`
	Restart     string              `json:"restart,omitempty"`
	Healthcheck *Healthcheck        `json:"healthcheck,omitempty"`
}

type ServiceDetail struct {
	Name       string          `json:"name"`
	Config     ServiceConfig   `json:"config"`
	ReadOnly   []string        `json:"readOnly"`
	Containers []ContainerInfo `json:"containers"`
	Library    *ServiceLibrary `json:"library,omitempty"`
}

// StackDetail flattens the summary but carries the per-service list under
// "services"; ServiceCount mirrors the summary field.
type StackDetail struct {
	Name         string          `json:"name"`
	Path         string          `json:"path"`
	Project      string          `json:"project"`
	Origin       string          `json:"origin"`
	Status       string          `json:"status"`
	Running      int             `json:"running"`
	ServiceCount int             `json:"serviceCount"`
	Hash         string          `json:"hash"`
	Services     []ServiceDetail `json:"services"`
	ParseError   string          `json:"parseError,omitempty"`
	Health       HealthCounts    `json:"health"`
	Ports        []string        `json:"ports"`
}

type Operation struct {
	ID        string     `json:"id"`
	Stack     string     `json:"stack"`
	Service   string     `json:"service,omitempty"`
	Action    string     `json:"action"`
	State     string     `json:"state"`
	StartedAt time.Time  `json:"startedAt"`
	EndedAt   *time.Time `json:"endedAt,omitempty"`
	ExitCode  *int       `json:"exitCode,omitempty"`
	Error     string     `json:"error,omitempty"`
}

type OperationDetail struct {
	Operation
	Lines []string `json:"lines"`
}

type Network struct {
	ID         string             `json:"id"`
	Name       string             `json:"name"`
	Driver     string             `json:"driver"`
	Scope      string             `json:"scope"`
	Subnets    []string           `json:"subnets"`
	Gateways   []string           `json:"gateways"`
	IPRange    string             `json:"ipRange"`
	Parent     string             `json:"parent"`
	IPvlanMode string             `json:"ipvlanMode"`
	Internal   bool               `json:"internal"`
	Builtin    bool               `json:"builtin"`
	Project    string             `json:"project"`
	Stack      string             `json:"stack"`
	Containers []NetworkContainer `json:"containers"`
	FullID     string             `json:"fullId"`
	Attachable bool               `json:"attachable"`
	IPv6       bool               `json:"ipv6"`
	Created    string             `json:"created"` // RFC3339 UTC, "" when unknown
}

type NetworkContainer struct {
	Name     string `json:"name"`
	IPv4     string `json:"ipv4"`
	ID       string `json:"id"` // first 12 hex
	MAC      string `json:"mac"`
	Stack    string `json:"stack"` // registered stack, else compose project, else ""
	State    string `json:"state"`
	Health   string `json:"health"`
	ExitCode *int   `json:"exitCode"`
}

// NetworkContainerRequest names the container to connect to or disconnect from a network.
type NetworkContainerRequest struct {
	Container string `json:"container"`
}

// NetworkPruneResult lists the networks Docker removed; never null.
type NetworkPruneResult struct {
	Removed []string `json:"removed"`
}

type FSEntry struct {
	Name  string `json:"name"`
	IsDir bool   `json:"isDir"`
	Size  int64  `json:"size"`
}

type Status struct {
	Docker string `json:"docker"`
	// DockerVersion is the engine version; empty when it could not be read.
	DockerVersion string `json:"dockerVersion"`
	Compose       string `json:"compose"`
	// Events is "connected" while the container status cache follows Docker
	// events, else "disconnected"; MetricsDegraded is true while the sampler
	// cannot store samples.
	Events          string `json:"events"`
	MetricsDegraded bool   `json:"metricsDegraded"`
	// Version is the server's build version; empty when unknown.
	Version string `json:"version"`
	// Metrics sampling settings, in seconds; 0 when unset.
	MetricsIntervalSeconds  int64 `json:"metricsIntervalSeconds"`
	MetricsRetentionSeconds int64 `json:"metricsRetentionSeconds"`
	// Arch is this server's Docker architecture (amd64, arm64); omitted when unknown.
	Arch string `json:"arch,omitempty"`
}

type FieldError struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

type ErrorBody struct {
	Error  string       `json:"error"`
	Fields []FieldError `json:"fields,omitempty"`
	// Code is a machine-readable error code, set by peer errors.
	Code string `json:"code,omitempty"`
}

type RawCompose struct {
	Content string `json:"content"`
	Hash    string `json:"hash"`
	// HasBackup is set on GET when compose.yaml.bak exists and can be restored
	// with POST /api/stacks/{name}/compose/restore-backup. Ignored on PUT.
	HasBackup bool `json:"hasBackup"`
}

// DockerfileContent is a service's Dockerfile text. Hash is the hash the
// Dockerfile was read at; it may be omitted when creating or adding a service.
type DockerfileContent struct {
	Content string `json:"content"`
	Hash    string `json:"hash"`
}

// DockerfileView is a service's Dockerfile as the server reads it. Reason says
// why the file cannot be edited, when Editable is false.
type DockerfileView struct {
	Content  string `json:"content"`
	Hash     string `json:"hash"`
	Exists   bool   `json:"exists"`
	Editable bool   `json:"editable"`
	Path     string `json:"path"`
	Reason   string `json:"reason,omitempty"`
}

type HashResponse struct {
	Hash string `json:"hash"`
}

// UpdateServiceResponse is the result of a service save: the new compose hash
// and, when the save wrote a Dockerfile, the hash of those written bytes.
type UpdateServiceResponse struct {
	Hash           string `json:"hash"`
	DockerfileHash string `json:"dockerfileHash,omitempty"`
}

// AddServiceResponse is the stack detail after an add, plus the hash of the
// Dockerfile the add wrote (omitted when it wrote none).
type AddServiceResponse struct {
	StackDetail
	DockerfileHash string `json:"dockerfileHash,omitempty"`
}

// PreviewResponse carries the candidate file and the hash it was computed
// against, which the save must send unchanged.
type PreviewResponse struct {
	Content string `json:"content"`
	Hash    string `json:"hash"`
}

type CreateStackService struct {
	Service    string             `json:"service"`
	Config     ServiceConfig      `json:"config"`
	Extra      json.RawMessage    `json:"extra,omitempty"`
	Dockerfile *DockerfileContent `json:"dockerfile,omitempty"`
}

type CreateStackRequest struct {
	Name            string               `json:"name"`
	Service         string               `json:"service,omitempty"`
	Config          *ServiceConfig       `json:"config,omitempty"`
	Services        []CreateStackService `json:"services,omitempty"`
	Extra           json.RawMessage      `json:"extra,omitempty"`
	servicesPresent bool
	legacyPresent   bool
}

// UnmarshalJSON preserves field presence: null and empty legacy fields still
// conflict with the services form. Decode strictly here because an outer
// decoder's DisallowUnknownFields does not reach custom unmarshallers.
func (r *CreateStackRequest) UnmarshalJSON(data []byte) error {
	type wire CreateStackRequest
	var decoded wire
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&decoded); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	for key := range fields {
		switch {
		case strings.EqualFold(key, "services"):
			decoded.servicesPresent = true
		case strings.EqualFold(key, "service"), strings.EqualFold(key, "config"):
			decoded.legacyPresent = true
		}
	}
	*r = CreateStackRequest(decoded)
	return nil
}

func (r CreateStackRequest) UsesServices() bool  { return r.servicesPresent }
func (r CreateStackRequest) HasMixedForms() bool { return r.servicesPresent && r.legacyPresent }

type AddServiceRequest struct {
	Service    string             `json:"service"`
	Config     ServiceConfig      `json:"config"`
	Hash       string             `json:"hash"`
	Dockerfile *DockerfileContent `json:"dockerfile,omitempty"`
}

type ImportRequest struct {
	Path string `json:"path"`
}

type UpdateServiceRequest struct {
	Config     ServiceConfig      `json:"config"`
	Hash       string             `json:"hash"`
	Dockerfile *DockerfileContent `json:"dockerfile,omitempty"`
}

type LogEvent struct {
	Service   string    `json:"service"`
	Container string    `json:"container"`
	Stream    string    `json:"stream"`
	Time      time.Time `json:"time"`
	Text      string    `json:"text"`
}

type LogError struct {
	Service   string `json:"service"`
	Container string `json:"container"`
	Error     string `json:"error"`
}

type MetricPoint struct {
	Time     string  `json:"time"`
	Service  string  `json:"service"`
	CPU      float64 `json:"cpu"`
	Mem      uint64  `json:"mem"`
	MemLimit uint64  `json:"memLimit"`
	// Rates are bytes per second, summed across the service's replicas;
	// absent when no replica has a previous bucket to diff against.
	NetRx    *float64 `json:"netRxBytesPerSec,omitempty"`
	NetTx    *float64 `json:"netTxBytesPerSec,omitempty"`
	BlkRead  *float64 `json:"blkReadBytesPerSec,omitempty"`
	BlkWrite *float64 `json:"blkWriteBytesPerSec,omitempty"`
}

type MetricsHistory struct {
	Points []MetricPoint `json:"points"`
}

// HealthHistory is a stack's per-service state timeline; times are Unix seconds.
type HealthHistory struct {
	From     int64           `json:"from"`
	To       int64           `json:"to"`
	Services []ServiceHealth `json:"services"`
}

type ServiceHealth struct {
	Service  string      `json:"service"`
	Restarts int         `json:"restarts"`
	Runs     []HealthRun `json:"runs"`
}

// HealthRun is one contiguous stretch of a single state.
type HealthRun struct {
	State string `json:"state"`
	From  int64  `json:"from"`
	To    int64  `json:"to"`
}

// Sample is one raw per-container reading with cumulative counters.
type Sample struct {
	Time      string  `json:"time"`
	Service   string  `json:"service"`
	Container string  `json:"container"`
	CPU       float64 `json:"cpu"`
	Mem       uint64  `json:"mem"`
	MemLimit  uint64  `json:"memLimit"`
	NetRx     uint64  `json:"netRx"`
	NetTx     uint64  `json:"netTx"`
	BlkRead   uint64  `json:"blkRead"`
	BlkWrite  uint64  `json:"blkWrite"`
}

type Change struct {
	Project string `json:"project"`
	Seq     uint64 `json:"seq"`
}

type StatusFlags struct {
	Events          string `json:"events"`
	MetricsDegraded bool   `json:"metricsDegraded"`
}

type SetupStatus struct {
	NeedsSetup bool `json:"needsSetup"`
}

type SetupRequest struct {
	Username   string `json:"username"`
	Password   string `json:"password"`
	SetupToken string `json:"setupToken"`
}

type LoginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

type Me struct {
	Username string `json:"username"`
}

type ChangePasswordRequest struct {
	Current string `json:"current"`
	New     string `json:"new"`
}

type MetricsTokenStatus struct {
	Configured bool `json:"configured"`
}

type MetricsToken struct {
	Token string `json:"token"`
}

// Health is the public liveness answer. Peering is the connected-servers
// protocol version this binary speaks, nothing more.
type Health struct {
	OK      bool `json:"ok"`
	Peering int  `json:"peering"`
}

// PeerTrust says how the receiving server verifies the connecting server's
// certificate when it calls back during pairing.
type PeerTrust struct {
	CAPEM     string `json:"caPem"`
	PinSHA256 string `json:"pinSha256"`
	Plaintext bool   `json:"plaintext"`
}

type PeerPairRequest struct {
	Protocol   int       `json:"protocol"`
	InstanceID string    `json:"instanceId"`
	Name       string    `json:"name"`
	URL        string    `json:"url"`
	Version    string    `json:"version"`
	Credential string    `json:"credential"`
	Trust      PeerTrust `json:"trust"`
}

type PeerPairResponse struct {
	Protocol   int    `json:"protocol"`
	InstanceID string `json:"instanceId"`
	Name       string `json:"name"`
	Version    string `json:"version"`
	Credential string `json:"credential"`
}

type PeerHello struct {
	Protocol   int    `json:"protocol"`
	InstanceID string `json:"instanceId"`
	Name       string `json:"name"`
	Version    string `json:"version"`
	URL        string `json:"url"`
	StackCount int    `json:"stackCount"`
	// Features lists the optional capabilities this server supports. Servers
	// that predate a feature omit it, so absence means unsupported.
	Features []string `json:"features"`
}

type PeerUpdate struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

// ServerSelf is how this server presents itself in Settings. SuggestedURL
// comes from the request the browser made, for the person to confirm.
type ServerSelf struct {
	InstanceID    string `json:"instanceId"`
	Name          string `json:"name"`
	Slug          string `json:"slug"`
	AdvertisedURL string `json:"advertisedUrl"`
	SuggestedURL  string `json:"suggestedUrl"`
	Version       string `json:"version"`
}

type ServerSelfUpdate struct {
	Name          string `json:"name"`
	AdvertisedURL string `json:"advertisedUrl"`
}

// ConnectionToken is shown once, at creation; nothing returns it again.
type ConnectionToken struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expiresAt"`
}

// AddPeerRequest pairs this server with another. Trust says how to verify the
// other server; SelfTrust how the other server should verify this one.
// Plaintext must be equal in both.
type AddPeerRequest struct {
	URL           string    `json:"url"`
	Token         string    `json:"token"`
	Trust         PeerTrust `json:"trust"`
	SelfTrust     PeerTrust `json:"selfTrust"`
	AdvertisedURL string    `json:"advertisedUrl"`
}

type PeerProbeRequest struct {
	URL string `json:"url"`
}

type PeerProbe struct {
	Peering           int    `json:"peering"`
	FingerprintSHA256 string `json:"fingerprintSha256"`
	SystemTrusted     bool   `json:"systemTrusted"`
	PlaintextAllowed  bool   `json:"plaintextAllowed"`
}

// PeerView is a connected server as Settings and the sidebar show it. Status
// is one of reachable, unreachable, wrong_instance, incompatible, removed or
// pending.
type PeerView struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Slug       string     `json:"slug"`
	URL        string     `json:"url"`
	Version    string     `json:"version"`
	Status     string     `json:"status"`
	StackCount int        `json:"stackCount"`
	LastSeenAt *time.Time `json:"lastSeenAt"`
	LastError  string     `json:"lastError"`
	Compatible bool       `json:"compatible"`
	Plaintext  bool       `json:"plaintext"`
	// Features is what the peer advertised in its last hello; empty until one
	// arrives and for peers that predate capability reporting.
	Features []string `json:"features"`
}

// FleetServer is one server in GET /api/fleet/stacks. Status is reachable for
// this server and a PeerView status (or unreachable) for the others; Error says
// why a peer's stacks are missing. Version is that server's own version.
type FleetServer struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Slug       string     `json:"slug"`
	Local      bool       `json:"local"`
	Status     string     `json:"status"`
	Error      string     `json:"error"`
	LastSeenAt *time.Time `json:"lastSeenAt"`
	Version    string     `json:"version"`
}

// FleetStack is a stack of the server whose instance ID is Server.
type FleetStack struct {
	Server string `json:"server"`
	StackSummary
}

// FleetEvent is a Docker container event of the server whose instance ID is Server.
type FleetEvent struct {
	Server string `json:"server"`
	EventMessage
}

// FleetStacks is the GET /api/fleet/stacks body: this server first, then the
// connected ones in the order they were added; events are newest first.
type FleetStacks struct {
	Servers []FleetServer `json:"servers"`
	Stacks  []FleetStack  `json:"stacks"`
	Events  []FleetEvent  `json:"events"`
}

// Actions are the lifecycle actions an operation can run.
var Actions = []string{"up", "down", "restart", "pull", "build"}

// Operation states.
const (
	OpRunning   = "running"
	OpSucceeded = "succeeded"
	OpFailed    = "failed"
	OpCancelled = "cancelled"
	OpTimedOut  = "timed_out"
)

// HostSnapshot is the GET /api/host body. Every section except the first four
// fields is a pointer without omitempty so an unavailable source is an
// explicit JSON null; rate fields are null until two readings exist.
type HostSnapshot struct {
	Hostname    string          `json:"hostname"`
	OS          string          `json:"os"`
	Source      string          `json:"source"` // "proc" or "docker"
	SampledAt   time.Time       `json:"sampledAt"`
	Containers  *HostContainers `json:"containers"`
	CPU         *HostCPU        `json:"cpu"`
	Memory      *HostMemory     `json:"memory"`
	Disk        *HostDisk       `json:"disk"`
	Network     *HostNetwork    `json:"network"`
	DiskIO      *HostDiskIO     `json:"diskIO"`
	Volumes     *HostVolumes    `json:"volumes"`
	Uptime      *HostUptime     `json:"uptime"`
	Restarts24h *HostRestarts   `json:"restarts24h"`
}

type HostContainers struct {
	Total   int `json:"total"`
	Running int `json:"running"`
	Exited  int `json:"exited"`
	Bad     int `json:"bad"`
}

type HostCPU struct {
	Percent *float64 `json:"percent"`
	Cores   int      `json:"cores"`
}

type HostMemory struct {
	Used      uint64 `json:"used"`
	Total     uint64 `json:"total"`
	SwapUsed  uint64 `json:"swapUsed"`
	SwapTotal uint64 `json:"swapTotal"`
}

type HostDisk struct {
	Path  string `json:"path"`
	Free  uint64 `json:"free"`
	Total uint64 `json:"total"`
}

type HostNetwork struct {
	RxBytesPerSec *float64 `json:"rxBytesPerSec"`
	TxBytesPerSec *float64 `json:"txBytesPerSec"`
	Interface     string   `json:"interface"`
}

type HostDiskIO struct {
	ReadBytesPerSec  *float64 `json:"readBytesPerSec"`
	WriteBytesPerSec *float64 `json:"writeBytesPerSec"`
}

type HostVolumes struct {
	Count    int    `json:"count"`
	Size     uint64 `json:"size"`
	Dangling int    `json:"dangling"`
}

type HostUptime struct {
	Seconds float64 `json:"seconds"`
	Load1   float64 `json:"load1"`
	Load5   float64 `json:"load5"`
	Load15  float64 `json:"load15"`
}

type HostRestarts struct {
	Total int              `json:"total"`
	Top   []HostRestartTop `json:"top"`
}

type HostRestartTop struct {
	Container string `json:"container"`
	Service   string `json:"service"`
	Project   string `json:"project"`
	Count     int    `json:"count"`
}

// Alert is one active problem from GET /api/alerts; stack, service and
// container are omitted when they do not apply.
type Alert struct {
	Kind      string    `json:"kind"`
	Severity  string    `json:"severity"` // danger, warning or info
	Stack     string    `json:"stack,omitempty"`
	Service   string    `json:"service,omitempty"`
	Container string    `json:"container,omitempty"`
	Message   string    `json:"message"`
	Since     time.Time `json:"since"`
	// ExitCode and MemLimit (bytes) are set on exited and restart_loop alerts
	// when Docker could be inspected; MemLimit is omitted without a limit.
	ExitCode *int  `json:"exitCode,omitempty"`
	MemLimit int64 `json:"memLimit,omitempty"`
}

// DiskForecast is the GET /api/host/disk-forecast body. DaysLeft is null
// without enough history (under 6 hours) or when usage is flat or falling.
type DiskForecast struct {
	DaysLeft    *float64 `json:"daysLeft"`
	SampledDays float64  `json:"sampledDays"`
}

// MetricsSummary is the GET /api/metrics/summary body. Step is in seconds;
// Stacks is keyed by compose project.
type MetricsSummary struct {
	Window string                    `json:"window"`
	Step   int                       `json:"step"`
	From   time.Time                 `json:"from"`
	To     time.Time                 `json:"to"`
	Stacks map[string]ProjectSummary `json:"stacks"`
	Top    SummaryTop                `json:"top"`
}

// ProjectSummary holds one project's sparkline data; null entries are empty
// buckets and Mem is in bytes.
type ProjectSummary struct {
	CPU              []*float64 `json:"cpu"`
	Mem              []*float64 `json:"mem"`
	CPUNow           *float64   `json:"cpuNow"`
	MemNow           *float64   `json:"memNow"`
	NetRxBytesPerSec *float64   `json:"netRxBytesPerSec"`
	NetTxBytesPerSec *float64   `json:"netTxBytesPerSec"`
}

type SummaryTop struct {
	CPU []TopEntry `json:"cpu"`
	Mem []TopEntry `json:"mem"`
}

type TopEntry struct {
	Container string  `json:"container"`
	Service   string  `json:"service"`
	Project   string  `json:"project"`
	Value     float64 `json:"value"`
}

// EventMessage is the payload of an "event" message on GET /api/events: one
// Docker container event. Project and Service are empty for containers that
// are not part of a compose project. ExitCode is set only for "die" and Health
// only for "health_status".
type EventMessage struct {
	Action    string    `json:"action"`
	Container string    `json:"container"`
	Project   string    `json:"project"`
	Service   string    `json:"service"`
	Image     string    `json:"image"`
	Time      time.Time `json:"time"`
	ExitCode  *int      `json:"exitCode,omitempty"`
	Health    string    `json:"health,omitempty"`
}

// ContainerRow is one row of GET /api/containers.
type ContainerRow struct {
	ID          string            `json:"id"` // first 12 hex
	Name        string            `json:"name"`
	Image       string            `json:"image"`
	ImageID     string            `json:"imageId"`
	State       string            `json:"state"`
	Status      string            `json:"status"`
	Health      string            `json:"health"`
	ExitCode    *int              `json:"exitCode"` // null unless exited with a parsed code
	CreatedAt   time.Time         `json:"createdAt"`
	Project     string            `json:"project"`
	Service     string            `json:"service"`
	Number      int               `json:"number,omitempty"` // compose replica number; 0 when unlabelled
	Stack       string            `json:"stack"`
	Managed     string            `json:"managed"`  // "stack" | "compose" | "none"
	Ports       []string          `json:"ports"`    // published only, never null
	Networks    map[string]string `json:"networks"` // never null
	CPU         *float64          `json:"cpu"`      // null without a sampler reading
	Mem         *uint64           `json:"mem"`
	MemLimit    *uint64           `json:"memLimit"`
	Restarts24h int               `json:"restarts24h"`
}

// ContainerMount is one mount in ContainerDetail.
type ContainerMount struct {
	Name        string `json:"name"`
	Type        string `json:"type"`
	Source      string `json:"source"`
	Destination string `json:"destination"`
	ReadOnly    bool   `json:"readOnly"`
}

// ContainerDetail is GET /api/containers/{id}. It is deliberately without
// env, command, entrypoint, user and host config: they can hold secrets.
type ContainerDetail struct {
	ID            string            `json:"id"` // full
	Name          string            `json:"name"`
	Image         string            `json:"image"`
	ImageID       string            `json:"imageId"`
	State         string            `json:"state"`
	Status        string            `json:"status"`
	Health        string            `json:"health"`
	StartedAt     *time.Time        `json:"startedAt"`  // null when Docker reports none
	FinishedAt    *time.Time        `json:"finishedAt"` // null when Docker reports none
	ExitCode      *int              `json:"exitCode"`   // null while running
	RestartPolicy string            `json:"restartPolicy"`
	MemoryLimit   *uint64           `json:"memoryLimit"` // HostConfig.Memory in bytes; null when unlimited
	Restarts24h   int               `json:"restarts24h"`
	Project       string            `json:"project"`
	Service       string            `json:"service"`
	Stack         string            `json:"stack"`
	Managed       string            `json:"managed"`
	Ports         []string          `json:"ports"`    // never null
	Networks      map[string]string `json:"networks"` // never null
	Mounts        []ContainerMount  `json:"mounts"`   // never null
	Labels        map[string]string `json:"labels"`   // never null
}

// NetworkCreateRequest configures a user-created Docker network.
type NetworkCreateRequest struct {
	Name       string `json:"name"`
	Driver     string `json:"driver"`
	Subnet     string `json:"subnet"`
	Gateway    string `json:"gateway"`
	IPRange    string `json:"ipRange"`
	Parent     string `json:"parent"`
	IPvlanMode string `json:"ipvlanMode"`
	Internal   bool   `json:"internal"`
}

// UpdateStatus is the update-notice state: GET /api/settings/update, the
// checker's Status(), and `stackstead upgrade --check -o json`.
type UpdateStatus struct {
	Current   string    `json:"current"`
	Installer string    `json:"installer"`
	Command   string    `json:"command"`
	State     string    `json:"state"`
	Latest    string    `json:"latest"`
	NotesURL  string    `json:"notesURL"`
	CheckedAt time.Time `json:"checkedAt,omitzero"`
	Error     string    `json:"error"`
}

// Storage response DTOs deliberately expose only safe inventory metadata.
type StorageConsumer struct {
	ContainerID string `json:"containerId"`
	Name        string `json:"name"`
	State       string `json:"state"`
	Project     string `json:"project"`
	Service     string `json:"service"`
	Stack       string `json:"stack"`
}

type StorageDeclaration struct {
	Stack      string `json:"stack"`
	Service    string `json:"service"`
	Ref        string `json:"ref"`
	StackState string `json:"stackState"`
}

type StorageProtection struct {
	Reason string `json:"reason"`
	Stack  string `json:"stack"`
}

type StorageImage struct {
	ID         string               `json:"id"`
	Tags       []string             `json:"tags"`
	Digests    []string             `json:"digests"`
	Created    time.Time            `json:"created"`
	Size       *int64               `json:"size"`
	SharedSize *int64               `json:"sharedSize"`
	Containers []StorageConsumer    `json:"containers"`
	DeclaredBy []StorageDeclaration `json:"declaredBy"`
	Dangling   bool                 `json:"dangling"`
	Status     string               `json:"status"`
	Protection *StorageProtection   `json:"protection"`
}

type StorageVolume struct {
	Name         string               `json:"name"`
	Driver       string               `json:"driver"`
	Scope        string               `json:"scope"`
	Project      string               `json:"project"`
	CreatedAt    time.Time            `json:"createdAt"`
	Labels       map[string]string    `json:"labels"`
	Size         *int64               `json:"size"`
	RefCount     *int64               `json:"refCount"`
	SizesPending bool                 `json:"sizesPending"`
	Containers   []StorageConsumer    `json:"containers"`
	DeclaredBy   []StorageDeclaration `json:"declaredBy"`
	Protection   *StorageProtection   `json:"protection"`
	Status       string               `json:"status"`
}

type StorageBuildRecord struct {
	ID          string     `json:"id"`
	Type        string     `json:"type"`
	Description string     `json:"description"`
	Size        *int64     `json:"size"`
	InUse       bool       `json:"inUse"`
	Shared      bool       `json:"shared"`
	CreatedAt   time.Time  `json:"createdAt"`
	LastUsedAt  *time.Time `json:"lastUsedAt"`
	UsageCount  int64      `json:"usageCount"`
}

type StorageKindTotals struct {
	Count       int        `json:"count"`
	Size        *int64     `json:"size"`
	Reclaimable *int64     `json:"reclaimable"`
	SizesAt     *time.Time `json:"sizesAt"`
	Refreshing  bool       `json:"refreshing"`
	Error       string     `json:"error"`
}

type StorageTopContainer struct {
	Name   string `json:"name"`
	Stack  string `json:"stack"`
	SizeRw *int64 `json:"sizeRw"`
}

type StorageOverview struct {
	Images              StorageKindTotals     `json:"images"`
	Containers          StorageKindTotals     `json:"containers"`
	Volumes             StorageKindTotals     `json:"volumes"`
	BuildCache          StorageKindTotals     `json:"buildCache"`
	TopContainers       []StorageTopContainer `json:"topContainers"`
	DeclarationsUnknown []string              `json:"declarationsUnknown"`
}

type StorageImages struct {
	Images []StorageImage    `json:"images"`
	Totals StorageKindTotals `json:"totals"`
}

type StorageVolumes struct {
	Volumes []StorageVolume   `json:"volumes"`
	Totals  StorageKindTotals `json:"totals"`
}

type StorageBuildCache struct {
	Records []StorageBuildRecord `json:"records"`
	Totals  StorageKindTotals    `json:"totals"`
}

type StoragePlanRequest struct {
	Kind      string `json:"kind"`
	Selection string `json:"selection,omitempty"`
	Ref       string `json:"ref,omitempty"`
	Name      string `json:"name,omitempty"`
}

type StoragePlanItem struct {
	Kind  string `json:"kind"`
	ID    string `json:"id"`
	Ref   string `json:"ref"`
	Bytes *int64 `json:"bytes"`
}

type StorageProtectedItem struct {
	Kind       string `json:"kind"`
	ID         string `json:"id"`
	Ref        string `json:"ref"`
	Reason     string `json:"reason"`
	Stack      string `json:"stack"`
	StackState string `json:"stackState"`
}

type StorageReclaim struct {
	Min   *int64 `json:"min"`
	Max   *int64 `json:"max"`
	Exact bool   `json:"exact"`
}

type StoragePlan struct {
	ID            string                 `json:"id"`
	Kind          string                 `json:"kind"`
	Mode          string                 `json:"mode,omitempty"`
	CreatedAt     time.Time              `json:"createdAt"`
	ExpiresAt     time.Time              `json:"expiresAt"`
	Items         []StoragePlanItem      `json:"items"`
	Protected     []StorageProtectedItem `json:"protected"`
	Warnings      []string               `json:"warnings"`
	Reclaim       StorageReclaim         `json:"reclaim"`
	ConfirmPhrase string                 `json:"confirmPhrase"`
}

type StorageConfirmRequest struct {
	Confirm string `json:"confirm"`
}

type StorageRefresh struct {
	StartedAt time.Time `json:"startedAt"`
}

type StorageRateLimit struct {
	Error      string `json:"error"`
	RetryAfter int    `json:"retryAfter"`
}

type ActionEntry struct {
	ID          int64     `json:"id"`
	TS          time.Time `json:"ts"`
	Username    string    `json:"username"`
	Kind        string    `json:"kind"`
	Scope       string    `json:"scope"`
	Target      string    `json:"target"`
	Detail      string    `json:"detail"`
	Bytes       *int64    `json:"bytes"`
	Result      string    `json:"result"`
	OperationID string    `json:"operationId"`
}

type StorageImageDetail struct {
	StorageImage
	Architecture string            `json:"architecture"`
	OS           string            `json:"os"`
	Layers       int               `json:"layers"`
	Labels       map[string]string `json:"labels"`
}

type StorageVolumeDetail struct {
	StorageVolume
	Mountpoint string `json:"mountpoint"`
}
