package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gpb/internal/config"
)

func withInput(t *testing.T, input string, fn func()) string {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "stdin-*")
	if err != nil {
		t.Fatalf("CreateTemp stdin: %v", err)
	}
	if _, err := f.WriteString(input); err != nil {
		f.Close()
		t.Fatalf("write stdin: %v", err)
	}
	if _, err := f.Seek(0, 0); err != nil {
		f.Close()
		t.Fatalf("seek stdin: %v", err)
	}
	defer f.Close()

	prevIn := stdin
	stdin = f
	defer func() { stdin = prevIn }()

	return capture(t, fn)
}

func extractRecoveryKey(t *testing.T, out string) string {
	t.Helper()
	for _, line := range strings.Split(out, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.Count(trimmed, "-") == 13 && len(trimmed) == 56+13 {
			return trimmed
		}
	}
	t.Fatalf("recovery key not found in output:\n%s", out)
	return ""
}

func TestVaultCLILifecycle(t *testing.T) {
	dataDir := t.TempDir()
	photosDir := filepath.Join(t.TempDir(), "photos")
	t.Setenv("GPB_DATA_DIR", dataDir)
	t.Setenv("GPB_PHOTOS_DIR", photosDir)

	cfg, err := config.Load(dataDir)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	if err := cfg.SetPassword("web-password-12345"); err != nil {
		t.Fatalf("SetPassword: %v", err)
	}

	// Refuse matching web UI password.
	withInput(t, "web-password-12345\nweb-password-12345\n", func() {
		err = runVault(t.Context(), []string{"init"})
	})
	if err == nil || !strings.Contains(err.Error(), "web UI password") {
		t.Fatalf("expected refusal when matching web UI password, got %v", err)
	}

	// Refuse short passphrase.
	withInput(t, "short\nshort\n", func() {
		err = runVault(t.Context(), []string{"init"})
	})
	if err == nil || !strings.Contains(err.Error(), "12 characters") {
		t.Fatalf("expected refusal for short passphrase, got %v", err)
	}

	// Init succeeds, pins vault ID in config.toml, prints recovery key once.
	const pass1 = "vault-passphrase-one"
	const pass2 = "vault-passphrase-two"
	const pass3 = "vault-passphrase-three"
	initOut := withInput(t, pass1+"\n"+pass1+"\n", func() {
		err = runVault(t.Context(), []string{"init"})
	})
	if err != nil {
		t.Fatalf("vault init: %v", err)
	}
	recKey := extractRecoveryKey(t, initOut)
	reloaded, err := config.Load(dataDir)
	if err != nil || len(reloaded.Vault.PinnedID) != 64 {
		t.Fatalf("expected pinned_id saved to config.toml, got %q err=%v", reloaded.Vault.PinnedID, err)
	}

	// Status while empty.
	statusOut := capture(t, func() { err = runVault(t.Context(), []string{"status"}) })
	if err != nil || !strings.Contains(statusOut, "Initialized: yes") || !strings.Contains(statusOut, "Encrypted blobs: 0") {
		t.Fatalf("unexpected status output (err=%v):\n%s", err, statusOut)
	}

	// Add while locked (two files with the same basename to exercise collision avoidance on export).
	dirA := filepath.Join(t.TempDir(), "a")
	dirB := filepath.Join(t.TempDir(), "b")
	_ = os.MkdirAll(dirA, 0o700)
	_ = os.MkdirAll(dirB, 0o700)
	fileA := filepath.Join(dirA, "secret.txt")
	fileB := filepath.Join(dirB, "secret.txt")
	_ = os.WriteFile(fileA, []byte("first secret"), 0o600)
	_ = os.WriteFile(fileB, []byte("second secret"), 0o600)

	addOut := capture(t, func() {
		err = runVault(t.Context(), []string{"add", "--notes", "private note", "--tags", "docs,tax", fileA, fileB})
	})
	if err != nil {
		t.Fatalf("vault add: %v", err)
	}
	var sealedIDs []string
	for _, line := range strings.Split(strings.TrimSpace(addOut), "\n") {
		if strings.HasPrefix(line, "sealed ") {
			sealedIDs = append(sealedIDs, strings.TrimPrefix(line, "sealed "))
		}
	}
	if len(sealedIDs) != 2 {
		t.Fatalf("expected 2 sealed IDs, got:\n%s", addOut)
	}

	// List absorbs inbox and filters by tag.
	listOut := withInput(t, pass1+"\n", func() {
		err = runVault(t.Context(), []string{"list", "--kind", "file", "--tag", "tax"})
	})
	if err != nil || !strings.Contains(listOut, "2 item(s)") || !strings.Contains(listOut, "secret.txt") {
		t.Fatalf("unexpected vault list (err=%v):\n%s", err, listOut)
	}

	// Verify locked & deep.
	verifyLockedOut := capture(t, func() { err = runVault(t.Context(), []string{"verify"}) })
	if err != nil || !strings.Contains(verifyLockedOut, "2 file(s) checked, 0 issue(s)") {
		t.Fatalf("vault verify locked (err=%v):\n%s", err, verifyLockedOut)
	}
	verifyDeepOut := withInput(t, pass1+"\n", func() { err = runVault(t.Context(), []string{"verify", "--deep"}) })
	if err != nil || !strings.Contains(verifyDeepOut, "2 file(s) checked, 0 issue(s)") {
		t.Fatalf("vault verify --deep (err=%v):\n%s", err, verifyDeepOut)
	}

	// Export all (checks collision-free filenames).
	exportDir := filepath.Join(t.TempDir(), "export")
	exportOut := withInput(t, pass1+"\n", func() {
		err = runVault(t.Context(), []string{"export", "all", exportDir})
	})
	if err != nil {
		t.Fatalf("vault export all: %v\n%s", err, exportOut)
	}
	exportedFiles, err := os.ReadDir(exportDir)
	if err != nil || len(exportedFiles) != 2 {
		t.Fatalf("expected 2 exported files without overwrite, got %v err=%v", exportedFiles, err)
	}
	var gotBodies []string
	for _, de := range exportedFiles {
		b, _ := os.ReadFile(filepath.Join(exportDir, de.Name()))
		gotBodies = append(gotBodies, string(b))
	}
	joined := strings.Join(gotBodies, "|")
	if !strings.Contains(joined, "first secret") || !strings.Contains(joined, "second secret") {
		t.Fatalf("exported bodies mismatch: %q", joined)
	}

	// Export filename sanitization.
	if got := sanitizeExportFilename("../../etc/passwd", "abcdef1234567890"); got != "passwd" {
		t.Fatalf("sanitizeExportFilename traversal = %q, want %q", got, "passwd")
	}
	if got := sanitizeExportFilename(`..\win\..`, "abcdef1234567890"); got != "abcdef123456" {
		t.Fatalf("sanitizeExportFilename fallback = %q, want %q", got, "abcdef123456")
	}

	// Passwd.
	withInput(t, pass1+"\n"+pass2+"\n"+pass2+"\n", func() {
		err = runVault(t.Context(), []string{"passwd"})
	})
	if err != nil {
		t.Fatalf("vault passwd: %v", err)
	}

	// Recover using original recovery key.
	withInput(t, recKey+"\n"+pass3+"\n"+pass3+"\n", func() {
		err = runVault(t.Context(), []string{"recover"})
	})
	if err != nil {
		t.Fatalf("vault recover: %v", err)
	}

	// Rotate recovery key.
	rotOut := withInput(t, pass3+"\n", func() {
		err = runVault(t.Context(), []string{"rotate-recovery"})
	})
	if err != nil {
		t.Fatalf("vault rotate-recovery: %v", err)
	}
	newRecKey := extractRecoveryKey(t, rotOut)
	if newRecKey == recKey {
		t.Fatal("rotate-recovery returned the same recovery key")
	}

	// Remove one item by unique prefix.
	withInput(t, pass3+"\n", func() {
		err = runVault(t.Context(), []string{"rm", sealedIDs[0][:12]})
	})
	if err != nil {
		t.Fatalf("vault rm: %v", err)
	}
	listAfter := withInput(t, pass3+"\n", func() {
		err = runVault(t.Context(), []string{"list"})
	})
	if err != nil || !strings.Contains(listAfter, "1 item(s)") {
		t.Fatalf("expected 1 item after rm (err=%v):\n%s", err, listAfter)
	}

	// Corrupt one blob file -> verify locked fails with non-zero error.
	blobPath := filepath.Join(reloaded.VaultDir(), "blobs", sealedIDs[1]+".gpbv")
	b, err := os.ReadFile(blobPath)
	if err != nil {
		t.Fatalf("read blob: %v", err)
	}
	b[len(b)-1] ^= 0xff
	if err := os.WriteFile(blobPath, b, 0o600); err != nil {
		t.Fatalf("write corrupt blob: %v", err)
	}
	var buf bytes.Buffer
	prev := stdout
	stdout = &buf
	err = runVault(t.Context(), []string{"verify"})
	stdout = prev
	if err == nil {
		t.Fatalf("expected vault verify to fail on corrupted blob, output:\n%s", buf.String())
	}
}
