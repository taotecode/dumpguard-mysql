package archive

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestExportedMetadataLimitsMatchArchiveValidation(t *testing.T) {
	if MaxChecksumBytes != 4*1024 {
		t.Fatalf("MaxChecksumBytes = %d, want %d", MaxChecksumBytes, 4*1024)
	}
	if MaxManifestBytes != 1<<20 {
		t.Fatalf("MaxManifestBytes = %d, want %d", MaxManifestBytes, 1<<20)
	}
}

func TestPathUsesUTCDateHierarchyAndFilename(t *testing.T) {
	at := time.Date(2026, time.July, 15, 20, 30, 0, 0, time.FixedZone("UTC+8", 8*60*60))

	got := Path("/root", "app", at)
	want := "/root/app/2026/07/15/20260715T123000Z-app.sql.gz"
	if got != want {
		t.Fatalf("Path() = %q, want %q", got, want)
	}
}

func TestPathRejectsUnsafeDatabaseNames(t *testing.T) {
	at := time.Date(2026, time.July, 15, 12, 30, 0, 0, time.UTC)
	tests := []string{
		"",
		".",
		"..",
		"../app",
		"app/child",
		`app\child`,
		filepath.Join("..", "app"),
		"sales\ndata",
		"sales\rdata",
		"sales\x00data",
		"sales\tdata",
		"sales\x7fdata",
		"sales\u0085data",
		"sales\u2028data",
		"sales\u2029data",
	}

	for _, database := range tests {
		t.Run(database, func(t *testing.T) {
			if got := Path(t.TempDir(), database, at); got != "" {
				t.Fatalf("Path(%q) = %q, want empty path", database, got)
			}
		})
	}
}

func TestNewReturnsService(t *testing.T) {
	var service *Service = New()
	if service == nil {
		t.Fatal("New() = nil, want *Service")
	}
}

func TestFinalizeCreatesPrivateArchiveChecksumAndManifest(t *testing.T) {
	root := t.TempDir()
	at := time.Date(2026, time.July, 15, 20, 30, 0, 0, time.FixedZone("UTC+8", 8*60*60))
	dump := []byte("CREATE TABLE widgets (id bigint);\nINSERT INTO widgets VALUES (1);\n")
	inputManifest := Manifest{
		FormatVersion:   99,
		Database:        "ignored",
		CreatedAt:       at.Add(-time.Hour),
		ServerVersion:   "8.0.42",
		DumpToolVersion: "mysqldump 8.0.42",
		BinlogFile:      "mysql-bin.000123",
		BinlogPosition:  456,
		GTIDExecuted:    "uuid:1-42",
	}

	result, err := New().Finalize(root, "app", bytes.NewReader(dump), inputManifest, at)
	if err != nil {
		t.Fatalf("Finalize() error = %v", err)
	}

	wantArchive := Path(canonicalRootForTest(t, root), "app", at)
	want := Result{
		Archive:  wantArchive,
		Checksum: wantArchive + ".sha256",
		Manifest: strings.TrimSuffix(wantArchive, ".sql.gz") + ".manifest.json",
	}
	if result != want {
		t.Fatalf("Finalize() result = %#v, want %#v", result, want)
	}

	if got := readGzipFile(t, result.Archive); !bytes.Equal(got, dump) {
		t.Fatalf("archive contents = %q, want %q", got, dump)
	}

	archiveBytes := readFile(t, result.Archive)
	wantChecksum := fmt.Sprintf("%x  %s\n", sha256.Sum256(archiveBytes), filepath.Base(result.Archive))
	if got := string(readFile(t, result.Checksum)); got != wantChecksum {
		t.Fatalf("checksum contents = %q, want %q", got, wantChecksum)
	}

	manifestBytes := readFile(t, result.Manifest)
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(manifestBytes, &keys); err != nil {
		t.Fatalf("json.Unmarshal(manifest keys) error = %v", err)
	}
	gotKeys := make([]string, 0, len(keys))
	for key := range keys {
		gotKeys = append(gotKeys, key)
	}
	sort.Strings(gotKeys)
	wantKeys := []string{
		"binlog_file",
		"binlog_position",
		"created_at",
		"database",
		"dump_tool_version",
		"format_version",
		"gtid_executed",
		"server_version",
	}
	if !reflect.DeepEqual(gotKeys, wantKeys) {
		t.Fatalf("manifest JSON keys = %q, want snake_case keys %q", gotKeys, wantKeys)
	}

	var gotManifest Manifest
	if err := json.Unmarshal(manifestBytes, &gotManifest); err != nil {
		t.Fatalf("json.Unmarshal(manifest) error = %v", err)
	}
	wantManifest := inputManifest
	wantManifest.FormatVersion = 1
	wantManifest.Database = "app"
	wantManifest.CreatedAt = at.UTC()
	if !reflect.DeepEqual(gotManifest, wantManifest) {
		t.Fatalf("stored manifest = %#v, want %#v", gotManifest, wantManifest)
	}

	for _, directory := range []string{
		filepath.Join(root, "app"),
		filepath.Join(root, "app", "2026"),
		filepath.Join(root, "app", "2026", "07"),
		filepath.Join(root, "app", "2026", "07", "15"),
	} {
		assertMode(t, directory, 0o700)
	}
	for _, path := range []string{result.Archive, result.Checksum, result.Manifest} {
		assertMode(t, path, 0o600)
	}

	entries, err := os.ReadDir(filepath.Dir(result.Archive))
	if err != nil {
		t.Fatalf("os.ReadDir() error = %v", err)
	}
	for _, entry := range entries {
		if strings.Contains(entry.Name(), ".part") {
			t.Fatalf("Finalize() left temporary file %q", entry.Name())
		}
	}
}

func TestFinalizeWithManifestCallsProviderOnceAfterDumpEOF(t *testing.T) {
	root := t.TempDir()
	at := time.Date(2026, time.July, 15, 12, 30, 0, 0, time.UTC)
	dump := &eofObservingReader{reader: strings.NewReader("dump")}
	inputManifest := Manifest{
		ServerVersion:   "8.0.42",
		DumpToolVersion: "mysqldump 8.0.42",
		BinlogFile:      "mysql-bin.000123",
		BinlogPosition:  456,
		GTIDExecuted:    "uuid:1-42",
	}
	providerCalls := 0

	result, err := FinalizeWithManifest(root, "app", dump, func() (Manifest, error) {
		providerCalls++
		if !dump.eof {
			return Manifest{}, errors.New("manifest provider called before dump EOF")
		}
		return inputManifest, nil
	}, at)
	if err != nil {
		t.Fatalf("FinalizeWithManifest() error = %v", err)
	}
	if providerCalls != 1 {
		t.Fatalf("manifest provider calls = %d, want 1", providerCalls)
	}

	wantManifest := inputManifest
	wantManifest.FormatVersion = 1
	wantManifest.Database = "app"
	wantManifest.CreatedAt = at
	if got := readManifestFixture(t, result.Manifest); !reflect.DeepEqual(got, wantManifest) {
		t.Fatalf("stored manifest = %#v, want %#v", got, wantManifest)
	}
}

func TestFinalizeWithManifestProviderErrorCleansPartsWithoutPublishing(t *testing.T) {
	root := t.TempDir()
	at := time.Date(2026, time.July, 15, 12, 30, 0, 0, time.UTC)
	providerErr := errors.New("injected manifest provider failure")
	providerCalls := 0
	expected := resultFor(root, "app", at)

	result, err := New().FinalizeWithManifest(root, "app", strings.NewReader("dump"), func() (Manifest, error) {
		providerCalls++
		return Manifest{}, providerErr
	}, at)
	if !errors.Is(err, providerErr) {
		t.Fatalf("FinalizeWithManifest() error = %v, want injected provider error", err)
	}
	if result != (Result{}) {
		t.Fatalf("FinalizeWithManifest() result = %#v, want zero result", result)
	}
	if providerCalls != 1 {
		t.Fatalf("manifest provider calls = %d, want 1", providerCalls)
	}
	for _, path := range []string{expected.Archive, expected.Checksum, expected.Manifest} {
		assertNotExist(t, path)
	}
	entries, readErr := os.ReadDir(filepath.Dir(expected.Archive))
	if readErr != nil {
		t.Fatalf("os.ReadDir(archive directory) error = %v", readErr)
	}
	for _, entry := range entries {
		if strings.Contains(entry.Name(), ".part") {
			t.Fatalf("FinalizeWithManifest() left temporary file %q", entry.Name())
		}
	}
}

