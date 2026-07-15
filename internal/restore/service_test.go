package restore

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/taotecode/dumpguard-mysql/internal/archive"
	"github.com/taotecode/dumpguard-mysql/internal/backup"
	"github.com/taotecode/dumpguard-mysql/internal/lock"
	"github.com/taotecode/dumpguard-mysql/internal/mysql"
	"github.com/taotecode/dumpguard-mysql/internal/runner"
	"github.com/taotecode/dumpguard-mysql/internal/testutil"
)

var restoreTestAt = time.Date(2026, time.July, 15, 9, 10, 11, 0, time.FixedZone("CST", 8*60*60))

const restoreTestSQL = "CREATE TABLE widgets (id bigint primary key);\nINSERT INTO widgets VALUES (1);\n"

type fakePreBackupper struct {
	calls  []backup.Request
	result backup.Result
	err    error
	hook   func(context.Context, backup.Request) (backup.Result, error)
}

func (fake *fakePreBackupper) Backup(ctx context.Context, request backup.Request) (backup.Result, error) {
	fake.calls = append(fake.calls, request)
	if fake.hook != nil {
		return fake.hook(ctx, request)
	}
	return fake.result, fake.err
}

type restoreObservation struct {
	stdin          string
	sqlFile        string
	sqlMode        os.FileMode
	tempDirectory  string
	tempMode       os.FileMode
	artifactModes  map[string]os.FileMode
	directoryModes map[string]os.FileMode
	createCommands []runner.Command
	importCommands []runner.Command
	verifyCommands []runner.Command
}

func TestNewServiceSuppliesProductionDependencies(t *testing.T) {
	service := NewService(nil, nil)

	if service == nil || service.Runner == nil || service.Client == nil || service.Archives == nil || service.PreBackupper == nil || service.Locker == nil {
		t.Fatalf("NewService(nil, nil) = %#v, want complete production dependencies", service)
	}
	if service.Client.Runner != service.Runner {
		t.Fatal("NewService() MySQL client and restore service use different runners")
	}
	if service.defaultLockRootErr != nil {
		t.Fatalf("NewService() default lock root error = %v", service.defaultLockRootErr)
	}
	if service.LockRoot == "" || !filepath.IsAbs(service.LockRoot) {
		t.Fatalf("NewService() LockRoot = %q, want non-empty absolute default", service.LockRoot)
	}
}

func TestDefaultRestoreLockRootIgnoresTMPDIR(t *testing.T) {
	firstTemp := t.TempDir()
	secondTemp := t.TempDir()
	t.Setenv("TMPDIR", firstTemp)
	first := NewService(&testutil.FakeRunner{}, archive.New())
	t.Setenv("TMPDIR", secondTemp)
	second := NewService(&testutil.FakeRunner{}, archive.New())

	if first.LockRoot != second.LockRoot {
		t.Fatalf("default restore lock roots changed with TMPDIR: %q != %q", first.LockRoot, second.LockRoot)
	}
	for _, tempRoot := range []string{firstTemp, secondTemp} {
		if strings.HasPrefix(first.LockRoot, tempRoot+string(filepath.Separator)) || first.LockRoot == tempRoot {
			t.Fatalf("default restore lock root %q depends on TMPDIR %q", first.LockRoot, tempRoot)
		}
	}
}

func TestRestoreReportsDefaultLockRootResolutionFailureBeforeAcquiring(t *testing.T) {
	cacheErr := errors.New("injected user cache directory failure")
	locker := &restoreRecordingLocker{err: lock.ErrLocked}
	service := newRestoreTestService(t, &testutil.FakeRunner{}, archive.New())
	service.Locker = locker
	service.LockRoot = ""
	service.defaultLockRootErr = cacheErr

	_, err := service.Restore(context.Background(), Request{
		Archive:  filepath.Join(t.TempDir(), "missing.sql.gz"),
		Database: restoreDatabase(),
		At:       restoreTestAt,
	})
	if !errors.Is(err, cacheErr) || !strings.Contains(err.Error(), "user cache") {
		t.Fatalf("Restore() error = %v, want diagnostic user-cache error", err)
	}
	if len(locker.paths) != 0 {
		t.Fatalf("Restore() lock paths = %#v, want none after default-root failure", locker.paths)
	}
}

func TestRestoreLockPathUsesNormalizedTargetWithoutSensitiveValues(t *testing.T) {
	lockRoot := t.TempDir()
	canonicalLockRoot, err := filepath.EvalSymlinks(lockRoot)
	if err != nil {
		t.Fatalf("filepath.EvalSymlinks(lock root) error = %v", err)
	}
	locker := &restoreRecordingLocker{err: lock.ErrLocked}
	archivePath := filepath.Join(t.TempDir(), "missing.sql.gz")
	tests := []struct {
		database   mysql.Database
		credential string
	}{
		{database: mysql.Database{Host: "", Port: 0, User: "first-user", Name: "app"}, credential: "/secret/first.cnf"},
		{database: mysql.Database{Host: " LOCALHOST. ", Port: 3306, User: "second-user", Name: "app"}, credential: "/secret/second.cnf"},
		{database: mysql.Database{Host: "localhost", Port: 3307, User: "first-user", Name: "app"}, credential: "/secret/third.cnf"},
		{database: mysql.Database{Host: "localhost", Port: 3306, User: "first-user", Name: "other"}, credential: "/secret/fourth.cnf"},
		{database: mysql.Database{Host: "../../escape\n", Port: 3306, User: "path-user", Name: "app"}, credential: "/secret/path.cnf"},
		{database: mysql.Database{Host: "127.0.0.1", Port: 3306, User: "ipv4-user", Name: "app"}, credential: "/secret/ipv4.cnf"},
		{database: mysql.Database{Host: "[::1]", Port: 3306, User: "ipv6-user", Name: "app"}, credential: "/secret/ipv6.cnf"},
	}

	for _, test := range tests {
		fakeRunner := &testutil.FakeRunner{}
		service := isolateRestoreTestService(t, NewService(fakeRunner, archive.New()))
		service.Locker = locker
		service.LockRoot = lockRoot
		service.TempRoot = t.TempDir()
		service.Client.CredentialFile = test.credential

		_, err := service.Restore(context.Background(), Request{
			Archive:  archivePath,
			Database: test.database,
			At:       restoreTestAt,
		})
		if !errors.Is(err, lock.ErrLocked) {
			t.Fatalf("Restore(%#v) error = %v, want lock.ErrLocked", test.database, err)
		}
		if len(fakeRunner.Calls) != 0 {
			t.Fatalf("Restore(%#v) runner calls = %#v, want none", test.database, fakeRunner.Calls)
		}
	}

	if got, want := len(locker.paths), len(tests); got != want {
		t.Fatalf("restore lock paths = %d, want %d", got, want)
	}
	if locker.paths[0] != locker.paths[1] {
		t.Fatalf("default and explicit localhost lock paths differ: %q != %q", locker.paths[0], locker.paths[1])
	}
	if locker.paths[0] == locker.paths[2] || locker.paths[0] == locker.paths[3] || locker.paths[0] == locker.paths[4] {
		t.Fatalf("distinct restore targets reused lock path: %#v", locker.paths)
	}
	if locker.paths[0] != locker.paths[5] || locker.paths[0] != locker.paths[6] {
		t.Fatalf("loopback restore targets use different lock paths: %#v", locker.paths)
	}
	for _, path := range locker.paths {
		if filepath.Dir(path) != canonicalLockRoot {
			t.Fatalf("restore lock path %q escaped canonical root %q", path, canonicalLockRoot)
		}
		base := strings.TrimSuffix(filepath.Base(path), ".lock")
		if len(base) != 64 || len(base) == len(filepath.Base(path)) || strings.Trim(base, "0123456789abcdef") != "" {
			t.Fatalf("restore lock basename = %q, want 64 lowercase hex characters plus .lock", filepath.Base(path))
		}
		for _, sensitive := range []string{"localhost", "app", "other", "first-user", "second-user", "secret", "escape"} {
			if strings.Contains(strings.ToLower(path), sensitive) {
				t.Fatalf("restore lock path %q leaked %q", path, sensitive)
			}
		}
	}
}

