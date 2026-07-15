package backup

import (
	"compress/gzip"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/taotecode/dumpguard-mysql/internal/archive"
	"github.com/taotecode/dumpguard-mysql/internal/lock"
	"github.com/taotecode/dumpguard-mysql/internal/mysql"
	"github.com/taotecode/dumpguard-mysql/internal/runner"
	"github.com/taotecode/dumpguard-mysql/internal/testutil"
)

var backupTestAt = time.Date(2026, time.July, 15, 12, 30, 0, 0, time.UTC)

func TestNewServiceProvidesAllDefaultDependencies(t *testing.T) {
	service := NewService(nil, nil, nil)

	if service == nil {
		t.Fatal("NewService() = nil")
	}
	if service.Runner == nil {
		t.Fatal("NewService().Runner = nil")
	}
	if service.Client == nil {
		t.Fatal("NewService().Client = nil")
	}
	if service.Client.Runner == nil {
		t.Fatal("NewService().Client.Runner = nil")
	}
	if service.Archives == nil {
		t.Fatal("NewService().Archives = nil")
	}
	if service.Locker == nil {
		t.Fatal("NewService().Locker = nil")
	}
}

func TestBackupStreamsOneDatabaseAndReturnsVerifiedArchive(t *testing.T) {
	root := t.TempDir()
	dump := "CREATE DATABASE `app`;\nCREATE TABLE `app`.`widgets` (id bigint);\n"
	fake := successfulBackupRunner("8.0.42", "mysqldump  Ver 10.13 Distrib 8.0.42, for Linux (x86_64)", dump)
	locker := &recordingLocker{handle: &recordingHandle{}}
	service := NewService(fake, archive.New(), locker)
	service.Client.DumpCommand = "/opt/mysql/bin/mysqldump-custom"
	service.Client.CredentialFile = "/secure/client-secret.cnf"

	result, err := service.Backup(context.Background(), Request{
		Root:       root,
		Connection: testConnection("app"),
		At:         backupTestAt,
	})
	if err != nil {
		t.Fatalf("Backup() error = %v", err)
	}
	if len(result.Items) != 1 {
		t.Fatalf("Backup() items = %d, want 1", len(result.Items))
	}
	if len(result.Pruned) != 0 {
		t.Fatalf("Backup() pruned = %#v, want none", result.Pruned)
	}

	item := result.Items[0]
	if !item.ChecksumValid {
		t.Fatal("Backup() item checksum is invalid")
	}
	if got, want := item.Metadata.Database, "app"; got != want {
		t.Fatalf("manifest database = %q, want %q", got, want)
	}
	if got, want := item.Metadata.CreatedAt, backupTestAt; !got.Equal(want) {
		t.Fatalf("manifest created_at = %v, want %v", got, want)
	}
	if got, want := item.Metadata.ServerVersion, "8.0.42"; got != want {
		t.Fatalf("manifest server_version = %q, want %q", got, want)
	}
	if got, want := item.Metadata.DumpToolVersion, "mysqldump  Ver 10.13 Distrib 8.0.42, for Linux (x86_64)"; got != want {
		t.Fatalf("manifest dump_tool_version = %q, want %q", got, want)
	}
	if got := readGzip(t, item.Result.Archive); got != dump {
		t.Fatalf("archive contents = %q, want %q", got, dump)
	}

	dumpCommand := onlyDumpCommand(t, fake)
	if got, want := dumpCommand.Name, service.Client.DumpCommand; got != want {
		t.Fatalf("dump command name = %q, want %q", got, want)
	}
	if !reflect.DeepEqual(dumpCommand.SensitiveValues, []string{service.Client.CredentialFile}) {
		t.Fatalf("dump sensitive values = %#v, want credential file", dumpCommand.SensitiveValues)
	}
	if !containsArg(dumpCommand.Args, "--source-data=2") || containsArg(dumpCommand.Args, "--master-data=2") {
		t.Fatalf("dump args = %#v, want only --source-data=2", dumpCommand.Args)
	}
	if got, want := locker.paths, []string{filepath.Join(root, ".dumpguard.lock")}; !reflect.DeepEqual(got, want) {
		t.Fatalf("lock paths = %#v, want %#v", got, want)
	}
	if got := locker.handle.(*recordingHandle).releaseCount; got != 1 {
		t.Fatalf("lock release count = %d, want 1", got)
	}
}