func TestFinalizeWithManifestRejectsNilProviderWithoutWriting(t *testing.T) {
	root := t.TempDir()
	var provider ManifestProvider

	result, err := New().FinalizeWithManifest(root, "app", strings.NewReader("dump"), provider, time.Now())
	if err == nil {
		t.Fatal("FinalizeWithManifest() error = nil, want nil-provider error")
	}
	if result != (Result{}) {
		t.Fatalf("FinalizeWithManifest() result = %#v, want zero result", result)
	}
	entries, readErr := os.ReadDir(root)
	if readErr != nil {
		t.Fatalf("os.ReadDir(root) error = %v", readErr)
	}
	if len(entries) != 0 {
		t.Fatalf("FinalizeWithManifest() wrote %d root entries for nil provider, want none", len(entries))
	}
}

func TestFinalizeRejectsManifestLargerThanLimitWithoutArtifacts(t *testing.T) {
	root := t.TempDir()
	at := time.Date(2026, time.July, 15, 12, 30, 0, 0, time.UTC)
	manifest := manifestWithEncodedSize(t, "app", at, MaxManifestBytes+1)
	expected := resultFor(root, "app", at)

	result, err := New().Finalize(root, "app", strings.NewReader("dump"), manifest, at)
	if err == nil {
		t.Fatal("Finalize() error = nil, want oversized-manifest error")
	}
	if !errors.Is(err, ErrManifestTooLarge) {
		t.Fatalf("Finalize() error = %v, want ErrManifestTooLarge", err)
	}
	if got, want := err.Error(), "archive manifest exceeds 1048576 bytes"; got != want {
		t.Fatalf("Finalize() error = %q, want fixed bounded error %q", got, want)
	}
	if result != (Result{}) {
		t.Fatalf("Finalize() result = %#v, want zero result", result)
	}
	for _, path := range []string{expected.Archive, expected.Checksum, expected.Manifest} {
		assertNotExist(t, path)
	}
	entries, readErr := os.ReadDir(filepath.Dir(expected.Archive))
	if readErr != nil {
		t.Fatalf("os.ReadDir(archive directory) error = %v", readErr)
	}
	for _, entry := range entries {
		if strings.Contains(entry.Name(), ".part") {
			t.Fatalf("Finalize() left temporary file %q after oversized manifest", entry.Name())
		}
	}
}

func TestFinalizeAllowsManifestExactlyAtLimitAndVerify(t *testing.T) {
	root := t.TempDir()
	at := time.Date(2026, time.July, 15, 12, 30, 0, 0, time.UTC)
	manifest := manifestWithEncodedSize(t, "app", at, MaxManifestBytes)

	result, err := New().Finalize(root, "app", strings.NewReader("dump"), manifest, at)
	if err != nil {
		t.Fatalf("Finalize() error = %v", err)
	}
	info, err := os.Stat(result.Manifest)
	if err != nil {
		t.Fatalf("os.Stat(manifest) error = %v", err)
	}
	if got := info.Size(); got != MaxManifestBytes {
		t.Fatalf("manifest size = %d, want %d", got, MaxManifestBytes)
	}
	item, err := New().Verify(result.Archive)
	if err != nil {
		t.Fatalf("Verify() error = %v", err)
	}
	if item.Metadata.GTIDExecuted != manifest.GTIDExecuted {
		t.Fatalf("Verify() GTID length = %d, want %d", len(item.Metadata.GTIDExecuted), len(manifest.GTIDExecuted))
	}
}

func TestFinalizeRejectsUnsafeDatabaseWithoutWriting(t *testing.T) {
	root := t.TempDir()
	_, err := New().Finalize(root, "../outside", strings.NewReader("dump"), Manifest{}, time.Now())
	if err == nil {
		t.Fatal("Finalize() error = nil, want unsafe-database error")
	}

	entries, readErr := os.ReadDir(root)
	if readErr != nil {
		t.Fatalf("os.ReadDir() error = %v", readErr)
	}
	if len(entries) != 0 {
		t.Fatalf("Finalize() wrote %d entries for unsafe database, want none", len(entries))
	}
}

func TestFinalizeCleansTemporaryAndPartialFilesWhenReaderFails(t *testing.T) {
	root := t.TempDir()
	at := time.Date(2026, time.July, 15, 12, 30, 0, 0, time.UTC)
	readerErr := errors.New("injected reader failure")
	reader := &failAfterReader{data: []byte("partial dump"), err: readerErr}

	_, err := New().Finalize(root, "app", reader, Manifest{}, at)
	if !errors.Is(err, readerErr) {
		t.Fatalf("Finalize() error = %v, want injected reader error", err)
	}

	want := resultFor(root, "app", at)
	for _, path := range []string{want.Archive, want.Checksum, want.Manifest} {
		if _, statErr := os.Lstat(path); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("os.Lstat(%q) error = %v, want not exist", path, statErr)
		}
	}
	entries, readErr := os.ReadDir(filepath.Dir(want.Archive))
	if readErr != nil {
		t.Fatalf("os.ReadDir() error = %v", readErr)
	}
	if len(entries) != 0 {
		names := make([]string, 0, len(entries))
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		t.Fatalf("Finalize() left files after failure: %q", names)
	}
}

func TestFinalizeDoesNotOverwriteSameTimestamp(t *testing.T) {
	root := t.TempDir()
	at := time.Date(2026, time.July, 15, 12, 30, 0, 0, time.UTC)
	service := New()

	first, err := service.Finalize(root, "app", strings.NewReader("first dump"), Manifest{}, at)
	if err != nil {
		t.Fatalf("first Finalize() error = %v", err)
	}
	firstArchive := readFile(t, first.Archive)
	firstChecksum := readFile(t, first.Checksum)
	firstManifest := readFile(t, first.Manifest)

	_, err = service.Finalize(root, "app", strings.NewReader("second dump"), Manifest{}, at)
	if err == nil {
		t.Fatal("second Finalize() error = nil, want existing-archive error")
	}
	if got := readFile(t, first.Archive); !bytes.Equal(got, firstArchive) {
		t.Fatal("second Finalize() overwrote archive")
	}
	if got := readFile(t, first.Checksum); !bytes.Equal(got, firstChecksum) {
		t.Fatal("second Finalize() overwrote checksum")
	}
	if got := readFile(t, first.Manifest); !bytes.Equal(got, firstManifest) {
		t.Fatal("second Finalize() overwrote manifest")
	}
	if got := string(readGzipFile(t, first.Archive)); got != "first dump" {
		t.Fatalf("surviving archive = %q, want first dump", got)
	}
}

func TestFinalizeAllowsOnlyOneConcurrentWriterForSameTimestamp(t *testing.T) {
	const writers = 32
	root := t.TempDir()
	at := time.Date(2026, time.July, 15, 12, 30, 0, 0, time.UTC)
	ready := make(chan struct{}, writers)
	start := make(chan struct{})
	errorsByWriter := make(chan error, writers)

	var group sync.WaitGroup
	for index := 0; index < writers; index++ {
		group.Add(1)
		go func(index int) {
			defer group.Done()
			reader := &barrierReader{
				ready: ready,
				start: start,
				data:  strings.NewReader(fmt.Sprintf("dump-%d", index)),
			}
			_, err := New().Finalize(root, "app", reader, Manifest{}, at)
			errorsByWriter <- err
		}(index)
	}
	for index := 0; index < writers; index++ {
		select {
		case <-ready:
		case <-time.After(2 * time.Second):
			t.Fatal("concurrent Finalize() calls did not all reach the streaming barrier")
		}
	}
	close(start)
	group.Wait()
	close(errorsByWriter)

	successes := 0
	for err := range errorsByWriter {
		if err == nil {
			successes++
		}
	}
	if successes != 1 {
		t.Fatalf("concurrent Finalize() successes = %d, want exactly 1", successes)
	}
	result := resultFor(root, "app", at)
	if _, err := New().Verify(result.Archive); err != nil {
		t.Fatalf("Verify(concurrent winner) error = %v", err)
	}
}

