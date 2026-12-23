package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/dvargas1/forge/internal/alloy"
	"github.com/dvargas1/forge/internal/catalog"
	"github.com/dvargas1/forge/internal/model"
	"github.com/dvargas1/forge/internal/river"
	"github.com/dvargas1/forge/internal/secrets"
	"github.com/dvargas1/forge/internal/store"
)

const (
	metaLastAppliedSHA256     = "last_applied_sha256"
	metaLastAppliedRevisionID = "last_applied_revision_id"
)

var (
	// ErrDriftDetected is returned when disk config diverges from Forge's last applied hash.
	ErrDriftDetected = errors.New("drift detected: disk configuration differs from last applied revision (run `forge adopt` or pass `--force`)")
	// ErrUnadoptedConfig is returned when a config file exists on disk without a Forge baseline.
	ErrUnadoptedConfig = errors.New("unadopted config file exists on disk (run `forge adopt` or pass `--force`)")
	// ErrDestinationInUse is returned when attempting to remove a destination referenced by integrations.
	ErrDestinationInUse = errors.New("destination is still referenced by one or more integrations")
)

// Options configures an Engine instance.
type Options struct {
	ConfigPath    string
	StateDir      string
	SecretsDir    string
	AlloyBin      string
	AlloyAddr     string
	Store         store.Store
	Registry      *catalog.Registry
	Secrets       *secrets.Manager
	System        *alloy.System
	HealthTimeout time.Duration
	PollInterval  time.Duration
}

// Engine is the UI-agnostic core shared by the v1 CLI and future v1.5 web portal.
type Engine struct {
	store         store.Store
	registry      *catalog.Registry
	secrets       *secrets.Manager
	sys           *alloy.System
	configPath    string
	backupDir     string
	alloyBin      string
	alloyAddr     string
	healthTimeout time.Duration
	pollInterval  time.Duration
}

// New constructs an Engine from Options.
func New(opts Options) *Engine {
	reg := opts.Registry
	if reg == nil {
		reg = catalog.DefaultRegistry()
	}
	sys := opts.System
	if sys == nil {
		sys = alloy.DefaultSystem()
	}
	sec := opts.Secrets
	if sec == nil {
		sec = secrets.NewManager(opts.SecretsDir)
	}
	cfgPath := alloy.ResolveConfigPath(opts.ConfigPath, nil)
	httpAddr := alloy.ResolveHTTPAddr(opts.AlloyAddr, nil)
	backupDir := filepath.Join(opts.StateDir, "backups")

	return &Engine{
		store:         opts.Store,
		registry:      reg,
		secrets:       sec,
		sys:           sys,
		configPath:    cfgPath,
		backupDir:     backupDir,
		alloyBin:      opts.AlloyBin,
		alloyAddr:     httpAddr,
		healthTimeout: opts.HealthTimeout,
		pollInterval:  opts.PollInterval,
	}
}

// ConfigPath returns the resolved Alloy configuration file path.
func (e *Engine) ConfigPath() string { return e.configPath }

// BackupDir returns the backup directory used before writing config files.
func (e *Engine) BackupDir() string { return e.backupDir }

// Registry returns the integration catalog registry.
func (e *Engine) Registry() *catalog.Registry { return e.registry }

// Secrets returns the secret file manager.
func (e *Engine) Secrets() *secrets.Manager { return e.secrets }

// System returns the OS/systemd/HTTP abstraction.
func (e *Engine) System() *alloy.System { return e.sys }

// AlloyInfo detects the local Alloy installation and health.
func (e *Engine) AlloyInfo(ctx context.Context) model.AlloyInfo {
	return alloy.Detect(ctx, e.sys, alloy.DetectOptions{
		AlloyBin:   e.alloyBin,
		ConfigPath: e.configPath,
		HTTPAddr:   e.alloyAddr,
	})
}