func TestBackupRunnerFailureAfterPartialStdoutPublishesNothingAndRedactsCredential(t *testing.T) {
	root := t.TempDir()
	credential := "/secure/do-not-leak.cnf"
	runnerFailure := errors.New("mysqldump failed while reading " + credential)
	fake := successfulBackupRunner("8.0.42", "8.0.42", "unused")
	fake.Hook = func(_ context.Context, command runner.Command) (runner.Result, error) {
		if isServerVersionCommand(command) {
			return runner.Result{Stdout: "8.0.42\n"}, nil
		}
		if isDumpVersionCommand(command) {
			return runner.Result{Stdout: "8.0.42\n"}, nil
		}
		return runner.Result{Stdout: "partial SQL that must never be committed\n"}, runnerFailure
	}
	service := NewService(fake, archive.New(), lock.Noop())
	service.Client.CredentialFile = credential

	result, err := service.Backup(context.Background(), Request{
		Root:       root,
		Connection: testConnection("app"),
		At:         backupTestAt,
	})
	if !errors.Is(err, runnerFailure) {
		t.Fatalf("Backup() error = %v, want runner failure", err)
	}
	if strings.Contains(err.Error(), credential) {
		t.Fatalf("Backup() error leaked credential path: %v", err)
	}
	if !strings.Contains(err.Error(), `database "app"`) {
		t.Fatalf("Backup() error = %v, want database stage", err)
	}
	if len(result.Items) != 0 {
		t.Fatalf("Backup() items = %#v, want none", result.Items)
	}
	assertArchiveTripletMissing(t, root, "app", backupTestAt)
}

func TestBackupSelectsReplicationMetadataArgumentFromDumpToolVersion(t *testing.T) {
	tests := []struct {
		name        string
		toolVersion string
		want        string
		reject      string
	}{
		{name: "MySQL 8.4", toolVersion: "mysqldump Ver 8.4.2 for Linux on x86_64", want: "--source-data=2", reject: "--master-data=2"},
		{name: "MySQL 5.7", toolVersion: "mysqldump Ver 5.7.44 for Linux on x86_64", want: "--master-data=2", reject: "--source-data=2"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fake := successfulBackupRunner("8.0.42", test.toolVersion, "SELECT 1;\n")
			service := NewService(fake, archive.New(), lock.Noop())
			_, err := service.Backup(context.Background(), Request{
				Root:       t.TempDir(),
				Connection: testConnection("app"),
				At:         backupTestAt,
			})
			if err != nil {
				t.Fatalf("Backup() error = %v", err)
			}

			args := onlyDumpCommand(t, fake).Args
			if !containsArg(args, test.want) || containsArg(args, test.reject) {
				t.Fatalf("dump args = %#v, want %q and no %q", args, test.want, test.reject)
			}
		})
	}
}

func TestBackupExplicitDatabasesTakePrecedenceAndAreDeduplicatedBeforeExclusion(t *testing.T) {
	fake := successfulBackupRunner("8.0.42", "8.0.42", "SELECT 1;\n")
	service := NewService(fake, archive.New(), lock.Noop())

	result, err := service.Backup(context.Background(), Request{
		Root:             t.TempDir(),
		Connection:       testConnection("connection_default"),
		Databases:        []string{"app", "logs", "app", "metrics", "logs"},
		ExcludeDatabases: []string{"logs", "not_listed"},
		At:               backupTestAt,
	})
	if err != nil {
		t.Fatalf("Backup() error = %v", err)
	}
	if got, want := itemDatabases(result.Items), []string{"app", "metrics"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("backed up databases = %#v, want %#v", got, want)
	}
	if fake.Called("mysql") && hasQuery(fake, "SHOW DATABASES") {
		t.Fatal("Backup() listed databases despite an explicit database list")
	}
	if got, want := dumpDatabases(t, fake), []string{"app", "metrics"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("dump database args = %#v, want %#v", got, want)
	}
}