func TestFinalizeLinkDoesNotReplaceExternalFileCreatedBeforePublish(t *testing.T) {
	root := t.TempDir()
	at := time.Date(2026, time.July, 15, 12, 30, 0, 0, time.UTC)
	service := New()
	expected := resultFor(root, "app", at)
	originalLink := service.ops.link
	createdExternal := false
	service.ops.link = func(part, final string) error {
		if final == expected.Archive && !createdExternal {
			createdExternal = true
			if err := os.WriteFile(final, []byte("external archive"), 0o600); err != nil {
				return fmt.Errorf("create external archive: %w", err)
			}
		}
		return originalLink(part, final)
	}

	_, err := service.Finalize(root, "app", strings.NewReader("our dump"), Manifest{}, at)
	if err == nil {
		t.Fatal("Finalize() error = nil, want no-replace conflict")
	}
	if !createdExternal {
		t.Fatal("test did not create the external archive before publish")
	}
	if got := string(readFile(t, expected.Archive)); got != "external archive" {
		t.Fatalf("surviving archive = %q, want external archive", got)
	}
	assertNotExist(t, expected.Checksum)
	assertNotExist(t, expected.Manifest)
}

func TestFinalizeRollbackDoesNotDeleteExternallyReplacedPublishedFile(t *testing.T) {
	root := t.TempDir()
	at := time.Date(2026, time.July, 15, 12, 30, 0, 0, time.UTC)
	service := New()
	expected := resultFor(root, "app", at)
	syncFailure := errors.New("injected directory sync failure")
	originalLstat := service.ops.lstat
	originalSyncDir := service.ops.syncDir
	rollbackStarted := false
	replaced := false
	rollbackSyncs := 0
	service.ops.lstat = func(path string) (os.FileInfo, error) {
		info, err := originalLstat(path)
		if rollbackStarted && path == expected.Archive && err == nil && !replaced {
			replacement := expected.Archive + ".external"
			if writeErr := os.WriteFile(replacement, []byte("external replacement"), 0o600); writeErr != nil {
				return nil, writeErr
			}
			if renameErr := os.Rename(replacement, expected.Archive); renameErr != nil {
				return nil, renameErr
			}
			replaced = true
		}
		return info, err
	}
	service.ops.syncDir = func(directory string) error {
		if !rollbackStarted {
			if _, err := os.Lstat(expected.Manifest); err == nil {
				rollbackStarted = true
				return syncFailure
			}
		} else if directory == filepath.Dir(expected.Archive) {
			rollbackSyncs++
		}
		return originalSyncDir(directory)
	}

	_, err := service.Finalize(root, "app", strings.NewReader("our dump"), Manifest{}, at)
	if !errors.Is(err, syncFailure) {
		t.Fatalf("Finalize() error = %v, want injected sync failure", err)
	}
	if !replaced {
		t.Fatal("test did not replace the published archive")
	}
	if got := string(readFile(t, expected.Archive)); got != "external replacement" {
		t.Fatalf("surviving archive = %q, want external replacement", got)
	}
	if rollbackSyncs == 0 {
		t.Fatal("Finalize() rollback did not sync the changed archive directory")
	}
	entries, readErr := os.ReadDir(filepath.Dir(expected.Archive))
	if readErr != nil {
		t.Fatalf("os.ReadDir(archive directory) error = %v", readErr)
	}
	for _, entry := range entries {
		if strings.Contains(entry.Name(), ".quarantine") {
			t.Fatalf("Finalize() left recovered quarantine %q", entry.Name())
		}
	}
}

func TestFinalizeSyncsParentForEveryNewArchiveDirectory(t *testing.T) {
	root := t.TempDir()
	at := time.Date(2026, time.July, 15, 12, 30, 0, 0, time.UTC)
	service := New()
	canonicalRoot := canonicalRootForTest(t, root)
	synced := make(map[string]int)
	service.ops.syncDir = func(path string) error {
		synced[path]++
		return nil
	}

	if _, err := service.Finalize(root, "app", strings.NewReader("dump"), Manifest{}, at); err != nil {
		t.Fatalf("Finalize() error = %v", err)
	}
	for _, parent := range []string{
		canonicalRoot,
		filepath.Join(canonicalRoot, "app"),
		filepath.Join(canonicalRoot, "app", "2026"),
		filepath.Join(canonicalRoot, "app", "2026", "07"),
	} {
		if synced[parent] == 0 {
			t.Errorf("Finalize() did not sync new-directory parent %q", parent)
		}
	}
}

func TestFinalizeReportsPartWriteCloseAndRemoveFailures(t *testing.T) {
	root := t.TempDir()
	service := New()
	writeFailure := errors.New("injected part write failure")
	closeFailure := errors.New("injected part close failure")
	removeFailure := errors.New("injected part remove failure")
	originalCreateTemp := service.ops.createTemp
	originalRename := service.ops.rename
	originalRemove := service.ops.remove
	createCalls := 0
	faultPath := ""
	faultQuarantine := ""
	service.ops.createTemp = func(directory, pattern string) (archiveFile, error) {
		file, err := originalCreateTemp(directory, pattern)
		if err != nil {
			return nil, err
		}
		createCalls++
		if createCalls == 2 {
			faultPath = file.Name()
			return &failingWriteArchiveFile{archiveFile: file, writeErr: writeFailure, closeErr: closeFailure}, nil
		}
		return file, nil
	}
	service.ops.rename = func(from, to string) error {
		err := originalRename(from, to)
		if err == nil && from == faultPath {
			faultQuarantine = to
		}
		return err
	}
	service.ops.remove = func(path string) error {
		err := originalRemove(path)
		if path == faultQuarantine {
			return errors.Join(err, removeFailure)
		}
		return err
	}

	_, err := service.Finalize(root, "app", strings.NewReader("dump"), Manifest{}, time.Date(2026, time.July, 15, 12, 30, 0, 0, time.UTC))
	for name, want := range map[string]error{
		"write":  writeFailure,
		"close":  closeFailure,
		"remove": removeFailure,
	} {
		if !errors.Is(err, want) {
			t.Errorf("Finalize() error = %v, want joined %s failure", err, name)
		}
	}
}

func TestFinalizeCanonicalizesSymlinkRootForFinalizeListAndPrune(t *testing.T) {
	parent := t.TempDir()
	realRoot := filepath.Join(parent, "real-root")
	if err := os.Mkdir(realRoot, 0o700); err != nil {
		t.Fatalf("os.Mkdir(real root) error = %v", err)
	}
	linkRoot := filepath.Join(parent, "root-link")
	if err := os.Symlink(realRoot, linkRoot); err != nil {
		t.Skipf("os.Symlink() unavailable: %v", err)
	}
	at := time.Date(2026, time.July, 15, 12, 30, 0, 0, time.UTC)
	service := New()

	result, err := service.Finalize(linkRoot, "app", strings.NewReader("dump"), Manifest{}, at)
	if err != nil {
		t.Fatalf("Finalize(symlink root) error = %v", err)
	}
	want := resultFor(realRoot, "app", at)
	if result != want {
		t.Fatalf("Finalize(symlink root) result = %#v, want canonical %#v", result, want)
	}
	items, err := service.List(linkRoot, "app")
	if err != nil {
		t.Fatalf("List(symlink root) error = %v", err)
	}
	if len(items) != 1 || items[0].Result != want {
		t.Fatalf("List(symlink root) = %#v, want canonical result %#v", items, want)
	}
	removed, err := service.Prune(linkRoot, at.Add(time.Second))
	if err != nil {
		t.Fatalf("Prune(symlink root) error = %v", err)
	}
	if !reflect.DeepEqual(removed, []Result{want}) {
		t.Fatalf("Prune(symlink root) = %#v, want %#v", removed, []Result{want})
	}
}