func TestRestoreLockContendsAcrossServicesUntilCleanupAndSeparatesTargets(t *testing.T) {
	archives, archived := seedRestoreArchive(t, restoreTestSQL)
	firstRunner, _ := successfulRestoreRunner(t, restoreTestSQL, 1)
	first := NewService(firstRunner, archives)
	sharedLockRoot := filepath.Join(t.TempDir(), "restore-locks")
	first.LockRoot = sharedLockRoot
	first.TempRoot = t.TempDir()
	database := restoreDatabase()
	database.Host = strings.ToUpper(strings.ReplaceAll(t.Name(), "/", "-")) + ".EXAMPLE.TEST"
	database.User = "first-user"
	cleanupStarted := make(chan struct{})
	allowCleanup := make(chan struct{})
	var cleanupOnce sync.Once
	originalRemoveAll := first.ops.removeAll
	first.ops.removeAll = func(path string) error {
		cleanupOnce.Do(func() { close(cleanupStarted) })
		<-allowCleanup
		return originalRemoveAll(path)
	}
	var releaseCleanup sync.Once
	release := func() { releaseCleanup.Do(func() { close(allowCleanup) }) }
	defer release()
	firstDone := make(chan error, 1)
	go func() {
		_, err := first.Restore(context.Background(), Request{
			Archive:  archived.Archive,
			Database: database,
			At:       restoreTestAt,
		})
		firstDone <- err
	}()

	select {
	case <-cleanupStarted:
	case err := <-firstDone:
		t.Fatalf("first Restore() returned before cleanup barrier: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("first Restore() did not reach cleanup barrier")
	}

	secondRunner := &testutil.FakeRunner{}
	second := NewService(secondRunner, archive.New())
	second.LockRoot = sharedLockRoot
	second.TempRoot = t.TempDir()
	secondDatabase := database
	secondDatabase.Host = strings.ToLower(database.Host) + "."
	secondDatabase.User = "different-user"
	secondDone := make(chan error, 1)
	go func() {
		_, err := second.Restore(context.Background(), Request{
			Archive:  filepath.Join(t.TempDir(), "missing.sql.gz"),
			Database: secondDatabase,
			At:       restoreTestAt,
		})
		secondDone <- err
	}()
	select {
	case err := <-secondDone:
		if !errors.Is(err, lock.ErrLocked) {
			t.Fatalf("second Restore() error = %v, want lock.ErrLocked before archive verification", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("second Restore() blocked instead of returning lock.ErrLocked")
	}
	if len(secondRunner.Calls) != 0 {
		t.Fatalf("second Restore() runner calls = %#v, want none", secondRunner.Calls)
	}

	otherRunner, _ := successfulRestoreRunner(t, restoreTestSQL, 2)
	other := NewService(otherRunner, archives)
	other.LockRoot = sharedLockRoot
	other.TempRoot = t.TempDir()
	otherDatabase := database
	otherDatabase.Host = "different-target.example.test"
	if _, err := other.Restore(context.Background(), Request{
		Archive:  archived.Archive,
		Database: otherDatabase,
		At:       restoreTestAt,
	}); err != nil {
		t.Fatalf("different-target Restore() error = %v, want no contention", err)
	}

	release()
	select {
	case err := <-firstDone:
		if err != nil {
			t.Fatalf("first Restore() error = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("first Restore() did not finish after cleanup release")
	}
}

func TestRestoreJoinsLockReleaseErrorWithPrimaryFailure(t *testing.T) {
	releaseErr := errors.New("injected restore lock release failure")
	handle := &restoreRecordingHandle{releaseErr: releaseErr}
	locker := &restoreRecordingLocker{handle: handle}
	service := isolateRestoreTestService(t, NewService(&testutil.FakeRunner{}, archive.New()))
	service.Locker = locker
	service.LockRoot = t.TempDir()
	service.TempRoot = t.TempDir()

	_, err := service.Restore(context.Background(), Request{
		Archive:  filepath.Join(t.TempDir(), "missing.sql.gz"),
		Database: restoreDatabase(),
		At:       restoreTestAt,
	})
	if !errors.Is(err, archive.ErrIncomplete) || !errors.Is(err, releaseErr) {
		t.Fatalf("Restore() error = %v, want archive and lock release errors", err)
	}
	if handle.releaseCount != 1 {
		t.Fatalf("restore lock Release() count = %d, want 1", handle.releaseCount)
	}
}

func TestRestoreVerifiesArchiveBeforePreBackupOrMySQL(t *testing.T) {
	tests := []struct {
		name   string
		tamper func(t *testing.T, result archive.Result)
		wantIs error
	}{
		{
			name: "checksum mismatch",
			tamper: func(t *testing.T, result archive.Result) {
				t.Helper()
				file, err := os.OpenFile(result.Archive, os.O_APPEND|os.O_WRONLY, 0)
				if err != nil {
					t.Fatalf("os.OpenFile() error = %v", err)
				}
				if _, err := file.WriteString("tampered"); err != nil {
					t.Fatalf("WriteString() error = %v", err)
				}
				if err := file.Close(); err != nil {
					t.Fatalf("Close() error = %v", err)
				}
			},
			wantIs: archive.ErrChecksumMismatch,
		},
		{
			name: "invalid manifest",
			tamper: func(t *testing.T, result archive.Result) {
				t.Helper()
				if err := os.WriteFile(result.Manifest, []byte("{not-json\n"), 0o600); err != nil {
					t.Fatalf("os.WriteFile() error = %v", err)
				}
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			archives, result := seedRestoreArchive(t, restoreTestSQL)
			test.tamper(t, result)
			fakeRunner := &testutil.FakeRunner{}
			preBackup := &fakePreBackupper{}
			service := isolateRestoreTestService(t, NewService(fakeRunner, archives))
			service.PreBackupper = preBackup

			_, err := service.Restore(context.Background(), Request{
				Archive:         result.Archive,
				Database:        restoreDatabase(),
				CreatePreBackup: true,
				PreBackupRoot:   t.TempDir(),
				At:              restoreTestAt,
			})
			if err == nil {
				t.Fatal("Restore() error = nil, want archive verification failure")
			}
			if test.wantIs != nil && !errors.Is(err, test.wantIs) {
				t.Fatalf("Restore() error = %v, want errors.Is(%v)", err, test.wantIs)
			}
			if len(preBackup.calls) != 0 {
				t.Fatalf("Restore() pre-backup calls = %#v, want none", preBackup.calls)
			}
			if len(fakeRunner.Calls) != 0 {
				t.Fatalf("Restore() runner calls = %#v, want none", fakeRunner.Calls)
			}
		})
	}
}

func TestRestoreRejectsArchiveForAnotherDatabaseBeforePreBackupOrMySQL(t *testing.T) {
	archives, archived := seedRestoreArchiveForDatabase(t, "source", restoreTestSQL)
	fakeRunner, _ := successfulRestoreRunner(t, restoreTestSQL, 1)
	preBackup := &fakePreBackupper{}
	service := isolateRestoreTestService(t, NewService(fakeRunner, archives))
	service.PreBackupper = preBackup
	service.TempRoot = t.TempDir()

	_, err := service.Restore(context.Background(), Request{
		Archive:         archived.Archive,
		Database:        restoreDatabase(),
		CreatePreBackup: true,
		PreBackupRoot:   t.TempDir(),
		At:              restoreTestAt,
	})
	if err == nil || !strings.Contains(err.Error(), "does not match target") {
		t.Fatalf("Restore() error = %v, want archive/target mismatch", err)
	}
	var failure *Failure
	if !errors.As(err, &failure) || failure.Stage != "validate archive target" || failure.SQLFile != "" {
		t.Fatalf("Restore() failure = %#v, want target-validation stage without SQL path", failure)
	}
	if len(preBackup.calls) != 0 {
		t.Fatalf("Restore() pre-backup calls = %#v, want none", preBackup.calls)
	}
	if len(fakeRunner.Calls) != 0 {
		t.Fatalf("Restore() runner calls = %#v, want none", fakeRunner.Calls)
	}
}

func TestRestorePreBackupFailureStopsBeforeMySQLAndPreservesErrorChain(t *testing.T) {
	archives, archived := seedRestoreArchive(t, restoreTestSQL)
	credential := "/secure/pre-backup-secret.cnf"
	cause := errors.New("backup failed with " + credential)
	partial := archive.Item{Metadata: archive.Manifest{Database: "app"}}
	preBackup := &fakePreBackupper{
		result: backup.Result{Items: []archive.Item{partial}},
		err:    cause,
	}
	fakeRunner := &testutil.FakeRunner{}
	service := isolateRestoreTestService(t, NewService(fakeRunner, archives))
	service.Client.CredentialFile = credential
	service.PreBackupper = preBackup

	result, err := service.Restore(context.Background(), Request{
		Archive:         archived.Archive,
		Database:        restoreDatabase(),
		CreatePreBackup: true,
		PreBackupRoot:   t.TempDir(),
		At:              restoreTestAt,
	})
	if !errors.Is(err, ErrPreRestoreBackup) || !errors.Is(err, cause) {
		t.Fatalf("Restore() error = %v, want ErrPreRestoreBackup and cause", err)
	}
	var failure *Failure
	if !errors.As(err, &failure) {
		t.Fatalf("Restore() error type = %T, want *Failure", err)
	}
	if failure.Stage != "create pre-restore backup" || failure.SQLFile != "" {
		t.Fatalf("Restore() failure = %#v, want pre-backup stage without SQL path", failure)
	}
	if strings.Contains(err.Error(), credential) {
		t.Fatalf("Restore() error leaked credential: %v", err)
	}
	if got, want := result.PreBackup, []archive.Item{partial}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Restore() pre-backup result = %#v, want %#v", got, want)
	}
	if result.SQLFile != "" {
		t.Fatalf("Restore() result SQLFile = %q, want empty", result.SQLFile)
	}
	if len(preBackup.calls) != 1 {
		t.Fatalf("Restore() pre-backup calls = %d, want 1", len(preBackup.calls))
	}
	if len(fakeRunner.Calls) != 0 {
		t.Fatalf("Restore() runner calls = %#v, want none", fakeRunner.Calls)
	}
}

func TestRestoreCreatesExactlyOnePreBackupWithTargetRequest(t *testing.T) {
	archives, archived := seedRestoreArchive(t, restoreTestSQL)
	fakeRunner, observation := successfulRestoreRunner(t, restoreTestSQL, 7)
	preItem := archive.Item{Metadata: archive.Manifest{Database: "app"}, ChecksumValid: true}
	preBackup := &fakePreBackupper{result: backup.Result{Items: []archive.Item{preItem}}}
	service := isolateRestoreTestService(t, NewService(fakeRunner, archives))
	service.PreBackupper = preBackup
	service.TempRoot = t.TempDir()
	database := restoreDatabase()
	root := t.TempDir()

	result, err := service.Restore(context.Background(), Request{
		Archive:         archived.Archive,
		Database:        database,
		CreatePreBackup: true,
		PreBackupRoot:   root,
		At:              restoreTestAt,
	})
	if err != nil {
		t.Fatalf("Restore() error = %v", err)
	}
	if len(preBackup.calls) != 1 {
		t.Fatalf("Restore() pre-backup calls = %d, want 1", len(preBackup.calls))
	}
	wantRequest := backup.Request{Root: root, Connection: database, At: restoreTestAt}
	if !reflect.DeepEqual(preBackup.calls[0], wantRequest) {
		t.Fatalf("pre-backup request = %#v, want %#v", preBackup.calls[0], wantRequest)
	}
	if got, want := result.PreBackup, []archive.Item{preItem}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Restore() pre-backup result = %#v, want %#v", got, want)
	}
	assertSuccessfulRestoreResult(t, result, 7)
	assertSuccessfulRunnerStages(t, observation)
}

func TestRestoreReverifiesArchiveAfterPreBackupBeforeMySQL(t *testing.T) {
	archives, archived := seedRestoreArchive(t, restoreTestSQL)
	fakeRunner := &testutil.FakeRunner{}
	preBackup := &fakePreBackupper{
		hook: func(context.Context, backup.Request) (backup.Result, error) {
			rewriteGzip(t, archived.Archive, "DROP TABLE widgets;\n")
			return backup.Result{}, nil
		},
	}
	service := isolateRestoreTestService(t, NewService(fakeRunner, archives))
	service.PreBackupper = preBackup
	service.TempRoot = t.TempDir()

	_, err := service.Restore(context.Background(), Request{
		Archive:         archived.Archive,
		Database:        restoreDatabase(),
		CreatePreBackup: true,
		PreBackupRoot:   t.TempDir(),
		At:              restoreTestAt,
	})
	if !errors.Is(err, archive.ErrChecksumMismatch) {
		t.Fatalf("Restore() error = %v, want checksum mismatch after pre-backup mutation", err)
	}
	var failure *Failure
	if !errors.As(err, &failure) || failure.Stage != "reverify archive" || failure.SQLFile != "" {
		t.Fatalf("Restore() failure = %#v, want reverify stage without SQL path", failure)
	}
	if len(preBackup.calls) != 1 {
		t.Fatalf("Restore() pre-backup calls = %d, want 1", len(preBackup.calls))
	}
	if len(fakeRunner.Calls) != 0 {
		t.Fatalf("Restore() runner calls = %#v, want none", fakeRunner.Calls)
	}
}

func TestRestoreRejectsArchiveABABetweenReverifyAndOpen(t *testing.T) {
	archives, archived := seedRestoreArchive(t, restoreTestSQL)
	malicious := filepath.Join(t.TempDir(), filepath.Base(archived.Archive))
	rewriteGzip(t, malicious, "DROP DATABASE app;\n")
	trustedBackup := archived.Archive + ".trusted"
	fakeRunner := &testutil.FakeRunner{}
	service := isolateRestoreTestService(t, NewService(fakeRunner, archives))
	service.TempRoot = t.TempDir()
	originalLstat := service.ops.lstat
	lstatSwapped := false
	service.ops.lstat = func(path string) (os.FileInfo, error) {
		if path != archived.Archive || lstatSwapped {
			return originalLstat(path)
		}
		lstatSwapped = true
		if err := os.Rename(archived.Archive, trustedBackup); err != nil {
			return nil, err
		}
		if err := os.Rename(malicious, archived.Archive); err != nil {
			return nil, err
		}
		maliciousIdentity, err := os.Lstat(archived.Archive)
		if err != nil {
			return nil, err
		}
		if err := os.Rename(archived.Archive, malicious); err != nil {
			return nil, err
		}
		if err := os.Rename(trustedBackup, archived.Archive); err != nil {
			return nil, err
		}
		return maliciousIdentity, nil
	}
	service.ops.openRead = func(path string) (statReadCloser, error) {
		if err := os.Rename(path, trustedBackup); err != nil {
			return nil, err
		}
		if err := os.Rename(malicious, path); err != nil {
			return nil, err
		}
		return os.Open(path)
	}

	_, err := service.Restore(context.Background(), Request{
		Archive:  archived.Archive,
		Database: restoreDatabase(),
		At:       restoreTestAt,
	})
	if !errors.Is(err, archive.ErrChecksumMismatch) {
		t.Fatalf("Restore() error = %v, want private snapshot checksum mismatch", err)
	}
	var failure *Failure
	if !errors.As(err, &failure) || failure.Stage != "verify private archive snapshot" || failure.SQLFile != "" {
		t.Fatalf("Restore() failure = %#v, want private-snapshot verification without SQL path", failure)
	}
	if len(fakeRunner.Calls) != 0 {
		t.Fatalf("Restore() runner calls = %#v, want none", fakeRunner.Calls)
	}
}

func TestRestoreRejectsSameInodeArchiveGrowthAtPinnedSize(t *testing.T) {
	archives, archived := seedRestoreArchive(t, restoreTestSQL)
	originalIdentity, err := os.Lstat(archived.Archive)
	if err != nil {
		t.Fatalf("os.Lstat(archive) error = %v", err)
	}
	fakeRunner := &testutil.FakeRunner{}
	service := isolateRestoreTestService(t, NewService(fakeRunner, archives))
	service.TempRoot = t.TempDir()
	var source *observedStatReadCloser
	service.ops.openRead = func(path string) (statReadCloser, error) {
		file, openErr := os.Open(path)
		if openErr != nil {
			return nil, openErr
		}
		appender, openErr := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
		if openErr != nil {
			return nil, errors.Join(openErr, file.Close())
		}
		_, writeErr := appender.Write(bytes.Repeat([]byte{'x'}, 128))
		closeErr := appender.Close()
		if err := errors.Join(writeErr, closeErr); err != nil {
			return nil, errors.Join(err, file.Close())
		}
		source = &observedStatReadCloser{file: file}
		return source, nil
	}

	_, err = service.Restore(context.Background(), Request{
		Archive:  archived.Archive,
		Database: restoreDatabase(),
		At:       restoreTestAt,
	})
	if err == nil || !strings.Contains(err.Error(), "size changed") {
		t.Fatalf("Restore() error = %v, want private snapshot size change", err)
	}
	var failure *Failure
	if !errors.As(err, &failure) || failure.Stage != "create private archive snapshot" || failure.SQLFile != "" {
		t.Fatalf("Restore() failure = %#v, want private-snapshot stage without SQL path", failure)
	}
	if source == nil {
		t.Fatal("Restore() did not open archive snapshot source")
	}
	if got, want := source.bytesRead, originalIdentity.Size()+1; got != want {
		t.Fatalf("Restore() archive bytes read = %d, want pinned size plus one (%d)", got, want)
	}
	if source.eof {
		t.Fatal("Restore() exhausted the archive after same-inode growth")
	}
	if len(fakeRunner.Calls) != 0 {
		t.Fatalf("Restore() runner calls = %#v, want none", fakeRunner.Calls)
	}
}

func TestRestoreCleansTemporaryDirectoryAfterSnapshotENOSPC(t *testing.T) {
	archives, archived := seedRestoreArchive(t, restoreTestSQL)
	fakeRunner := &testutil.FakeRunner{}
	service := isolateRestoreTestService(t, NewService(fakeRunner, archives))
	tempRoot := t.TempDir()
	service.TempRoot = tempRoot
	originalCreateFile := service.ops.createFile
	service.ops.createFile = func(path string) (syncedFile, error) {
		file, err := originalCreateFile(path)
		if err != nil {
			return nil, err
		}
		return &writeErrorSyncedFile{syncedFile: file, writeErr: syscall.ENOSPC}, nil
	}

	_, err := service.Restore(context.Background(), Request{
		Archive:  archived.Archive,
		Database: restoreDatabase(),
		At:       restoreTestAt,
	})
	if !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("Restore() error = %v, want ENOSPC", err)
	}
	var failure *Failure
	if !errors.As(err, &failure) || failure.Stage != "create private archive snapshot" || failure.SQLFile != "" {
		t.Fatalf("Restore() failure = %#v, want snapshot stage without SQL path", failure)
	}
	assertDirectoryEmpty(t, tempRoot)
	if len(fakeRunner.Calls) != 0 {
		t.Fatalf("Restore() runner calls = %#v, want none", fakeRunner.Calls)
	}
}

func TestRestoreCleansTemporaryDirectoryAfterSnapshotCancellation(t *testing.T) {
	archives, archived := seedRestoreArchive(t, strings.Repeat(restoreTestSQL, 256))
	fakeRunner := &testutil.FakeRunner{}
	service := isolateRestoreTestService(t, NewService(fakeRunner, archives))
	tempRoot := t.TempDir()
	service.TempRoot = tempRoot
	ctx, cancel := context.WithCancel(context.Background())
	var source *cancelAfterFirstRestoreReadCloser
	service.ops.openRead = func(path string) (statReadCloser, error) {
		file, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		source = &cancelAfterFirstRestoreReadCloser{source: file, cancel: cancel, maximum: 16}
		return &cancelAfterFirstStatReadCloser{cancelAfterFirstRestoreReadCloser: source, file: file}, nil
	}

	_, err := service.Restore(ctx, Request{
		Archive:  archived.Archive,
		Database: restoreDatabase(),
		At:       restoreTestAt,
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Restore() error = %v, want context.Canceled", err)
	}
	if source == nil || source.readCalls != 1 || source.eof || !source.closed {
		t.Fatalf("Restore() snapshot source = %#v, want one read, no EOF, and close", source)
	}
	assertDirectoryEmpty(t, tempRoot)
	if len(fakeRunner.Calls) != 0 {
		t.Fatalf("Restore() runner calls = %#v, want none", fakeRunner.Calls)
	}
}

func TestRestoreSnapshotFailureJoinsCleanupError(t *testing.T) {
	archives, archived := seedRestoreArchive(t, restoreTestSQL)
	service := isolateRestoreTestService(t, NewService(&testutil.FakeRunner{}, archives))
	service.TempRoot = t.TempDir()
	originalCreateFile := service.ops.createFile
	service.ops.createFile = func(path string) (syncedFile, error) {
		file, err := originalCreateFile(path)
		if err != nil {
			return nil, err
		}
		return &writeErrorSyncedFile{syncedFile: file, writeErr: syscall.ENOSPC}, nil
	}
	cleanupErr := errors.New("injected snapshot cleanup failure")
	service.ops.removeAll = func(string) error { return cleanupErr }

	_, err := service.Restore(context.Background(), Request{
		Archive:  archived.Archive,
		Database: restoreDatabase(),
		At:       restoreTestAt,
	})
	if !errors.Is(err, syscall.ENOSPC) || !errors.Is(err, cleanupErr) {
		t.Fatalf("Restore() error = %v, want ENOSPC and cleanup error", err)
	}
}

func TestRestoreRejectsCompleteDifferentTripletAfterInitialVerification(t *testing.T) {
	archives, trusted := seedRestoreArchiveWithMetadata(t, restoreTestSQL, "8.0.42")
	_, malicious := seedRestoreArchiveWithMetadata(t, "DROP DATABASE app;\n", "8.0.42")
	fakeRunner := &testutil.FakeRunner{}
	preBackup := &fakePreBackupper{
		hook: func(context.Context, backup.Request) (backup.Result, error) {
			swapArchiveTriplet(t, trusted, malicious)
			return backup.Result{}, nil
		},
	}
	service := isolateRestoreTestService(t, NewService(fakeRunner, archives))
	service.PreBackupper = preBackup
	service.TempRoot = t.TempDir()

	_, err := service.Restore(context.Background(), Request{
		Archive:         trusted.Archive,
		Database:        restoreDatabase(),
		CreatePreBackup: true,
		PreBackupRoot:   t.TempDir(),
		At:              restoreTestAt,
	})
	if err == nil || !strings.Contains(err.Error(), "digest changed") {
		t.Fatalf("Restore() error = %v, want private snapshot digest change", err)
	}
	var failure *Failure
	if !errors.As(err, &failure) || failure.Stage != "validate private archive snapshot" || failure.SQLFile != "" {
		t.Fatalf("Restore() failure = %#v, want private-snapshot validation without SQL path", failure)
	}
	if len(preBackup.calls) != 1 {
		t.Fatalf("Restore() pre-backup calls = %d, want 1", len(preBackup.calls))
	}
	if len(fakeRunner.Calls) != 0 {
		t.Fatalf("Restore() runner calls = %#v, want none", fakeRunner.Calls)
	}
}

func TestRestoreRejectsOversizedSnapshotSidecarsBeforeSQLOrMySQL(t *testing.T) {
	tests := []struct {
		name  string
		path  func(archive.Result) string
		limit int
	}{
		{name: "checksum", path: func(result archive.Result) string { return result.Checksum }, limit: archive.MaxChecksumBytes},
		{name: "manifest", path: func(result archive.Result) string { return result.Manifest }, limit: archive.MaxManifestBytes},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			archives, archived := seedRestoreArchive(t, restoreTestSQL)
			target := test.path(archived)
			fakeRunner := &testutil.FakeRunner{}
			service := isolateRestoreTestService(t, NewService(fakeRunner, archives))
			service.TempRoot = t.TempDir()
			originalOpen := service.ops.openFile
			service.ops.openFile = func(path string) (io.ReadCloser, error) {
				if path == target {
					if err := os.WriteFile(path, bytes.Repeat([]byte{'x'}, test.limit+1), 0o600); err != nil {
						return nil, err
					}
				}
				return originalOpen(path)
			}

			_, err := service.Restore(context.Background(), Request{
				Archive:  archived.Archive,
				Database: restoreDatabase(),
				At:       restoreTestAt,
			})
			if err == nil || !strings.Contains(err.Error(), "exceeds snapshot limit") {
				t.Fatalf("Restore() error = %v, want bounded %s snapshot error", err, test.name)
			}
			var failure *Failure
			if !errors.As(err, &failure) || failure.Stage != "create private archive snapshot" || failure.SQLFile != "" {
				t.Fatalf("Restore() failure = %#v, want bounded snapshot-copy stage without SQL", failure)
			}
			if len(fakeRunner.Calls) != 0 {
				t.Fatalf("Restore() runner calls = %#v, want none", fakeRunner.Calls)
			}
		})
	}
}

func TestRestoreRejectsSnapshotSidecarSymlinkBeforeOpening(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink behavior is platform-specific")
	}
	archives, archived := seedRestoreArchive(t, restoreTestSQL)
	external := filepath.Join(t.TempDir(), "external-checksum")
	contents, err := os.ReadFile(archived.Checksum)
	if err != nil {
		t.Fatalf("os.ReadFile(checksum) error = %v", err)
	}
	if err := os.WriteFile(external, contents, 0o600); err != nil {
		t.Fatalf("os.WriteFile(external checksum) error = %v", err)
	}
	fakeRunner := &testutil.FakeRunner{}
	service := isolateRestoreTestService(t, NewService(fakeRunner, archives))
	service.TempRoot = t.TempDir()
	originalLstat := service.ops.lstat
	replaced := false
	service.ops.lstat = func(path string) (os.FileInfo, error) {
		if path == archived.Checksum && !replaced {
			replaced = true
			if err := os.Remove(path); err != nil {
				return nil, err
			}
			if err := os.Symlink(external, path); err != nil {
				return nil, err
			}
		}
		return originalLstat(path)
	}

	_, err = service.Restore(context.Background(), Request{
		Archive:  archived.Archive,
		Database: restoreDatabase(),
		At:       restoreTestAt,
	})
	if err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("Restore() error = %v, want sidecar regular-file rejection", err)
	}
	var failure *Failure
	if !errors.As(err, &failure) || failure.Stage != "create private archive snapshot" || failure.SQLFile != "" {
		t.Fatalf("Restore() failure = %#v, want snapshot-copy stage without SQL", failure)
	}
	if len(fakeRunner.Calls) != 0 {
		t.Fatalf("Restore() runner calls = %#v, want none", fakeRunner.Calls)
	}
}

