package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"gpb/internal/config"
	"gpb/internal/engine"
	"gpb/internal/store"
	"gpb/internal/syncer"
	"gpb/internal/thumbs"
	"gpb/internal/vault"
)

const (
	minVaultPassphraseLength = 12
	vaultIDDisplayLength     = 12
)

// stdin is a variable so tests can feed passphrases and recovery keys directly.
var stdin = os.Stdin

const vaultUsage = `usage:
  gpb vault init
  gpb vault status
  gpb vault add [--notes TEXT] [--tags a,b] [--album NAME] <path>...
  gpb vault move [--keep] [--notes TEXT] [--tags a,b] <media_key|pool_file>...
  gpb vault list [--kind photo|video|file] [--tag TAG]
  gpb vault albums [list|create <name>|rename <id-prefix> <name>|delete <id-prefix>]
  gpb vault export <id-prefix|all> <dest-dir>
  gpb vault verify [--deep]
  gpb vault quarantine [list|restore]
  gpb vault unexclude <media_key_or_sha256>
  gpb vault passwd
  gpb vault recover
  gpb vault rotate-recovery
  gpb vault rm [--unexclude] <id-prefix>
`

func runVault(ctx context.Context, args []string) error {
	if len(args) < 1 {
		return errors.New(strings.TrimSpace(vaultUsage))
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "init":
		return runVaultInit()
	case "status":
		return runVaultStatus()
	case "add":
		return runVaultAdd(ctx, rest)
	case "move":
		return runVaultMove(ctx, rest)
	case "list":
		return runVaultList(rest)
	case "albums":
		return runVaultAlbums(rest)
	case "export":
		return runVaultExport(rest)
	case "verify":
		return runVaultVerify(ctx, rest)
	case "quarantine":
		return runVaultQuarantine(rest)
	case "unexclude":
		return runVaultUnexclude(rest)
	case "passwd":
		return runVaultPasswd()
	case "recover":
		return runVaultRecover()
	case "rotate-recovery":
		return runVaultRotateRecovery()
	case "rm":
		return runVaultRM(rest)
	case "-h", "--help", "help":
		fmt.Fprint(stdout, vaultUsage)
		return nil
	default:
		return fmt.Errorf("unknown vault subcommand %q\n%s", sub, vaultUsage)
	}
}

func promptNewVaultPassphrase(prompter *passwordPrompter, cfg config.Config, prompt string) (string, error) {
	passphrase, err := prompter.read(prompt)
	if err != nil {
		return "", err
	}
	if len(passphrase) < minVaultPassphraseLength {
		return "", fmt.Errorf("vault passphrase must be at least %d characters", minVaultPassphraseLength)
	}
	if cfg.HasPassword() {
		var matches bool
		var verifyErr error
		_ = vault.WithArgon2Lock(func() error {
			matches, verifyErr = config.VerifyPassword(cfg.Web.PasswordHash, passphrase)
			return nil
		})
		if verifyErr != nil {
			return "", fmt.Errorf("checking web UI password hash: %w", verifyErr)
		}
		if matches {
			return "", errors.New("the vault passphrase must not match the web UI password")
		}
	}
	confirmation, err := prompter.read("Repeat vault passphrase: ")
	if err != nil {
		return "", err
	}
	if passphrase != confirmation {
		return "", errors.New("passphrases do not match")
	}
	return passphrase, nil
}