func TestBackupListsAllDatabasesThenDeduplicatesAndExcludesExactMatches(t *testing.T) {
	fake := successfulBackupRunner("8.0.42", "8.0.42", "SELECT 1;\n")
	originalHook := fake.Hook
	fake.Hook = func(ctx context.Context, command runner.Command) (runner.Result, error) {
		if commandQuery(command) == "SHOW DATABASES" {
			return runner.Result{Stdout: "app\nlogs\napp\napplication\nskip\n"}, nil
		}
		return originalHook(ctx, command)
	}
	service := NewService(fake, archive.New(), lock.Noop())

	result, err := service.Backup(context.Background(), Request{
		Root:             t.TempDir(),
		Connection:       testConnection(""),
		ExcludeDatabases: []string{"app", "skip"},
		At:               backupTestAt,
	})
	if err != nil {
		t.Fatalf("Backup() error = %v", err)
	}
	if got, want := itemDatabases(result.Items), []string{"logs", "application"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("backed up databases = %#v, want exact-match exclusions %#v", got, want)
	}
	if !hasQuery(fake, "SHOW DATABASES") {
		t.Fatal("Backup() did not call ListDatabases")
	}
}

func TestBackupRejectsAnEmptyTargetSet(t *testing.T) {
	fake := successfulBackupRunner("8.0.42", "8.0.42", "SELECT 1;\n")
	service := NewService(fake, archive.New(), lock.Noop())

	_, err := service.Backup(context.Background(), Request{
		Root:             t.TempDir(),
		Connection:       testConnection("app"),
		ExcludeDatabases: []string{"app"},
		At:               backupTestAt,
	})
	if err == nil || !strings.Contains(err.Error(), "no databases") {
		t.Fatalf("Backup() error = %v, want no-databases error", err)
	}
	if fake.Called("mysqldump") || fake.Called("mysql") {
		t.Fatalf("Backup() runner calls = %#v, want none", fake.Calls)
	}
}

func TestBackupValidatesRequestBeforeLockingOrRunning(t *testing.T) {
	tests := []struct {
		name    string
		request Request
	}{
		{name: "relative root", request: Request{Root: "relative", Connection: testConnection("app"), At: backupTestAt}},
		{name: "unsafe database", request: Request{Root: t.TempDir(), Databases: []string{"app/name"}, At: backupTestAt}},
		{name: "unsafe exclusion", request: Request{Root: t.TempDir(), Databases: []string{"app"}, ExcludeDatabases: []string{"bad name"}, At: backupTestAt}},
		{name: "negative retention", request: Request{Root: t.TempDir(), Connection: testConnection("app"), RetentionDays: -1, At: backupTestAt}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fake := &testutil.FakeRunner{}
			locker := &recordingLocker{handle: &recordingHandle{}}
			service := NewService(fake, archive.New(), locker)

			_, err := service.Backup(context.Background(), test.request)
			if err == nil {
				t.Fatal("Backup() error = nil, want validation error")
			}
			if len(locker.paths) != 0 {
				t.Fatalf("Backup() acquired lock for invalid request: %#v", locker.paths)
			}
			if len(fake.Calls) != 0 {
				t.Fatalf("Backup() ran commands for invalid request: %#v", fake.Calls)
			}
		})
	}
}