func TestFinalizeRejectsDatabaseSymlinkWithoutTouchingExternalDirectory(t *testing.T) {
	root := t.TempDir()
	external := t.TempDir()
	if err := os.Chmod(external, 0o755); err != nil {
		t.Fatalf("os.Chmod(external) error = %v", err)
	}
	if err := os.Symlink(external, filepath.Join(root, "app")); err != nil {
		t.Skipf("os.Symlink() unavailable: %v", err)
	}

	_, err := New().Finalize(root, "app", strings.NewReader("dump"), Manifest{}, time.Date(2026, time.July, 15, 12, 30, 0, 0, time.UTC))
	if err == nil {
		t.Fatal("Finalize() error = nil, want database-symlink rejection")
	}
	entries, readErr := os.ReadDir(external)
	if readErr != nil {
		t.Fatalf("os.ReadDir(external) error = %v", readErr)
	}
	if len(entries) != 0 {
		t.Fatalf("Finalize() wrote %d entries through database symlink, want none", len(entries))
	}
	assertMode(t, external, 0o755)
}

func TestListRejectsDatabaseSymlinkWithoutReadingExternalArchive(t *testing.T) {
	root := t.TempDir()
	externalParent := t.TempDir()
	external := finalizeFixture(t, externalParent, "app", time.Date(2026, time.July, 15, 12, 30, 0, 0, time.UTC), "external dump")
	if err := os.Symlink(filepath.Join(canonicalRootForTest(t, externalParent), "app"), filepath.Join(root, "app")); err != nil {
		t.Skipf("os.Symlink() unavailable: %v", err)
	}

	items, err := New().List(root, "app")
	if err == nil {
		t.Fatalf("List() = %#v, nil; want database-symlink rejection", items)
	}
	assertExists(t, external.Archive)
}

func TestVerifyReturnsMetadataForValidArchive(t *testing.T) {
	root := t.TempDir()
	at := time.Date(2026, time.July, 15, 12, 30, 0, 0, time.UTC)
	manifest := Manifest{ServerVersion: "8.0.42", BinlogFile: "mysql-bin.000123", BinlogPosition: 456}
	service := New()
	result, err := service.Finalize(root, "app", strings.NewReader("dump"), manifest, at)
	if err != nil {
		t.Fatalf("Finalize() error = %v", err)
	}

	item, err := service.Verify(result.Archive)
	if err != nil {
		t.Fatalf("Verify() error = %v", err)
	}
	if item.Result != result {
		t.Fatalf("Verify().Result = %#v, want %#v", item.Result, result)
	}
	if !item.ChecksumValid {
		t.Fatal("Verify().ChecksumValid = false, want true")
	}
	wantSHA256 := fmt.Sprintf("%x", sha256.Sum256(readFile(t, result.Archive)))
	if item.SHA256 != wantSHA256 {
		t.Fatalf("Verify().SHA256 = %q, want %q", item.SHA256, wantSHA256)
	}
	manifest.FormatVersion = 1
	manifest.Database = "app"
	manifest.CreatedAt = at
	if !reflect.DeepEqual(item.Metadata, manifest) {
		t.Fatalf("Verify().Metadata = %#v, want %#v", item.Metadata, manifest)
	}
}

func TestVerifyContextCancelsArchiveHashAfterFirstChunk(t *testing.T) {
	root := t.TempDir()
	at := time.Date(2026, time.July, 15, 12, 30, 0, 0, time.UTC)
	result := finalizeFixture(t, root, "app", at, strings.Repeat("INSERT INTO t VALUES (1);\n", 256))
	ctx, cancel := context.WithCancel(context.Background())
	service := New()
	openCalls := 0
	var source *cancelAfterFirstReadCloser
	service.ops.openRead = func(path string) (io.ReadCloser, error) {
		file, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		if path == result.Archive {
			openCalls++
		}
		if path == result.Archive && openCalls == 1 {
			source = &cancelAfterFirstReadCloser{source: file, cancel: cancel, maximum: 16}
			return source, nil
		}
		return file, nil
	}

	_, err := service.VerifyContext(ctx, result.Archive)
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "hash archive") {
		t.Fatalf("VerifyContext() error = %v, want hash-stage context cancellation", err)
	}
	if openCalls != 1 {
		t.Fatalf("VerifyContext() archive open calls = %d, want 1", openCalls)
	}
	if source == nil || source.readCalls != 1 || source.bytesRead == 0 || source.bytesRead > source.maximum {
		t.Fatalf("VerifyContext() source = %#v, want exactly one bounded read", source)
	}
	if source.eof || !source.closed {
		t.Fatalf("VerifyContext() source eof/closed = %t/%t, want false/true", source.eof, source.closed)
	}
}

func TestVerifyContextCancelsGzipValidationAfterFirstChunk(t *testing.T) {
	root := t.TempDir()
	at := time.Date(2026, time.July, 15, 12, 30, 0, 0, time.UTC)
	result := finalizeFixture(t, root, "app", at, strings.Repeat("INSERT INTO t VALUES (1);\n", 256))
	ctx, cancel := context.WithCancel(context.Background())
	service := New()
	openCalls := 0
	var source *cancelAfterFirstReadCloser
	service.ops.openRead = func(path string) (io.ReadCloser, error) {
		file, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		if path == result.Archive {
			openCalls++
		}
		if path == result.Archive && openCalls == 2 {
			source = &cancelAfterFirstReadCloser{source: file, cancel: cancel, maximum: 16}
			return source, nil
		}
		return file, nil
	}

	_, err := service.VerifyContext(ctx, result.Archive)
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "validate gzip stream") {
		t.Fatalf("VerifyContext() error = %v, want gzip-stage context cancellation", err)
	}
	if openCalls != 2 {
		t.Fatalf("VerifyContext() archive open calls = %d, want 2", openCalls)
	}
	if source == nil || source.readCalls != 1 || source.bytesRead == 0 || source.bytesRead > source.maximum {
		t.Fatalf("VerifyContext() gzip source = %#v, want exactly one bounded read", source)
	}
	if source.eof || !source.closed {
		t.Fatalf("VerifyContext() gzip source eof/closed = %t/%t, want false/true", source.eof, source.closed)
	}
}

func TestVerifyContextPreservesChecksumCancellationAfterFirstChunk(t *testing.T) {
	root := t.TempDir()
	at := time.Date(2026, time.July, 15, 12, 30, 0, 0, time.UTC)
	result := finalizeFixture(t, root, "app", at, "dump")
	ctx, cancel := context.WithCancel(context.Background())
	service := New()
	var source *cancelAfterFirstReadCloser
	service.ops.openRead = func(path string) (io.ReadCloser, error) {
		file, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		if path == result.Checksum {
			source = &cancelAfterFirstReadCloser{source: file, cancel: cancel, maximum: 16}
			return source, nil
		}
		return file, nil
	}

	_, err := service.VerifyContext(ctx, result.Archive)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("VerifyContext() error = %v, want context.Canceled", err)
	}
	if errors.Is(err, ErrChecksumMismatch) {
		t.Fatalf("VerifyContext() error = %v, cancellation must not be classified as checksum mismatch", err)
	}
	if source == nil || source.readCalls != 1 || source.bytesRead == 0 || source.eof || !source.closed {
		t.Fatalf("VerifyContext() checksum source = %#v, want one partial read and close", source)
	}
}

