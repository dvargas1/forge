package secrets

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestManagerWriteCheckRotateDelete(t *testing.T) {
	dir := t.TempDir()
	mgr := NewManager(dir)

	p, hash1, err := mgr.Write("prom-prod", []byte("super-secret-value\r\n"))
	if err != nil {
		t.Fatalf("Write failed: %v", err)
	}
	if filepath.Dir(p) != dir {
		t.Fatalf("expected file inside %s, got %s", dir, p)
	}

	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("ReadFile failed: %v", err)
	}
	if string(raw) != "super-secret-value" {
		t.Fatalf("expected trimmed secret, got %q", string(raw))
	}

	info, err := os.Stat(p)
	if err != nil {
		t.Fatalf("Stat failed: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("expected mode 0600, got %04o", info.Mode().Perm())
	}

	if err := mgr.Check(p); err != nil {
		t.Fatalf("Check failed: %v", err)
	}

	// Rotate value
	p2, hash2, err := mgr.Write("prom-prod", []byte("rotated-secret\n"))
	if err != nil {
		t.Fatalf("rotate Write failed: %v", err)
	}
	if p2 != p {
		t.Fatalf("expected same path %s, got %s", p, p2)
	}
	if hash1 == hash2 {
		t.Fatalf("expected hash to change after rotation")
	}

	// Permission failure
	if err := os.Chmod(p, 0o644); err != nil {
		t.Fatalf("Chmod failed: %v", err)
	}
	if err := mgr.Check(p); err == nil || !strings.Contains(err.Error(), "overly permissive") {
		t.Fatalf("expected permission error, got %v", err)
	}

	// Delete works inside dir
	if err := mgr.Delete(p); err != nil {
		t.Fatalf("Delete failed: %v", err)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatalf("expected file to be deleted, stat err=%v", err)
	}
	// Deleting missing file is a no-op
	if err := mgr.Delete(p); err != nil {
		t.Fatalf("Delete missing failed: %v", err)
	}
}

func TestManagerRejectsTraversalAndEmpty(t *testing.T) {
	dir := t.TempDir()
	mgr := NewManager(dir)

	if _, _, err := mgr.Write("../escape", []byte("secret")); err == nil {
		t.Fatalf("expected traversal error")
	}
	if _, _, err := mgr.Write("empty-key", []byte("\r\n")); err == nil {
		t.Fatalf("expected empty secret error")
	}
	outside := filepath.Join(t.TempDir(), "outside.secret")
	if err := os.WriteFile(outside, []byte("x"), 0o600); err != nil {
		t.Fatalf("write outside: %v", err)
	}
	if err := mgr.Delete(outside); err == nil {
		t.Fatalf("expected refusing to delete outside secrets dir")
	}
}