func TestRestoreSkipsPreBackupWhenDisabled(t *testing.T) {
	archives, archived := seedRestoreArchive(t, restoreTestSQL)
	fakeRunner, _ := successfulRestoreRunner(t, restoreTestSQL, 1)
	preBackup := &fakePreBackupper{err: errors.New("must not be called")}
	service := isolateRestoreTestService(t, NewService(fakeRunner, archives))
	service.PreBackupper = preBackup
	service.TempRoot = t.TempDir()

	result, err := service.Restore(context.Background(), Request{
		Archive:         archived.Archive,
		Database:        restoreDatabase(),
		CreatePreBackup: false,
		PreBackupRoot:   "relative-root-is-ignored",
		At:              restoreTestAt,
	})
	if err != nil {
		t.Fatalf("Restore() error = %v", err)
	}
	if len(preBackup.calls) != 0 {
		t.Fatalf("Restore() pre-backup calls = %#v, want none", preBackup.calls)
	}
	if result.PreBackup != nil {
		t.Fatalf("Restore() pre-backup result = %#v, want nil", result.PreBackup)
	}
}

func TestRestoreUsesServerScopeCreateThenTargetImportAndVerify(t *testing.T) {
	archives, archived := seedRestoreArchive(t, restoreTestSQL)
	fakeRunner, observation := successfulRestoreRunner(t, restoreTestSQL, 12)
	service := isolateRestoreTestService(t, NewService(fakeRunner, archives))
	service.TempRoot = t.TempDir()
	service.Client.MySQLCommand = "/opt/mysql/bin/custom-mysql"
	service.Client.CredentialFile = "/secure/client.cnf"

	result, err := service.Restore(context.Background(), Request{
		Archive:  archived.Archive,
		Database: restoreDatabase(),
		At:       restoreTestAt,
	})
	if err != nil {
		t.Fatalf("Restore() error = %v", err)
	}
	assertSuccessfulRestoreResult(t, result, 12)
	assertSuccessfulRunnerStages(t, observation)

	create := observation.createCommands[0]
	wantServerArgs := []string{
		"--defaults-extra-file=/secure/client.cnf",
		"--host", "db.example.test",
		"--port", "3307",
		"--user", "restore_user",
		"--execute=CREATE DATABASE IF NOT EXISTS `app`",
	}
	if create.Name != service.Client.MySQLCommand || !reflect.DeepEqual(create.Args, wantServerArgs) {
		t.Fatalf("create command = %q %#v, want %q %#v", create.Name, create.Args, service.Client.MySQLCommand, wantServerArgs)
	}
	if containsArgumentPrefix(create.Args, "--database=") {
		t.Fatalf("create command selected a database: %#v", create.Args)
	}
	assertSensitiveValues(t, create, service.Client.CredentialFile)

	importCommand := observation.importCommands[0]
	wantImportArgs := []string{
		"--defaults-extra-file=/secure/client.cnf",
		"--host", "db.example.test",
		"--port", "3307",
		"--user", "restore_user",
		"--database=app",
	}
	if importCommand.Name != service.Client.MySQLCommand || !reflect.DeepEqual(importCommand.Args, wantImportArgs) {
		t.Fatalf("import command = %q %#v, want %q %#v", importCommand.Name, importCommand.Args, service.Client.MySQLCommand, wantImportArgs)
	}
	assertSensitiveValues(t, importCommand, service.Client.CredentialFile)
	if observation.stdin != restoreTestSQL {
		t.Fatalf("import stdin = %q, want %q", observation.stdin, restoreTestSQL)
	}

	verify := observation.verifyCommands[0]
	if verify.Name != service.Client.MySQLCommand || !containsArgument(verify.Args, "--database=app") ||
		!containsArgument(verify.Args, "--execute=SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = DATABASE()") {
		t.Fatalf("verify command = %q %#v, want target table-count query", verify.Name, verify.Args)
	}
	assertSensitiveValues(t, verify, service.Client.CredentialFile)
}

