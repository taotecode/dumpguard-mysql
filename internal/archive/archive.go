// Package archive writes, verifies, lists, and prunes database dump archives.
package archive

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"
)

const (
	archiveSuffix   = ".sql.gz"
	checksumSuffix  = ".sha256"
	manifestSuffix  = ".manifest.json"
	timestampLayout = "20060102T150405Z"

	// MaxChecksumBytes is the largest checksum sidecar accepted by Verify.
	MaxChecksumBytes = 4 * 1024
	// MaxManifestBytes is the largest manifest sidecar accepted by Verify.
	MaxManifestBytes = 1 << 20
)

var (
	// ErrChecksumMismatch reports a malformed checksum, a checksum for another
	// filename, or archive bytes that do not match the recorded digest.
	ErrChecksumMismatch = errors.New("archive checksum mismatch")
	// ErrIncomplete reports an archive missing one or more committed artifacts.
	ErrIncomplete = errors.New("archive is incomplete")
	// ErrManifestTooLarge reports a manifest that cannot be read within the
	// archive metadata limit.
	ErrManifestTooLarge = errors.New("archive manifest exceeds 1048576 bytes")
	errRootMissing      = errors.New("archive root does not exist")
)

// Manifest records the metadata required to validate and restore an archive.
type Manifest struct {
	FormatVersion   int       `json:"format_version"`
	Database        string    `json:"database"`
	CreatedAt       time.Time `json:"created_at"`
	ServerVersion   string    `json:"server_version"`
	DumpToolVersion string    `json:"dump_tool_version"`
	BinlogFile      string    `json:"binlog_file"`
	BinlogPosition  uint64    `json:"binlog_position"`
	GTIDExecuted    string    `json:"gtid_executed"`
}

// ManifestProvider returns archive metadata after the dump has been consumed.
type ManifestProvider func() (Manifest, error)

// Result names the three files that make up one committed archive.
type Result struct {
	Archive  string `json:"archive"`
	Checksum string `json:"checksum"`
	Manifest string `json:"manifest"`
}

// Item combines archive paths, decoded metadata, and integrity state.
type Item struct {
	Result        Result   `json:"result"`
	Metadata      Manifest `json:"metadata"`
	ChecksumValid bool     `json:"checksum_valid"`
	SHA256        string   `json:"sha256"`
}

type archiveFile interface {
	io.Reader
	io.Writer
	Name() string
	Stat() (os.FileInfo, error)
	Sync() error
	Close() error
}

type fileOps struct {
	link              func(string, string) error
	rename            func(string, string) error
	remove            func(string) error
	lstat             func(string) (os.FileInfo, error)
	openRead          func(string) (io.ReadCloser, error)
	createTemp        func(string, string) (archiveFile, error)
	newQuarantinePath func(string, string) (string, error)
	syncDir           func(string) error
}

type ownedFile struct {
	path     string
	identity os.FileInfo
}

// Service implements archive lifecycle operations.
type Service struct {
	ops fileOps
}

// New returns an archive service.
func New() *Service {
	return &Service{ops: defaultFileOps()}
}

func defaultFileOps() fileOps {
	return fileOps{
		link:   os.Link,
		rename: os.Rename,
		remove: os.Remove,
		lstat:  os.Lstat,
		openRead: func(path string) (io.ReadCloser, error) {
			return os.Open(path)
		},
		createTemp: func(directory, pattern string) (archiveFile, error) {
			return os.CreateTemp(directory, pattern)
		},
		newQuarantinePath: reserveQuarantinePath,
		syncDir:           syncDirectory,
	}
}

func (s *Service) effectiveOps() fileOps {
	defaults := defaultFileOps()
	if s == nil {
		return defaults
	}
	if s.ops.link == nil {
		s.ops.link = defaults.link
	}
	if s.ops.rename == nil {
		s.ops.rename = defaults.rename
	}
	if s.ops.remove == nil {
		s.ops.remove = defaults.remove
	}
	if s.ops.lstat == nil {
		s.ops.lstat = defaults.lstat
	}
	if s.ops.openRead == nil {
		s.ops.openRead = defaults.openRead
	}
	if s.ops.createTemp == nil {
		s.ops.createTemp = defaults.createTemp
	}
	if s.ops.newQuarantinePath == nil {
		s.ops.newQuarantinePath = defaults.newQuarantinePath
	}
	if s.ops.syncDir == nil {
		s.ops.syncDir = defaults.syncDir
	}
	return s.ops
}