// Snapshot loads the full desired state from storage.
func (e *Engine) Snapshot(ctx context.Context) (model.StateSnapshot, error) {
	dests, err := e.store.ListDestinations(ctx)
	if err != nil {
		return model.StateSnapshot{}, err
	}
	integs, err := e.store.ListIntegrations(ctx)
	if err != nil {
		return model.StateSnapshot{}, err
	}
	raws, err := e.store.ListRawBlocks(ctx)
	if err != nil {
		return model.StateSnapshot{}, err
	}
	opaques, err := e.store.ListOpaqueBlocks(ctx)
	if err != nil {
		return model.StateSnapshot{}, err
	}
	return model.StateSnapshot{
		Destinations: dests,
		Integrations: integs,
		RawBlocks:    raws,
		OpaqueBlocks: opaques,
	}, nil
}

// Status returns aggregated Alloy state, drift report, object counts, and latest revision.
func (e *Engine) Status(ctx context.Context) (*model.HostStatus, error) {
	snap, err := e.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	drift, _, err := e.CheckDrift(ctx)
	if err != nil {
		return nil, err
	}
	var lastRev *model.Revision
	revs, err := e.store.ListRevisions(ctx, 1)
	if err != nil {
		return nil, err
	}
	if len(revs) > 0 {
		lastRev = &revs[0]
	}
	return &model.HostStatus{
		Alloy:            e.AlloyInfo(ctx),
		Drift:            *drift,
		DestinationCount: len(snap.Destinations),
		IntegrationCount: len(snap.Integrations),
		RawBlockCount:    len(snap.RawBlocks),
		OpaqueBlockCount: len(snap.OpaqueBlocks),
		LastRevision:     lastRev,
	}, nil
}

// CheckDrift compares disk config, last applied revision, and desired compiled config.
func (e *Engine) CheckDrift(ctx context.Context) (*model.DriftReport, string, error) {
	snap, err := e.Snapshot(ctx)
	if err != nil {
		return nil, "", err
	}
	desired, desiredSHA, err := river.Compile(snap, e.registry)
	if err != nil {
		return nil, "", err
	}
	return e.computeDrift(ctx, desired, desiredSHA)
}

func (e *Engine) computeDrift(ctx context.Context, desired, desiredSHA string) (*model.DriftReport, string, error) {
	report := &model.DriftReport{
		ConfigPath:    e.configPath,
		DesiredSHA256: desiredSHA,
	}

	diskBytes, readErr := os.ReadFile(e.configPath)
	diskText := ""
	switch {
	case readErr == nil:
		report.ConfigExists = true
		diskText = string(diskBytes)
		report.DiskSHA256 = river.HashString(diskText)
	case errors.Is(readErr, os.ErrNotExist):
		report.ConfigExists = false
	default:
		return nil, "", fmt.Errorf("read config %s: %w", e.configPath, readErr)
	}

	lastSHA, err := e.store.GetMeta(ctx, metaLastAppliedSHA256)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, "", err
	}
	report.LastAppliedSHA256 = lastSHA

	var lastText string
	if lastRevIDStr, err := e.store.GetMeta(ctx, metaLastAppliedRevisionID); err == nil {
		if id, perr := strconv.ParseInt(lastRevIDStr, 10, 64); perr == nil {
			if rev, rerr := e.store.GetRevision(ctx, id); rerr == nil {
				lastText = rev.RenderedConfig
			}
		}
	}

	switch {
	case lastSHA == "" && !report.ConfigExists:
		report.State = model.DriftNotInitialized
	case lastSHA == "" && report.ConfigExists:
		report.State = model.DriftUnadopted
		report.DesiredVsDiskDiff = river.UnifiedDiff("disk:"+e.configPath, "desired", diskText, desired)
	case !report.ConfigExists || report.DiskSHA256 != lastSHA:
		report.State = model.DriftDrifted
		report.DiskVsLastDiff = river.UnifiedDiff("last-applied", "disk:"+e.configPath, lastText, diskText)
		report.DesiredVsDiskDiff = river.UnifiedDiff("disk:"+e.configPath, "desired", diskText, desired)
	case report.DiskSHA256 == desiredSHA:
		report.State = model.DriftInSync
	default:
		report.State = model.DriftPendingChanges
		report.DesiredVsDiskDiff = river.UnifiedDiff("disk:"+e.configPath, "desired", diskText, desired)
	}

	return report, desired, nil
}