func TestVerifyContextPreservesChecksumDeadlineAfterFirstChunk(t *testing.T) {
	root := t.TempDir()
	at := time.Date(2026, time.July, 15, 12, 30, 0, 0, time.UTC)
	result := finalizeFixture(t, root, "app", at, "dump")
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()
	service := New()
	var source *deadlineAfterFirstReadCloser
	service.ops.openRead = func(path string) (io.ReadCloser, error) {
		file, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		if path == result.Checksum {
			source = &deadlineAfterFirstReadCloser{source: file, done: ctx.Done(), maximum: 16}
			return source, nil
		}
		return file, nil
	}

	_, err := service.VerifyContext(ctx, result.Archive)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("VerifyContext() error = %v, want context.DeadlineExceeded", err)
	}
	if errors.Is(err, ErrChecksumMismatch) {
		t.Fatalf("VerifyContext() error = %v, deadline must not be classified as checksum mismatch", err)
	}
	if source == nil || source.readCalls != 1 || source.bytesRead == 0 || source.eof || !source.closed {
		t.Fatalf("VerifyContext() checksum source = %#v, want one partial read and close", source)
	}
}

func TestFinalizeAndVerifySupportsDatabaseNameWithInternalDoubleSpaces(t *testing.T) {
	root := t.TempDir()
	database := "sales  data"
	at := time.Date(2026, time.July, 15, 12, 30, 0, 0, time.UTC)
	service := New()
	result, err := service.Finalize(root, database, strings.NewReader("dump"), Manifest{}, at)
	if err != nil {
		t.Fatalf("Finalize() error = %v", err)
	}

	item, err := service.Verify(result.Archive)
	if err != nil {
		t.Fatalf("Verify() error = %v, want database name with internal double spaces to verify", err)
	}
	if item.Metadata.Database != database {
		t.Fatalf("Verify().Metadata.Database = %q, want %q", item.Metadata.Database, database)
	}
}

func TestVerifyAcceptsFinalizeTimestampWithSubsecondPrecision(t *testing.T) {
	root := t.TempDir()
	at := time.Date(2026, time.July, 15, 12, 30, 0, 987654321, time.UTC)
	service := New()
	result, err := service.Finalize(root, "app", strings.NewReader("dump"), Manifest{}, at)
	if err != nil {
		t.Fatalf("Finalize() error = %v", err)
	}

	item, err := service.Verify(result.Archive)
	if err != nil {
		t.Fatalf("Verify() error = %v, want archive created with subsecond timestamp to verify", err)
	}
	if !item.Metadata.CreatedAt.Equal(at) {
		t.Fatalf("Verify().Metadata.CreatedAt = %s, want %s", item.Metadata.CreatedAt, at)
	}
}

func TestVerifyDetectsTamperedArchive(t *testing.T) {
	result := finalizeFixture(t, t.TempDir(), "app", time.Date(2026, time.July, 15, 12, 30, 0, 0, time.UTC), "dump")
	file, err := os.OpenFile(result.Archive, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatalf("os.OpenFile() error = %v", err)
	}
	if _, err := file.WriteString("tampered"); err != nil {
		_ = file.Close()
		t.Fatalf("WriteString() error = %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	item, err := New().Verify(result.Archive)
	if !errors.Is(err, ErrChecksumMismatch) {
		t.Fatalf("Verify() error = %v, want ErrChecksumMismatch", err)
	}
	if item.SHA256 != "" {
		t.Fatalf("Verify(tampered).SHA256 = %q, want empty", item.SHA256)
	}
}

func TestVerifyRejectsChecksumForDifferentFilename(t *testing.T) {
	result := finalizeFixture(t, t.TempDir(), "app", time.Date(2026, time.July, 15, 12, 30, 0, 0, time.UTC), "dump")
	sum := sha256.Sum256(readFile(t, result.Archive))
	contents := fmt.Sprintf("%x  %s\n", sum, "different.sql.gz")
	if err := os.WriteFile(result.Checksum, []byte(contents), 0o600); err != nil {
		t.Fatalf("os.WriteFile(checksum) error = %v", err)
	}

	_, err := New().Verify(result.Archive)
	if !errors.Is(err, ErrChecksumMismatch) {
		t.Fatalf("Verify() error = %v, want ErrChecksumMismatch", err)
	}
}

func TestVerifyRejectsMalformedOrMultilineChecksum(t *testing.T) {
	tests := map[string]func(sum [sha256.Size]byte, basename string) string{
		"short hash": func(_ [sha256.Size]byte, basename string) string {
			return strings.Repeat("a", sha256.Size*2-1) + "  " + basename + "\n"
		},
		"non hexadecimal hash": func(_ [sha256.Size]byte, basename string) string {
			return strings.Repeat("z", sha256.Size*2) + "  " + basename + "\n"
		},
		"missing final newline": func(sum [sha256.Size]byte, basename string) string {
			return fmt.Sprintf("%x  %s", sum, basename)
		},
		"extra blank line": func(sum [sha256.Size]byte, basename string) string {
			return fmt.Sprintf("%x  %s\n\n", sum, basename)
		},
		"extra forged line": func(sum [sha256.Size]byte, basename string) string {
			return fmt.Sprintf("%x  %s\n%x  forged.sql.gz\n", sum, basename, sum)
		},
		"carriage return line ending": func(sum [sha256.Size]byte, basename string) string {
			return fmt.Sprintf("%x  %s\r\n", sum, basename)
		},
	}

	for name, contents := range tests {
		t.Run(name, func(t *testing.T) {
			result := finalizeFixture(t, t.TempDir(), "app", time.Date(2026, time.July, 15, 12, 30, 0, 0, time.UTC), "dump")
			sum := sha256.Sum256(readFile(t, result.Archive))
			if err := os.WriteFile(result.Checksum, []byte(contents(sum, filepath.Base(result.Archive))), 0o600); err != nil {
				t.Fatalf("os.WriteFile(checksum) error = %v", err)
			}

			_, err := New().Verify(result.Archive)
			if !errors.Is(err, ErrChecksumMismatch) {
				t.Fatalf("Verify() error = %v, want ErrChecksumMismatch", err)
			}
		})
	}
}

func TestVerifyRejectsChecksumLargerThanFourKiB(t *testing.T) {
	result := finalizeFixture(t, t.TempDir(), "app", time.Date(2026, time.July, 15, 12, 30, 0, 0, time.UTC), "dump")
	if err := os.WriteFile(result.Checksum, bytes.Repeat([]byte("x"), 4*1024+1), 0o600); err != nil {
		t.Fatalf("os.WriteFile(oversized checksum) error = %v", err)
	}

	_, err := New().Verify(result.Archive)
	if !errors.Is(err, ErrChecksumMismatch) || !strings.Contains(err.Error(), "exceeds 4096 bytes") {
		t.Fatalf("Verify() error = %v, want bounded-checksum ErrChecksumMismatch", err)
	}
}

func TestVerifyAndListBoundOversizedManifest(t *testing.T) {
	root := t.TempDir()
	result := finalizeFixture(t, root, "app", time.Date(2026, time.July, 15, 12, 30, 0, 0, time.UTC), "dump")
	oversized := append([]byte(`{"format_version":1,"database":"`), bytes.Repeat([]byte("x"), 1<<20)...)
	oversized = append(oversized, []byte(`"}`)...)
	if err := os.WriteFile(result.Manifest, oversized, 0o600); err != nil {
		t.Fatalf("os.WriteFile(oversized manifest) error = %v", err)
	}

	_, err := New().Verify(result.Archive)
	if err == nil || !strings.Contains(err.Error(), "exceeds 1048576 bytes") {
		t.Fatalf("Verify() error = %v, want bounded-manifest error", err)
	}
	items, err := New().List(root, "app")
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	if len(items) != 1 || items[0].ChecksumValid {
		t.Fatalf("List() = %#v, want one bounded damaged item", items)
	}
}

func TestVerifyChecksGzipIntegrityAfterChecksum(t *testing.T) {
	result := finalizeFixture(t, t.TempDir(), "app", time.Date(2026, time.July, 15, 12, 30, 0, 0, time.UTC), "dump")
	if err := os.WriteFile(result.Archive, []byte("not a gzip stream"), 0o600); err != nil {
		t.Fatalf("os.WriteFile(archive) error = %v", err)
	}
	rewriteChecksum(t, result)

	_, err := New().Verify(result.Archive)
	if err == nil {
		t.Fatal("Verify() error = nil, want invalid-gzip error")
	}
	if errors.Is(err, ErrChecksumMismatch) {
		t.Fatalf("Verify() error = %v, checksum matches and gzip should be checked separately", err)
	}
}

func TestVerifyJoinsFileCloseErrorWhenGzipReaderCreationFails(t *testing.T) {
	result := finalizeFixture(t, t.TempDir(), "app", time.Date(2026, time.July, 15, 12, 30, 0, 0, time.UTC), "dump")
	if err := os.WriteFile(result.Archive, []byte("not a gzip stream"), 0o600); err != nil {
		t.Fatalf("os.WriteFile(archive) error = %v", err)
	}
	rewriteChecksum(t, result)
	service := New()
	closeFailure := errors.New("injected gzip file close failure")
	openCalls := 0
	service.ops.openRead = func(path string) (io.ReadCloser, error) {
		file, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		if path == result.Archive {
			openCalls++
		}
		if path == result.Archive && openCalls == 2 {
			return &failingCloseReadCloser{ReadCloser: file, closeErr: closeFailure}, nil
		}
		return file, nil
	}

	_, err := service.Verify(result.Archive)
	if !errors.Is(err, gzip.ErrHeader) {
		t.Fatalf("Verify() error = %v, want gzip.ErrHeader", err)
	}
	if !errors.Is(err, closeFailure) {
		t.Fatalf("Verify() error = %v, want joined close failure", err)
	}
	if openCalls != 2 {
		t.Fatalf("hash and gzip validation open calls = %d, want 2", openCalls)
	}
}

func TestVerifyReturnsErrIncompleteWhenAnyArtifactIsMissing(t *testing.T) {
	tests := map[string]func(Result) string{
		"archive":  func(result Result) string { return result.Archive },
		"checksum": func(result Result) string { return result.Checksum },
		"manifest": func(result Result) string { return result.Manifest },
	}

	for name, missingPath := range tests {
		t.Run(name, func(t *testing.T) {
			result := finalizeFixture(t, t.TempDir(), "app", time.Date(2026, time.July, 15, 12, 30, 0, 0, time.UTC), "dump")
			if err := os.Remove(missingPath(result)); err != nil {
				t.Fatalf("os.Remove() error = %v", err)
			}

			_, err := New().Verify(result.Archive)
			if !errors.Is(err, ErrIncomplete) {
				t.Fatalf("Verify() error = %v, want ErrIncomplete", err)
			}
		})
	}
}

func TestVerifyValidatesManifestAgainstArchivePath(t *testing.T) {
	tests := map[string]func(*Manifest){
		"format version": func(manifest *Manifest) { manifest.FormatVersion = 2 },
		"database":       func(manifest *Manifest) { manifest.Database = "other" },
		"created at":     func(manifest *Manifest) { manifest.CreatedAt = manifest.CreatedAt.Add(time.Minute) },
	}

	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			result := finalizeFixture(t, t.TempDir(), "app", time.Date(2026, time.July, 15, 12, 30, 0, 0, time.UTC), "dump")
			manifest := readManifestFixture(t, result.Manifest)
			mutate(&manifest)
			writeManifest(t, result.Manifest, manifest)

			_, err := New().Verify(result.Archive)
			if err == nil {
				t.Fatalf("Verify() error = nil, want manifest %s mismatch", name)
			}
		})
	}
}