func TestBackupRejectsOutOfRangeUTCYearsBeforeLockingOrRunning(t *testing.T) {
	tests := []struct {
		name string
		at   time.Time
	}{
		{name: "year zero", at: time.Date(0, time.January, 1, 0, 0, 0, 0, time.UTC)},
		{name: "year above 9999", at: time.Date(10000, time.January, 1, 0, 0, 0, 0, time.UTC)},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fake := &testutil.FakeRunner{}
			locker := &recordingLocker{handle: &recordingHandle{}}
			service := NewService(fake, archive.New(), locker)

			_, err := service.Backup(context.Background(), Request{
				Root:       t.TempDir(),
				Connection: testConnection("app"),
				At:         test.at,
			})
			if err == nil || !strings.Contains(err.Error(), "UTC year") {
				t.Fatalf("Backup() error = %v, want UTC-year validation error", err)
			}
			if len(locker.paths) != 0 {
				t.Fatalf("Backup() acquired lock for invalid UTC year: %#v", locker.paths)
			}
			if len(fake.Calls) != 0 {
				t.Fatalf("Backup() ran commands for invalid UTC year: %#v", fake.Calls)
			}
		})
	}
}

func TestBackupLockContentionReturnsImmediatelyWithoutRunning(t *testing.T) {
	fake := &testutil.FakeRunner{}
	locker := &recordingLocker{err: lock.ErrLocked}
	service := NewService(fake, archive.New(), locker)

	_, err := service.Backup(context.Background(), Request{
		Root:       t.TempDir(),
		Connection: testConnection("app"),
		At:         backupTestAt,
	})
	if !errors.Is(err, lock.ErrLocked) {
		t.Fatalf("Backup() error = %v, want ErrLocked", err)
	}
	if len(fake.Calls) != 0 {
		t.Fatalf("Backup() runner calls = %#v, want none", fake.Calls)
	}
}

func TestBackupPreservesContextCancellationAndPublishesNothing(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	fake := successfulBackupRunner("8.0.42", "8.0.42", "SELECT 1;\n")
	service := NewService(fake, archive.New(), lock.Noop())
	root := t.TempDir()

	_, err := service.Backup(ctx, Request{
		Root:       root,
		Connection: testConnection("app"),
		At:         backupTestAt,
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Backup() error = %v, want context.Canceled", err)
	}
	assertArchiveTripletMissing(t, root, "app", backupTestAt)
}

func TestBackupFinalizeConflictDoesNotLeaveRunnerGoroutineBlocked(t *testing.T) {
	root := t.TempDir()
	existing, err := archive.New().Finalize(root, "app", strings.NewReader("original dump"), archive.Manifest{}, backupTestAt)
	if err != nil {
		t.Fatalf("seed Finalize() error = %v", err)
	}
	fake := successfulBackupRunner("8.0.42", "8.0.42", strings.Repeat("new dump data\n", 256*1024))
	service := NewService(fake, archive.New(), lock.Noop())
	done := make(chan error, 1)

	go func() {
		_, backupErr := service.Backup(context.Background(), Request{
			Root:       root,
			Connection: testConnection("app"),
			At:         backupTestAt,
		})
		done <- backupErr
	}()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("Backup() error = nil, want existing-archive conflict")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Backup() blocked after Finalize conflict")
	}
	if got := readGzip(t, existing.Archive); got != "original dump" {
		t.Fatalf("existing archive = %q, want original contents", got)
	}
}

