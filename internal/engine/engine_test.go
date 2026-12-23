package engine

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dvargas1/forge/internal/alloy"
	"github.com/dvargas1/forge/internal/model"
	"github.com/dvargas1/forge/internal/secrets"
	"github.com/dvargas1/forge/internal/store/sqlite"
)

func newTestEngine(t *testing.T) (*Engine, string) {
	t.Helper()
	dir := t.TempDir()
	db, err := sqlite.Open(filepath.Join(dir, "state", "forge.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	cfgPath := filepath.Join(dir, "etc", "config.alloy")
	secDir := filepath.Join(dir, "etc", "secrets")
	eng := New(Options{
		ConfigPath: cfgPath,
		StateDir:   filepath.Join(dir, "state"),
		SecretsDir: secDir,
		Store:      db,
		Secrets:    secrets.NewManager(secDir),
		System: &alloy.System{
			LookPath: func(string) (string, error) { return "", errors.New("no bin") },
		},
	})
	return eng, cfgPath
}

func TestEngineAdoptDriftApplyRollback(t *testing.T) {
	ctx := context.Background()
	eng, cfgPath := newTestEngine(t)

	// Seed unadopted config
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
		t.Fatal(err)
	}
	existing := `// User opaque block
discovery.relabel "keep_me" {
  targets = [{"__address__" = "127.0.0.1:9000"}]
}

prometheus.remote_write "prom_main" {
  endpoint {
    url = "http://127.0.0.1:9090/api/v1/write"
  }
}

prometheus.exporter.unix "host" {}

prometheus.scrape "host_scrape" {
  targets    = prometheus.exporter.unix.host.targets
  forward_to = [prometheus.remote_write.prom_main.receiver]
}
`
	if err := os.WriteFile(cfgPath, []byte(existing), 0o640); err != nil {
		t.Fatal(err)
	}

	// Unadopted config blocks apply unless forced
	if _, err := eng.Apply(ctx, ApplyOptions{NoReload: true}); !errors.Is(err, ErrUnadoptedConfig) {
		t.Fatalf("expected ErrUnadoptedConfig, got %v", err)
	}

	// Adopt baseline
	plan, rev1, err := eng.ApplyAdopt(ctx)
	if err != nil {
		t.Fatalf("ApplyAdopt failed: %v", err)
	}
	if len(plan.Destinations) != 1 || len(plan.Integrations) != 1 || rev1 == 0 {
		t.Fatalf("unexpected adopt plan: %+v rev=%d", plan, rev1)
	}

	// Add secret-backed loki destination and logs integration
	lokiDest, err := eng.AddDestination(ctx, DestinationInput{
		Name:        "loki-prod",
		Type:        model.DestinationLoki,
		URL:         "https://loki.example.com/loki/api/v1/push",
		AuthType:    model.AuthBearer,
		SecretValue: []byte("top-secret-token-xyz"),
	})
	if err != nil {
		t.Fatalf("AddDestination loki failed: %v", err)
	}
	if _, err := eng.AddIntegration(ctx, &model.Integration{
		Name:    "syslogs",
		Type:    "logs",
		Enabled: true,
		Params:  json.RawMessage(`{"destination":"loki-prod","source":"journal"}`),
	}); err != nil {
		t.Fatalf("AddIntegration failed: %v", err)
	}

	// Cannot delete destination still in use
	if err := eng.RemoveDestination(ctx, lokiDest.Name); !errors.Is(err, ErrDestinationInUse) {
		t.Fatalf("expected ErrDestinationInUse, got %v", err)
	}

	// Apply changes
	res2, err := eng.Apply(ctx, ApplyOptions{NoReload: true, Message: "add loki"})
	if err != nil {
		t.Fatalf("Apply failed: %v", err)
	}
	if res2.NoOp {
		t.Fatal("expected non-noop apply")
	}

	// Ensure opaque block preserved & secret never appears in config or sqlite file
	diskBytes, _ := os.ReadFile(cfgPath)
	disk := string(diskBytes)
	if !strings.Contains(disk, `discovery.relabel "keep_me"`) {
		t.Fatalf("expected opaque block preserved:\n%s", disk)
	}
	if strings.Contains(disk, "top-secret-token-xyz") {
		t.Fatal("plaintext secret leaked into config.alloy!")
	}
	dbBytes, _ := os.ReadFile(filepath.Join(filepath.Dir(eng.BackupDir()), "forge.db"))
	if strings.Contains(string(dbBytes), "top-secret-token-xyz") {
		t.Fatal("plaintext secret leaked into forge.db!")
	}

	// Simulate manual drift on disk -> apply must fail unless --force
	if err := os.WriteFile(cfgPath, append(diskBytes, []byte("\n// manual drift\n")...), 0o640); err != nil {
		t.Fatal(err)
	}
	drift, err := eng.Diff(ctx)
	if err != nil || drift.State != model.DriftDrifted {
		t.Fatalf("expected drifted state, got %+v err=%v", drift, err)
	}
	if _, err := eng.Apply(ctx, ApplyOptions{NoReload: true}); !errors.Is(err, ErrDriftDetected) {
		t.Fatalf("expected ErrDriftDetected, got %v", err)
	}

	// Force re-apply clears drift
	if _, err := eng.Apply(ctx, ApplyOptions{NoReload: true, Force: true, Message: "reapply"}); err != nil {
		t.Fatalf("force Apply failed: %v", err)
	}

	// Rollback to rev1 restores pre-loki state without removing secret file
	rbRes, err := eng.Rollback(ctx, rev1, ApplyOptions{NoReload: true})
	if err != nil {
		t.Fatalf("Rollback failed: %v", err)
	}
	if rbRes.Action != model.RevisionActionRollback {
		t.Fatalf("expected rollback action, got %s", rbRes.Action)
	}
	dests, _ := eng.ListDestinations(ctx)
	if len(dests) != 1 || dests[0].RiverLabel != "prom_main" {
		t.Fatalf("expected rolled-back destinations to contain only prom_main, got %+v", dests)
	}
	if _, err := os.Stat(lokiDest.SecretPath); err != nil {
		t.Fatalf("expected rollback NOT to delete secret file, stat err=%v", err)
	}
}
