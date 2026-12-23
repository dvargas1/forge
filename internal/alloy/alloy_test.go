package alloy

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fakeRunner struct {
	fn func(name string, args ...string) (string, string, error)
}

func (f fakeRunner) Run(_ context.Context, name string, args ...string) (string, string, error) {
	return f.fn(name, args...)
}

type fakeHTTP struct {
	fn func(req *http.Request) (*http.Response, error)
}

func (f fakeHTTP) Do(req *http.Request) (*http.Response, error) {
	return f.fn(req)
}

func httpResp(code int, body string) *http.Response {
	return &http.Response{
		StatusCode: code,
		Status:     http.StatusText(code),
		Body:       io.NopCloser(bytes.NewBufferString(body)),
		Header:     make(http.Header),
	}
}

func TestValidateTwoLayers(t *testing.T) {
	ctx := context.Background()

	// Layer 1 only when binary missing
	sysNoBin := &System{
		LookPath: func(string) (string, error) { return "", errors.New("not found") },
		Runner:   fakeRunner{fn: func(string, ...string) (string, string, error) { return "", "", nil }},
		HTTP:     fakeHTTP{fn: func(*http.Request) (*http.Response, error) { return nil, errors.New("unused") }},
	}
	res, err := Validate(ctx, sysNoBin, `logging { level = "info" }`, "", nil)
	if err != nil || !res.Valid || res.AlloyBinaryAvailable {
		t.Fatalf("expected layer-1-only success, got res=%+v err=%v", res, err)
	}

	// Layer 1 syntax error
	if _, err := Validate(ctx, sysNoBin, `logging { level = `, "", nil); err == nil {
		t.Fatal("expected syntax error")
	}

	// Layer 2 passes with mock alloy binary
	bin := filepath.Join(t.TempDir(), "alloy")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	sysWithBin := &System{
		LookPath: func(string) (string, error) { return bin, nil },
		Runner: fakeRunner{fn: func(name string, args ...string) (string, string, error) {
			if name != bin || len(args) < 2 || args[0] != "validate" {
				t.Fatalf("unexpected call: %s %v", name, args)
			}
			return "", "", nil
		}},
	}
	res, err = Validate(ctx, sysWithBin, `logging { level = "info" }`, bin, nil)
	if err != nil || !res.Valid || !res.AlloyValidateRan {
		t.Fatalf("expected layer 2 success, got res=%+v err=%v", res, err)
	}

	// Layer 2 fails with stderr diagnostic
	sysFail := &System{
		LookPath: func(string) (string, error) { return bin, nil },
		Runner: fakeRunner{fn: func(string, ...string) (string, string, error) {
			return "", "unknown attribute foo", errors.New("exit status 1")
		}},
	}
	if _, err := Validate(ctx, sysFail, `logging { level = "info" }`, bin, nil); err == nil || !strings.Contains(err.Error(), "unknown attribute foo") {
		t.Fatalf("expected layer 2 diagnostic error, got %v", err)
	}
}