// Diff returns the drift report comparing disk config and desired rendered state.
func (e *Engine) Diff(ctx context.Context) (*model.DriftReport, error) {
	report, _, err := e.CheckDrift(ctx)
	return report, err
}

// PreviewAdopt parses the current disk configuration and returns what would be adopted vs preserved verbatim.
func (e *Engine) PreviewAdopt(ctx context.Context) (*river.AdoptionPlan, error) {
	_ = ctx
	data, err := os.ReadFile(e.configPath)
	if err != nil {
		return nil, fmt.Errorf("read config %s for adoption: %w", e.configPath, err)
	}
	return river.AnalyzeForAdoption(e.configPath, data)
}

// ApplyAdopt records the conservative adoption baseline in SQLite without rewriting disk.
// It updates last_applied_sha256 to the current disk SHA-256 so the host immediately becomes tracked.
func (e *Engine) ApplyAdopt(ctx context.Context) (*river.AdoptionPlan, int64, error) {
	data, err := os.ReadFile(e.configPath)
	if err != nil {
		return nil, 0, fmt.Errorf("read config %s for adoption: %w", e.configPath, err)
	}
	diskText := string(data)
	plan, err := river.AnalyzeForAdoption(e.configPath, data)
	if err != nil {
		return nil, 0, err
	}

	snap := model.StateSnapshot{
		Destinations: plan.Destinations,
		Integrations: plan.Integrations,
		RawBlocks:    nil,
		OpaqueBlocks: plan.OpaqueBlocks,
	}
	if err := e.store.RestoreSnapshot(ctx, snap); err != nil {
		return nil, 0, fmt.Errorf("save adopted snapshot: %w", err)
	}

	snapJSON, err := json.Marshal(snap)
	if err != nil {
		return nil, 0, err
	}
	diskSHA := river.HashString(diskText)
	revID, err := e.store.CreateRevision(ctx, &model.Revision{
		Action:         model.RevisionActionAdopt,
		Status:         model.RevisionStatusApplied,
		Message:        fmt.Sprintf("adopted %d destinations, %d integrations, %d opaque blocks from %s", len(plan.Destinations), len(plan.Integrations), len(plan.OpaqueBlocks), e.configPath),
		RenderedConfig: diskText,
		SHA256:         diskSHA,
		SnapshotJSON:   string(snapJSON),
	})
	if err != nil {
		return nil, 0, err
	}
	if err := e.store.SetMeta(ctx, metaLastAppliedSHA256, diskSHA); err != nil {
		return nil, 0, err
	}
	if err := e.store.SetMeta(ctx, metaLastAppliedRevisionID, strconv.FormatInt(revID, 10)); err != nil {
		return nil, 0, err
	}
	return plan, revID, nil
}

// DestinationInput carries parameters for adding or editing a Destination.
// SecretValue is written straight to /etc/alloy/secrets/ and never persisted in SQLite.
type DestinationInput struct {
	Name        string
	Type        model.DestinationType
	URL         string
	Protocol    model.OTLPProtocol
	AuthType    model.AuthType
	Username    string
	SecretValue []byte
	TLSInsecure bool
	Headers     map[string]string
}