func TestRestoreTemporaryArtifactsArePrivateAndRemovedAfterSuccess(t *testing.T) {
	archives, archived := seedRestoreArchive(t, restoreTestSQL)
	fakeRunner, observation := successfulRestoreRunner(t, restoreTestSQL, 2)
	tempRoot := t.TempDir()
	service := isolateRestoreTestService(t, NewService(fakeRunner, archives))
	service.TempRoot = tempRoot

	result, err := service.Restore(context.Background(), Request{
		Archive:  archived.Archive,
		Database: restoreDatabase(),
		At:       restoreTestAt,
	})
	if err != nil {
		t.Fatalf("Restore() error = %v", err)
	}
	if observation.sqlMode.Perm() != 0o600 {
		t.Fatalf("temporary SQL mode = %#o, want 0600", observation.sqlMode.Perm())
	}
	if observation.tempMode.Perm() != 0o700 {
		t.Fatalf("temporary directory mode = %#o, want 0700", observation.tempMode.Perm())
	}
	for _, path := range []string{archived.Archive, archived.Checksum, archived.Manifest} {
		name := filepath.Base(path)
		mode, ok := observation.artifactModes[name]
		if !ok {
			t.Fatalf("private snapshot is missing %q: %#v", name, observation.artifactModes)
		}
		if mode.Perm() != 0o600 {
			t.Fatalf("private snapshot %q mode = %#o, want 0600", name, mode.Perm())
		}
	}
	for path, mode := range observation.directoryModes {
		if mode.Perm() != 0o700 {
			t.Fatalf("private snapshot directory %q mode = %#o, want 0700", path, mode.Perm())
		}
	}
	if result.SQLFile != "" {
		t.Fatalf("Restore() SQLFile = %q, want empty after success", result.SQLFile)
	}
	if _, err := os.Lstat(observation.sqlFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("temporary SQL still exists or stat failed: %v", err)
	}
	if _, err := os.Lstat(observation.tempDirectory); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("temporary directory still exists or stat failed: %v", err)
	}
	entries, err := os.ReadDir(tempRoot)
	if err != nil {
		t.Fatalf("os.ReadDir() error = %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("temporary root entries = %#v, want none", entries)
	}
}

