package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"gpb/internal/config"
	"gpb/internal/engine"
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

func TestVaultCLIAddDirectory(t *testing.T) {
	dataDir := t.TempDir()
	photosDir := filepath.Join(t.TempDir(), "photos")
	t.Setenv("GPB_DATA_DIR", dataDir)
	t.Setenv("GPB_PHOTOS_DIR", photosDir)

	const pass = "vault-dir-passphrase-1"
	var err error
	withInput(t, pass+"\n"+pass+"\n", func() {
		err = runVault(t.Context(), []string{"init"})
	})
	if err != nil {
		t.Fatalf("vault init: %v", err)
	}

	// Empty directory must fail.
	emptyDir := filepath.Join(t.TempDir(), "empty")
	if err := os.MkdirAll(emptyDir, 0o700); err != nil {
		t.Fatalf("mkdir empty: %v", err)
	}
	capture(t, func() {
		err = runVault(t.Context(), []string{"add", emptyDir})
	})
	if err == nil || !strings.Contains(err.Error(), "no files") {
		t.Fatalf("expected empty directory error, got %v", err)
	}

	// Build a nested folder tree with OS junk, symlinked file, and symlinked top-level dir.
	srcRoot := t.TempDir()
	tripDir := filepath.Join(srcRoot, "Trip")
	day1Dir := filepath.Join(tripDir, "Day 1")
	macosxDir := filepath.Join(tripDir, "__MACOSX")
	_ = os.MkdirAll(day1Dir, 0o700)
	_ = os.MkdirAll(macosxDir, 0o700)
	_ = os.WriteFile(filepath.Join(tripDir, "root.txt"), []byte("root"), 0o600)
	_ = os.WriteFile(filepath.Join(day1Dir, "day1.txt"), []byte("day1"), 0o600)
	_ = os.WriteFile(filepath.Join(tripDir, ".DS_Store"), []byte("junk"), 0o600)
	_ = os.WriteFile(filepath.Join(day1Dir, "._day1.txt"), []byte("junk"), 0o600)
	_ = os.WriteFile(filepath.Join(macosxDir, "ghost.txt"), []byte("junk"), 0o600)

	linkedTarget := filepath.Join(srcRoot, "outside.txt")
	_ = os.WriteFile(linkedTarget, []byte("outside"), 0o600)
	if err := os.Symlink(linkedTarget, filepath.Join(day1Dir, "linked.txt")); err != nil {
		t.Fatalf("symlink file: %v", err)
	}
	if err := os.Symlink(filepath.Join(srcRoot, "missing.txt"), filepath.Join(day1Dir, "broken.txt")); err != nil {
		t.Fatalf("symlink broken: %v", err)
	}
	if err := os.Symlink("..", filepath.Join(day1Dir, "loop")); err != nil {
		t.Fatalf("symlink cycle: %v", err)
	}
	if err := syscall.Mkfifo(filepath.Join(day1Dir, "named-pipe"), 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}

	symDir := filepath.Join(srcRoot, "TripLink")
	if err := os.Symlink(tripDir, symDir); err != nil {
		t.Fatalf("symlink top-level dir: %v", err)
	}
	looseFile := filepath.Join(srcRoot, "loose.txt")
	_ = os.WriteFile(looseFile, []byte("loose"), 0o600)

	// Add mixed file + symlinked top-level directory with explicit --album.
	addOut := capture(t, func() {
		err = runVault(t.Context(), []string{"add", "--album", "Archive", "--tags", "cli", symDir, looseFile})
	})
	if err != nil {
		t.Fatalf("vault add dir + file: %v", err)
	}
	var sealedCount int
	for _, line := range strings.Split(strings.TrimSpace(addOut), "\n") {
		if strings.HasPrefix(line, "sealed ") {
			sealedCount++
		}
	}
	// Expect root.txt, day1.txt, linked.txt, loose.txt = 4 files.
	if sealedCount != 4 {
		t.Fatalf("expected 4 sealed files, got %d:\n%s", sealedCount, addOut)
	}

	cfg, err := config.Load(dataDir)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	v, _, _ := engine.VaultFor(cfg)
	sess, err := v.Unlock(pass)
	if err != nil {
		t.Fatalf("Unlock: %v", err)
	}
	defer sess.Lock()

	albums, err := sess.ListAlbums()
	if err != nil {
		t.Fatalf("ListAlbums: %v", err)
	}
	byName := make(map[string]string, len(albums))
	for _, a := range albums {
		byName[a.Name] = a.ID
	}
	for _, want := range []string{"Archive", "TripLink", "TripLink / Day 1"} {
		if byName[want] == "" {
			t.Fatalf("expected album %q, got %+v", want, albums)
		}
	}

	entries, err := sess.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(entries) != 4 {
		t.Fatalf("expected 4 entries, got %+v", entries)
	}
	byFile := make(map[string][]string, len(entries))
	for _, e := range entries {
		byFile[e.Filename] = e.AlbumIDs
	}
	containsAll := func(got []string, want ...string) bool {
		if len(got) != len(want) {
			return false
		}
		set := make(map[string]bool, len(got))
		for _, id := range got {
			set[id] = true
		}
		for _, id := range want {
			if !set[id] {
				return false
			}
		}
		return true
	}
	if !containsAll(byFile["root.txt"], byName["Archive"], byName["TripLink"]) {
		t.Errorf("root.txt albums = %v, want Archive + TripLink", byFile["root.txt"])
	}
	if !containsAll(byFile["day1.txt"], byName["Archive"], byName["TripLink / Day 1"]) {
		t.Errorf("day1.txt albums = %v, want Archive + TripLink / Day 1", byFile["day1.txt"])
	}
	if !containsAll(byFile["linked.txt"], byName["Archive"], byName["TripLink / Day 1"]) {
		t.Errorf("linked.txt albums = %v, want Archive + TripLink / Day 1", byFile["linked.txt"])
	}
	if !containsAll(byFile["loose.txt"], byName["Archive"]) {
		t.Errorf("loose.txt albums = %v, want only Archive", byFile["loose.txt"])
	}

	// Refuse sealing the vault's own directory directly.
	capture(t, func() {
		err = runVault(t.Context(), []string{"add", cfg.VaultDir()})
	})
	if err == nil || !strings.Contains(err.Error(), "vault's own directory") {
		t.Fatalf("expected refusal when sealing vault directory itself, got %v", err)
	}

	// Sealing the parent photos directory skips the vault directory inside it.
	extraDir := filepath.Join(photosDir, "Extra")
	if err := os.MkdirAll(extraDir, 0o700); err != nil {
		t.Fatalf("mkdir extra: %v", err)
	}
	if err := os.WriteFile(filepath.Join(extraDir, "only-this.txt"), []byte("ok"), 0o600); err != nil {
		t.Fatalf("write extra file: %v", err)
	}
	parentOut := capture(t, func() {
		err = runVault(t.Context(), []string{"add", photosDir})
	})
	if err != nil {
		t.Fatalf("vault add photosDir (skipping vault/): %v", err)
	}
	var parentSealed int
	for _, line := range strings.Split(strings.TrimSpace(parentOut), "\n") {
		if strings.HasPrefix(line, "sealed ") {
			parentSealed++
		}
	}
	if parentSealed != 1 {
		t.Fatalf("expected exactly 1 sealed file (skipping vault/), got %d:\n%s", parentSealed, parentOut)
	}
}
