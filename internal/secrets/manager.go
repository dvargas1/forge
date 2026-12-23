package secrets

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/dvargas1/forge/internal/model"
)

// Manager writes, checks, and removes local Alloy secret files under Dir.
// Plaintext secrets are never stored in SQLite.
type Manager struct {
	Dir        string
	OwnerUser  string
	OwnerGroup string
	OnWarning  func(msg string)
}

// NewManager creates a secret file Manager with default alloy ownership.
func NewManager(dir string) *Manager {
	return &Manager{
		Dir:        dir,
		OwnerUser:  "alloy",
		OwnerGroup: "alloy",
	}
}

// SecretPath returns the canonical path for a secret key inside Dir.
func (m *Manager) SecretPath(key string) (string, error) {
	if err := model.ValidateName(key); err != nil {
		return "", fmt.Errorf("invalid secret key: %w", err)
	}
	absDir, err := filepath.Abs(m.Dir)
	if err != nil {
		return "", fmt.Errorf("resolve secrets dir: %w", err)
	}
	target := filepath.Join(absDir, key+".secret")
	if !isWithinDir(absDir, target) {
		return "", fmt.Errorf("secret path escapes secrets directory: %s", key)
	}
	return target, nil
}

// Write trims trailing CR/LF characters, validates the value is non-empty,
// writes it atomically with mode 0600 (best-effort chown to alloy:alloy when root),
// and returns the final file path and hex-encoded SHA-256 digest.
func (m *Manager) Write(key string, value []byte) (string, string, error) {
	finalPath, err := m.SecretPath(key)
	if err != nil {
		return "", "", err
	}
	trimmed := bytes.TrimRight(value, "\r\n")
	if len(trimmed) == 0 {
		return "", "", errors.New("secret value must not be empty")
	}

	absDir := filepath.Dir(finalPath)
	if err := os.MkdirAll(absDir, 0o750); err != nil {
		return "", "", fmt.Errorf("create secrets dir %s: %w", absDir, err)
	}

	tmp, err := os.CreateTemp(absDir, ".forge-secret-*.tmp")
	if err != nil {
		return "", "", fmt.Errorf("create temp secret file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return "", "", fmt.Errorf("chmod temp secret file: %w", err)
	}
	if _, err := tmp.Write(trimmed); err != nil {
		_ = tmp.Close()
		return "", "", fmt.Errorf("write temp secret file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return "", "", fmt.Errorf("sync temp secret file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return "", "", fmt.Errorf("close temp secret file: %w", err)
	}

	if err := os.Rename(tmpPath, finalPath); err != nil {
		return "", "", fmt.Errorf("rename temp secret file: %w", err)
	}
	cleanup = false

	if err := os.Chmod(finalPath, 0o600); err != nil {
		return "", "", fmt.Errorf("chmod secret file %s: %w", finalPath, err)
	}

	m.tryChown(finalPath)

	sum := sha256.Sum256(trimmed)
	return finalPath, hex.EncodeToString(sum[:]), nil
}

// Delete removes a secret file if it resides inside Dir. Missing files are ignored.
func (m *Manager) Delete(path string) error {
	if path == "" {
		return nil
	}
	absDir, err := filepath.Abs(m.Dir)
	if err != nil {
		return fmt.Errorf("resolve secrets dir: %w", err)
	}
	absPath, err := filepath.Abs(path)
	if err != nil {
		return fmt.Errorf("resolve secret path: %w", err)
	}
	if !isWithinDir(absDir, absPath) {
		return fmt.Errorf("refusing to delete secret outside %s: %s", absDir, absPath)
	}
	if err := os.Remove(absPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove secret file %s: %w", absPath, err)
	}
	return nil
}

// Check verifies that a secret file exists, is a non-empty regular file,
// and does not grant group or other permissions.
func (m *Manager) Check(path string) error {
	if strings.TrimSpace(path) == "" {
		return errors.New("secret path is empty")
	}
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("stat secret file %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("secret file %s is not a regular file", path)
	}
	if info.Size() == 0 {
		return fmt.Errorf("secret file %s is empty", path)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("secret file %s has overly permissive mode %04o (expected 0600)", path, info.Mode().Perm())
	}
	return nil
}

func (m *Manager) tryChown(path string) {
	if os.Geteuid() != 0 || m.OwnerUser == "" {
		return
	}
	u, err := user.Lookup(m.OwnerUser)
	if err != nil {
		m.warn(fmt.Sprintf("user %q not found; keeping current owner on %s", m.OwnerUser, path))
		return
	}
	uid, err := strconv.Atoi(u.Uid)
	if err != nil {
		return
	}
	gid := -1
	if m.OwnerGroup != "" {
		if g, err := user.LookupGroup(m.OwnerGroup); err == nil {
			if parsed, err := strconv.Atoi(g.Gid); err == nil {
				gid = parsed
			}
		}
	}
	if gid == -1 {
		if parsed, err := strconv.Atoi(u.Gid); err == nil {
			gid = parsed
		}
	}
	if err := os.Chown(path, uid, gid); err != nil {
		m.warn(fmt.Sprintf("chown %s to %s:%s failed: %v", path, m.OwnerUser, m.OwnerGroup, err))
	}
}

func (m *Manager) warn(msg string) {
	if m.OnWarning != nil {
		m.OnWarning(msg)
	}
}

func isWithinDir(dir, target string) bool {
	rel, err := filepath.Rel(dir, target)
	if err != nil {
		return false
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return false
	}
	return true
}
