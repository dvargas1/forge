package sqlite

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"github.com/dvargas1/forge/internal/model"
	"github.com/dvargas1/forge/internal/store"
)

func TestStoreCRUDAndRestore(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "state", "forge.db")

	s, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer s.Close()

	// Meta
	if _, err := s.GetMeta(ctx, "missing"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
	if err := s.SetMeta(ctx, "last_applied_sha256", "abc123"); err != nil {
		t.Fatalf("SetMeta failed: %v", err)
	}
	if got, err := s.GetMeta(ctx, "last_applied_sha256"); err != nil || got != "abc123" {
		t.Fatalf("GetMeta got (%q, %v)", got, err)
	}

	// Destination CRUD & duplicate error
	d := &model.Destination{
		Name:       "prom-prod",
		RiverLabel: "prom_prod",
		Type:       model.DestinationPrometheus,
		URL:        "https://mimir.example.com/api/v1/push",
		AuthType:   model.AuthBearer,
		SecretPath: "/etc/alloy/secrets/prom-prod.secret",
		Headers:    map[string]string{"X-Scope-OrgID": "acme"},
	}
	if err := s.CreateDestination(ctx, d); err != nil {
		t.Fatalf("CreateDestination failed: %v", err)
	}
	if err := s.CreateDestination(ctx, &model.Destination{
		Name:       "prom-prod",
		RiverLabel: "prom_prod_2",
		Type:       model.DestinationPrometheus,
		URL:        "https://other",
		AuthType:   model.AuthNone,
	}); !errors.Is(err, store.ErrAlreadyExists) {
		t.Fatalf("expected ErrAlreadyExists, got %v", err)
	}

	gotDest, err := s.GetDestinationByName(ctx, "prom-prod")
	if err != nil {
		t.Fatalf("GetDestinationByName failed: %v", err)
	}
	if gotDest.Headers["X-Scope-OrgID"] != "acme" {
		t.Fatalf("expected header acme, got %+v", gotDest.Headers)
	}

	// Integration CRUD
	integ := &model.Integration{
		Name:    "host",
		Type:    "host-metrics",
		Enabled: true,
		Params:  json.RawMessage(`{"destination":"prom-prod"}`),
	}
	if err := s.CreateIntegration(ctx, integ); err != nil {
		t.Fatalf("CreateIntegration failed: %v", err)
	}

	// Raw block CRUD
	raw := &model.RawBlock{
		Name:    "custom",
		Enabled: true,
		Content: `logging { level = "info" }`,
	}
	if err := s.CreateRawBlock(ctx, raw); err != nil {
		t.Fatalf("CreateRawBlock failed: %v", err)
	}

	// Opaque blocks
	if err := s.ReplaceOpaqueBlocks(ctx, []model.OpaqueBlock{
		{Content: "// untouched\nlogging { level = \"debug\" }\n", SourceNote: "adopted"},
	}); err != nil {
		t.Fatalf("ReplaceOpaqueBlocks failed: %v", err)
	}

	// Snapshot & revision
	snap := model.StateSnapshot{
		Destinations: []model.Destination{*gotDest},
		Integrations: []model.Integration{*integ},
		RawBlocks:    []model.RawBlock{*raw},
		OpaqueBlocks: []model.OpaqueBlock{{Content: "// untouched\n"}},
	}
	snapJSON, _ := json.Marshal(snap)
	revID, err := s.CreateRevision(ctx, &model.Revision{
		Action:         model.RevisionActionApply,
		Status:         model.RevisionStatusApplied,
		Message:        "initial",
		RenderedConfig: "cfg1",
		SHA256:         "sha1",
		SnapshotJSON:   string(snapJSON),
	})
	if err != nil || revID == 0 {
		t.Fatalf("CreateRevision failed: id=%d err=%v", revID, err)
	}

	// Mutate state, then restore snapshot
	if err := s.DeleteIntegration(ctx, "host"); err != nil {
		t.Fatalf("DeleteIntegration failed: %v", err)
	}
	if err := s.DeleteDestination(ctx, "prom-prod"); err != nil {
		t.Fatalf("DeleteDestination failed: %v", err)
	}
	if err := s.RestoreSnapshot(ctx, snap); err != nil {
		t.Fatalf("RestoreSnapshot failed: %v", err)
	}
	dests, _ := s.ListDestinations(ctx)
	integs, _ := s.ListIntegrations(ctx)
	if len(dests) != 1 || len(integs) != 1 {
		t.Fatalf("expected restored 1 dest & 1 integ, got %d / %d", len(dests), len(integs))
	}

	// Failed revision should not displace latest applied revision
	if _, err := s.CreateRevision(ctx, &model.Revision{
		Action:         model.RevisionActionApply,
		Status:         model.RevisionStatusFailedRolledBack,
		RenderedConfig: "bad",
		SHA256:         "badsha",
		SnapshotJSON:   "{}",
		ErrorMessage:   "boom",
	}); err != nil {
		t.Fatalf("CreateRevision failed rev: %v", err)
	}
	latest, err := s.GetLatestAppliedRevision(ctx)
	if err != nil {
		t.Fatalf("GetLatestAppliedRevision failed: %v", err)
	}
	if latest.ID != revID {
		t.Fatalf("expected latest applied rev %d, got %d", revID, latest.ID)
	}

	// Reopen persistence check
	if err := s.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	s2, err := Open(dbPath)
	if err != nil {
		t.Fatalf("reopen failed: %v", err)
	}
	defer s2.Close()
	if got, err := s2.GetMeta(ctx, "last_applied_sha256"); err != nil || got != "abc123" {
		t.Fatalf("after reopen GetMeta got (%q, %v)", got, err)
	}
}