func runVaultInit() error {
	cfg, err := config.Load(config.DataDir())
	if err != nil {
		return err
	}

	prompter := newPasswordPrompter(stdin)
	passphrase, err := promptNewVaultPassphrase(prompter, cfg, "New vault passphrase: ")
	if err != nil {
		return err
	}

	guard := vault.NewGuard(cfg.VaultDataDir())
	_, recoveryKey, vaultID, err := vault.Init(cfg.VaultDir(), passphrase, vault.WithGuard(guard))
	if err != nil {
		return err
	}

	cfg.Vault.PinnedID = vaultID
	if err := cfg.Save(); err != nil {
		return fmt.Errorf("vault was created, but pinning its ID in config.toml failed: %w", err)
	}

	fmt.Fprintf(stdout, "Vault initialized at %s\n", cfg.VaultDir())
	fmt.Fprintf(stdout, "Vault ID: %s\n", vaultID)
	fmt.Fprintf(stdout, "\nOffline Recovery Key (shown once — store this somewhere offline and separate from the disk):\n\n  %s\n\n", recoveryKey)
	fmt.Fprintln(stdout, "If you lose your passphrase, this recovery key is the only way to unlock the vault.")
	fmt.Fprintln(stdout, "It is not written to config.toml or any log file.")
	return nil
}

func runVaultStatus() error {
	cfg, err := config.Load(config.DataDir())
	if err != nil {
		return err
	}
	v, _, _ := engine.VaultFor(cfg)
	st, err := v.Status()
	if err != nil {
		return err
	}

	fmt.Fprintf(stdout, "Vault dir: %s\n", cfg.VaultDir())
	if !st.Initialized {
		fmt.Fprintln(stdout, "Initialized: no")
		fmt.Fprintf(stdout, "Encrypted blobs: %d\n", st.BlobCount)
		fmt.Fprintf(stdout, "Pending inbox: %d\n", st.InboxCount)
		fmt.Fprintf(stdout, "Quarantined: %d\n", st.QuarantineCount)
		return nil
	}
	fmt.Fprintln(stdout, "Initialized: yes")
	fmt.Fprintf(stdout, "Vault ID: %s\n", st.VaultID)
	fmt.Fprintf(stdout, "Encrypted blobs: %d\n", st.BlobCount)
	fmt.Fprintf(stdout, "Pending inbox: %d\n", st.InboxCount)
	fmt.Fprintf(stdout, "Quarantined: %d\n", st.QuarantineCount)
	return nil
}

func parseCommaTags(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var tags []string
	for _, part := range strings.Split(raw, ",") {
		t := strings.TrimSpace(part)
		if t != "" && !slices.Contains(tags, t) {
			tags = append(tags, t)
		}
	}
	return tags
}

func runVaultAdd(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("vault add", flag.ContinueOnError)
	flags.SetOutput(stdout)
	notes := flags.String("notes", "", "optional notes stored encrypted with each item")
	rawTags := flags.String("tags", "", "comma-separated tags stored encrypted with each item")
	album := flags.String("album", "", "optional vault album name stored encrypted with each item")
	if err := flags.Parse(args); err != nil {
		return err
	}
	paths := flags.Args()
	if len(paths) == 0 {
		return errors.New("give at least one file or directory to seal into the vault")
	}

	cfg, err := config.Load(config.DataDir())
	if err != nil {
		return err
	}
	v, _, _ := engine.VaultFor(cfg)
	tags := parseCommaTags(*rawTags)
	var explicitAlbums []string
	if name := strings.TrimSpace(*album); name != "" {
		explicitAlbums = []string{name}
	}

	for _, target := range paths {
		info, err := os.Stat(target)
		if err != nil {
			return fmt.Errorf("reading target: %w", err)
		}
		switch {
		case info.Mode().IsRegular():
			sealed, err := sealLocalFile(ctx, v, target, *notes, tags, explicitAlbums)
			if err != nil {
				return fmt.Errorf("sealing file: %w", err)
			}
			fmt.Fprintf(stdout, "sealed %s\n", sealed.ID)
		case info.IsDir():
			if err := sealLocalDirectory(ctx, v, target, *notes, tags, explicitAlbums, cfg.VaultDir(), cfg.VaultDataDir()); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unsupported file type for %q (expected a regular file or directory)", target)
		}
	}
	return nil
}

