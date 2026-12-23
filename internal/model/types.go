package model

import (
	"encoding/json"
	"time"
)

// DestinationType identifies the telemetry backend protocol of a Destination.
type DestinationType string

const (
	DestinationPrometheus DestinationType = "prometheus"
	DestinationLoki       DestinationType = "loki"
	DestinationOTLP       DestinationType = "otlp"
)

// AuthType identifies the authentication method used by a Destination or scrape job.
type AuthType string

const (
	AuthNone   AuthType = "none"
	AuthBasic  AuthType = "basic"
	AuthBearer AuthType = "bearer"
)

// OTLPProtocol identifies the transport protocol for an OTLP Destination.
type OTLPProtocol string

const (
	OTLPGRPC OTLPProtocol = "grpc"
	OTLPHTTP OTLPProtocol = "http"
)

// Destination represents a reusable telemetry endpoint and its secret-file metadata.
// Plaintext secrets are never stored in the model or database.
type Destination struct {
	ID           string            `json:"id"`
	Name         string            `json:"name"`
	RiverLabel   string            `json:"river_label"`
	Type         DestinationType   `json:"type"`
	URL          string            `json:"url"`
	Protocol     OTLPProtocol      `json:"protocol,omitempty"`
	AuthType     AuthType          `json:"auth_type"`
	Username     string            `json:"username,omitempty"`
	SecretPath   string            `json:"secret_path,omitempty"`
	SecretSHA256 string            `json:"secret_sha256,omitempty"`
	TLSInsecure  bool              `json:"tls_insecure,omitempty"`
	Headers      map[string]string `json:"headers,omitempty"`
	CreatedAt    time.Time         `json:"created_at"`
	UpdatedAt    time.Time         `json:"updated_at"`
}

// Integration represents a high-level catalog integration compiled to River.
type Integration struct {
	ID         string          `json:"id"`
	Name       string          `json:"name"`
	Type       string          `json:"type"`
	Enabled    bool            `json:"enabled"`
	TargetExpr string          `json:"target_expr"`
	Params     json.RawMessage `json:"params"`
	CreatedAt  time.Time       `json:"created_at"`
	UpdatedAt  time.Time       `json:"updated_at"`
}

// RawBlock represents a user-managed raw River escape-hatch block.
type RawBlock struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Enabled    bool      `json:"enabled"`
	TargetExpr string    `json:"target_expr"`
	Content    string    `json:"content"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// OpaqueBlock stores pre-existing River configuration preserved verbatim.
type OpaqueBlock struct {
	ID         string    `json:"id"`
	Position   int       `json:"position"`
	Content    string    `json:"content"`
	SourceNote string    `json:"source_note,omitempty"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// RevisionAction describes what triggered a revision entry.
type RevisionAction string

const (
	RevisionActionApply    RevisionAction = "apply"
	RevisionActionRollback RevisionAction = "rollback"
	RevisionActionAdopt    RevisionAction = "adopt"
)

// RevisionStatus records whether a revision succeeded or was rolled back.
type RevisionStatus string

const (
	RevisionStatusApplied          RevisionStatus = "applied"
	RevisionStatusFailedRolledBack RevisionStatus = "failed_rolled_back"
)

// Revision is an immutable record of an apply, rollback, or adopt event.
type Revision struct {
	ID             int64          `json:"id"`
	CreatedAt      time.Time      `json:"created_at"`
	Action         RevisionAction `json:"action"`
	Status         RevisionStatus `json:"status"`
	Message        string         `json:"message,omitempty"`
	RenderedConfig string         `json:"rendered_config"`
	SHA256         string         `json:"sha256"`
	SnapshotJSON   string         `json:"snapshot_json"`
	BackupPath     string         `json:"backup_path,omitempty"`
	ErrorMessage   string         `json:"error_message,omitempty"`
}

// StateSnapshot captures the complete desired state for lossless rollbacks.
type StateSnapshot struct {
	Destinations []Destination `json:"destinations"`
	Integrations []Integration `json:"integrations"`
	RawBlocks    []RawBlock    `json:"raw_blocks"`
	OpaqueBlocks []OpaqueBlock `json:"opaque_blocks"`
}

// DriftState summarizes how disk configuration compares to Forge's tracked state.
type DriftState string

const (
	DriftInSync         DriftState = "in_sync"
	DriftPendingChanges DriftState = "pending_changes"
	DriftDrifted        DriftState = "drifted"
	DriftUnadopted      DriftState = "unadopted"
	DriftNotInitialized DriftState = "not_initialized"
)

// DriftReport contains hashes and diffs comparing disk, last applied, and desired configs.
type DriftReport struct {
	State             DriftState `json:"state"`
	ConfigPath        string     `json:"config_path"`
	ConfigExists      bool       `json:"config_exists"`
	DiskSHA256        string     `json:"disk_sha256,omitempty"`
	LastAppliedSHA256 string     `json:"last_applied_sha256,omitempty"`
	DesiredSHA256     string     `json:"desired_sha256"`
	DiskVsLastDiff    string     `json:"disk_vs_last_diff,omitempty"`
	DesiredVsDiskDiff string     `json:"desired_vs_disk_diff,omitempty"`
}

// AlloyInfo describes the local Alloy installation and runtime health.
type AlloyInfo struct {
	Installed     bool   `json:"installed"`
	BinaryPath    string `json:"binary_path,omitempty"`
	Version       string `json:"version,omitempty"`
	ConfigPath    string `json:"config_path"`
	HTTPAddr      string `json:"http_addr"`
	ServiceActive bool   `json:"service_active"`
	ServiceStatus string `json:"service_status"`
	Ready         bool   `json:"ready"`
}

// HostStatus aggregates Alloy state, drift report, entity counts, and latest revision.
type HostStatus struct {
	Alloy            AlloyInfo   `json:"alloy"`
	Drift            DriftReport `json:"drift"`
	DestinationCount int         `json:"destination_count"`
	IntegrationCount int         `json:"integration_count"`
	RawBlockCount    int         `json:"raw_block_count"`
	OpaqueBlockCount int         `json:"opaque_block_count"`
	LastRevision     *Revision   `json:"last_revision,omitempty"`
}