func TestListUsesManifestMarkersFiltersDatabaseSortsAndReportsDamage(t *testing.T) {
	root := t.TempDir()
	service := New()
	oldAt := time.Date(2026, time.July, 14, 12, 30, 0, 0, time.UTC)
	newAt := oldAt.Add(24 * time.Hour)
	otherAt := newAt.Add(time.Hour)
	oldResult := finalizeFixture(t, root, "app", oldAt, "old dump")
	newResult := finalizeFixture(t, root, "app", newAt, "new dump")
	_ = finalizeFixture(t, root, "other", otherAt, "other dump")

	if err := os.WriteFile(oldResult.Archive, []byte("tampered"), 0o600); err != nil {
		t.Fatalf("os.WriteFile(tampered archive) error = %v", err)
	}
	incomplete := resultFor(root, "app", oldAt.Add(-time.Hour))
	if err := os.MkdirAll(filepath.Dir(incomplete.Archive), 0o700); err != nil {
		t.Fatalf("os.MkdirAll() error = %v", err)
	}
	if err := os.WriteFile(incomplete.Archive, []byte("incomplete"), 0o600); err != nil {
		t.Fatalf("os.WriteFile(incomplete archive) error = %v", err)
	}
	if err := os.WriteFile(incomplete.Manifest+".part", []byte("temporary marker"), 0o600); err != nil {
		t.Fatalf("os.WriteFile(part marker) error = %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "app", "unknown.txt"), []byte("unknown"), 0o600); err != nil {
		t.Fatalf("os.WriteFile(unknown) error = %v", err)
	}

	items, err := service.List(root, "app")
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("List() returned %d items, want 2: %#v", len(items), items)
	}
	if items[0].Result != newResult || !items[0].ChecksumValid {
		t.Fatalf("List()[0] = %#v, want valid newest result %#v", items[0], newResult)
	}
	if items[1].Result != oldResult || items[1].ChecksumValid {
		t.Fatalf("List()[1] = %#v, want damaged oldest result %#v", items[1], oldResult)
	}
	if items[0].SHA256 == "" || items[1].SHA256 != "" {
		t.Fatalf("List() SHA256 values = valid:%q damaged:%q, want valid digest and empty damaged digest", items[0].SHA256, items[1].SHA256)
	}
	if !items[0].Metadata.CreatedAt.After(items[1].Metadata.CreatedAt) {
		t.Fatalf("List() is not sorted by CreatedAt descending: %v then %v", items[0].Metadata.CreatedAt, items[1].Metadata.CreatedAt)
	}
}

func TestListWithEmptyDatabaseReturnsAllDatabasesNewestFirst(t *testing.T) {
	root := t.TempDir()
	oldAt := time.Date(2026, time.July, 14, 12, 30, 0, 0, time.UTC)
	newAt := oldAt.Add(24 * time.Hour)
	oldResult := finalizeFixture(t, root, "app", oldAt, "old dump")
	newResult := finalizeFixture(t, root, "other", newAt, "new dump")

	items, err := New().List(root, "")
	if err != nil {
		t.Fatalf("List(all databases) error = %v", err)
	}
	want := []Result{newResult, oldResult}
	if len(items) != len(want) {
		t.Fatalf("List(all databases) returned %d items, want %d: %#v", len(items), len(want), items)
	}
	for index := range want {
		if items[index].Result != want[index] || !items[index].ChecksumValid {
			t.Fatalf("List(all databases)[%d] = %#v, want valid result %#v", index, items[index], want[index])
		}
	}
}

func TestListRejectsUnsafeDatabase(t *testing.T) {
	items, err := New().List(t.TempDir(), "../outside")
	if err == nil {
		t.Fatalf("List() = %#v, nil; want unsafe-database error", items)
	}
}

func TestListContextHonorsCancellationAndRejectsNilContext(t *testing.T) {
	service := New()
	root := t.TempDir()
	finalizeFixture(t, root, "app", time.Date(2026, time.July, 15, 12, 30, 0, 0, time.UTC), "dump")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if items, err := service.ListContext(ctx, root, "app"); !errors.Is(err, context.Canceled) || items != nil {
		t.Fatalf("ListContext(canceled) = %#v, %v, want nil items and context.Canceled", items, err)
	}
	if items, err := service.ListContext(nil, root, "app"); err == nil || items != nil {
		t.Fatalf("ListContext(nil) = %#v, %v, want nil items and error", items, err)
	}
}