func TestBackupCancelsSilentRunnerWhenFinalizeFailsBeforeReading(t *testing.T) {
	root := t.TempDir()
	existing, err := archive.New().Finalize(root, "app", strings.NewReader("original dump"), archive.Manifest{}, backupTestAt)
	if err != nil {
		t.Fatalf("seed Finalize() error = %v", err)
	}
	runnerStarted := make(chan struct{}, 1)
	runnerCanceled := make(chan error, 1)
	fake := successfulBackupRunner("8.0.42", "8.0.42", "unused")
	fake.Hook = func(ctx context.Context, command runner.Command) (runner.Result, error) {
		if isServerVersionCommand(command) {
			return runner.Result{Stdout: "8.0.42\n"}, nil
		}
		if isDumpVersionCommand(command) {
			return runner.Result{Stdout: "8.0.42\n"}, nil
		}
		closer, ok := command.Stdout.(io.Closer)
		if !ok {
			return runner.Result{}, errors.New("dump stdout is not an io.Closer")
		}
		if err := closer.Close(); err != nil {
			return runner.Result{}, err
		}
		runnerStarted <- struct{}{}
		<-ctx.Done()
		runnerCanceled <- ctx.Err()
		return runner.Result{}, ctx.Err()
	}
	service := NewService(fake, archive.New(), lock.Noop())
	ctx, cancelParent := context.WithCancel(context.Background())
	defer cancelParent()
	done := make(chan error, 1)
	go func() {
		_, err := service.Backup(ctx, Request{
			Root:       root,
			Connection: testConnection("app"),
			At:         backupTestAt,
		})
		done <- err
	}()

	var backupErr error
	select {
	case backupErr = <-done:
	case <-time.After(500 * time.Millisecond):
		cancelParent()
		backupErr = <-done
		t.Fatalf("Backup() did not cancel the runner after Finalize failed; eventual error = %v", backupErr)
	}
	if ctx.Err() != nil {
		t.Fatalf("parent context was canceled by Backup(): %v", ctx.Err())
	}
	if !errors.Is(backupErr, os.ErrExist) || !errors.Is(backupErr, context.Canceled) {
		t.Fatalf("Backup() error = %v, want joined archive conflict and context.Canceled", backupErr)
	}
	if !strings.Contains(backupErr.Error(), "finalize archive") {
		t.Fatalf("Backup() error = %v, want Finalize stage", backupErr)
	}
	if got := len(dumpCommands(fake)); got != 1 {
		t.Fatalf("mysqldump command count = %d, want 1", got)
	}
	select {
	case <-runnerStarted:
	default:
		t.Fatal("mysqldump Hook did not start")
	}
	select {
	case observed := <-runnerCanceled:
		if !errors.Is(observed, context.Canceled) {
			t.Fatalf("runner context error = %v, want context.Canceled", observed)
		}
	default:
		t.Fatal("mysqldump Hook did not observe dump-context cancellation")
	}
	if got := readGzip(t, existing.Archive); got != "original dump" {
		t.Fatalf("existing archive = %q, want original contents", got)
	}
}

func TestBackupPrunesOnlyArchivesOlderThanRetentionCutoff(t *testing.T) {
	root := t.TempDir()
	oldAt := backupTestAt.AddDate(0, 0, -5)
	old, err := archive.New().Finalize(root, "old_app", strings.NewReader("old dump"), archive.Manifest{}, oldAt)
	if err != nil {
		t.Fatalf("seed Finalize() error = %v", err)
	}
	fake := successfulBackupRunner("8.0.42", "8.0.42", "new dump")
	service := NewService(fake, archive.New(), lock.Noop())

	result, err := service.Backup(context.Background(), Request{
		Root:          root,
		Connection:    testConnection("app"),
		RetentionDays: 3,
		At:            backupTestAt,
	})
	if err != nil {
		t.Fatalf("Backup() error = %v", err)
	}
	if got, want := result.Pruned, []archive.Result{old}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Backup() pruned = %#v, want %#v", got, want)
	}
	for _, path := range []string{old.Archive, old.Checksum, old.Manifest} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("old artifact %q still exists or stat failed: %v", path, err)
		}
	}
	if len(result.Items) != 1 {
		t.Fatalf("Backup() items = %d, want new archive", len(result.Items))
	}
	if _, err := os.Stat(result.Items[0].Result.Archive); err != nil {
		t.Fatalf("new archive stat error = %v", err)
	}
}