// Path returns the UTC archive path for database at, or an empty string when
// database is unsafe to use as a path component.
func Path(root, database string, at time.Time) string {
	if !validDatabaseName(database) {
		return ""
	}
	at = at.UTC()
	return filepath.Join(
		root,
		database,
		at.Format("2006"),
		at.Format("01"),
		at.Format("02"),
		fmt.Sprintf("%s-%s%s", at.Format(timestampLayout), database, archiveSuffix),
	)
}

// Finalize streams dump into a private gzip archive and atomically publishes
// its checksum and manifest. The manifest is linked last as the commit marker.
func (s *Service) Finalize(root, database string, dump io.Reader, manifest Manifest, at time.Time) (_ Result, retErr error) {
	return s.FinalizeWithManifest(root, database, dump, func() (Manifest, error) {
		return manifest, nil
	}, at)
}

// FinalizeWithManifest streams dump before obtaining its manifest and
// atomically publishes the archive triplet. The manifest is linked last as the
// commit marker.
func (s *Service) FinalizeWithManifest(root, database string, dump io.Reader, provider ManifestProvider, at time.Time) (_ Result, retErr error) {
	if !validDatabaseName(database) {
		return Result{}, fmt.Errorf("unsafe database name %q", database)
	}
	if dump == nil {
		return Result{}, errors.New("dump reader is nil")
	}
	if provider == nil {
		return Result{}, errors.New("manifest provider is nil")
	}

	canonicalRoot, err := s.canonicalRoot(root, true)
	if err != nil {
		return Result{}, err
	}
	at = at.UTC()
	directory, err := s.ensureArchiveDirectory(canonicalRoot, database, at)
	if err != nil {
		return Result{}, err
	}
	result := resultFromArchive(Path(canonicalRoot, database, at))

	temporary := make([]ownedFile, 0, 3)
	published := make([]ownedFile, 0, 3)
	succeeded := false
	defer func() {
		var cleanupErr error
		if !succeeded {
			for index := len(published) - 1; index >= 0; index-- {
				_, err := s.removeOwned(published[index])
				cleanupErr = errors.Join(cleanupErr, err)
			}
		}
		for index := len(temporary) - 1; index >= 0; index-- {
			_, err := s.removeOwned(temporary[index])
			cleanupErr = errors.Join(cleanupErr, err)
		}
		retErr = errors.Join(retErr, cleanupErr)
	}()

	archivePart, archivePartOwned, err := s.createPart(directory, "."+filepath.Base(result.Archive)+".*.part")
	if archivePartOwned.path != "" {
		temporary = append(temporary, archivePartOwned)
	}
	if err != nil {
		return Result{}, fmt.Errorf("create archive part: %w", err)
	}

	zipWriter := gzip.NewWriter(archivePart)
	_, copyErr := io.Copy(zipWriter, dump)
	zipCloseErr := zipWriter.Close()
	syncErr := archivePart.Sync()
	closeErr := archivePart.Close()
	if err := errors.Join(copyErr, zipCloseErr, syncErr, closeErr); err != nil {
		return Result{}, fmt.Errorf("write archive part: %w", err)
	}

	manifest, err := provider()
	if err != nil {
		return Result{}, fmt.Errorf("provide manifest: %w", err)
	}

	digest, err := digestFile(archivePartOwned.path)
	if err != nil {
		return Result{}, fmt.Errorf("hash archive part: %w", err)
	}
	checksumContents := []byte(fmt.Sprintf("%x  %s\n", digest, filepath.Base(result.Archive)))
	checksumPart, err := s.writeSyncedPart(directory, filepath.Base(result.Checksum), checksumContents)
	if checksumPart.path != "" {
		temporary = append(temporary, checksumPart)
	}
	if err != nil {
		return Result{}, fmt.Errorf("write checksum part: %w", err)
	}

	manifest.FormatVersion = 1
	manifest.Database = database
	manifest.CreatedAt = at
	manifestContents, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return Result{}, fmt.Errorf("encode manifest: %w", err)
	}
	manifestContents = append(manifestContents, '\n')
	if len(manifestContents) > MaxManifestBytes {
		return Result{}, ErrManifestTooLarge
	}
	manifestPart, err := s.writeSyncedPart(directory, filepath.Base(result.Manifest), manifestContents)
	if manifestPart.path != "" {
		temporary = append(temporary, manifestPart)
	}
	if err != nil {
		return Result{}, fmt.Errorf("write manifest part: %w", err)
	}

	for _, pair := range []struct {
		part  ownedFile
		final string
	}{
		{part: archivePartOwned, final: result.Archive},
		{part: checksumPart, final: result.Checksum},
		{part: manifestPart, final: result.Manifest},
	} {
		owned, err := s.publishNoReplace(pair.part, pair.final)
		if owned.path != "" {
			published = append(published, owned)
		}
		if err != nil {
			return Result{}, err
		}
	}
	for _, artifact := range published {
		owned, err := s.stillOwned(artifact)
		if err != nil {
			return Result{}, err
		}
		if !owned {
			return Result{}, fmt.Errorf("published artifact ownership changed: %q", artifact.path)
		}
	}

	succeeded = true
	return result, nil
}