func TestRestorePinsCanonicalTempRootBeforeSymlinkRetarget(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink permissions are platform-specific")
	}
	archives, archived := seedRestoreArchive(t, restoreTestSQL)
	fakeRunner, _ := successfulRestoreRunner(t, restoreTestSQL, 2)
	originalTarget := t.TempDir()
	newTarget := t.TempDir()
	link := filepath.Join(t.TempDir(), "restore-temp")
	if err := os.Symlink(originalTarget, link); err != nil {
		t.Fatalf("os.Symlink() error = %v", err)
	}
	canonicalOriginal, err := filepath.EvalSymlinks(originalTarget)
	if err != nil {
		t.Fatalf("filepath.EvalSymlinks() error = %v", err)
	}
	service := isolateRestoreTestService(t, NewService(fakeRunner, archives))
	service.TempRoot = link
	var mkdirRoot string
	service.ops.mkdirTemp = func(root, pattern string) (string, error) {
		mkdirRoot = root
		if err := os.Remove(link); err != nil {
			return "", err
		}
		if err := os.Symlink(newTarget, link); err != nil {
			return "", err
		}
		return os.MkdirTemp(root, pattern)
	}

	_, err = service.Restore(context.Background(), Request{
		Archive:  archived.Archive,
		Database: restoreDatabase(),
		At:       restoreTestAt,
	})
	if err != nil {
		t.Fatalf("Restore() error = %v", err)
	}
	if filepath.Clean(mkdirRoot) != filepath.Clean(canonicalOriginal) {
		t.Fatalf("MkdirTemp root = %q, want pinned canonical root %q", mkdirRoot, canonicalOriginal)
	}
	entries, err := os.ReadDir(newTarget)
	if err != nil {
		t.Fatalf("os.ReadDir(new target) error = %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("retargeted symlink destination was touched: %#v", entries)
	}
}

func TestRestoreExtractionFailuresRetainPrivateSQLWithoutCallingMySQL(t *testing.T) {
	tests := []struct {
		name     string
		openRead func(string) (io.ReadCloser, error)
		wantIs   error
	}{
		{
			name: "corrupt gzip after verification",
			openRead: func(string) (io.ReadCloser, error) {
				return io.NopCloser(strings.NewReader("not a gzip stream")), nil
			},
		},
		{
			name:   "archive close failure",
			wantIs: errInjectedArchiveClose,
			openRead: func(path string) (io.ReadCloser, error) {
				file, err := os.Open(path)
				if err != nil {
					return nil, err
				}
				return &closeErrorReader{ReadCloser: file, err: errInjectedArchiveClose}, nil
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			archives, archived := seedRestoreArchive(t, restoreTestSQL)
			fakeRunner := &testutil.FakeRunner{}
			service := isolateRestoreTestService(t, NewService(fakeRunner, archives))
			service.TempRoot = t.TempDir()
			service.ops.openPrivate = test.openRead

			result, err := service.Restore(context.Background(), Request{
				Archive:  archived.Archive,
				Database: restoreDatabase(),
				At:       restoreTestAt,
			})
			if err == nil {
				t.Fatal("Restore() error = nil, want extraction failure")
			}
			if test.wantIs != nil && !errors.Is(err, test.wantIs) {
				t.Fatalf("Restore() error = %v, want errors.Is(%v)", err, test.wantIs)
			}
			var failure *Failure
			if !errors.As(err, &failure) {
				t.Fatalf("Restore() error type = %T, want *Failure", err)
			}
			if failure.Stage != "extract archive" || failure.SQLFile == "" {
				t.Fatalf("Restore() failure = %#v, want extraction stage with SQL path", failure)
			}
			if result.SQLFile != "" {
				t.Fatalf("Restore() result SQLFile = %q, want failure path only in error", result.SQLFile)
			}
			assertRetainedPrivateSQL(t, failure.SQLFile)
			assertDirectoryContainsOnlyFile(t, failure.SQLFile)
			if len(fakeRunner.Calls) != 0 {
				t.Fatalf("Restore() runner calls = %#v, want none", fakeRunner.Calls)
			}
			if err := os.RemoveAll(filepath.Dir(failure.SQLFile)); err != nil {
				t.Fatalf("cleanup retained SQL: %v", err)
			}
		})
	}
}

func TestRestoreMySQLAndVerificationFailuresRetainSQLAndErrorChain(t *testing.T) {
	tests := []struct {
		name      string
		stage     string
		wantCalls int
		fail      func(runner.Command) bool
	}{
		{name: "create database", stage: "create target database", wantCalls: 1, fail: isCreateDatabaseCommand},
		{name: "import SQL", stage: "import SQL", wantCalls: 2, fail: isImportCommand},
		{name: "verify database", stage: "verify restored database", wantCalls: 3, fail: isVerifyDatabaseCommand},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			archives, archived := seedRestoreArchive(t, restoreTestSQL)
			credential := "/secure/restore-credential.cnf"
			cause := errors.New("injected failure containing " + credential)
			fakeRunner := &testutil.FakeRunner{}
			fakeRunner.Hook = func(_ context.Context, command runner.Command) (runner.Result, error) {
				if test.fail(command) {
					return runner.Result{}, cause
				}
				if isImportCommand(command) {
					if _, err := io.ReadAll(command.Stdin); err != nil {
						return runner.Result{}, err
					}
				}
				if isVerifyDatabaseCommand(command) {
					return runner.Result{Stdout: "4\n"}, nil
				}
				return runner.Result{}, nil
			}
			service := isolateRestoreTestService(t, NewService(fakeRunner, archives))
			service.Client.CredentialFile = credential
			service.TempRoot = t.TempDir()

			result, err := service.Restore(context.Background(), Request{
				Archive:  archived.Archive,
				Database: restoreDatabase(),
				At:       restoreTestAt,
			})
			if !errors.Is(err, cause) {
				t.Fatalf("Restore() error = %v, want errors.Is(cause)", err)
			}
			var failure *Failure
			if !errors.As(err, &failure) {
				t.Fatalf("Restore() error type = %T, want *Failure", err)
			}
			if failure.Stage != test.stage || failure.SQLFile == "" {
				t.Fatalf("Restore() failure = %#v, want stage %q with SQL path", failure, test.stage)
			}
			if strings.Contains(err.Error(), credential) {
				t.Fatalf("Restore() error leaked credential: %v", err)
			}
			if result.SQLFile != "" {
				t.Fatalf("Restore() result SQLFile = %q, want empty", result.SQLFile)
			}
			assertRetainedSQLContents(t, failure.SQLFile, restoreTestSQL)
			assertDirectoryContainsOnlyFile(t, failure.SQLFile)
			if got := len(fakeRunner.Calls); got != test.wantCalls {
				t.Fatalf("Restore() runner calls = %d, want %d: %#v", got, test.wantCalls, fakeRunner.Calls)
			}
			if err := os.RemoveAll(filepath.Dir(failure.SQLFile)); err != nil {
				t.Fatalf("cleanup retained SQL: %v", err)
			}
		})
	}
}