func TestListFiltersByDatabaseAndVerifyPreservesTamperError(t *testing.T) {
	root := t.TempDir()
	archives := archive.New()
	app, err := archives.Finalize(root, "app", strings.NewReader("app dump"), archive.Manifest{}, backupTestAt)
	if err != nil {
		t.Fatalf("app Finalize() error = %v", err)
	}
	_, err = archives.Finalize(root, "logs", strings.NewReader("logs dump"), archive.Manifest{}, backupTestAt)
	if err != nil {
		t.Fatalf("logs Finalize() error = %v", err)
	}
	service := NewService(nil, archives, lock.Noop())

	items, err := service.List(root, "app")
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	if got, want := itemDatabases(items), []string{"app"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("List() databases = %#v, want %#v", got, want)
	}
	file, err := os.OpenFile(app.Archive, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatalf("os.OpenFile() error = %v", err)
	}
	if _, err := io.WriteString(file, "tampered"); err != nil {
		_ = file.Close()
		t.Fatalf("tamper write error = %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("tamper close error = %v", err)
	}

	_, err = service.Verify(app.Archive)
	if !errors.Is(err, archive.ErrChecksumMismatch) {
		t.Fatalf("Verify() error = %v, want ErrChecksumMismatch", err)
	}
}

func TestBackupJoinsReleaseErrorWithOperationError(t *testing.T) {
	operationErr := errors.New("dump operation failed")
	releaseErr := errors.New("lock release failed")
	fake := successfulBackupRunner("8.0.42", "8.0.42", "partial")
	fake.Hook = func(_ context.Context, command runner.Command) (runner.Result, error) {
		if isServerVersionCommand(command) {
			return runner.Result{Stdout: "8.0.42"}, nil
		}
		if isDumpVersionCommand(command) {
			return runner.Result{Stdout: "8.0.42"}, nil
		}
		return runner.Result{Stdout: "partial"}, operationErr
	}
	handle := &recordingHandle{err: releaseErr}
	service := NewService(fake, archive.New(), &recordingLocker{handle: handle})

	_, err := service.Backup(context.Background(), Request{
		Root:       t.TempDir(),
		Connection: testConnection("app"),
		At:         backupTestAt,
	})
	if !errors.Is(err, operationErr) || !errors.Is(err, releaseErr) {
		t.Fatalf("Backup() error = %v, want joined operation and release errors", err)
	}
	if handle.releaseCount != 1 {
		t.Fatalf("Release() count = %d, want 1", handle.releaseCount)
	}
}

func TestBackupUsesCurrentUTCTimeWhenAtIsZero(t *testing.T) {
	fake := successfulBackupRunner("8.0.42", "8.0.42", "dump")
	service := NewService(fake, archive.New(), lock.Noop())
	before := time.Now().UTC().Add(-time.Second)

	result, err := service.Backup(context.Background(), Request{
		Root:       t.TempDir(),
		Connection: testConnection("app"),
	})
	after := time.Now().UTC().Add(time.Second)
	if err != nil {
		t.Fatalf("Backup() error = %v", err)
	}
	got := result.Items[0].Metadata.CreatedAt
	if got.Location() != time.UTC || got.Before(before) || got.After(after) {
		t.Fatalf("manifest created_at = %v, want current UTC between %v and %v", got, before, after)
	}
}

type recordingLocker struct {
	paths  []string
	handle lock.Handle
	err    error
}

func (locker *recordingLocker) Acquire(path string) (lock.Handle, error) {
	locker.paths = append(locker.paths, path)
	if locker.err != nil {
		return nil, locker.err
	}
	if locker.handle == nil {
		locker.handle = &recordingHandle{}
	}
	return locker.handle, nil
}

type recordingHandle struct {
	releaseCount int
	err          error
}

func (handle *recordingHandle) Release() error {
	handle.releaseCount++
	return handle.err
}

func successfulBackupRunner(serverVersion, toolVersion, dump string) *testutil.FakeRunner {
	return &testutil.FakeRunner{Hook: func(_ context.Context, command runner.Command) (runner.Result, error) {
		switch {
		case isServerVersionCommand(command):
			return runner.Result{Stdout: serverVersion + "\n"}, nil
		case isDumpVersionCommand(command):
			return runner.Result{Stdout: toolVersion + "\n"}, nil
		case filepath.Base(command.Name) == "mysqldump", filepath.Base(command.Name) == "mysqldump-custom":
			return runner.Result{Stdout: dump}, nil
		default:
			return runner.Result{}, errors.New("unexpected command: " + filepath.Base(command.Name))
		}
	}}
}

func testConnection(database string) mysql.Database {
	return mysql.Database{Host: "db.internal", Port: 3307, User: "backup", Name: database}
}

func isServerVersionCommand(command runner.Command) bool {
	return filepath.Base(command.Name) == "mysql" && commandQuery(command) == "SELECT VERSION()"
}

func isDumpVersionCommand(command runner.Command) bool {
	return strings.HasPrefix(filepath.Base(command.Name), "mysqldump") && reflect.DeepEqual(command.Args, []string{"--version"})
}

func commandQuery(command runner.Command) string {
	for _, arg := range command.Args {
		if strings.HasPrefix(arg, "--execute=") {
			return strings.TrimPrefix(arg, "--execute=")
		}
	}
	return ""
}

func onlyDumpCommand(t *testing.T, fake *testutil.FakeRunner) runner.Command {
	t.Helper()
	commands := dumpCommands(fake)
	if len(commands) != 1 {
		t.Fatalf("dump command count = %d, want 1; calls = %#v", len(commands), fake.Calls)
	}
	return commands[0]
}

func dumpCommands(fake *testutil.FakeRunner) []runner.Command {
	commands := make([]runner.Command, 0)
	for _, command := range fake.Calls {
		if strings.HasPrefix(filepath.Base(command.Name), "mysqldump") && !isDumpVersionCommand(command) {
			commands = append(commands, command)
		}
	}
	return commands
}

func dumpDatabases(t *testing.T, fake *testutil.FakeRunner) []string {
	t.Helper()
	var databases []string
	for _, command := range dumpCommands(fake) {
		for index, arg := range command.Args {
			if arg == "--databases" && index+1 < len(command.Args) {
				databases = append(databases, command.Args[index+1])
				break
			}
		}
	}
	return databases
}

func hasQuery(fake *testutil.FakeRunner, query string) bool {
	for _, command := range fake.Calls {
		if commandQuery(command) == query {
			return true
		}
	}
	return false
}

func containsArg(args []string, want string) bool {
	for _, arg := range args {
		if arg == want {
			return true
		}
	}
	return false
}

func itemDatabases(items []archive.Item) []string {
	databases := make([]string, 0, len(items))
	for _, item := range items {
		databases = append(databases, item.Metadata.Database)
	}
	return databases
}

func readGzip(t *testing.T, path string) string {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatalf("os.Open(%q) error = %v", path, err)
	}
	defer func() {
		if err := file.Close(); err != nil {
			t.Errorf("close archive error = %v", err)
		}
	}()
	reader, err := gzip.NewReader(file)
	if err != nil {
		t.Fatalf("gzip.NewReader() error = %v", err)
	}
	contents, err := io.ReadAll(reader)
	if err != nil {
		_ = reader.Close()
		t.Fatalf("io.ReadAll() error = %v", err)
	}
	if err := reader.Close(); err != nil {
		t.Fatalf("gzip reader close error = %v", err)
	}
	return string(contents)
}

func assertArchiveTripletMissing(t *testing.T, root, database string, at time.Time) {
	t.Helper()
	path := archive.Path(root, database, at)
	paths := []string{
		path,
		path + ".sha256",
		strings.TrimSuffix(path, ".sql.gz") + ".manifest.json",
	}
	for _, artifact := range paths {
		if _, err := os.Lstat(artifact); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("artifact %q exists or stat failed after backup failure: %v", artifact, err)
		}
	}
}

var _ lock.Locker = (*recordingLocker)(nil)
var _ lock.Handle = (*recordingHandle)(nil)