// Verify validates the committed triplet, checksum, gzip stream, and manifest.
func (s *Service) Verify(archivePath string) (Item, error) {
	return s.VerifyContext(context.Background(), archivePath)
}

// VerifyContext validates one archive and stops long reads when ctx is canceled.
func (s *Service) VerifyContext(ctx context.Context, archivePath string) (Item, error) {
	result := resultFromArchive(archivePath)
	item := Item{Result: result}
	if ctx == nil {
		return item, errors.New("archive verification context is nil")
	}
	if err := ctx.Err(); err != nil {
		return item, err
	}
	if !strings.HasSuffix(archivePath, archiveSuffix) {
		return item, fmt.Errorf("%w: invalid archive filename", ErrIncomplete)
	}
	complete, err := s.completeRegularArtifacts(result)
	if err != nil {
		return item, err
	}
	if !complete {
		return item, ErrIncomplete
	}

	metadata, err := readAndValidateManifestContext(ctx, result)
	item.Metadata = metadata
	if err != nil {
		return item, err
	}

	wantDigest, checksumFilename, err := readChecksumContextWithOpen(ctx, result.Checksum, s.effectiveOps().openRead)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return item, fmt.Errorf("read archive checksum: %w", err)
		}
		return item, fmt.Errorf("%w: %v", ErrChecksumMismatch, err)
	}
	if checksumFilename != filepath.Base(result.Archive) {
		return item, fmt.Errorf("%w: checksum names %q, want %q", ErrChecksumMismatch, checksumFilename, filepath.Base(result.Archive))
	}
	gotDigest, err := digestFileContext(ctx, result.Archive, s.effectiveOps().openRead)
	if err != nil {
		return item, fmt.Errorf("hash archive: %w", err)
	}
	if gotDigest != wantDigest {
		return item, ErrChecksumMismatch
	}
	if err := s.validateGzipContext(ctx, result.Archive); err != nil {
		return item, fmt.Errorf("validate gzip stream: %w", err)
	}

	item.ChecksumValid = true
	item.SHA256 = hex.EncodeToString(wantDigest[:])
	return item, nil
}

// List returns committed archives for database, newest first. Complete archives
// whose contents fail verification remain visible with ChecksumValid false.
func (s *Service) List(root, database string) ([]Item, error) {
	return s.ListContext(context.Background(), root, database)
}