func TestRestoreCleanupFailureReturnsFailureAndRetainsSQL(t *testing.T) {
	archives, archived := seedRestoreArchive(t, restoreTestSQL)
	fakeRunner, _ := successfulRestoreRunner(t, restoreTestSQL, 5)
	service := isolateRestoreTestService(t, NewService(fakeRunner, archives))
	service.TempRoot = t.TempDir()
	cleanupErr := errors.New("injected cleanup failure")
	service.ops.removeAll = func(string) error {
		return cleanupErr
	}

	result, err := service.Restore(context.Background(), Request{
		Archive:  archived.Archive,
		Database: restoreDatabase(),
		At:       restoreTestAt,
	})
	if !errors.Is(err, cleanupErr) {
		t.Fatalf("Restore() error = %v, want errors.Is(cleanupErr)", err)
	}
	var failure *Failure
	if !errors.As(err, &failure) {
		t.Fatalf("Restore() error type = %T, want *Failure", err)
	}
	if failure.Stage != "clean up temporary SQL" || failure.SQLFile == "" {
		t.Fatalf("Restore() failure = %#v, want cleanup stage with retained SQL", failure)
	}
	if result.SQLFile != "" {
		t.Fatalf("Restore() result SQLFile = %q, want empty", result.SQLFile)
	}
	assertRetainedSQLContents(t, failure.SQLFile, restoreTestSQL)
	if err := os.RemoveAll(filepath.Dir(failure.SQLFile)); err != nil {
		t.Fatalf("cleanup retained SQL: %v", err)
	}
}

func TestRestoreCleanupFailureDoesNotClaimAlreadyRemovedSQL(t *testing.T) {
	archives, archived := seedRestoreArchive(t, restoreTestSQL)
	fakeRunner, observation := successfulRestoreRunner(t, restoreTestSQL, 5)
	service := isolateRestoreTestService(t, NewService(fakeRunner, archives))
	service.TempRoot = t.TempDir()
	cleanupErr := errors.New("cleanup failed after removing SQL")
	service.ops.removeAll = func(string) error {
		if err := os.Remove(observation.sqlFile); err != nil {
			return errors.Join(cleanupErr, err)
		}
		return cleanupErr
	}

	result, err := service.Restore(context.Background(), Request{
		Archive:  archived.Archive,
		Database: restoreDatabase(),
		At:       restoreTestAt,
	})
	if !errors.Is(err, cleanupErr) {
		t.Fatalf("Restore() error = %v, want cleanup error", err)
	}
	var failure *Failure
	if !errors.As(err, &failure) {
		t.Fatalf("Restore() error type = %T, want *Failure", err)
	}
	if failure.Stage != "clean up temporary SQL" || failure.SQLFile != "" {
		t.Fatalf("Restore() failure = %#v, want cleanup stage without nonexistent SQL path", failure)
	}
	if result.SQLFile != "" {
		t.Fatalf("Restore() result SQLFile = %q, want empty", result.SQLFile)
	}
	if _, statErr := os.Lstat(observation.sqlFile); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("removed SQL unexpectedly exists or stat failed: %v", statErr)
	}
	if err := os.RemoveAll(observation.tempDirectory); err != nil {
		t.Fatalf("cleanup retained directory: %v", err)
	}
}

func TestRestoreRejectsUnsafeRequestsBeforeSideEffects(t *testing.T) {
	archives, archived := seedRestoreArchive(t, restoreTestSQL)
	nonDirectoryRoot := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(nonDirectoryRoot, []byte("not a directory"), 0o600); err != nil {
		t.Fatalf("os.WriteFile() error = %v", err)
	}
	tests := []struct {
		name       string
		request    Request
		tempRoot   string
		wantInText string
	}{
		{name: "empty archive", request: Request{Database: restoreDatabase(), At: restoreTestAt}, wantInText: "archive"},
		{name: "relative archive", request: Request{Archive: "relative.sql.gz", Database: restoreDatabase(), At: restoreTestAt}, wantInText: "absolute"},
		{name: "unsafe database", request: Request{Archive: archived.Archive, Database: mysql.Database{Name: "app; DROP DATABASE app"}, At: restoreTestAt}, wantInText: "identifier"},
		{name: "year zero", request: Request{Archive: archived.Archive, Database: restoreDatabase(), At: time.Date(0, time.January, 1, 0, 0, 0, 0, time.UTC)}, wantInText: "year"},
		{name: "year too large", request: Request{Archive: archived.Archive, Database: restoreDatabase(), At: time.Date(10000, time.January, 1, 0, 0, 0, 0, time.UTC)}, wantInText: "year"},
		{name: "relative pre-backup root", request: Request{Archive: archived.Archive, Database: restoreDatabase(), CreatePreBackup: true, PreBackupRoot: "relative", At: restoreTestAt}, wantInText: "pre-backup root"},
		{name: "relative temp root", request: Request{Archive: archived.Archive, Database: restoreDatabase(), At: restoreTestAt}, tempRoot: "relative", wantInText: "temporary root"},
		{name: "missing temp root", request: Request{Archive: archived.Archive, Database: restoreDatabase(), At: restoreTestAt}, tempRoot: filepath.Join(t.TempDir(), "missing"), wantInText: "temporary root"},
		{name: "non-directory temp root", request: Request{Archive: archived.Archive, Database: restoreDatabase(), At: restoreTestAt}, tempRoot: nonDirectoryRoot, wantInText: "directory"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fakeRunner := &testutil.FakeRunner{}
			preBackup := &fakePreBackupper{}
			service := isolateRestoreTestService(t, NewService(fakeRunner, archives))
			service.PreBackupper = preBackup
			service.TempRoot = test.tempRoot

			_, err := service.Restore(context.Background(), test.request)
			if err == nil || !strings.Contains(strings.ToLower(err.Error()), strings.ToLower(test.wantInText)) {
				t.Fatalf("Restore() error = %v, want text %q", err, test.wantInText)
			}
			if len(preBackup.calls) != 0 {
				t.Fatalf("Restore() pre-backup calls = %#v, want none", preBackup.calls)
			}
			if len(fakeRunner.Calls) != 0 {
				t.Fatalf("Restore() runner calls = %#v, want none", fakeRunner.Calls)
			}
		})
	}
}

func TestRestoreCancellationStopsBeforeInitialArchiveVerificationAndMySQL(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	t.Run("tampered archive is not read after cancellation", func(t *testing.T) {
		archives, archived := seedRestoreArchive(t, restoreTestSQL)
		file, err := os.OpenFile(archived.Archive, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatalf("os.OpenFile() error = %v", err)
		}
		if _, err := file.WriteString("tampered"); err != nil {
			t.Fatalf("WriteString() error = %v", err)
		}
		if err := file.Close(); err != nil {
			t.Fatalf("Close() error = %v", err)
		}
		fakeRunner := &testutil.FakeRunner{}
		service := isolateRestoreTestService(t, NewService(fakeRunner, archives))

		_, err = service.Restore(ctx, Request{Archive: archived.Archive, Database: restoreDatabase(), At: restoreTestAt})
		if !errors.Is(err, context.Canceled) || errors.Is(err, archive.ErrChecksumMismatch) {
			t.Fatalf("Restore() error = %v, want context cancellation before checksum work", err)
		}
		var failure *Failure
		if !errors.As(err, &failure) || failure.Stage != "check context" {
			t.Fatalf("Restore() failure = %#v, want pre-verification context stage", failure)
		}
		if len(fakeRunner.Calls) != 0 {
			t.Fatalf("Restore() runner calls = %#v, want none", fakeRunner.Calls)
		}
	})

	t.Run("valid archive returns context cancellation without MySQL", func(t *testing.T) {
		archives, archived := seedRestoreArchive(t, restoreTestSQL)
		fakeRunner := &testutil.FakeRunner{}
		service := isolateRestoreTestService(t, NewService(fakeRunner, archives))

		_, err := service.Restore(ctx, Request{Archive: archived.Archive, Database: restoreDatabase(), At: restoreTestAt})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Restore() error = %v, want context.Canceled", err)
		}
		var failure *Failure
		if !errors.As(err, &failure) || failure.Stage != "check context" {
			t.Fatalf("Restore() failure = %#v, want pre-verification context stage", failure)
		}
		if len(fakeRunner.Calls) != 0 {
			t.Fatalf("Restore() runner calls = %#v, want none", fakeRunner.Calls)
		}
	})
}

