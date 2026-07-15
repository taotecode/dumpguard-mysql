package archive

import (
	"bytes"
	"compress/gzip"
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

	wantArchive := Path(root, "app", at)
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
	manifest.FormatVersion = 1
	manifest.Database = "app"
	manifest.CreatedAt = at
	if !reflect.DeepEqual(item.Metadata, manifest) {
		t.Fatalf("Verify().Metadata = %#v, want %#v", item.Metadata, manifest)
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

	_, err = New().Verify(result.Archive)
	if !errors.Is(err, ErrChecksumMismatch) {
		t.Fatalf("Verify() error = %v, want ErrChecksumMismatch", err)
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
	if !items[0].Metadata.CreatedAt.After(items[1].Metadata.CreatedAt) {
		t.Fatalf("List() is not sorted by CreatedAt descending: %v then %v", items[0].Metadata.CreatedAt, items[1].Metadata.CreatedAt)
	}
}

func TestListRejectsUnsafeDatabase(t *testing.T) {
	items, err := New().List(t.TempDir(), "../outside")
	if err == nil {
		t.Fatalf("List() = %#v, nil; want unsafe-database error", items)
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

type failAfterReader struct {
	data []byte
	err  error
	done bool
}

type barrierReader struct {
	ready chan<- struct{}
	start <-chan struct{}
	data  io.Reader
	once  sync.Once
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

func finalizeFixture(t *testing.T, root, database string, at time.Time, dump string) Result {
	t.Helper()
	result, err := New().Finalize(root, database, strings.NewReader(dump), Manifest{}, at)
	if err != nil {
		t.Fatalf("Finalize() error = %v", err)
	}
	return result
}

func resultFor(root, database string, at time.Time) Result {
	archivePath := Path(root, database, at)
	return Result{
		Archive:  archivePath,
		Checksum: archivePath + ".sha256",
		Manifest: strings.TrimSuffix(archivePath, ".sql.gz") + ".manifest.json",
	}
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