func (e *Engine) AddDestination(ctx context.Context, in DestinationInput) (*model.Destination, error) {
	if err := model.ValidateName(in.Name); err != nil {
		return nil, err
	}
	if err := model.ValidateDestinationType(in.Type); err != nil {
		return nil, err
	}
	if strings.TrimSpace(in.URL) == "" {
		return nil, errors.New("destination url is required")
	}
	authType := in.AuthType
	if authType == "" {
		authType = model.AuthNone
	}
	if err := model.ValidateAuthType(authType); err != nil {
		return nil, err
	}
	proto := in.Protocol
	if in.Type == model.DestinationOTLP && proto == "" {
		proto = model.OTLPGRPC
	}
	if in.Type == model.DestinationOTLP && proto != model.OTLPGRPC && proto != model.OTLPHTTP {
		return nil, fmt.Errorf("invalid OTLP protocol %q (expected grpc or http)", proto)
	}
	if in.Type != model.DestinationOTLP {
		proto = ""
	}

	d := &model.Destination{
		Name:        in.Name,
		RiverLabel:  model.SanitizeRiverLabel("forge_dst", in.Name),
		Type:        in.Type,
		URL:         strings.TrimSpace(in.URL),
		Protocol:    proto,
		AuthType:    authType,
		Username:    in.Username,
		TLSInsecure: in.TLSInsecure,
		Headers:     in.Headers,
	}

	if authType == model.AuthBasic && d.Username == "" {
		return nil, errors.New("basic auth requires --username")
	}
	if authType == model.AuthBasic || authType == model.AuthBearer {
		if len(in.SecretValue) == 0 {
			return nil, fmt.Errorf("%s auth requires a secret via --secret-stdin, --secret-file, or interactive prompt", authType)
		}
		secPath, secHash, err := e.secrets.Write("dest-"+d.Name, in.SecretValue)
		if err != nil {
			return nil, err
		}
		d.SecretPath = secPath
		d.SecretSHA256 = secHash
	}

	if err := e.store.CreateDestination(ctx, d); err != nil {
		if d.SecretPath != "" {
			_ = e.secrets.Delete(d.SecretPath)
		}
		return nil, err
	}
	return d, nil
}

func (e *Engine) EditDestination(ctx context.Context, in DestinationInput) (*model.Destination, error) {
	existing, err := e.store.GetDestinationByName(ctx, in.Name)
	if err != nil {
		return nil, err
	}
	if in.URL != "" {
		existing.URL = strings.TrimSpace(in.URL)
	}
	if in.Type != "" && in.Type != existing.Type {
		return nil, errors.New("changing a destination's type is not supported; create a new destination instead")
	}
	if existing.Type == model.DestinationOTLP && in.Protocol != "" {
		if in.Protocol != model.OTLPGRPC && in.Protocol != model.OTLPHTTP {
			return nil, fmt.Errorf("invalid OTLP protocol %q (expected grpc or http)", in.Protocol)
		}
		existing.Protocol = in.Protocol
	}
	if in.AuthType != "" {
		if err := model.ValidateAuthType(in.AuthType); err != nil {
			return nil, err
		}
		existing.AuthType = in.AuthType
	}
	if in.Username != "" {
		existing.Username = in.Username
	}
	existing.TLSInsecure = in.TLSInsecure
	if in.Headers != nil {
		existing.Headers = in.Headers
	}
	if len(in.SecretValue) > 0 {
		secPath, secHash, err := e.secrets.Write("dest-"+existing.Name, in.SecretValue)
		if err != nil {
			return nil, err
		}
		existing.SecretPath = secPath
		existing.SecretSHA256 = secHash
	}
	if existing.AuthType == model.AuthNone {
		existing.Username = ""
		existing.SecretPath = ""
		existing.SecretSHA256 = ""
	}
	if existing.AuthType == model.AuthBasic && (existing.Username == "" || existing.SecretPath == "") {
		return nil, errors.New("basic auth requires username and secret")
	}
	if existing.AuthType == model.AuthBearer && existing.SecretPath == "" {
		return nil, errors.New("bearer auth requires secret")
	}

	if err := e.store.UpdateDestination(ctx, existing); err != nil {
		return nil, err
	}
	return existing, nil
}

func (e *Engine) RotateDestinationSecret(ctx context.Context, name string, secretVal []byte) (*model.Destination, error) {
	d, err := e.store.GetDestinationByName(ctx, name)
	if err != nil {
		return nil, err
	}
	if d.AuthType != model.AuthBasic && d.AuthType != model.AuthBearer {
		return nil, fmt.Errorf("destination %q uses auth_type=%s and has no secret to rotate", name, d.AuthType)
	}
	key := "dest-" + d.Name
	secPath, secHash, err := e.secrets.Write(key, secretVal)
	if err != nil {
		return nil, err
	}
	d.SecretPath = secPath
	d.SecretSHA256 = secHash
	if err := e.store.UpdateDestination(ctx, d); err != nil {
		return nil, err
	}
	return d, nil
}