func combineAlbumNames(explicit []string, extra string) []string {
	if extra == "" {
		return slices.Clone(explicit)
	}
	out := make([]string, 0, len(explicit)+1)
	seen := make(map[string]bool, len(explicit)+1)
	for _, raw := range explicit {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		key := strings.ToLower(trimmed)
		if !seen[key] {
			seen[key] = true
			out = append(out, trimmed)
		}
	}
	extraTrimmed := strings.TrimSpace(extra)
	if extraTrimmed != "" && !seen[strings.ToLower(extraTrimmed)] {
		out = append(out, extraTrimmed)
	}
	return out
}

func canonicalDirPath(dir string) string {
	if strings.TrimSpace(dir) == "" {
		return ""
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(resolved)
	}
	return filepath.Clean(abs)
}

func isWithinDir(path, root string) bool {
	if root == "" {
		return false
	}
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func sealLocalDirectory(ctx context.Context, v *vault.Vault, target, notes string, tags, explicitAlbums []string, skipDirs ...string) error {
	absTarget, err := filepath.Abs(target)
	if err != nil {
		return err
	}
	rootName := filepath.Base(absTarget)
	if rootName == "." || rootName == "/" || rootName == string(filepath.Separator) {
		rootName = ""
	}
	walkRoot, err := filepath.EvalSymlinks(absTarget)
	if err != nil {
		return err
	}
	walkRoot = filepath.Clean(walkRoot)

	var skipRoots []string
	for _, dir := range skipDirs {
		if canon := canonicalDirPath(dir); canon != "" {
			if isWithinDir(walkRoot, canon) {
				return errors.New("refusing to seal the vault's own directory into itself")
			}
			skipRoots = append(skipRoots, canon)
		}
	}

	var count int
	err = filepath.WalkDir(walkRoot, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.IsDir() {
			if vault.IsOSJunkDir(d.Name()) {
				return filepath.SkipDir
			}
			cleanP := filepath.Clean(p)
			for _, skip := range skipRoots {
				if cleanP == skip {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if vault.IsOSJunkFile(d.Name()) {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			info, statErr := os.Stat(p)
			if statErr != nil {
				fmt.Fprintf(os.Stderr, "warning: skipping broken symlink %q\n", d.Name())
				return nil
			}
			if info.IsDir() || !info.Mode().IsRegular() {
				return nil
			}
		} else if !d.Type().IsRegular() {
			return nil
		}

		rel, err := filepath.Rel(walkRoot, p)
		if err != nil {
			return err
		}
		relPosix := filepath.ToSlash(rel)
		if rootName != "" {
			relPosix = rootName + "/" + relPosix
		}
		dirAlbum := vault.AlbumNameForRelPath(relPosix)
		itemAlbums := combineAlbumNames(explicitAlbums, dirAlbum)

		sealed, err := sealLocalFile(ctx, v, p, notes, tags, itemAlbums)
		if err != nil {
			return fmt.Errorf("sealing file: %w", err)
		}
		fmt.Fprintf(stdout, "sealed %s\n", sealed.ID)
		count++
		return nil
	})
	if err != nil {
		return err
	}
	if count == 0 {
		return errors.New("directory contains no files to seal")
	}
	return nil
}

func sealLocalFile(ctx context.Context, v *vault.Vault, path, notes string, tags, albumNames []string) (*vault.SealedItem, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		return nil, errors.New("cannot seal a directory")
	}

	var sniff [512]byte
	n, readErr := io.ReadFull(f, sniff[:])
	if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
		return nil, readErr
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}

	filename := filepath.Base(path)
	mimeType, kind := vault.ClassifyMedia(filename, sniff[:n])
	thumb, err := vault.GenerateThumbIfImageFile(path, kind)
	if err != nil {
		return nil, err
	}

	meta := vault.BlobMeta{
		Filename:   filename,
		MIME:       mimeType,
		CapturedAt: info.ModTime().UTC(),
		AddedAt:    time.Now().UTC(),
		Notes:      notes,
		Tags:       tags,
		AlbumNames: albumNames,
		Kind:       kind,
	}
	return v.Seal(ctx, f, meta, thumb)
}

func runVaultMove(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("vault move", flag.ContinueOnError)
	flags.SetOutput(stdout)
	keep := flags.Bool("keep", false, "copy into the vault and leave the plaintext pool file and library row intact")
	notes := flags.String("notes", "", "optional notes stored encrypted with each item")
	rawTags := flags.String("tags", "", "comma-separated tags stored encrypted with each item")
	if err := flags.Parse(args); err != nil {
		return err
	}
	targets := flags.Args()
	if len(targets) == 0 {
		return errors.New("give at least one media key or pool file path")
	}

	cfg, err := config.Load(config.DataDir())
	if err != nil {
		return err
	}

	if !*keep {
		release, err := engine.LockRun(cfg)
		if err != nil {
			return err
		}
		defer release()
	}

	v, exclusions, _ := engine.VaultFor(cfg)
	thumbCache := thumbs.NewCache(cfg.ThumbCacheDir(), cfg.Thumbs.CacheMaxBytes)
	tags := parseCommaTags(*rawTags)

	return withStore(cfg, func(db *store.Store) error {
		for _, target := range targets {
			mediaKey, err := resolveLibraryTarget(db, target)
			if err != nil {
				return err
			}
			res, err := engine.MoveLibraryItem(ctx, engine.MoveOptions{
				Store:           db,
				Vault:           v,
				Exclusions:      exclusions,
				Thumbs:          thumbCache,
				PoolDir:         cfg.PoolDir(),
				TempDir:         engine.TempDir(cfg),
				PhotosDir:       cfg.PhotosDir,
				MediaKey:        mediaKey,
				RemovePlaintext: !*keep,
				Notes:           *notes,
				Tags:            tags,
			})
			if err != nil {
				return err
			}
			if *keep {
				fmt.Fprintf(stdout, "copied %s into vault as %s\n", mediaKey, res.ItemID)
			} else {
				fmt.Fprintf(stdout, "moved %s into vault as %s (removed %d library row(s) and %d pool file(s))\n",
					mediaKey, res.ItemID, len(res.RemovedKeys), len(res.RemovedFiles))
			}
		}
		if !*keep {
			fmt.Fprintln(stdout, "\nReminder: Google Photos still holds the original copy until you delete it there yourself. Future syncs will skip re-downloading this item.")
		}
		return nil
	})
}

func resolveLibraryTarget(db *store.Store, target string) (string, error) {
	if item, err := db.Item(target); err == nil {
		return item.MediaKey, nil
	}
	abs, err := filepath.Abs(target)
	if err == nil {
		if item, found, err := db.ItemByLocalPath(abs); err != nil {
			return "", err
		} else if found {
			return item.MediaKey, nil
		}
		if evaled, evalErr := filepath.EvalSymlinks(abs); evalErr == nil && evaled != abs {
			if item, found, err := db.ItemByLocalPath(evaled); err != nil {
				return "", err
			} else if found {
				return item.MediaKey, nil
			}
		}
	}
	if item, err := db.ItemStoredAs(filepath.Base(target)); err == nil {
		return item.MediaKey, nil
	}
	return "", fmt.Errorf("no library item matches %q", target)
}

func unlockVaultSession(cfg config.Config) (*vault.Session, error) {
	v, _, _ := engine.VaultFor(cfg)
	prompter := newPasswordPrompter(stdin)
	passphrase, err := prompter.read("Vault passphrase: ")
	if err != nil {
		return nil, err
	}
	sess, err := v.Unlock(passphrase)
	if err != nil {
		return nil, err
	}
	for _, w := range sess.Warnings() {
		fmt.Fprintf(os.Stderr, "warning: %s\n", w)
	}
	return sess, nil
}

func runVaultList(args []string) error {
	flags := flag.NewFlagSet("vault list", flag.ContinueOnError)
	flags.SetOutput(stdout)
	kindFilter := flags.String("kind", "", "filter by kind: photo, video, or file")
	tagFilter := flags.String("tag", "", "filter by exact tag")
	if err := flags.Parse(args); err != nil {
		return err
	}

	cfg, err := config.Load(config.DataDir())
	if err != nil {
		return err
	}
	session, err := unlockVaultSession(cfg)
	if err != nil {
		return err
	}
	defer session.Lock()

	entries, err := session.List()
	if err != nil {
		return err
	}

	var filtered []vault.Entry
	for _, e := range entries {
		if *kindFilter != "" && e.Kind != *kindFilter {
			continue
		}
		if *tagFilter != "" && !slices.Contains(e.Tags, *tagFilter) {
			continue
		}
		filtered = append(filtered, e)
	}

	if len(filtered) == 0 {
		fmt.Fprintln(stdout, "No matching vault items.")
		return nil
	}

	table := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(table, "ID\tKIND\tSIZE\tDATE\tFILENAME\tTAGS")
	for _, e := range filtered {
		id := e.ID
		if len(id) > vaultIDDisplayLength {
			id = id[:vaultIDDisplayLength]
		}
		date := "-"
		when := e.CapturedAt
		if when.IsZero() {
			when = e.AddedAt
		}
		if !when.IsZero() {
			date = when.UTC().Format(time.DateOnly)
		}
		tags := strings.Join(e.Tags, ",")
		if tags == "" {
			tags = "-"
		}
		fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\t%s\n",
			id, e.Kind, humanBytes(int64(e.Size)), date, e.Filename, tags)
	}
	table.Flush()
	fmt.Fprintf(stdout, "\n%d item(s)\n", len(filtered))
	return nil
}

