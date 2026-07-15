// Package archive writes, verifies, lists, and prunes database dump archives.
package archive

import (
	"compress/gzip"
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
)

var (
	// ErrChecksumMismatch reports a malformed checksum, a checksum for another
	// filename, or archive bytes that do not match the recorded digest.
	ErrChecksumMismatch = errors.New("archive checksum mismatch")
	// ErrIncomplete reports an archive missing one or more committed artifacts.
	ErrIncomplete = errors.New("archive is incomplete")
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
}

// Service implements archive lifecycle operations.
type Service struct{}

// New returns an archive service.
func New() *Service {
	return &Service{}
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

// Finalize streams dump into a private gzip archive and publishes its checksum
// and manifest. The manifest is renamed last and is the commit marker.
func (s *Service) Finalize(root, database string, dump io.Reader, manifest Manifest, at time.Time) (_ Result, retErr error) {
	if !validDatabaseName(database) {
		return Result{}, fmt.Errorf("unsafe database name %q", database)
	}
	if dump == nil {
		return Result{}, errors.New("dump reader is nil")
	}

	at = at.UTC()
	result := resultFromArchive(Path(root, database, at))
	directory := filepath.Dir(result.Archive)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return Result{}, fmt.Errorf("create archive directory: %w", err)
	}
	if err := os.Chmod(directory, 0o700); err != nil {
		return Result{}, fmt.Errorf("set archive directory permissions: %w", err)
	}
	if err := ensureAbsent(result); err != nil {
		return Result{}, err
	}

	temporary := make([]string, 0, 3)
	published := make([]string, 0, 3)
	succeeded := false
	defer func() {
		var cleanupErr error
		for _, path := range temporary {
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				cleanupErr = errors.Join(cleanupErr, fmt.Errorf("remove temporary file %q: %w", path, err))
			}
		}
		if !succeeded {
			for index := len(published) - 1; index >= 0; index-- {
				path := published[index]
				if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
					cleanupErr = errors.Join(cleanupErr, fmt.Errorf("remove partial artifact %q: %w", path, err))
				}
			}
		}
		retErr = errors.Join(retErr, cleanupErr)
	}()

	archivePart, err := os.CreateTemp(directory, "."+filepath.Base(result.Archive)+".*.part")
	if err != nil {
		return Result{}, fmt.Errorf("create archive part: %w", err)
	}
	archivePartPath := archivePart.Name()
	temporary = append(temporary, archivePartPath)
	if err := os.Chmod(archivePartPath, 0o600); err != nil {
		_ = archivePart.Close()
		return Result{}, fmt.Errorf("set archive part permissions: %w", err)
	}

	zipWriter := gzip.NewWriter(archivePart)
	_, copyErr := io.Copy(zipWriter, dump)
	zipCloseErr := zipWriter.Close()
	syncErr := archivePart.Sync()
	closeErr := archivePart.Close()
	if err := errors.Join(copyErr, zipCloseErr, syncErr, closeErr); err != nil {
		return Result{}, fmt.Errorf("write archive part: %w", err)
	}

	digest, err := digestFile(archivePartPath)
	if err != nil {
		return Result{}, fmt.Errorf("hash archive part: %w", err)
	}
	checksumContents := []byte(fmt.Sprintf("%x  %s\n", digest, filepath.Base(result.Archive)))
	checksumPartPath, err := writeSyncedPart(directory, filepath.Base(result.Checksum), checksumContents)
	if err != nil {
		return Result{}, fmt.Errorf("write checksum part: %w", err)
	}
	temporary = append(temporary, checksumPartPath)

	manifest.FormatVersion = 1
	manifest.Database = database
	manifest.CreatedAt = at
	manifestContents, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return Result{}, fmt.Errorf("encode manifest: %w", err)
	}
	manifestContents = append(manifestContents, '\n')
	manifestPartPath, err := writeSyncedPart(directory, filepath.Base(result.Manifest), manifestContents)
	if err != nil {
		return Result{}, fmt.Errorf("write manifest part: %w", err)
	}
	temporary = append(temporary, manifestPartPath)
	claimPath := result.Manifest + ".finalize.part"
	if err := createFinalizeClaim(claimPath); err != nil {
		return Result{}, err
	}
	temporary = append(temporary, claimPath)

	if err := ensureAbsent(result); err != nil {
		return Result{}, err
	}
	for _, pair := range []struct {
		part  string
		final string
	}{
		{part: archivePartPath, final: result.Archive},
		{part: checksumPartPath, final: result.Checksum},
		{part: manifestPartPath, final: result.Manifest},
	} {
		if err := ensurePathAbsent(pair.final); err != nil {
			return Result{}, err
		}
		if err := os.Rename(pair.part, pair.final); err != nil {
			return Result{}, fmt.Errorf("publish %q: %w", pair.final, err)
		}
		published = append(published, pair.final)
	}
	if err := syncDirectory(directory); err != nil {
		return Result{}, fmt.Errorf("sync archive directory: %w", err)
	}

	succeeded = true
	return result, nil
}