func (e *Engine) RemoveDestination(ctx context.Context, name string) error {
	d, err := e.store.GetDestinationByName(ctx, name)
	if err != nil {
		return err
	}
	integs, err := e.store.ListIntegrations(ctx)
	if err != nil {
		return err
	}
	var refs []string
	for _, integ := range integs {
		typ, ok := e.registry.Get(integ.Type)
		if !ok {
			continue
		}
		used, err := typ.ReferencedDestinations(integ.Params)
		if err != nil {
			continue
		}
		for _, u := range used {
			if u == name {
				refs = append(refs, integ.Name)
				break
			}
		}
	}
	if len(refs) > 0 {
		return fmt.Errorf("%w: %s", ErrDestinationInUse, strings.Join(refs, ", "))
	}
	if err := e.store.DeleteDestination(ctx, name); err != nil {
		return err
	}
	if d.SecretPath != "" {
		_ = e.secrets.Delete(d.SecretPath)
	}
	return nil
}

func (e *Engine) GetDestination(ctx context.Context, name string) (*model.Destination, error) {
	return e.store.GetDestinationByName(ctx, name)
}

func (e *Engine) ListDestinations(ctx context.Context) ([]model.Destination, error) {
	return e.store.ListDestinations(ctx)
}

func (e *Engine) destLookup(ctx context.Context) (catalog.DestinationLookup, error) {
	dests, err := e.store.ListDestinations(ctx)
	if err != nil {
		return nil, err
	}
	byName := make(map[string]model.Destination, len(dests))
	for _, d := range dests {
		byName[d.Name] = d
	}
	return func(name string) (*model.Destination, bool) {
		d, ok := byName[name]
		if !ok {
			return nil, false
		}
		cp := d
		return &cp, true
	}, nil
}

func (e *Engine) AddIntegration(ctx context.Context, integ *model.Integration) (*model.Integration, error) {
	if err := model.ValidateName(integ.Name); err != nil {
		return nil, err
	}
	typ, ok := e.registry.Get(integ.Type)
	if !ok {
		return nil, fmt.Errorf("unknown integration type %q", integ.Type)
	}
	lookup, err := e.destLookup(ctx)
	if err != nil {
		return nil, err
	}
	if err := typ.Validate(integ.Params, lookup); err != nil {
		return nil, err
	}
	if integ.TargetExpr == "" {
		integ.TargetExpr = "*"
	}
	if err := e.store.CreateIntegration(ctx, integ); err != nil {
		return nil, err
	}
	return integ, nil
}

func (e *Engine) EditIntegration(ctx context.Context, name string, params json.RawMessage, enabled *bool, targetExpr *string) (*model.Integration, error) {
	existing, err := e.store.GetIntegrationByName(ctx, name)
	if err != nil {
		return nil, err
	}
	if len(params) > 0 {
		existing.Params = params
	}
	if enabled != nil {
		existing.Enabled = *enabled
	}
	if targetExpr != nil && *targetExpr != "" {
		existing.TargetExpr = *targetExpr
	}
	typ, ok := e.registry.Get(existing.Type)
	if !ok {
		return nil, fmt.Errorf("unknown integration type %q", existing.Type)
	}
	lookup, err := e.destLookup(ctx)
	if err != nil {
		return nil, err
	}
	if err := typ.Validate(existing.Params, lookup); err != nil {
		return nil, err
	}
	if err := e.store.UpdateIntegration(ctx, existing); err != nil {
		return nil, err
	}
	return existing, nil
}

func (e *Engine) RemoveIntegration(ctx context.Context, name string) error {
	return e.store.DeleteIntegration(ctx, name)
}

func (e *Engine) GetIntegration(ctx context.Context, name string) (*model.Integration, error) {
	return e.store.GetIntegrationByName(ctx, name)
}

func (e *Engine) ListIntegrations(ctx context.Context) ([]model.Integration, error) {
	return e.store.ListIntegrations(ctx)
}

func (e *Engine) AddRawBlock(ctx context.Context, raw *model.RawBlock) (*model.RawBlock, error) {
	if err := model.ValidateName(raw.Name); err != nil {
		return nil, err
	}
	if strings.TrimSpace(raw.Content) == "" {
		return nil, errors.New("raw block content must not be empty")
	}
	if _, err := river.Parse(raw.Name+".alloy", []byte(raw.Content)); err != nil {
		return nil, fmt.Errorf("invalid River in raw block %q: %w", raw.Name, err)
	}
	if raw.TargetExpr == "" {
		raw.TargetExpr = "*"
	}
	if err := e.store.CreateRawBlock(ctx, raw); err != nil {
		return nil, err
	}
	return raw, nil
}