func TestListContextPropagatesCancellationDuringFinalArchiveVerification(t *testing.T) {
	service := New()
	root := t.TempDir()
	result := finalizeFixture(t, root, "app", time.Date(2026, time.July, 15, 12, 30, 0, 0, time.UTC), strings.Repeat("dump", 1024))
	ctx, cancel := context.WithCancel(context.Background())
	originalOpen := service.ops.openRead
	service.ops.openRead = func(path string) (io.ReadCloser, error) {
		file, err := originalOpen(path)
		if err != nil || path != result.Archive {
			return file, err
		}
		return &cancelAfterFirstReadCloser{source: file, cancel: cancel, maximum: 16}, nil
	}

	items, err := service.ListContext(ctx, root, "app")
	if !errors.Is(err, context.Canceled) || items != nil {
		t.Fatalf("ListContext(cancel during verify) = %#v, %v, want nil items and context.Canceled", items, err)
	}
}

func TestListSupportsSafeDatabaseNameContainingPart(t *testing.T) {
	root := t.TempDir()
	database := "sales.part"
	want := finalizeFixture(t, root, database, time.Date(2026, time.July, 15, 12, 30, 0, 0, time.UTC), "dump")

	items, err := New().List(root, database)
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	if len(items) != 1 || items[0].Result != want {
		t.Fatalf("List() = %#v, want archive %#v", items, want)
	}
}

func TestListSkipsMarkerRemovedBetweenWalkAndVerify(t *testing.T) {
	root := t.TempDir()
	result := finalizeFixture(t, root, "app", time.Date(2026, time.July, 15, 12, 30, 0, 0, time.UTC), "dump")
	service := New()
	originalLstat := service.ops.lstat
	manifestStats := 0
	service.ops.lstat = func(path string) (os.FileInfo, error) {
		info, err := originalLstat(path)
		if path == result.Manifest && err == nil {
			manifestStats++
			if manifestStats == 1 {
				if removeErr := os.Remove(path); removeErr != nil {
					return nil, removeErr
				}
			}
		}
		return info, err
	}

	items, err := service.List(root, "app")
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	if len(items) != 0 {
		t.Fatalf("List() = %#v, want marker-disappeared archive skipped", items)
	}
}

func TestPruneRemovesOnlyCompleteArchivesStrictlyBeforeBoundary(t *testing.T) {
	root := t.TempDir()
	service := New()
	boundary := time.Date(2026, time.July, 15, 12, 30, 0, 0, time.UTC)
	oldResult := finalizeFixture(t, root, "app", boundary.Add(-time.Second), "old dump")
	boundaryResult := finalizeFixture(t, root, "app", boundary, "boundary dump")
	newResult := finalizeFixture(t, root, "other", boundary.Add(time.Second), "new dump")
	incompleteResult := finalizeFixture(t, root, "app", boundary.Add(-time.Hour), "incomplete dump")
	if err := os.Remove(incompleteResult.Checksum); err != nil {
		t.Fatalf("os.Remove(incomplete checksum) error = %v", err)
	}

	unknownPath := filepath.Join(root, "unknown.data")
	partPath := filepath.Join(root, "unfinished.sql.gz.part")
	for path, contents := range map[string]string{unknownPath: "unknown", partPath: "part"} {
		if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
			t.Fatalf("os.WriteFile(%q) error = %v", path, err)
		}
	}

	outsideRoot := t.TempDir()
	outsideResult := finalizeFixture(t, outsideRoot, "outside", boundary.Add(-2*time.Hour), "outside dump")
	symlinkPath := filepath.Join(root, "linked-outside")
	if err := os.Symlink(outsideRoot, symlinkPath); err != nil {
		t.Skipf("os.Symlink() unavailable: %v", err)
	}

	removed, err := service.Prune(root, boundary)
	if err != nil {
		t.Fatalf("Prune() error = %v", err)
	}
	if !reflect.DeepEqual(removed, []Result{oldResult}) {
		t.Fatalf("Prune() removed = %#v, want only %#v", removed, []Result{oldResult})
	}
	for _, path := range []string{oldResult.Archive, oldResult.Checksum, oldResult.Manifest} {
		assertNotExist(t, path)
	}
	for _, result := range []Result{boundaryResult, newResult} {
		for _, path := range []string{result.Archive, result.Checksum, result.Manifest} {
			assertExists(t, path)
		}
	}
	for _, path := range []string{
		incompleteResult.Archive,
		incompleteResult.Manifest,
		unknownPath,
		partPath,
		symlinkPath,
		outsideResult.Archive,
		outsideResult.Checksum,
		outsideResult.Manifest,
	} {
		assertExists(t, path)
	}
}

func TestPruneSyncsDirectoryAfterRemovingArtifacts(t *testing.T) {
	root := t.TempDir()
	at := time.Date(2026, time.July, 15, 12, 30, 0, 0, time.UTC)
	result := finalizeFixture(t, root, "app", at, "dump")
	service := New()
	originalSyncDir := service.ops.syncDir
	synced := 0
	service.ops.syncDir = func(path string) error {
		if path == filepath.Dir(result.Archive) {
			synced++
		}
		return originalSyncDir(path)
	}

	if _, err := service.Prune(root, at.Add(time.Second)); err != nil {
		t.Fatalf("Prune() error = %v", err)
	}
	if synced == 0 {
		t.Fatal("Prune() did not sync the directory after removing artifacts")
	}
}

func TestPruneRetainsRacedReplacementWhenQuarantineRestoreConflicts(t *testing.T) {
	root := t.TempDir()
	at := time.Date(2026, time.July, 15, 12, 30, 0, 0, time.UTC)
	result := finalizeFixture(t, root, "app", at, "dump")
	service := New()
	originalLstat := service.ops.lstat
	originalLink := service.ops.link
	manifestStats := 0
	replaced := false
	quarantinePath := ""
	service.ops.lstat = func(path string) (os.FileInfo, error) {
		info, err := originalLstat(path)
		if path == result.Manifest && err == nil {
			manifestStats++
			if manifestStats == 2 {
				replacement := result.Manifest + ".external"
				if writeErr := os.WriteFile(replacement, []byte("first external replacement"), 0o600); writeErr != nil {
					return nil, writeErr
				}
				if renameErr := os.Rename(replacement, result.Manifest); renameErr != nil {
					return nil, renameErr
				}
				replaced = true
			}
		}
		return info, err
	}
	service.ops.link = func(existing, newPath string) error {
		if replaced && newPath == result.Manifest {
			quarantinePath = existing
			if err := os.WriteFile(newPath, []byte("second external replacement"), 0o600); err != nil {
				return err
			}
		}
		return originalLink(existing, newPath)
	}

	removed, err := service.Prune(root, at.Add(time.Second))
	if err == nil {
		t.Fatalf("Prune() removed = %#v, error = nil; want safe quarantine conflict", removed)
	}
	if !replaced {
		t.Fatal("test did not replace manifest after ownership check")
	}
	if quarantinePath == "" {
		t.Fatalf("Prune() error = %v, want quarantine restore attempt", err)
	}
	if !strings.Contains(err.Error(), quarantinePath) {
		t.Fatalf("Prune() error = %v, want quarantine path %q", err, quarantinePath)
	}
	if len(removed) != 0 {
		t.Fatalf("Prune() removed = %#v, want none after conflict", removed)
	}
	if got := string(readFile(t, result.Manifest)); got != "second external replacement" {
		t.Fatalf("manifest contents = %q, want second external replacement", got)
	}
	if got := string(readFile(t, quarantinePath)); got != "first external replacement" {
		t.Fatalf("quarantine contents = %q, want first external replacement", got)
	}
	assertExists(t, result.Archive)
	assertExists(t, result.Checksum)
}