func resolveVaultEntry(entries []vault.Entry, prefix string) (vault.Entry, error) {
	prefix = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(prefix), "…"))
	if prefix == "" {
		return vault.Entry{}, errors.New("give a vault item ID prefix")
	}
	var matches []vault.Entry
	for _, e := range entries {
		if strings.HasPrefix(e.ID, prefix) {
			matches = append(matches, e)
		}
	}
	switch len(matches) {
	case 1:
		return matches[0], nil
	case 0:
		return vault.Entry{}, fmt.Errorf("no vault item ID starts with %q", prefix)
	default:
		return vault.Entry{}, fmt.Errorf("%q matches %d vault items; use more characters", prefix, len(matches))
	}
}

func runVaultExport(args []string) error {
	flags := flag.NewFlagSet("vault export", flag.ContinueOnError)
	flags.SetOutput(stdout)
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 2 {
		return errors.New("usage: gpb vault export <id-prefix|all> <dest-dir>")
	}
	target, destDir := flags.Arg(0), flags.Arg(1)

	cfg, err := config.Load(config.DataDir())
	if err != nil {
		return err
	}
	session, err := unlockVaultSession(cfg)
	if err != nil {
		return err
	}
	defer session.Lock()

	entries, err := session.List()
	if err != nil {
		return err
	}

	var selected []vault.Entry
	if target == "all" {
		selected = entries
	} else {
		e, err := resolveVaultEntry(entries, target)
		if err != nil {
			return err
		}
		selected = []vault.Entry{e}
	}

	if err := os.MkdirAll(destDir, 0o700); err != nil {
		return err
	}

	for _, e := range selected {
		outPath, err := exportVaultEntry(session, e, destDir)
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "exported %s -> %s\n", e.ID[:vaultIDDisplayLength], outPath)
	}
	return nil
}