// Verify validates the committed triplet, checksum, gzip stream, and manifest.
func (s *Service) Verify(archivePath string) (Item, error) {
	result := resultFromArchive(archivePath)
	item := Item{Result: result}
	if !strings.HasSuffix(archivePath, archiveSuffix) {
		return item, fmt.Errorf("%w: invalid archive filename", ErrIncomplete)
	}
	complete, err := completeRegularArtifacts(result)
	if err != nil {
		return item, err
	}
	if !complete {
		return item, ErrIncomplete
	}

	metadata, err := readAndValidateManifest(result)
	item.Metadata = metadata
	if err != nil {
		return item, err
	}

	wantDigest, checksumFilename, err := readChecksum(result.Checksum)
	if err != nil {
		return item, fmt.Errorf("%w: %v", ErrChecksumMismatch, err)
	}
	if checksumFilename != filepath.Base(result.Archive) {
		return item, fmt.Errorf("%w: checksum names %q, want %q", ErrChecksumMismatch, checksumFilename, filepath.Base(result.Archive))
	}
	gotDigest, err := digestFile(result.Archive)
	if err != nil {
		return item, fmt.Errorf("hash archive: %w", err)
	}
	if gotDigest != wantDigest {
		return item, ErrChecksumMismatch
	}
	if err := validateGzip(result.Archive); err != nil {
		return item, fmt.Errorf("validate gzip stream: %w", err)
	}

	item.ChecksumValid = true
	return item, nil
}