func TestRestoreCancellationStopsExtractionAfterFirstChunkBeforeMySQL(t *testing.T) {
	archives, archived := seedRestoreArchive(t, strings.Repeat(restoreTestSQL, 256))
	fakeRunner, _ := successfulRestoreRunner(t, strings.Repeat(restoreTestSQL, 256), 1)
	service := isolateRestoreTestService(t, NewService(fakeRunner, archives))
	service.TempRoot = t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	var source *cancelAfterFirstRestoreReadCloser
	service.ops.openPrivate = func(path string) (io.ReadCloser, error) {
		file, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		source = &cancelAfterFirstRestoreReadCloser{source: file, cancel: cancel, maximum: 16}
		return source, nil
	}

	_, err := service.Restore(ctx, Request{
		Archive:  archived.Archive,
		Database: restoreDatabase(),
		At:       restoreTestAt,
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Restore() error = %v, want context.Canceled", err)
	}
	var failure *Failure
	if !errors.As(err, &failure) || failure.Stage != "extract archive" {
		t.Fatalf("Restore() failure = %#v, want extract stage", failure)
	}
	if source == nil || source.readCalls != 1 || source.bytesRead == 0 || source.bytesRead > source.maximum {
		t.Fatalf("Restore() extraction source = %#v, want exactly one bounded read", source)
	}
	if source.eof || !source.closed {
		t.Fatalf("Restore() extraction source eof/closed = %t/%t, want false/true", source.eof, source.closed)
	}
	if len(fakeRunner.Calls) != 0 {
		t.Fatalf("Restore() runner calls = %#v, want no create/import/verify MySQL calls", fakeRunner.Calls)
	}
}

func TestCopyPrivateArtifactRejectsGrowthAtPinnedSizeWithoutExhaustingSource(t *testing.T) {
	const expectedSize = int64(8)
	source := newObservedReadCloser(bytes.Repeat([]byte{'x'}, 128))
	destination := filepath.Join(t.TempDir(), "archive.sql.gz")

	err := copyPrivateArtifact(context.Background(), source, destination, expectedSize, 0, defaultFileOps())
	if err == nil || !strings.Contains(err.Error(), "size changed") {
		t.Fatalf("copyPrivateArtifact() error = %v, want size changed", err)
	}
	if got, want := source.bytesRead, expectedSize+1; got != want {
		t.Fatalf("copyPrivateArtifact() bytes read = %d, want %d", got, want)
	}
	if source.eof {
		t.Fatal("copyPrivateArtifact() exhausted a source that grew after its size was pinned")
	}
	if !source.closed {
		t.Fatal("copyPrivateArtifact() did not close source")
	}
	contents, readErr := os.ReadFile(destination)
	if readErr != nil {
		t.Fatalf("os.ReadFile(destination) error = %v", readErr)
	}
	if got, want := int64(len(contents)), expectedSize+1; got != want {
		t.Fatalf("private artifact size = %d, want bounded size %d", got, want)
	}
}

func TestCopyPrivateArtifactStopsAtSidecarSafetyLimit(t *testing.T) {
	const (
		expectedSize = int64(32)
		safetyLimit  = int64(8)
	)
	source := newObservedReadCloser(bytes.Repeat([]byte{'x'}, 128))
	destination := filepath.Join(t.TempDir(), "archive.sha256")

	err := copyPrivateArtifact(context.Background(), source, destination, expectedSize, safetyLimit, defaultFileOps())
	if err == nil || !strings.Contains(err.Error(), "exceeds snapshot limit") {
		t.Fatalf("copyPrivateArtifact() error = %v, want snapshot limit error", err)
	}
	if got, want := source.bytesRead, safetyLimit+1; got != want {
		t.Fatalf("copyPrivateArtifact() bytes read = %d, want %d", got, want)
	}
	if source.eof {
		t.Fatal("copyPrivateArtifact() exhausted a source larger than the sidecar safety limit")
	}
}

func TestCopyPrivateArtifactRejectsTruncationAtPinnedSize(t *testing.T) {
	const expectedSize = int64(16)
	source := newObservedReadCloser([]byte("short"))
	destination := filepath.Join(t.TempDir(), "archive.sql.gz")

	err := copyPrivateArtifact(context.Background(), source, destination, expectedSize, 0, defaultFileOps())
	if err == nil || !strings.Contains(err.Error(), "size changed") {
		t.Fatalf("copyPrivateArtifact() error = %v, want size changed", err)
	}
	if got, want := source.bytesRead, int64(len("short")); got != want {
		t.Fatalf("copyPrivateArtifact() bytes read = %d, want %d", got, want)
	}
	if !source.eof {
		t.Fatal("copyPrivateArtifact() did not observe the truncated source EOF")
	}
}

func TestCopyPrivateArtifactReturnsCanceledContextWithoutReadingSource(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	source := newObservedReadCloser([]byte("must not be read"))
	destination := filepath.Join(t.TempDir(), "archive.sql.gz")

	err := copyPrivateArtifact(ctx, source, destination, int64(source.reader.Len()), 0, defaultFileOps())
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("copyPrivateArtifact() error = %v, want context.Canceled", err)
	}
	if source.readCalls != 0 || source.bytesRead != 0 {
		t.Fatalf("copyPrivateArtifact() source reads = %d/%d bytes, want none", source.readCalls, source.bytesRead)
	}
	if !source.closed {
		t.Fatal("copyPrivateArtifact() did not close source after cancellation")
	}
}

func TestCopyPrivateArtifactRejectsNegativeExpectedSize(t *testing.T) {
	source := newObservedReadCloser([]byte("must not be read"))
	destination := filepath.Join(t.TempDir(), "archive.sql.gz")

	err := copyPrivateArtifact(context.Background(), source, destination, -1, 0, defaultFileOps())
	if err == nil || !strings.Contains(err.Error(), "expected size") {
		t.Fatalf("copyPrivateArtifact() error = %v, want invalid expected size", err)
	}
	if source.readCalls != 0 || !source.closed {
		t.Fatalf("copyPrivateArtifact() source reads/closed = %d/%t, want 0/true", source.readCalls, source.closed)
	}
	if _, statErr := os.Lstat(destination); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("negative expected size created destination or stat failed: %v", statErr)
	}
}

func TestFailureRedactsSensitiveValuesAndSupportsErrorsIsAs(t *testing.T) {
	credential := "/secure/never-print-me.cnf"
	cause := errors.New("runner failed with " + credential)
	failure := &Failure{
		Stage:           "import SQL",
		SQLFile:         "/private/tmp/restore.sql",
		Err:             cause,
		sensitiveValues: []string{credential},
	}
	wrapped := fmt.Errorf("outer restore error: %w", failure)

	if strings.Contains(wrapped.Error(), credential) || !strings.Contains(wrapped.Error(), "[REDACTED]") {
		t.Fatalf("Failure.Error() = %q, want redaction", wrapped.Error())
	}
	if !errors.Is(wrapped, cause) {
		t.Fatalf("errors.Is(%v, cause) = false", wrapped)
	}
	var got *Failure
	if !errors.As(wrapped, &got) || got != failure {
		t.Fatalf("errors.As() = %#v, want original failure", got)
	}
}

var errInjectedArchiveClose = errors.New("injected archive close failure")

type closeErrorReader struct {
	io.ReadCloser
	err error
}

func (reader *closeErrorReader) Close() error {
	return errors.Join(reader.ReadCloser.Close(), reader.err)
}

type observedReadCloser struct {
	reader    *bytes.Reader
	readCalls int
	bytesRead int64
	eof       bool
	closed    bool
}

func newObservedReadCloser(contents []byte) *observedReadCloser {
	return &observedReadCloser{reader: bytes.NewReader(contents)}
}

func (reader *observedReadCloser) Read(buffer []byte) (int, error) {
	reader.readCalls++
	read, err := reader.reader.Read(buffer)
	reader.bytesRead += int64(read)
	if errors.Is(err, io.EOF) {
		reader.eof = true
	}
	return read, err
}

func (reader *observedReadCloser) Close() error {
	reader.closed = true
	return nil
}

type observedStatReadCloser struct {
	file      *os.File
	bytesRead int64
	eof       bool
}

func (reader *observedStatReadCloser) Read(buffer []byte) (int, error) {
	read, err := reader.file.Read(buffer)
	reader.bytesRead += int64(read)
	if errors.Is(err, io.EOF) {
		reader.eof = true
	}
	return read, err
}

func (reader *observedStatReadCloser) Stat() (os.FileInfo, error) {
	return reader.file.Stat()
}

func (reader *observedStatReadCloser) Close() error {
	return reader.file.Close()
}

type cancelAfterFirstRestoreReadCloser struct {
	source    io.ReadCloser
	cancel    context.CancelFunc
	maximum   int
	readCalls int
	bytesRead int
	eof       bool
	closed    bool
}