func TestApplyWithAutoRollback(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.alloy")
	backupDir := filepath.Join(dir, "backups")
	if err := os.WriteFile(cfgPath, []byte("old-config\n"), 0o640); err != nil {
		t.Fatal(err)
	}

	// Happy path: hot-reload 200 + ready 200
	sysOK := &System{
		LookPath: func(name string) (string, error) { return "/usr/bin/" + name, nil },
		Runner: fakeRunner{fn: func(name string, args ...string) (string, string, error) {
			return "active\n", "", nil
		}},
		HTTP: fakeHTTP{fn: func(req *http.Request) (*http.Response, error) {
			if req.Method == http.MethodPost && req.URL.Path == "/-/reload" {
				return httpResp(200, "ok"), nil
			}
			return httpResp(200, "Alloy is ready."), nil
		}},
	}
	bp, rb, err := ApplyWithAutoRollback(ctx, sysOK, ApplyOptions{
		ConfigPath:    cfgPath,
		BackupDir:     backupDir,
		HTTPAddr:      "127.0.0.1:12345",
		HealthTimeout: time.Second,
		PollInterval:  10 * time.Millisecond,
	}, "new-config\n")
	if err != nil || rb || bp == "" {
		t.Fatalf("expected apply ok, backup=%q rolledBack=%v err=%v", bp, rb, err)
	}
	got, _ := os.ReadFile(cfgPath)
	if string(got) != "new-config\n" {
		t.Fatalf("expected new-config, got %q", string(got))
	}

	// Failure path: /-/reload returns 400 -> auto-rollback restores previous content!
	sysFail := &System{
		LookPath: func(name string) (string, error) { return "/usr/bin/" + name, nil },
		Runner: fakeRunner{fn: func(string, ...string) (string, string, error) {
			return "active\n", "", nil
		}},
		HTTP: fakeHTTP{fn: func(req *http.Request) (*http.Response, error) {
			if req.Method == http.MethodPost && req.URL.Path == "/-/reload" {
				cur, _ := os.ReadFile(cfgPath)
				if strings.Contains(string(cur), "broken") {
					return httpResp(400, "bad component"), nil
				}
				return httpResp(200, "restored"), nil
			}
			return httpResp(200, "Alloy is ready."), nil
		}},
	}
	_, rb, err = ApplyWithAutoRollback(ctx, sysFail, ApplyOptions{
		ConfigPath:    cfgPath,
		BackupDir:     backupDir,
		HTTPAddr:      "127.0.0.1:12345",
		HealthTimeout: time.Second,
		PollInterval:  10 * time.Millisecond,
	}, "broken-config\n")
	if err == nil || !rb {
		t.Fatalf("expected rollback=true and error, got rolledBack=%v err=%v", rb, err)
	}
	restored, _ := os.ReadFile(cfgPath)
	if string(restored) != "new-config\n" {
		t.Fatalf("expected auto-rollback to restore new-config, got %q", string(restored))
	}

	// Stopped service path: starts alloy when inactive
	started := false
	sysStart := &System{
		LookPath: func(name string) (string, error) { return "/usr/bin/" + name, nil },
		Runner: fakeRunner{fn: func(name string, args ...string) (string, string, error) {
			if len(args) >= 2 && args[0] == "is-active" {
				if started {
					return "active\n", "", nil
				}
				return "inactive\n", "", errors.New("exit 3")
			}
			if len(args) >= 2 && args[0] == "start" {
				started = true
				return "", "", nil
			}
			return "", "", nil
		}},
		HTTP: fakeHTTP{fn: func(req *http.Request) (*http.Response, error) {
			return httpResp(200, "Alloy is ready."), nil
		}},
	}
	if err := ReloadAndVerify(ctx, sysStart, ApplyOptions{
		HTTPAddr:      "127.0.0.1:12345",
		HealthTimeout: time.Second,
		PollInterval:  10 * time.Millisecond,
	}); err != nil || !started {
		t.Fatalf("expected start fallback to succeed, started=%v err=%v", started, err)
	}
}

func TestDetectDistroAndPlanInstall(t *testing.T) {
	dir := t.TempDir()
	debFile := filepath.Join(dir, "os-deb")
	_ = os.WriteFile(debFile, []byte("ID=ubuntu\nVERSION_ID=\"24.04\"\nID_LIKE=debian\n"), 0o644)
	d, err := DetectDistro(debFile)
	if err != nil || d.Family != "debian" {
		t.Fatalf("expected debian, got %+v err=%v", d, err)
	}
	steps, err := PlanInstall(d, InstallOptions{Version: "1.5.0-1"})
	if err != nil {
		t.Fatalf("PlanInstall debian failed: %v", err)
	}
	joined := ""
	for _, s := range steps {
		joined += s.String() + "\n"
	}
	if !strings.Contains(joined, "apt.grafana.com") || !strings.Contains(joined, "alloy=1.5.0-1") {
		t.Fatalf("unexpected debian install plan:\n%s", joined)
	}

	rhelFile := filepath.Join(dir, "os-rhel")
	_ = os.WriteFile(rhelFile, []byte("ID=rocky\nID_LIKE=\"rhel centos fedora\"\n"), 0o644)
	r, err := DetectDistro(rhelFile)
	if err != nil || r.Family != "rhel" {
		t.Fatalf("expected rhel, got %+v err=%v", r, err)
	}
	rSteps, err := PlanInstall(r, InstallOptions{Upgrade: true})
	if err != nil {
		t.Fatalf("PlanInstall rhel failed: %v", err)
	}
	rJoined := ""
	for _, s := range rSteps {
		rJoined += s.String() + "\n"
	}
	if !strings.Contains(rJoined, "rpm.grafana.com") || !strings.Contains(rJoined, "dnf upgrade -y alloy") {
		t.Fatalf("unexpected rhel upgrade plan:\n%s", rJoined)
	}

	badFile := filepath.Join(dir, "os-bad")
	_ = os.WriteFile(badFile, []byte("ID=alpine\n"), 0o644)
	if _, err := DetectDistro(badFile); err == nil {
		t.Fatal("expected unsupported distro error")
	}
}