// List returns committed archives for database, newest first. Complete archives
// whose contents fail verification remain visible with ChecksumValid false.
func (s *Service) List(root, database string) ([]Item, error) {
	if !validDatabaseName(database) {
		return nil, fmt.Errorf("unsafe database name %q", database)
	}
	items := make([]Item, 0)
	databaseRoot := filepath.Join(root, database)
	info, err := os.Lstat(databaseRoot)
	if errors.Is(err, os.ErrNotExist) {
		return items, nil
	}
	if err != nil {
		return nil, fmt.Errorf("inspect database archive root: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return items, nil
	}

	err = filepath.WalkDir(databaseRoot, func(path string, entry os.DirEntry, walkErr error) error {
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
		complete, err := completeRegularArtifacts(result)
		if err != nil {
			return err
		}
		if !complete {
			return nil
		}
		item, verifyErr := s.Verify(result.Archive)
		if verifyErr != nil && item.Metadata.CreatedAt.IsZero() {
			metadata, metadataErr := readManifest(result.Manifest)
			if metadataErr == nil {
				item.Metadata = metadata
			}
		}
		item.Result = result
		item.ChecksumValid = verifyErr == nil && item.ChecksumValid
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
	info, err := os.Lstat(root)
	if errors.Is(err, os.ErrNotExist) {
		return removed, nil
	}
	if err != nil {
		return nil, fmt.Errorf("inspect archive root: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return removed, nil
	}

	err = filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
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
		complete, err := completeRegularArtifacts(result)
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
		for _, artifact := range []string{result.Manifest, result.Checksum, result.Archive} {
			if err := os.Remove(artifact); err != nil {
				return fmt.Errorf("remove archive artifact %q: %w", artifact, err)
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

// Verify validates one archive using a stateless service.
func Verify(archivePath string) (Item, error) {
	return New().Verify(archivePath)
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

func ensureAbsent(result Result) error {
	for _, path := range []string{result.Archive, result.Checksum, result.Manifest} {
		if err := ensurePathAbsent(path); err != nil {
			return err
		}
	}
	return nil
}

func ensurePathAbsent(path string) error {
	_, err := os.Lstat(path)
	if err == nil {
		return fmt.Errorf("archive artifact already exists: %q", path)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect archive artifact %q: %w", path, err)
	}
	return nil
}

func writeSyncedPart(directory, basename string, contents []byte) (string, error) {
	file, err := os.CreateTemp(directory, "."+basename+".*.part")
	if err != nil {
		return "", err
	}
	path := file.Name()
	ok := false
	defer func() {
		if !ok {
			_ = file.Close()
			_ = os.Remove(path)
		}
	}()
	if err := os.Chmod(path, 0o600); err != nil {
		return "", err
	}
	if _, err := file.Write(contents); err != nil {
		return "", err
	}
	if err := file.Sync(); err != nil {
		return "", err
	}
	if err := file.Close(); err != nil {
		return "", err
	}
	ok = true
	return path, nil
}

func createFinalizeClaim(path string) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return fmt.Errorf("archive is already being finalized: %q", path)
	}
	if err != nil {
		return fmt.Errorf("create archive finalize claim: %w", err)
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(path)
		return fmt.Errorf("close archive finalize claim: %w", err)
	}
	return nil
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
	var digest [sha256.Size]byte
	file, err := os.Open(path)
	if err != nil {
		return digest, err
	}
	hash := sha256.New()
	_, copyErr := io.Copy(hash, file)
	closeErr := file.Close()
	if err := errors.Join(copyErr, closeErr); err != nil {
		return digest, err
	}
	copy(digest[:], hash.Sum(nil))
	return digest, nil
}

func completeRegularArtifacts(result Result) (bool, error) {
	for _, path := range []string{result.Archive, result.Checksum, result.Manifest} {
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("inspect archive artifact %q: %w", path, err)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return false, nil
		}
	}
	return true, nil
}

func readChecksum(path string) ([sha256.Size]byte, string, error) {
	var digest [sha256.Size]byte
	contents, err := os.ReadFile(path)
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

func validateGzip(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	reader, err := gzip.NewReader(file)
	if err != nil {
		_ = file.Close()
		return err
	}
	_, readErr := io.Copy(io.Discard, reader)
	readerCloseErr := reader.Close()
	fileCloseErr := file.Close()
	return errors.Join(readErr, readerCloseErr, fileCloseErr)
}

func readAndValidateManifest(result Result) (Manifest, error) {
	manifest, err := readManifest(result.Manifest)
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
		return manifest, fmt.Errorf("manifest database %q does not match archive database %q", manifest.Database, database)
	}
	if manifest.CreatedAt.UTC().Format(timestampLayout) != at.Format(timestampLayout) {
		return manifest, fmt.Errorf("manifest creation time %s does not match archive time %s", manifest.CreatedAt, at)
	}
	return manifest, nil
}

func readManifest(path string) (Manifest, error) {
	var manifest Manifest
	file, err := os.Open(path)
	if err != nil {
		return manifest, err
	}
	decoder := json.NewDecoder(file)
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
	closeErr := file.Close()
	return manifest, errors.Join(decodeErr, closeErr)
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