func (reader *cancelAfterFirstRestoreReadCloser) Read(buffer []byte) (int, error) {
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

func (reader *cancelAfterFirstRestoreReadCloser) Close() error {
	reader.closed = true
	return reader.source.Close()
}

type cancelAfterFirstStatReadCloser struct {
	*cancelAfterFirstRestoreReadCloser
	file *os.File
}

func (reader *cancelAfterFirstStatReadCloser) Stat() (os.FileInfo, error) {
	return reader.file.Stat()
}

type writeErrorSyncedFile struct {
	syncedFile
	writeErr error
}

func (file *writeErrorSyncedFile) Write([]byte) (int, error) {
	return 0, file.writeErr
}

type restoreRecordingLocker struct {
	paths  []string
	handle lock.Handle
	err    error
}

func (locker *restoreRecordingLocker) Acquire(path string) (lock.Handle, error) {
	locker.paths = append(locker.paths, path)
	if locker.err != nil {
		return nil, locker.err
	}
	if locker.handle == nil {
		locker.handle = &restoreRecordingHandle{}
	}
	return locker.handle, nil
}

type restoreRecordingHandle struct {
	releaseErr   error
	releaseCount int
}

func (handle *restoreRecordingHandle) Release() error {
	handle.releaseCount++
	return handle.releaseErr
}

func seedRestoreArchive(t *testing.T, sql string) (*archive.Service, archive.Result) {
	t.Helper()
	return seedRestoreArchiveWithMetadata(t, sql, "8.0.42")
}

func seedRestoreArchiveForDatabase(t *testing.T, database, sql string) (*archive.Service, archive.Result) {
	t.Helper()
	archives := archive.New()
	root := t.TempDir()
	result, err := archives.Finalize(root, database, strings.NewReader(sql), archive.Manifest{
		ServerVersion:   "8.0.42",
		DumpToolVersion: "mysqldump Ver 8.0.42 for Linux on x86_64",
		BinlogFile:      "binlog.000001",
		BinlogPosition:  123,
	}, restoreTestAt)
	if err != nil {
		t.Fatalf("archive.Finalize() error = %v", err)
	}
	return archives, result
}

func seedRestoreArchiveWithMetadata(t *testing.T, sql, serverVersion string) (*archive.Service, archive.Result) {
	t.Helper()
	archives := archive.New()
	root := t.TempDir()
	result, err := archives.Finalize(root, "app", strings.NewReader(sql), archive.Manifest{
		ServerVersion:   serverVersion,
		DumpToolVersion: "mysqldump Ver 8.0.42 for Linux on x86_64",
		BinlogFile:      "binlog.000001",
		BinlogPosition:  123,
	}, restoreTestAt)
	if err != nil {
		t.Fatalf("archive.Finalize() error = %v", err)
	}
	return archives, result
}

func swapArchiveTriplet(t *testing.T, trusted, replacement archive.Result) {
	t.Helper()
	pairs := []struct {
		trusted     string
		replacement string
	}{
		{trusted: trusted.Archive, replacement: replacement.Archive},
		{trusted: trusted.Checksum, replacement: replacement.Checksum},
		{trusted: trusted.Manifest, replacement: replacement.Manifest},
	}
	for _, pair := range pairs {
		if err := os.Rename(pair.trusted, pair.trusted+".trusted"); err != nil {
			t.Fatalf("preserve trusted artifact %q: %v", pair.trusted, err)
		}
		if err := os.Rename(pair.replacement, pair.trusted); err != nil {
			t.Fatalf("replace trusted artifact %q: %v", pair.trusted, err)
		}
	}
}

func rewriteGzip(t *testing.T, path, contents string) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		t.Fatalf("os.OpenFile(%q) error = %v", path, err)
	}
	zipWriter := gzip.NewWriter(file)
	if _, err := io.WriteString(zipWriter, contents); err != nil {
		t.Fatalf("gzip WriteString() error = %v", err)
	}
	if err := zipWriter.Close(); err != nil {
		t.Fatalf("gzip Close() error = %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("archive Close() error = %v", err)
	}
}

func restoreDatabase() mysql.Database {
	return mysql.Database{
		Host: "db.example.test",
		Port: 3307,
		User: "restore_user",
		Name: "app",
	}
}

func successfulRestoreRunner(t *testing.T, wantSQL string, tableCount int) (*testutil.FakeRunner, *restoreObservation) {
	t.Helper()
	observation := &restoreObservation{}
	fakeRunner := &testutil.FakeRunner{}
	fakeRunner.Hook = func(_ context.Context, command runner.Command) (runner.Result, error) {
		switch {
		case isCreateDatabaseCommand(command):
			observation.createCommands = append(observation.createCommands, command)
			return runner.Result{}, nil
		case isImportCommand(command):
			observation.importCommands = append(observation.importCommands, command)
			file, ok := command.Stdin.(*os.File)
			if !ok {
				return runner.Result{}, fmt.Errorf("import stdin type = %T, want *os.File", command.Stdin)
			}
			info, err := file.Stat()
			if err != nil {
				return runner.Result{}, err
			}
			parentInfo, err := os.Stat(filepath.Dir(file.Name()))
			if err != nil {
				return runner.Result{}, err
			}
			contents, err := io.ReadAll(file)
			if err != nil {
				return runner.Result{}, err
			}
			observation.stdin = string(contents)
			observation.sqlFile = file.Name()
			observation.sqlMode = info.Mode()
			observation.tempDirectory = filepath.Dir(file.Name())
			observation.tempMode = parentInfo.Mode()
			observation.artifactModes = make(map[string]os.FileMode)
			observation.directoryModes = make(map[string]os.FileMode)
			if err := filepath.WalkDir(observation.tempDirectory, func(path string, entry os.DirEntry, walkErr error) error {
				if walkErr != nil {
					return walkErr
				}
				info, err := entry.Info()
				if err != nil {
					return err
				}
				if entry.IsDir() {
					observation.directoryModes[path] = info.Mode()
				} else {
					observation.artifactModes[entry.Name()] = info.Mode()
				}
				return nil
			}); err != nil {
				return runner.Result{}, err
			}
			if observation.stdin != wantSQL {
				return runner.Result{}, fmt.Errorf("import stdin = %q, want %q", observation.stdin, wantSQL)
			}
			return runner.Result{}, nil
		case isVerifyDatabaseCommand(command):
			observation.verifyCommands = append(observation.verifyCommands, command)
			return runner.Result{Stdout: strconv.Itoa(tableCount) + "\n"}, nil
		default:
			return runner.Result{}, fmt.Errorf("unexpected command: %q %#v", command.Name, command.Args)
		}
	}
	return fakeRunner, observation
}

func assertSuccessfulRunnerStages(t *testing.T, observation *restoreObservation) {
	t.Helper()
	if len(observation.createCommands) != 1 || len(observation.importCommands) != 1 || len(observation.verifyCommands) != 1 {
		t.Fatalf("restore command stages = create:%d import:%d verify:%d, want one each",
			len(observation.createCommands), len(observation.importCommands), len(observation.verifyCommands))
	}
}

func assertSuccessfulRestoreResult(t *testing.T, result Result, tableCount int) {
	t.Helper()
	want := mysql.Verification{DatabaseExists: true, TableCount: tableCount}
	if result.Verification != want {
		t.Fatalf("Restore() verification = %#v, want %#v", result.Verification, want)
	}
	if result.SQLFile != "" {
		t.Fatalf("Restore() SQLFile = %q, want empty", result.SQLFile)
	}
}

func assertSensitiveValues(t *testing.T, command runner.Command, credential string) {
	t.Helper()
	if got, want := command.SensitiveValues, []string{credential}; !reflect.DeepEqual(got, want) {
		t.Fatalf("command sensitive values = %#v, want %#v", got, want)
	}
}

func assertRetainedPrivateSQL(t *testing.T, path string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("retained SQL stat error = %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("retained SQL mode = %#o, want 0600", info.Mode().Perm())
	}
	parentInfo, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatalf("retained SQL directory stat error = %v", err)
	}
	if parentInfo.Mode().Perm() != 0o700 {
		t.Fatalf("retained SQL directory mode = %#o, want 0700", parentInfo.Mode().Perm())
	}
}

func assertRetainedSQLContents(t *testing.T, path, want string) {
	t.Helper()
	assertRetainedPrivateSQL(t, path)
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("os.ReadFile(%q) error = %v", path, err)
	}
	if string(contents) != want {
		t.Fatalf("retained SQL = %q, want %q", contents, want)
	}
}

func assertDirectoryEmpty(t *testing.T, path string) {
	t.Helper()
	entries, err := os.ReadDir(path)
	if err != nil {
		t.Fatalf("os.ReadDir(%q) error = %v", path, err)
	}
	if len(entries) != 0 {
		t.Fatalf("directory %q entries = %#v, want empty", path, entries)
	}
}

func assertDirectoryContainsOnlyFile(t *testing.T, path string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatalf("os.ReadDir(retained SQL directory) error = %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != filepath.Base(path) || entries[0].IsDir() {
		t.Fatalf("retained SQL directory entries = %#v, want only %q", entries, filepath.Base(path))
	}
}

func isCreateDatabaseCommand(command runner.Command) bool {
	return strings.HasPrefix(executeArgument(command), "CREATE DATABASE IF NOT EXISTS ")
}

func isImportCommand(command runner.Command) bool {
	return command.Stdin != nil && containsArgument(command.Args, "--database=app")
}

func isVerifyDatabaseCommand(command runner.Command) bool {
	return executeArgument(command) == "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = DATABASE()"
}

func executeArgument(command runner.Command) string {
	const prefix = "--execute="
	for _, argument := range command.Args {
		if strings.HasPrefix(argument, prefix) {
			return strings.TrimPrefix(argument, prefix)
		}
	}
	return ""
}

func containsArgument(arguments []string, want string) bool {
	for _, argument := range arguments {
		if argument == want {
			return true
		}
	}
	return false
}

func containsArgumentPrefix(arguments []string, prefix string) bool {
	for _, argument := range arguments {
		if strings.HasPrefix(argument, prefix) {
			return true
		}
	}
	return false
}

func newRestoreTestService(t *testing.T, executor runner.Executor, archives *archive.Service) *Service {
	t.Helper()
	return isolateRestoreTestService(t, NewService(executor, archives))
}

func isolateRestoreTestService(t *testing.T, service *Service) *Service {
	t.Helper()
	service.Locker = lock.Noop()
	service.LockRoot = t.TempDir()
	return service
}
