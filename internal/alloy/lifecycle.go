package alloy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ApplyOptions configures safe config writing, reloading, health-checking, and rollback.
type ApplyOptions struct {
	ConfigPath    string
	BackupDir     string
	HTTPAddr      string
	NoReload      bool
	HealthTimeout time.Duration
	PollInterval  time.Duration
}

// BackupFile copies srcPath (if it exists) into backupDir with a timestamped name.
// Returns an empty path if srcPath does not exist yet.
func BackupFile(srcPath, backupDir string) (string, error) {
	data, err := os.ReadFile(srcPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", fmt.Errorf("read config for backup %s: %w", srcPath, err)
	}
	if err := os.MkdirAll(backupDir, 0o750); err != nil {
		return "", fmt.Errorf("create backup dir %s: %w", backupDir, err)
	}
	base := filepath.Base(srcPath)
	stamp := time.Now().UTC().Format("20060102T150405.000000000Z")
	backupPath := filepath.Join(backupDir, fmt.Sprintf("%s.%s.bak", base, stamp))
	if err := AtomicWriteFile(backupPath, data, 0o640); err != nil {
		return "", fmt.Errorf("write backup %s: %w", backupPath, err)
	}
	return backupPath, nil
}

// AtomicWriteFile writes data via temp file + fsync + chmod + atomic rename.
// If path already exists, its existing mode is preserved instead of perm.
func AtomicWriteFile(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create dir %s: %w", dir, err)
	}
	if info, err := os.Stat(path); err == nil {
		perm = info.Mode().Perm()
	}

	tmp, err := os.CreateTemp(dir, ".forge-tmp-*")
	if err != nil {
		return fmt.Errorf("create temp file in %s: %w", dir, err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp file: %w", err)
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp file: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("rename temp file to %s: %w", path, err)
	}
	cleanup = false
	return nil
}

// ReloadAndVerify attempts hot-reload (/-/reload or systemctl reload alloy) when active,
// or starts alloy when stopped, then polls systemd + /-/ready until healthy or timed out.
func ReloadAndVerify(ctx context.Context, sys *System, opts ApplyOptions) error {
	if sys == nil {
		sys = DefaultSystem()
	}
	timeout := opts.HealthTimeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	interval := opts.PollInterval
	if interval <= 0 {
		interval = 500 * time.Millisecond
	}
	addr := normalizeHTTPAddr(opts.HTTPAddr)
	if addr == "" {
		addr = DefaultHTTPAddr
	}

	hasSystemctl := false
	if _, err := sys.LookPath("systemctl"); err == nil {
		hasSystemctl = true
	}

	active := false
	if hasSystemctl {
		stdout, _, err := sys.Runner.Run(ctx, "systemctl", "is-active", "alloy")
		active = err == nil && strings.TrimSpace(stdout) == "active"
	} else {
		active = CheckReady(ctx, sys, addr)
	}

	if active {
		reloaded, err := tryHTTPReload(ctx, sys, addr)
		if err != nil {
			return err
		}
		if !reloaded {
			if hasSystemctl {
				if _, stderr, rerr := sys.Runner.Run(ctx, "systemctl", "reload", "alloy"); rerr != nil {
					if _, rstderr, resterr := sys.Runner.Run(ctx, "systemctl", "restart", "alloy"); resterr != nil {
						return fmt.Errorf("reload alloy failed (%s) and restart failed (%s)", strings.TrimSpace(stderr), strings.TrimSpace(rstderr))
					}
				}
			} else {
				return fmt.Errorf("failed to hot-reload alloy at http://%s/-/reload and systemctl is unavailable", addr)
			}
		}
	} else if hasSystemctl {
		if _, stderr, err := sys.Runner.Run(ctx, "systemctl", "start", "alloy"); err != nil {
			return fmt.Errorf("start alloy failed: %s", strings.TrimSpace(stderr))
		}
	} else {
		return errors.New("alloy is not reachable and systemctl is unavailable")
	}

	deadline := time.Now().Add(timeout)
	for {
		svcOK := true
		if hasSystemctl {
			stdout, _, err := sys.Runner.Run(ctx, "systemctl", "is-active", "alloy")
			svcOK = err == nil && strings.TrimSpace(stdout) == "active"
		}
		readyOK := CheckReady(ctx, sys, addr)
		if svcOK && readyOK {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("alloy health check timed out after %s (service_active=%v ready=%v)", timeout, svcOK, readyOK)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(interval):
		}
	}
}

// tryHTTPReload returns (true, nil) on HTTP 200, (false, err) on HTTP 400/5xx config error,
// or (false, nil) if the HTTP endpoint could not be reached.
func tryHTTPReload(ctx context.Context, sys *System, addr string) (bool, error) {
	rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	url := fmt.Sprintf("http://%s/-/reload", strings.TrimPrefix(strings.TrimPrefix(addr, "http://"), "https://"))
	req, err := http.NewRequestWithContext(rctx, http.MethodPost, url, nil)
	if err != nil {
		return false, nil
	}
	resp, err := sys.HTTP.Do(req)
	if err != nil {
		return false, nil
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return true, nil
	}
	msg := strings.TrimSpace(string(body))
	if msg == "" {
		msg = resp.Status
	}
	return false, fmt.Errorf("alloy /-/reload rejected configuration (HTTP %d): %s", resp.StatusCode, msg)
}

// ApplyWithAutoRollback backs up the existing file, atomically writes newContent,
// optionally reloads & verifies Alloy, and automatically restores the backup if
// reload or health-check fails.
func ApplyWithAutoRollback(ctx context.Context, sys *System, opts ApplyOptions, newContent string) (backupPath string, rolledBack bool, err error) {
	if sys == nil {
		sys = DefaultSystem()
	}
	backupPath, err = BackupFile(opts.ConfigPath, opts.BackupDir)
	if err != nil {
		return "", false, err
	}
	existedBefore := backupPath != ""

	if err := AtomicWriteFile(opts.ConfigPath, []byte(newContent), 0o640); err != nil {
		return backupPath, false, err
	}

	if opts.NoReload {
		return backupPath, false, nil
	}

	reloadErr := ReloadAndVerify(ctx, sys, opts)
	if reloadErr == nil {
		return backupPath, false, nil
	}

	// Auto-rollback immediately.
	if existedBefore {
		prevData, readErr := os.ReadFile(backupPath)
		if readErr != nil {
			return backupPath, false, fmt.Errorf("reload failed (%v) and could not read backup %s (%v)", reloadErr, backupPath, readErr)
		}
		if writeErr := AtomicWriteFile(opts.ConfigPath, prevData, 0o640); writeErr != nil {
			return backupPath, false, fmt.Errorf("reload failed (%v) and auto-rollback write failed (%v)", reloadErr, writeErr)
		}
		_ = ReloadAndVerify(ctx, sys, ApplyOptions{
			ConfigPath:    opts.ConfigPath,
			HTTPAddr:      opts.HTTPAddr,
			HealthTimeout: 5 * time.Second,
			PollInterval:  opts.PollInterval,
		})
	} else {
		_ = os.Remove(opts.ConfigPath)
	}
	return backupPath, true, fmt.Errorf("reload failed and config was automatically rolled back: %w", reloadErr)
}