func sanitizeExportFilename(name, fallbackID string) string {
	// Strip any directory components before applying SafeName so "../foo" becomes "foo".
	base := strings.ReplaceAll(name, `\`, "/")
	if idx := strings.LastIndex(base, "/"); idx >= 0 {
		base = base[idx+1:]
	}
	cleaned := syncer.SafeName(base)
	if cleaned == "" {
		if len(fallbackID) > vaultIDDisplayLength {
			return fallbackID[:vaultIDDisplayLength]
		}
		return fallbackID
	}
	return cleaned
}

func openUniqueExportFile(destDir, baseName string) (*os.File, string, error) {
	ext := filepath.Ext(baseName)
	stem := strings.TrimSuffix(baseName, ext)
	for i := 0; i < 10000; i++ {
		candidate := baseName
		if i > 0 {
			candidate = fmt.Sprintf("%s_%d%s", stem, i, ext)
		}
		path := filepath.Join(destDir, candidate)
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			return f, path, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, "", err
		}
	}
	return nil, "", fmt.Errorf("could not choose a unique export filename for %q", baseName)
}

func exportVaultEntry(session *vault.Session, e vault.Entry, destDir string) (string, error) {
	br, err := session.OpenBlob(e.ID)
	if err != nil {
		return "", err
	}
	defer br.Close()

	baseName := sanitizeExportFilename(e.Filename, e.ID)
	out, outPath, err := openUniqueExportFile(destDir, baseName)
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(out, br); err != nil {
		_ = out.Close()
		_ = os.Remove(outPath)
		return "", err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		_ = os.Remove(outPath)
		return "", err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(outPath)
		return "", err
	}
	return outPath, nil
}

func runVaultVerify(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("vault verify", flag.ContinueOnError)
	flags.SetOutput(stdout)
	deep := flags.Bool("deep", false, "unlock and decrypt-verify every AEAD box and plaintext hash")
	if err := flags.Parse(args); err != nil {
		return err
	}

	cfg, err := config.Load(config.DataDir())
	if err != nil {
		return err
	}

	var report *vault.VerifyReport
	if *deep {
		session, err := unlockVaultSession(cfg)
		if err != nil {
			return err
		}
		defer session.Lock()
		report, err = session.VerifyDeep(ctx)
		if err != nil {
			return err
		}
	} else {
		v, _, _ := engine.VaultFor(cfg)
		report, err = v.VerifyLocked(ctx)
		if err != nil {
			return err
		}
	}

	for _, issue := range report.Issues {
		label := issue.ItemID
		if label == "" {
			label = filepath.Base(issue.Path)
		}
		fmt.Fprintf(stdout, "issue %s: %s\n", label, issue.Reason)
	}
	fmt.Fprintf(stdout, "%d file(s) checked, %d issue(s)\n", report.CheckedFiles, len(report.Issues))
	if !report.OK() {
		return errors.New("vault verification found issues")
	}
	return nil
}

func runVaultPasswd() error {
	cfg, err := config.Load(config.DataDir())
	if err != nil {
		return err
	}
	v, _, _ := engine.VaultFor(cfg)
	prompter := newPasswordPrompter(stdin)

	current, err := prompter.read("Current vault passphrase: ")
	if err != nil {
		return err
	}
	next, err := promptNewVaultPassphrase(prompter, cfg, "New vault passphrase: ")
	if err != nil {
		return err
	}
	if err := v.ChangePassphrase(current, next); err != nil {
		return err
	}
	fmt.Fprintln(stdout, "Vault passphrase updated.")
	return nil
}

func runVaultRecover() error {
	cfg, err := config.Load(config.DataDir())
	if err != nil {
		return err
	}
	v, _, _ := engine.VaultFor(cfg)
	prompter := newPasswordPrompter(stdin)

	recKey, err := prompter.read("Offline recovery key: ")
	if err != nil {
		return err
	}
	next, err := promptNewVaultPassphrase(prompter, cfg, "New vault passphrase: ")
	if err != nil {
		return err
	}
	if err := v.ResetPassphraseWithRecovery(recKey, next); err != nil {
		return err
	}
	fmt.Fprintln(stdout, "Vault passphrase reset using the offline recovery key.")
	return nil
}

func runVaultRotateRecovery() error {
	cfg, err := config.Load(config.DataDir())
	if err != nil {
		return err
	}
	v, _, _ := engine.VaultFor(cfg)
	prompter := newPasswordPrompter(stdin)

	passphrase, err := prompter.read("Vault passphrase: ")
	if err != nil {
		return err
	}
	newKey, err := v.RotateRecoveryKey(passphrase)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "\nNew Offline Recovery Key (shown once — the previous key no longer works):\n\n  %s\n\n", newKey)
	fmt.Fprintln(stdout, "Store this key offline and separate from the disk.")
	return nil
}

func runVaultQuarantine(args []string) error {
	action := "list"
	if len(args) > 0 {
		action = args[0]
	}
	if len(args) > 1 {
		return errors.New("usage: gpb vault quarantine [list|restore]")
	}

	cfg, err := config.Load(config.DataDir())
	if err != nil {
		return err
	}
	v, _, _ := engine.VaultFor(cfg)

	switch action {
	case "list":
		names, err := v.ListQuarantine()
		if err != nil {
			return err
		}
		if len(names) == 0 {
			fmt.Fprintln(stdout, "No quarantined files.")
			return nil
		}
		for _, name := range names {
			fmt.Fprintln(stdout, name)
		}
		fmt.Fprintf(stdout, "\n%d quarantined file(s)\n", len(names))
		return nil
	case "restore":
		restored, err := v.RestoreQuarantine()
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Restored %d file(s) from quarantine back to inbox.\n", restored)
		return nil
	default:
		return fmt.Errorf("unknown quarantine action %q (use list or restore)", action)
	}
}

func runVaultUnexclude(args []string) error {
	if len(args) != 1 || strings.TrimSpace(args[0]) == "" {
		return errors.New("usage: gpb vault unexclude <media_key_or_sha256>")
	}
	token := strings.TrimSpace(args[0])

	cfg, err := config.Load(config.DataDir())
	if err != nil {
		return err
	}
	_, exclusions, _ := engine.VaultFor(cfg)
	excluded, err := exclusions.IsExcluded(token, token)
	if err != nil {
		return err
	}
	if !excluded {
		fmt.Fprintln(stdout, "No matching exclusion found.")
		return nil
	}
	if err := exclusions.Remove(token, token); err != nil {
		return err
	}
	fmt.Fprintln(stdout, "Removed exclusion. Future syncs may download this item again if it is still in Google Photos.")
	return nil
}

func runVaultRM(args []string) error {
	flags := flag.NewFlagSet("vault rm", flag.ContinueOnError)
	flags.SetOutput(stdout)
	unexclude := flags.Bool("unexclude", false, "also remove any sync exclusion for this item")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 1 {
		return errors.New("usage: gpb vault rm [--unexclude] <id-prefix>")
	}

	cfg, err := config.Load(config.DataDir())
	if err != nil {
		return err
	}
	session, err := unlockVaultSession(cfg)
	if err != nil {
		return err
	}
	defer session.Lock()

	entries, err := session.List()
	if err != nil {
		return err
	}
	entry, err := resolveVaultEntry(entries, flags.Arg(0))
	if err != nil {
		return err
	}
	if err := session.Delete(entry.ID); err != nil {
		return err
	}
	if *unexclude && (entry.SourceMediaKey != "" || entry.SHA256 != "") {
		_, exclusions, _ := engine.VaultFor(cfg)
		if err := exclusions.Remove(entry.SourceMediaKey, entry.SHA256); err != nil {
			return fmt.Errorf("deleted %s, but removing sync exclusion failed: %w", entry.ID[:vaultIDDisplayLength], err)
		}
		fmt.Fprintf(stdout, "deleted %s and removed its sync exclusion\n", entry.ID[:vaultIDDisplayLength])
		return nil
	}
	fmt.Fprintf(stdout, "deleted %s\n", entry.ID[:vaultIDDisplayLength])
	return nil
}

func resolveVaultAlbum(albums []vault.VaultAlbum, prefix string) (vault.VaultAlbum, error) {
	prefix = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(prefix), "…"))
	if prefix == "" {
		return vault.VaultAlbum{}, errors.New("give a vault album ID prefix")
	}
	var matches []vault.VaultAlbum
	for _, a := range albums {
		if strings.HasPrefix(a.ID, prefix) {
			matches = append(matches, a)
		}
	}
	switch len(matches) {
	case 1:
		return matches[0], nil
	case 0:
		return vault.VaultAlbum{}, fmt.Errorf("no vault album ID starts with %q", prefix)
	default:
		return vault.VaultAlbum{}, fmt.Errorf("%q matches %d vault albums; use more characters", prefix, len(matches))
	}
}

func runVaultAlbums(args []string) error {
	action := "list"
	rest := args
	if len(args) > 0 {
		action = args[0]
		rest = args[1:]
	}

	cfg, err := config.Load(config.DataDir())
	if err != nil {
		return err
	}
	session, err := unlockVaultSession(cfg)
	if err != nil {
		return err
	}
	defer session.Lock()

	switch action {
	case "list":
		albums, err := session.ListAlbums()
		if err != nil {
			return err
		}
		if len(albums) == 0 {
			fmt.Fprintln(stdout, "No vault albums.")
			return nil
		}
		items, err := session.List()
		if err != nil {
			return err
		}
		counts := make(map[string]int, len(albums))
		for _, item := range items {
			for _, aid := range item.AlbumIDs {
				counts[aid]++
			}
		}
		table := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(table, "ID\tITEMS\tCREATED\tNAME")
		for _, a := range albums {
			id := a.ID
			if len(id) > vaultIDDisplayLength {
				id = id[:vaultIDDisplayLength]
			}
			created := "-"
			if !a.CreatedAt.IsZero() {
				created = a.CreatedAt.UTC().Format(time.DateOnly)
			}
			fmt.Fprintf(table, "%s\t%d\t%s\t%s\n", id, counts[a.ID], created, a.Name)
		}
		table.Flush()
		fmt.Fprintf(stdout, "\n%d album(s)\n", len(albums))
		return nil

	case "create":
		if len(rest) == 0 {
			return errors.New("usage: gpb vault albums create <name>")
		}
		album, err := session.CreateAlbum(strings.Join(rest, " "))
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "created album %s (%s)\n", album.ID[:vaultIDDisplayLength], album.Name)
		return nil

	case "rename":
		if len(rest) < 2 {
			return errors.New("usage: gpb vault albums rename <id-prefix> <name>")
		}
		albums, err := session.ListAlbums()
		if err != nil {
			return err
		}
		album, err := resolveVaultAlbum(albums, rest[0])
		if err != nil {
			return err
		}
		renamed, err := session.RenameAlbum(album.ID, strings.Join(rest[1:], " "))
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "renamed album %s -> %s\n", renamed.ID[:vaultIDDisplayLength], renamed.Name)
		return nil

	case "delete":
		if len(rest) != 1 {
			return errors.New("usage: gpb vault albums delete <id-prefix>")
		}
		albums, err := session.ListAlbums()
		if err != nil {
			return err
		}
		album, err := resolveVaultAlbum(albums, rest[0])
		if err != nil {
			return err
		}
		if err := session.DeleteAlbum(album.ID); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "deleted album %s (%s); encrypted items were kept\n", album.ID[:vaultIDDisplayLength], album.Name)
		return nil

	default:
		return fmt.Errorf("unknown vault albums action %q (use list, create, rename, or delete)", action)
	}
}