// ListContext returns committed archives while allowing long verification and
// directory walks to be canceled. List preserves the original background API.
func (s *Service) ListContext(ctx context.Context, root, database string) ([]Item, error) {
	if ctx == nil {
		return nil, errors.New("archive list context is nil")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if database != "" && !validDatabaseName(database) {
		return nil, fmt.Errorf("unsafe database name %q", database)
	}
	items := make([]Item, 0)
	canonicalRoot, err := s.canonicalRoot(root, false)
	if errors.Is(err, errRootMissing) {
		return items, nil
	}
	if err != nil {
		return nil, err
	}
	walkRoot := canonicalRoot
	if database != "" {
		walkRoot = filepath.Join(canonicalRoot, database)
		ops := s.effectiveOps()
		info, err := ops.lstat(walkRoot)
		if errors.Is(err, os.ErrNotExist) {
			return items, nil
		}
		if err != nil {
			return nil, fmt.Errorf("inspect database archive root: %w", err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("unsafe symlink in archive hierarchy: %q", walkRoot)
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("database archive path is not a directory: %q", walkRoot)
		}
	}

	err = filepath.WalkDir(walkRoot, func(path string, entry os.DirEntry, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if walkErr != nil {
			return walkErr
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("unsafe symlink in archive hierarchy: %q", path)
		}
		if entry.IsDir() || !entry.Type().IsRegular() || !isManifestMarker(entry.Name()) {
			return nil
		}

		result := resultFromManifest(path)
		artifacts, complete, err := s.regularArtifactIdentities(result)
		if err != nil {
			return err
		}
		if !complete {
			return nil
		}
		item, verifyErr := s.VerifyContext(ctx, result.Archive)
		if errors.Is(verifyErr, ErrIncomplete) || errors.Is(verifyErr, os.ErrNotExist) {
			return nil
		}
		if verifyErr != nil && item.Metadata.CreatedAt.IsZero() {
			metadata, metadataErr := readManifestContext(ctx, result.Manifest)
			if metadataErr == nil {
				item.Metadata = metadata
			}
		}
		item.Result = result
		item.ChecksumValid = verifyErr == nil && item.ChecksumValid
		marker := artifactByPath(artifacts, result.Manifest)
		stillMarker, markerErr := s.stillOwned(marker)
		if markerErr != nil {
			return markerErr
		}
		if !stillMarker {
			return nil
		}
		items = append(items, item)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walk database archives: %w", err)
	}

	sort.Slice(items, func(i, j int) bool {
		if items[i].Metadata.CreatedAt.Equal(items[j].Metadata.CreatedAt) {
			return items[i].Result.Archive < items[j].Result.Archive
		}
		return items[i].Metadata.CreatedAt.After(items[j].Metadata.CreatedAt)
	})
	return items, nil
}

// Prune removes committed triplets whose manifest creation time is strictly
// before before. It never follows symlinks or removes unrecognized files.
func (s *Service) Prune(root string, before time.Time) ([]Result, error) {
	removed := make([]Result, 0)
	canonicalRoot, err := s.canonicalRoot(root, false)
	if errors.Is(err, errRootMissing) {
		return removed, nil
	}
	if err != nil {
		return nil, err
	}

	err = filepath.WalkDir(canonicalRoot, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.Type()&os.ModeSymlink != 0 {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.IsDir() || !entry.Type().IsRegular() || !isManifestMarker(entry.Name()) {
			return nil
		}

		result := resultFromManifest(path)
		artifacts, complete, err := s.regularArtifactIdentities(result)
		if err != nil {
			return err
		}
		if !complete {
			return nil
		}
		metadata, err := readAndValidateManifest(result)
		if err != nil || !metadata.CreatedAt.Before(before) {
			return nil
		}
		for _, path := range []string{result.Manifest, result.Checksum, result.Archive} {
			wasRemoved, err := s.removeOwned(artifactByPath(artifacts, path))
			if err != nil {
				return fmt.Errorf("remove archive artifact %q: %w", path, err)
			}
			if !wasRemoved {
				return fmt.Errorf("archive artifact ownership changed before prune: %q", path)
			}
		}
		removed = append(removed, result)
		return nil
	})
	if err != nil {
		return removed, fmt.Errorf("prune archives: %w", err)
	}
	return removed, nil
}

// Package-level helpers use a stateless service.
func Finalize(root, database string, dump io.Reader, manifest Manifest, at time.Time) (Result, error) {
	return New().Finalize(root, database, dump, manifest, at)
}

// FinalizeWithManifest streams dump before obtaining its manifest and writes
// the committed archive triplet.
func FinalizeWithManifest(root, database string, dump io.Reader, provider ManifestProvider, at time.Time) (Result, error) {
	return New().FinalizeWithManifest(root, database, dump, provider, at)
}

// Verify validates one archive using a stateless service.
func Verify(archivePath string) (Item, error) {
	return New().Verify(archivePath)
}

// VerifyContext validates one archive using a stateless service and ctx.
func VerifyContext(ctx context.Context, archivePath string) (Item, error) {
	return New().VerifyContext(ctx, archivePath)
}

// List lists one database's archives using a stateless service.
func List(root, database string) ([]Item, error) {
	return New().List(root, database)
}

// Prune prunes archives using a stateless service.
func Prune(root string, before time.Time) ([]Result, error) {
	return New().Prune(root, before)
}

func validDatabaseName(database string) bool {
	if database == "" || strings.TrimSpace(database) != database {
		return false
	}
	if database == "." || database == ".." || filepath.IsAbs(database) {
		return false
	}
	if strings.ContainsAny(database, `/\`) || filepath.Clean(database) != database {
		return false
	}
	for _, character := range database {
		if unicode.IsControl(character) || unicode.In(character, unicode.Zl, unicode.Zp) {
			return false
		}
	}
	return true
}

func resultFromArchive(archivePath string) Result {
	return Result{
		Archive:  archivePath,
		Checksum: archivePath + checksumSuffix,
		Manifest: strings.TrimSuffix(archivePath, archiveSuffix) + manifestSuffix,
	}
}

func resultFromManifest(manifestPath string) Result {
	archivePath := strings.TrimSuffix(manifestPath, manifestSuffix) + archiveSuffix
	return resultFromArchive(archivePath)
}

func (s *Service) canonicalRoot(root string, create bool) (string, error) {
	if strings.TrimSpace(root) == "" {
		return "", errors.New("archive root is empty")
	}
	absolute, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("resolve archive root: %w", err)
	}
	if create {
		if err := s.ensureRoot(absolute); err != nil {
			return "", err
		}
	} else if _, err := os.Lstat(absolute); errors.Is(err, os.ErrNotExist) {
		return "", errRootMissing
	} else if err != nil {
		return "", fmt.Errorf("inspect archive root: %w", err)
	}
	canonical, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		if !create && errors.Is(err, os.ErrNotExist) {
			return "", errRootMissing
		}
		return "", fmt.Errorf("canonicalize archive root: %w", err)
	}
	info, err := os.Stat(canonical)
	if err != nil {
		return "", fmt.Errorf("inspect canonical archive root: %w", err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("archive root is not a directory: %q", canonical)
	}
	return filepath.Clean(canonical), nil
}

func (s *Service) ensureRoot(root string) error {
	missing := make([]string, 0)
	current := filepath.Clean(root)
	for {
		info, err := os.Stat(current)
		if err == nil {
			if !info.IsDir() {
				return fmt.Errorf("archive root ancestor is not a directory: %q", current)
			}
			break
		}
		if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("inspect archive root ancestor %q: %w", current, err)
		}
		missing = append(missing, current)
		parent := filepath.Dir(current)
		if parent == current {
			return fmt.Errorf("cannot find existing ancestor for archive root %q", root)
		}
		current = parent
	}
	ops := s.effectiveOps()
	for index := len(missing) - 1; index >= 0; index-- {
		path := missing[index]
		if err := os.Mkdir(path, 0o700); err != nil {
			if !errors.Is(err, os.ErrExist) {
				return fmt.Errorf("create archive root directory %q: %w", path, err)
			}
			info, statErr := os.Stat(path)
			if statErr != nil || !info.IsDir() {
				return fmt.Errorf("archive root path changed during creation: %q", path)
			}
		}
		if err := ops.syncDir(filepath.Dir(path)); err != nil {
			return fmt.Errorf("sync new archive root parent %q: %w", filepath.Dir(path), err)
		}
	}
	return nil
}

func (s *Service) ensureArchiveDirectory(root, database string, at time.Time) (string, error) {
	components := []string{database, at.Format("2006"), at.Format("01"), at.Format("02")}
	current := root
	ops := s.effectiveOps()
	for _, component := range components {
		next := filepath.Join(current, component)
		info, err := ops.lstat(next)
		created := false
		if errors.Is(err, os.ErrNotExist) {
			if err := os.Mkdir(next, 0o700); err != nil {
				if !errors.Is(err, os.ErrExist) {
					return "", fmt.Errorf("create archive directory %q: %w", next, err)
				}
			}
			created = true
			info, err = ops.lstat(next)
		}
		if err != nil {
			return "", fmt.Errorf("inspect archive directory %q: %w", next, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("unsafe symlink in archive hierarchy: %q", next)
		}
		if !info.IsDir() {
			return "", fmt.Errorf("archive hierarchy component is not a directory: %q", next)
		}
		if err := os.Chmod(next, 0o700); err != nil {
			return "", fmt.Errorf("set archive directory permissions %q: %w", next, err)
		}
		if created {
			if err := ops.syncDir(current); err != nil {
				return "", fmt.Errorf("sync new archive directory parent %q: %w", current, err)
			}
		}
		current = next
	}
	return current, nil
}

func (s *Service) createPart(directory, pattern string) (archiveFile, ownedFile, error) {
	ops := s.effectiveOps()
	file, err := ops.createTemp(directory, pattern)
	if err != nil {
		return nil, ownedFile{}, err
	}
	path := file.Name()
	identity, statErr := file.Stat()
	if statErr != nil {
		closeErr := file.Close()
		removeErr := ops.remove(path)
		syncErr := ops.syncDir(directory)
		return nil, ownedFile{}, errors.Join(statErr, closeErr, removeErr, syncErr)
	}
	owned := ownedFile{path: path, identity: identity}
	if err := os.Chmod(path, 0o600); err != nil {
		closeErr := file.Close()
		return nil, owned, errors.Join(err, closeErr)
	}
	return file, owned, nil
}

func (s *Service) writeSyncedPart(directory, basename string, contents []byte) (ownedFile, error) {
	file, owned, err := s.createPart(directory, "."+basename+".*.part")
	if err != nil {
		return owned, err
	}
	_, writeErr := file.Write(contents)
	syncErr := file.Sync()
	closeErr := file.Close()
	return owned, errors.Join(writeErr, syncErr, closeErr)
}

func (s *Service) publishNoReplace(part ownedFile, final string) (ownedFile, error) {
	if part.path == "" || part.identity == nil {
		return ownedFile{}, errors.New("cannot publish unowned archive part")
	}
	ops := s.effectiveOps()
	if err := ops.link(part.path, final); err != nil {
		return ownedFile{}, fmt.Errorf("publish archive artifact without replacement %q: %w", final, err)
	}
	published := ownedFile{path: final, identity: part.identity}
	finalOwned, ownershipErr := s.stillOwned(published)
	if ownershipErr != nil || !finalOwned {
		syncErr := ops.syncDir(filepath.Dir(final))
		if ownershipErr == nil {
			ownershipErr = fmt.Errorf("published artifact was replaced before commit: %q", final)
		}
		return published, errors.Join(ownershipErr, syncErr)
	}
	partOwned, ownershipErr := s.stillOwned(part)
	var removeErr error
	if partOwned {
		removeErr = ops.remove(part.path)
	} else if ownershipErr == nil {
		ownershipErr = fmt.Errorf("archive part ownership changed before unlink: %q", part.path)
	}
	syncErr := ops.syncDir(filepath.Dir(final))
	if err := errors.Join(ownershipErr, removeErr, syncErr); err != nil {
		return published, fmt.Errorf("commit archive artifact %q: %w", final, err)
	}
	return published, nil
}

func (s *Service) stillOwned(owned ownedFile) (bool, error) {
	if owned.path == "" || owned.identity == nil {
		return false, nil
	}
	info, err := s.effectiveOps().lstat(owned.path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("inspect owned file %q: %w", owned.path, err)
	}
	return info.Mode()&os.ModeSymlink == 0 && info.Mode().IsRegular() && os.SameFile(owned.identity, info), nil
}

func (s *Service) removeOwned(owned ownedFile) (bool, error) {
	isOwned, err := s.stillOwned(owned)
	if err != nil || !isOwned {
		return false, err
	}
	ops := s.effectiveOps()
	directory := filepath.Dir(owned.path)
	quarantine, err := ops.newQuarantinePath(directory, ".dumpguard-*.quarantine")
	if err != nil {
		return false, fmt.Errorf("reserve quarantine for owned file %q: %w", owned.path, err)
	}
	if _, err := ops.lstat(quarantine); err == nil {
		return false, fmt.Errorf("refuse to overwrite occupied quarantine path %q", quarantine)
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("inspect quarantine path %q: %w", quarantine, err)
	}
	if err := ops.rename(owned.path, quarantine); err != nil {
		return false, fmt.Errorf("move owned file %q to quarantine %q: %w", owned.path, quarantine, err)
	}
	if err := ops.syncDir(directory); err != nil {
		return false, fmt.Errorf("sync quarantined owned file retained at %q: %w", quarantine, err)
	}

	quarantinedInfo, err := ops.lstat(quarantine)
	if err != nil {
		return false, fmt.Errorf("inspect quarantined owned file retained at %q: %w", quarantine, err)
	}
	quarantinedOwned := quarantinedInfo.Mode()&os.ModeSymlink == 0 && quarantinedInfo.Mode().IsRegular() && os.SameFile(owned.identity, quarantinedInfo)
	if !quarantinedOwned {
		if restoreErr := ops.link(quarantine, owned.path); restoreErr != nil {
			syncErr := ops.syncDir(directory)
			return false, fmt.Errorf("owned file changed during removal; replacement retained at quarantine %q after restore to %q failed: %w", quarantine, owned.path, errors.Join(restoreErr, syncErr))
		}
		removeErr := ops.remove(quarantine)
		syncErr := ops.syncDir(directory)
		if err := errors.Join(removeErr, syncErr); err != nil {
			return false, fmt.Errorf("restore changed owned file %q from quarantine %q: %w", owned.path, quarantine, err)
		}
		return false, nil
	}

	removeErr := ops.remove(quarantine)
	syncErr := ops.syncDir(directory)
	if err := errors.Join(removeErr, syncErr); err != nil {
		return false, fmt.Errorf("remove quarantined owned file %q: %w", quarantine, err)
	}
	return true, nil
}

func reserveQuarantinePath(directory, pattern string) (string, error) {
	file, err := os.CreateTemp(directory, pattern)
	if err != nil {
		return "", err
	}
	path := file.Name()
	closeErr := file.Close()
	removeErr := os.Remove(path)
	if err := errors.Join(closeErr, removeErr); err != nil {
		return "", fmt.Errorf("release quarantine reservation %q: %w", path, err)
	}
	return path, nil
}

func syncDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	syncErr := directory.Sync()
	closeErr := directory.Close()
	return errors.Join(syncErr, closeErr)
}

func digestFile(path string) ([sha256.Size]byte, error) {
	return digestFileContext(context.Background(), path, func(path string) (io.ReadCloser, error) {
		return os.Open(path)
	})
}

func digestFileContext(
	ctx context.Context,
	path string,
	openRead func(string) (io.ReadCloser, error),
) ([sha256.Size]byte, error) {
	var digest [sha256.Size]byte
	file, err := openRead(path)
	if err != nil {
		return digest, err
	}
	hash := sha256.New()
	_, copyErr := io.Copy(hash, &contextReader{ctx: ctx, reader: file})
	closeErr := file.Close()
	if err := errors.Join(copyErr, closeErr); err != nil {
		return digest, err
	}
	copy(digest[:], hash.Sum(nil))
	return digest, nil
}

func (s *Service) regularArtifactIdentities(result Result) ([]ownedFile, bool, error) {
	artifacts := make([]ownedFile, 0, 3)
	ops := s.effectiveOps()
	for _, path := range []string{result.Archive, result.Checksum, result.Manifest} {
		info, err := ops.lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			return artifacts, false, nil
		}
		if err != nil {
			return artifacts, false, fmt.Errorf("inspect archive artifact %q: %w", path, err)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return artifacts, false, nil
		}
		artifacts = append(artifacts, ownedFile{path: path, identity: info})
	}
	return artifacts, true, nil
}

func (s *Service) completeRegularArtifacts(result Result) (bool, error) {
	_, complete, err := s.regularArtifactIdentities(result)
	return complete, err
}

func artifactByPath(artifacts []ownedFile, path string) ownedFile {
	for _, artifact := range artifacts {
		if artifact.path == path {
			return artifact
		}
	}
	return ownedFile{}
}

func readChecksum(path string) ([sha256.Size]byte, string, error) {
	return readChecksumContext(context.Background(), path)
}

func readChecksumContext(ctx context.Context, path string) ([sha256.Size]byte, string, error) {
	return readChecksumContextWithOpen(ctx, path, func(path string) (io.ReadCloser, error) {
		return os.Open(path)
	})
}

func readChecksumContextWithOpen(
	ctx context.Context,
	path string,
	openRead func(string) (io.ReadCloser, error),
) ([sha256.Size]byte, string, error) {
	var digest [sha256.Size]byte
	contents, err := readLimitedFileContextWithOpen(ctx, path, MaxChecksumBytes, "checksum", openRead)
	if err != nil {
		return digest, "", err
	}
	if len(contents) == 0 || contents[len(contents)-1] != '\n' || strings.Count(string(contents), "\n") != 1 {
		return digest, "", errors.New("checksum must contain exactly one newline-terminated line")
	}
	line := string(contents[:len(contents)-1])
	parts := strings.SplitN(line, "  ", 2)
	if len(parts) != 2 || len(parts[0]) != sha256.Size*2 || parts[1] == "" || strings.ContainsRune(line, '\r') {
		return digest, "", errors.New("malformed checksum line")
	}
	decoded, err := hex.DecodeString(parts[0])
	if err != nil || len(decoded) != sha256.Size {
		return digest, "", errors.New("malformed checksum digest")
	}
	copy(digest[:], decoded)
	return digest, parts[1], nil
}

func (s *Service) validateGzip(path string) error {
	return s.validateGzipContext(context.Background(), path)
}

func (s *Service) validateGzipContext(ctx context.Context, path string) error {
	file, err := s.effectiveOps().openRead(path)
	if err != nil {
		return err
	}
	reader, err := gzip.NewReader(&contextReader{ctx: ctx, reader: file})
	if err != nil {
		return errors.Join(err, file.Close())
	}
	_, readErr := io.Copy(io.Discard, &contextReader{ctx: ctx, reader: reader})
	readerCloseErr := reader.Close()
	fileCloseErr := file.Close()
	return errors.Join(readErr, readerCloseErr, fileCloseErr)
}

func readAndValidateManifest(result Result) (Manifest, error) {
	return readAndValidateManifestContext(context.Background(), result)
}

func readAndValidateManifestContext(ctx context.Context, result Result) (Manifest, error) {
	manifest, err := readManifestContext(ctx, result.Manifest)
	if err != nil {
		return manifest, fmt.Errorf("read manifest: %w", err)
	}
	at, database, err := archiveIdentity(result.Archive)
	if err != nil {
		return manifest, err
	}
	if manifest.FormatVersion != 1 {
		return manifest, fmt.Errorf("unsupported manifest format version %d", manifest.FormatVersion)
	}
	if manifest.Database != database {
		return manifest, errors.New("manifest database does not match archive filename")
	}
	if manifest.CreatedAt.UTC().Format(timestampLayout) != at.Format(timestampLayout) {
		return manifest, fmt.Errorf("manifest creation time %s does not match archive time %s", manifest.CreatedAt, at)
	}
	return manifest, nil
}

func readManifest(path string) (Manifest, error) {
	return readManifestContext(context.Background(), path)
}

func readManifestContext(ctx context.Context, path string) (Manifest, error) {
	var manifest Manifest
	contents, err := readLimitedFileContext(ctx, path, MaxManifestBytes, "manifest")
	if err != nil {
		return manifest, err
	}
	decoder := json.NewDecoder(bytes.NewReader(contents))
	decoder.DisallowUnknownFields()
	decodeErr := decoder.Decode(&manifest)
	if decodeErr == nil {
		var extra any
		if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
			if err == nil {
				decodeErr = errors.New("manifest contains multiple JSON values")
			} else {
				decodeErr = err
			}
		}
	}
	return manifest, decodeErr
}

func readLimitedFile(path string, maximum int, label string) ([]byte, error) {
	return readLimitedFileContext(context.Background(), path, maximum, label)
}

func readLimitedFileContext(ctx context.Context, path string, maximum int, label string) ([]byte, error) {
	return readLimitedFileContextWithOpen(ctx, path, maximum, label, func(path string) (io.ReadCloser, error) {
		return os.Open(path)
	})
}

func readLimitedFileContextWithOpen(
	ctx context.Context,
	path string,
	maximum int,
	label string,
	openRead func(string) (io.ReadCloser, error),
) ([]byte, error) {
	file, err := openRead(path)
	if err != nil {
		return nil, err
	}
	contents, readErr := io.ReadAll(io.LimitReader(&contextReader{ctx: ctx, reader: file}, int64(maximum)+1))
	closeErr := file.Close()
	if err := errors.Join(readErr, closeErr); err != nil {
		return nil, err
	}
	if len(contents) > maximum {
		return nil, fmt.Errorf("%s exceeds %d bytes", label, maximum)
	}
	return contents, nil
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (reader *contextReader) Read(buffer []byte) (int, error) {
	if err := reader.ctx.Err(); err != nil {
		return 0, err
	}
	return reader.reader.Read(buffer)
}

func archiveIdentity(archivePath string) (time.Time, string, error) {
	base := filepath.Base(archivePath)
	if !strings.HasSuffix(base, archiveSuffix) {
		return time.Time{}, "", errors.New("archive filename does not end in .sql.gz")
	}
	stem := strings.TrimSuffix(base, archiveSuffix)
	if len(stem) <= len(timestampLayout)+1 || stem[len(timestampLayout)] != '-' {
		return time.Time{}, "", fmt.Errorf("invalid archive filename %q", base)
	}
	timestamp := stem[:len(timestampLayout)]
	database := stem[len(timestampLayout)+1:]
	if !validDatabaseName(database) {
		return time.Time{}, "", fmt.Errorf("invalid database in archive filename %q", base)
	}
	at, err := time.Parse(timestampLayout, timestamp)
	if err != nil {
		return time.Time{}, "", fmt.Errorf("parse archive timestamp: %w", err)
	}

	dayDirectory := filepath.Dir(archivePath)
	monthDirectory := filepath.Dir(dayDirectory)
	yearDirectory := filepath.Dir(monthDirectory)
	databaseDirectory := filepath.Dir(yearDirectory)
	if filepath.Base(dayDirectory) != at.Format("02") ||
		filepath.Base(monthDirectory) != at.Format("01") ||
		filepath.Base(yearDirectory) != at.Format("2006") ||
		filepath.Base(databaseDirectory) != database {
		return time.Time{}, "", fmt.Errorf("archive path hierarchy does not match %s/%s", database, timestamp)
	}
	return at, database, nil
}

func isManifestMarker(name string) bool {
	return strings.HasSuffix(name, manifestSuffix)
}