func (e *Engine) RemoveRawBlock(ctx context.Context, name string) error {
	return e.store.DeleteRawBlock(ctx, name)
}

func (e *Engine) GetRawBlock(ctx context.Context, name string) (*model.RawBlock, error) {
	return e.store.GetRawBlockByName(ctx, name)
}

func (e *Engine) ListRawBlocks(ctx context.Context) ([]model.RawBlock, error) {
	return e.store.ListRawBlocks(ctx)
}

// Validate compiles the desired snapshot and runs 2-layer validation.
func (e *Engine) Validate(ctx context.Context) (*alloy.ValidationResult, error) {
	snap, err := e.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	rendered, _, err := river.Compile(snap, e.registry)
	if err != nil {
		return nil, err
	}
	return alloy.Validate(ctx, e.sys, rendered, e.alloyBin, nil)
}

// ApplyOptions controls apply and rollback execution.
type ApplyOptions struct {
	Force    bool
	NoReload bool
	Message  string
}

// ApplyResult summarizes a completed apply or rollback operation.
type ApplyResult struct {
	RevisionID int64                  `json:"revision_id"`
	Action     model.RevisionAction   `json:"action"`
	SHA256     string                 `json:"sha256"`
	BackupPath string                 `json:"backup_path,omitempty"`
	NoOp       bool                   `json:"no_op"`
	Validation *alloy.ValidationResult `json:"validation"`
}

func (e *Engine) checkReferencedSecrets(snap model.StateSnapshot) error {
	for _, d := range snap.Destinations {
		if d.AuthType == model.AuthBasic || d.AuthType == model.AuthBearer {
			if err := e.secrets.Check(d.SecretPath); err != nil {
				return fmt.Errorf("destination %q secret check failed: %w", d.Name, err)
			}
		}
	}
	for _, integ := range snap.Integrations {
		if !integ.Enabled || integ.Type != "metrics-scrape" {
			continue
		}
		var p catalog.MetricsScrapeParams
		if err := json.Unmarshal(integ.Params, &p); err != nil {
			continue
		}
		if p.AuthType == model.AuthBasic || p.AuthType == model.AuthBearer {
			if err := e.secrets.Check(p.SecretPath); err != nil {
				return fmt.Errorf("integration %q secret check failed: %w", integ.Name, err)
			}
		}
	}
	return nil
}

// Apply compiles, checks drift, verifies secrets, validates, atomically writes,
// reloads/health-checks Alloy (auto-rolling back on failure), and records an immutable revision.
func (e *Engine) Apply(ctx context.Context, opts ApplyOptions) (*ApplyResult, error) {
	snap, err := e.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	return e.applySnapshot(ctx, snap, model.RevisionActionApply, opts, false)
}

// Rollback restores a previous revision's structured snapshot and disk config through
// the same safe apply pipeline. Secrets are never versioned or reverted.
// If revID == 0, it rolls back to the applied revision immediately before last_applied_revision_id.
func (e *Engine) Rollback(ctx context.Context, revID int64, opts ApplyOptions) (*ApplyResult, error) {
	targetID := revID
	if targetID == 0 {
		lastIDStr, err := e.store.GetMeta(ctx, metaLastAppliedRevisionID)
		if err != nil {
			return nil, errors.New("no applied revision found to roll back from")
		}
		lastID, err := strconv.ParseInt(lastIDStr, 10, 64)
		if err != nil {
			return nil, err
		}
		revs, err := e.store.ListRevisions(ctx, 100)
		if err != nil {
			return nil, err
		}
		for _, r := range revs {
			if r.Status == model.RevisionStatusApplied && r.ID < lastID {
				targetID = r.ID
				break
			}
		}
		if targetID == 0 {
			return nil, errors.New("no previous applied revision available to roll back to")
		}
	}

	rev, err := e.store.GetRevision(ctx, targetID)
	if err != nil {
		return nil, err
	}
	if rev.Status != model.RevisionStatusApplied {
		return nil, fmt.Errorf("revision %d has status %s and cannot be rolled back to", rev.ID, rev.Status)
	}
	var snap model.StateSnapshot
	if err := json.Unmarshal([]byte(rev.SnapshotJSON), &snap); err != nil {
		return nil, fmt.Errorf("decode snapshot for revision %d: %w", rev.ID, err)
	}
	if opts.Message == "" {
		opts.Message = fmt.Sprintf("rollback to revision %d", rev.ID)
	}
	return e.applySnapshot(ctx, snap, model.RevisionActionRollback, opts, true)
}