func TestPruneDoesNotOverwriteOccupiedQuarantinePath(t *testing.T) {
	root := t.TempDir()
	at := time.Date(2026, time.July, 15, 12, 30, 0, 0, time.UTC)
	result := finalizeFixture(t, root, "app", at, "dump")
	manifestContents := readFile(t, result.Manifest)
	occupied := filepath.Join(filepath.Dir(result.Manifest), ".occupied.quarantine")
	if err := os.WriteFile(occupied, []byte("external quarantine occupant"), 0o600); err != nil {
		t.Fatalf("os.WriteFile(occupied quarantine) error = %v", err)
	}
	service := New()
	service.ops.newQuarantinePath = func(string, string) (string, error) {
		return occupied, nil
	}

	removed, err := service.Prune(root, at.Add(time.Second))
	if err == nil {
		t.Fatalf("Prune() removed = %#v, error = nil; want occupied-quarantine conflict", removed)
	}
	if len(removed) != 0 {
		t.Fatalf("Prune() removed = %#v, want none", removed)
	}
	if got := string(readFile(t, occupied)); got != "external quarantine occupant" {
		t.Fatalf("occupied quarantine contents = %q, want external occupant", got)
	}
	if got := readFile(t, result.Manifest); !bytes.Equal(got, manifestContents) {
		t.Fatal("Prune() changed manifest when quarantine path was occupied")
	}
	assertExists(t, result.Archive)
	assertExists(t, result.Checksum)
}

type failAfterReader struct {
	data []byte
	err  error
	done bool
}

type eofObservingReader struct {
	reader io.Reader
	eof    bool
}

type barrierReader struct {
	ready chan<- struct{}
	start <-chan struct{}
	data  io.Reader
	once  sync.Once
}

type failingWriteArchiveFile struct {
	archiveFile
	writeErr error
	closeErr error
}

type failingCloseReadCloser struct {
	io.ReadCloser
	closeErr error
}

type cancelAfterFirstReadCloser struct {
	source    io.ReadCloser
	cancel    context.CancelFunc
	maximum   int
	readCalls int
	bytesRead int
	eof       bool
	closed    bool
}

func (reader *cancelAfterFirstReadCloser) Read(buffer []byte) (int, error) {
	reader.readCalls++
	if len(buffer) > reader.maximum {
		buffer = buffer[:reader.maximum]
	}
	read, err := reader.source.Read(buffer)
	reader.bytesRead += read
	if errors.Is(err, io.EOF) {
		reader.eof = true
	}
	if reader.readCalls == 1 {
		reader.cancel()
	}
	return read, err
}

func (reader *cancelAfterFirstReadCloser) Close() error {
	reader.closed = true
	return reader.source.Close()
}

type deadlineAfterFirstReadCloser struct {
	source    io.ReadCloser
	done      <-chan struct{}
	maximum   int
	readCalls int
	bytesRead int
	eof       bool
	closed    bool
}

func (reader *deadlineAfterFirstReadCloser) Read(buffer []byte) (int, error) {
	reader.readCalls++
	if len(buffer) > reader.maximum {
		buffer = buffer[:reader.maximum]
	}
	read, err := reader.source.Read(buffer)
	reader.bytesRead += read
	if errors.Is(err, io.EOF) {
		reader.eof = true
	}
	if reader.readCalls == 1 {
		<-reader.done
	}
	return read, err
}

func (reader *deadlineAfterFirstReadCloser) Close() error {
	reader.closed = true
	return reader.source.Close()
}

func (file *failingCloseReadCloser) Close() error {
	return errors.Join(file.ReadCloser.Close(), file.closeErr)
}

func (file *failingWriteArchiveFile) Write([]byte) (int, error) {
	return 0, file.writeErr
}

func (file *failingWriteArchiveFile) Close() error {
	return errors.Join(file.archiveFile.Close(), file.closeErr)
}

func (r *barrierReader) Read(p []byte) (int, error) {
	r.once.Do(func() {
		r.ready <- struct{}{}
		<-r.start
	})
	return r.data.Read(p)
}

func (r *failAfterReader) Read(p []byte) (int, error) {
	if !r.done {
		r.done = true
		return copy(p, r.data), nil
	}
	return 0, r.err
}

func (r *eofObservingReader) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p)
	if errors.Is(err, io.EOF) {
		r.eof = true
	}
	return n, err
}

func finalizeFixture(t *testing.T, root, database string, at time.Time, dump string) Result {
	t.Helper()
	result, err := New().Finalize(root, database, strings.NewReader(dump), Manifest{}, at)
	if err != nil {
		t.Fatalf("Finalize() error = %v", err)
	}
	return result
}

func manifestWithEncodedSize(t *testing.T, database string, at time.Time, size int) Manifest {
	t.Helper()
	manifest := Manifest{
		FormatVersion: 1,
		Database:      database,
		CreatedAt:     at.UTC(),
	}
	contents, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatalf("json.MarshalIndent(base manifest) error = %v", err)
	}
	gtidBytes := size - len(contents) - 1
	if gtidBytes < 0 {
		t.Fatalf("manifest target size %d is smaller than encoded base size %d", size, len(contents)+1)
	}
	manifest.GTIDExecuted = strings.Repeat("g", gtidBytes)
	contents, err = json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatalf("json.MarshalIndent(sized manifest) error = %v", err)
	}
	if got := len(contents) + 1; got != size {
		t.Fatalf("encoded manifest size = %d, want %d", got, size)
	}
	return manifest
}

func resultFor(root, database string, at time.Time) Result {
	if canonical, err := filepath.EvalSymlinks(root); err == nil {
		root = canonical
	}
	archivePath := Path(root, database, at)
	return Result{
		Archive:  archivePath,
		Checksum: archivePath + ".sha256",
		Manifest: strings.TrimSuffix(archivePath, ".sql.gz") + ".manifest.json",
	}
}

func canonicalRootForTest(t *testing.T, root string) string {
	t.Helper()
	canonical, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatalf("filepath.EvalSymlinks(%q) error = %v", root, err)
	}
	return canonical
}

func readGzipFile(t *testing.T, path string) []byte {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatalf("os.Open(%q) error = %v", path, err)
	}
	defer func() {
		if err := file.Close(); err != nil {
			t.Errorf("Close(%q) error = %v", path, err)
		}
	}()
	reader, err := gzip.NewReader(file)
	if err != nil {
		t.Fatalf("gzip.NewReader(%q) error = %v", path, err)
	}
	defer func() {
		if err := reader.Close(); err != nil {
			t.Errorf("gzip.Close(%q) error = %v", path, err)
		}
	}()
	contents, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("io.ReadAll(gzip %q) error = %v", path, err)
	}
	return contents
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("os.ReadFile(%q) error = %v", path, err)
	}
	return contents
}

func readManifestFixture(t *testing.T, path string) Manifest {
	t.Helper()
	var manifest Manifest
	if err := json.Unmarshal(readFile(t, path), &manifest); err != nil {
		t.Fatalf("json.Unmarshal(%q) error = %v", path, err)
	}
	return manifest
}

func writeManifest(t *testing.T, path string, manifest Manifest) {
	t.Helper()
	contents, err := json.Marshal(manifest)
	if err != nil {
		t.Fatalf("json.Marshal(manifest) error = %v", err)
	}
	if err := os.WriteFile(path, contents, 0o600); err != nil {
		t.Fatalf("os.WriteFile(%q) error = %v", path, err)
	}
}

func rewriteChecksum(t *testing.T, result Result) {
	t.Helper()
	sum := sha256.Sum256(readFile(t, result.Archive))
	contents := fmt.Sprintf("%x  %s\n", sum, filepath.Base(result.Archive))
	if err := os.WriteFile(result.Checksum, []byte(contents), 0o600); err != nil {
		t.Fatalf("os.WriteFile(%q) error = %v", result.Checksum, err)
	}
}

func assertMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("os.Stat(%q) error = %v", path, err)
	}
	if got := info.Mode().Perm(); got != want {
		t.Fatalf("mode(%q) = %04o, want %04o", path, got, want)
	}
}

func assertExists(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("os.Lstat(%q) error = %v, want path to exist", path, err)
	}
}

func assertNotExist(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("os.Lstat(%q) error = %v, want not exist", path, err)
	}
}
