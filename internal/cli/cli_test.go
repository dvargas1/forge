package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func runCLI(t *testing.T, stdin string, args ...string) (string, error) {
	t.Helper()
	cmd := NewRootCmd("v1-test")
	var out, errBuf bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errBuf)
	cmd.SetIn(strings.NewReader(stdin))
	cmd.SetArgs(args)
	err := cmd.Execute()
	if err != nil {
		return out.String() + errBuf.String(), err
	}
	return out.String(), nil
}

func TestCLIEndToEndWorkflow(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.alloy")
	stateDir := filepath.Join(dir, "state")
	secDir := filepath.Join(dir, "secrets")
	base := []string{"--config", cfgPath, "--state-dir", stateDir, "--secrets-dir", secDir}

	// Ensure no literal --password / --token flags exist
	destAdd, _, err := NewRootCmd("test").Find([]string{"destination", "add"})
	if err != nil {
		t.Fatal(err)
	}
	if destAdd.Flags().Lookup("password") != nil || destAdd.Flags().Lookup("token") != nil {
		t.Fatal("destination add must NOT expose literal --password or --token flags")
	}

	// Add destination with secret via stdin
	if _, err := runCLI(t, "my-secret-123\n", append(base, "destination", "add", "prom", "--type", "prometheus", "--url", "https://prom.example.com/push", "--auth", "bearer", "--secret-stdin")...); err != nil {
		t.Fatalf("destination add failed: %v", err)
	}

	// Add host-metrics integration
	if _, err := runCLI(t, "", append(base, "integration", "add", "host", "--type", "host-metrics", "--destination", "prom", "--interval", "30s")...); err != nil {
		t.Fatalf("integration add failed: %v", err)
	}

	// Add raw block
	if _, err := runCLI(t, "logging { level = \"info\" }\n", append(base, "raw", "add", "base-log")...); err != nil {
		t.Fatalf("raw add failed: %v", err)
	}

	// Validate & apply
	if out, err := runCLI(t, "", append(base, "validate")...); err != nil {
		t.Fatalf("validate failed: %v (%s)", err, out)
	}
	if out, err := runCLI(t, "", append(base, "apply", "--yes", "--no-reload", "-m", "init")...); err != nil {
		t.Fatalf("apply failed: %v (%s)", err, out)
	}

	// Status JSON reports in_sync
	out, err := runCLI(t, "", append(base, "status", "--json")...)
	if err != nil {
		t.Fatalf("status --json failed: %v (%s)", err, out)
	}
	var st struct {
		Drift struct {
			State string `json:"state"`
		} `json:"drift"`
		DestinationCount int `json:"destination_count"`
		IntegrationCount int `json:"integration_count"`
		RawBlockCount    int `json:"raw_block_count"`
	}
	if err := json.Unmarshal([]byte(out), &st); err != nil {
		t.Fatalf("invalid status json: %v\n%s", err, out)
	}
	if st.Drift.State != "in_sync" || st.DestinationCount != 1 || st.IntegrationCount != 1 || st.RawBlockCount != 1 {
		t.Fatalf("unexpected status: %+v", st)
	}

	// Alloy install --dry-run
	osRel := filepath.Join(dir, "os-release")
	_ = os.WriteFile(osRel, []byte("ID=debian\nVERSION_ID=\"12\"\n"), 0o644)
	dryOut, err := runCLI(t, "", "alloy", "install", "--dry-run", "--os-release", osRel)
	if err != nil || !strings.Contains(dryOut, "apt.grafana.com") {
		t.Fatalf("alloy install --dry-run failed: err=%v out=%s", err, dryOut)
	}
}