func (e *Engine) applySnapshot(ctx context.Context, snap model.StateSnapshot, action model.RevisionAction, opts ApplyOptions, restoreStateOnSuccess bool) (*ApplyResult, error) {
	rendered, desiredSHA, err := river.Compile(snap, e.registry)
	if err != nil {
		return nil, err
	}

	drift, _, err := e.computeDrift(ctx, rendered, desiredSHA)
	if err != nil {
		return nil, err
	}
	if !opts.Force {
		if drift.State == model.DriftUnadopted {
			return nil, ErrUnadoptedConfig
		}
		if drift.State == model.DriftDrifted {
			return nil, ErrDriftDetected
		}
	}

	if err := e.checkReferencedSecrets(snap); err != nil {
		return nil, err
	}

	valRes, err := alloy.Validate(ctx, e.sys, rendered, e.alloyBin, nil)
	if err != nil {
		return nil, err
	}

	if drift.State == model.DriftInSync && !opts.Force && !restoreStateOnSuccess {
		return &ApplyResult{
			Action:     action,
			SHA256:     desiredSHA,
			NoOp:       true,
			Validation: valRes,
		}, nil
	}

	snapJSON, err := json.Marshal(snap)
	if err != nil {
		return nil, err
	}

	backupPath, _, applyErr := alloy.ApplyWithAutoRollback(ctx, e.sys, alloy.ApplyOptions{
		ConfigPath:    e.configPath,
		BackupDir:     e.backupDir,
		HTTPAddr:      e.alloyAddr,
		NoReload:      opts.NoReload,
		HealthTimeout: e.healthTimeout,
		PollInterval:  e.pollInterval,
	}, rendered)

	if applyErr != nil {
		_, _ = e.store.CreateRevision(ctx, &model.Revision{
			Action:         action,
			Status:         model.RevisionStatusFailedRolledBack,
			Message:        opts.Message,
			RenderedConfig: rendered,
			SHA256:         desiredSHA,
			SnapshotJSON:   string(snapJSON),
			BackupPath:     backupPath,
			ErrorMessage:   applyErr.Error(),
		})
		return nil, applyErr
	}

	if restoreStateOnSuccess {
		if err := e.store.RestoreSnapshot(ctx, snap); err != nil {
			return nil, fmt.Errorf("config applied on disk but failed to restore SQLite state: %w", err)
		}
	}

	revID, err := e.store.CreateRevision(ctx, &model.Revision{
		Action:         action,
		Status:         model.RevisionStatusApplied,
		Message:        opts.Message,
		RenderedConfig: rendered,
		SHA256:         desiredSHA,
		SnapshotJSON:   string(snapJSON),
		BackupPath:     backupPath,
	})
	if err != nil {
		return nil, err
	}
	if err := e.store.SetMeta(ctx, metaLastAppliedSHA256, desiredSHA); err != nil {
		return nil, err
	}
	if err := e.store.SetMeta(ctx, metaLastAppliedRevisionID, strconv.FormatInt(revID, 10)); err != nil {
		return nil, err
	}

	return &ApplyResult{
		RevisionID: revID,
		Action:     action,
		SHA256:     desiredSHA,
		BackupPath: backupPath,
		Validation: valRes,
	}, nil
}

// History returns immutable revisions newest first.
func (e *Engine) History(ctx context.Context, limit int) ([]model.Revision, error) {
	return e.store.ListRevisions(ctx, limit)
}
