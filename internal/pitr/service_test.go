package pitr

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/taotecode/dumpguard-mysql/internal/archive"
	"github.com/taotecode/dumpguard-mysql/internal/mysql"
	"github.com/taotecode/dumpguard-mysql/internal/runner"
	"github.com/taotecode/dumpguard-mysql/internal/testutil"
)

const (
	testFrom       = "2026-07-15T09:00:00Z"
	testTo         = "2026-07-15T10:00:00Z"
	testCredential = "/secure/pitr-client.cnf"
)

var testBackupAt = time.Date(2026, time.July, 15, 8, 0, 0, 0, time.UTC)

func TestValidateWindowAcceptsCanonicalOffsetsAndRejectsInvalidValues(t *testing.T) {
	valid := []struct {
		name string
		from string
		to   string
	}{
		{name: "UTC", from: "2026-07-15T09:00:00Z", to: "2026-07-15T10:00:00Z"},
		{name: "different offsets", from: "2026-07-15T17:00:00+08:00", to: "2026-07-15T11:00:01+01:00"},
		{name: "negative offset", from: "2026-07-15T01:00:00-08:00", to: "2026-07-15T10:00:00Z"},
	}
	for _, test := range valid {
		t.Run("accept "+test.name, func(t *testing.T) {
			if err := ValidateWindow(test.from, test.to); err != nil {
				t.Fatalf("ValidateWindow(%q, %q) error = %v", test.from, test.to, err)
			}
		})
	}

	invalid := []struct {
		name string
		from string
		to   string
	}{
		{name: "empty", from: "", to: testTo},
		{name: "no timezone", from: "2026-07-15T09:00:00", to: testTo},
		{name: "space separator", from: "2026-07-15 09:00:00Z", to: testTo},
		{name: "fractional seconds", from: "2026-07-15T09:00:00.1Z", to: testTo},
		{name: "surrounding whitespace", from: " 2026-07-15T09:00:00Z", to: testTo},
		{name: "non-padded", from: "2026-7-15T09:00:00Z", to: testTo},
		{name: "invalid calendar day", from: "2026-02-30T09:00:00Z", to: testTo},
		{name: "equal", from: testFrom, to: testFrom},
		{name: "reversed", from: testTo, to: testFrom},
		{name: "same instant different offsets", from: "2026-07-15T09:00:00Z", to: "2026-07-15T10:00:00+01:00"},
	}
	for _, test := range invalid {
		t.Run("reject "+test.name, func(t *testing.T) {
			if err := ValidateWindow(test.from, test.to); err == nil {
				t.Fatalf("ValidateWindow(%q, %q) error = nil, want rejection", test.from, test.to)
			}
		})
	}
}

func TestPreviewAndApplyUseSamePrivateSQLFileAndSummary(t *testing.T) {
	sql := "BEGIN\nINSERT INTO widgets VALUES (1);\nCOMMIT/*!*/;\n"
	fixture := newPreviewFixture(t, sql)
	t.Setenv("MYSQL_PWD", "preview-password")
	t.Setenv("DUMPGUARD_DB_PASSWORD", "dumpguard-password")
	t.Setenv("TZ", "Asia/Shanghai")

	preview, err := fixture.service.Preview(context.Background(), fixture.request)
	if err != nil {
		t.Fatalf("Preview() error = %v", err)
	}
	if preview.SQLFile == "" || !filepath.IsAbs(preview.SQLFile) {
		t.Fatalf("Preview().SQLFile = %q, want retained absolute path", preview.SQLFile)
	}
	assertMode(t, filepath.Dir(preview.SQLFile), 0o700)
	assertMode(t, preview.SQLFile, 0o600)
	wantSHA := digestString(sql)
	if preview.SQLSHA256 != wantSHA || preview.Lines != 3 || preview.Transactions != 1 {
		t.Fatalf("Preview() = %#v, want SHA %q, 3 lines, 1 transaction", preview, wantSHA)
	}
	if got := string(readFile(t, preview.SQLFile)); got != sql {
		t.Fatalf("preview SQL = %q, want %q", got, sql)
	}

	previewCommand := fixture.fake.Calls[0]
	if got, want := filepath.Base(previewCommand.Name), "mysqlbinlog"; got != want {
		t.Fatalf("Preview command = %q, want %q", got, want)
	}
	assertSafeEnvironment(t, previewCommand.Env)
	if got := argWithPrefix(previewCommand.Args, "--start-datetime="); got != "--start-datetime=2026-07-15 09:00:00" {
		t.Fatalf("start datetime arg = %q, want UTC conversion", got)
	}
	if got := argWithPrefix(previewCommand.Args, "--stop-datetime="); got != "--stop-datetime=2026-07-15 10:00:00" {
		t.Fatalf("stop datetime arg = %q, want UTC conversion", got)
	}

	apply, err := fixture.service.Apply(context.Background(), Request{
		Database:          fixture.request.Database,
		SQLFile:           preview.SQLFile,
		ExpectedSQLSHA256: strings.ToUpper(preview.SQLSHA256),
	})
	if err != nil {
		t.Fatalf("Apply() error = %v", err)
	}
	if !reflect.DeepEqual(apply, preview) {
		t.Fatalf("Apply() = %#v, want preview result %#v", apply, preview)
	}
	if len(fixture.fake.Calls) != 2 {
		t.Fatalf("runner calls = %d, want mysqlbinlog and mysql", len(fixture.fake.Calls))
	}
	applyCommand := fixture.fake.Calls[1]
	if got, want := filepath.Base(applyCommand.Name), "mysql"; got != want {
		t.Fatalf("Apply command = %q, want %q", got, want)
	}
	if applyCommand.Stdin == nil {
		t.Fatal("Apply command stdin = nil, want verified SQL descriptor")
	}
	assertSafeEnvironment(t, applyCommand.Env)
}

func TestPreviewSelectsLatestValidManifestNotAfterFrom(t *testing.T) {
	archives := archive.New()
	root := t.TempDir()
	seedArchive(t, archives, root, testBackupAt.Add(-2*time.Hour), "mysql-bin.000001", 11)
	invalid := seedArchive(t, archives, root, testBackupAt.Add(-time.Hour), "mysql-bin.000002", 22)
	appendFile(t, invalid.Archive, "tamper")
	seedArchive(t, archives, root, testBackupAt.Add(30*time.Minute), "mysql-bin.000003", 33)
	seedArchive(t, archives, root, testBackupAt.Add(2*time.Hour), "mysql-bin.000004", 44)
	binlogDir := t.TempDir()
	for _, name := range []string{"mysql-bin.000003", "mysql-bin.000004"} {
		writePrivateFile(t, filepath.Join(binlogDir, name), "binlog")
	}
	fake := &testutil.FakeRunner{Result: runner.Result{Stdout: "COMMIT/*!*/;\n"}}
	service := NewService(fake, privateTempFactory(t))
	service.Archives = archives
	service.Client.CredentialFile = testCredential

	_, err := service.Preview(context.Background(), Request{
		Database:   testDatabase(),
		BackupRoot: root,
		From:       testFrom,
		To:         testTo,
		BinlogDir:  binlogDir,
	})
	if err != nil {
		t.Fatalf("Preview() error = %v", err)
	}
	command := onlyCall(t, fake)
	canonicalBinlogDir := canonicalPath(t, binlogDir)
	if got := argWithPrefix(command.Args, "--start-position="); got != "--start-position=33" {
		t.Fatalf("start position arg = %q, want latest eligible valid backup position", got)
	}
	if got := filesAfterTerminator(t, command.Args); !reflect.DeepEqual(got, []string{
		filepath.Join(canonicalBinlogDir, "mysql-bin.000003"),
		filepath.Join(canonicalBinlogDir, "mysql-bin.000004"),
	}) {
		t.Fatalf("binlog files = %#v, want sequence starting at selected manifest", got)
	}
}

func TestPreviewDoesNotFallBackWhenSelectedManifestCoordinatesAreInvalid(t *testing.T) {
	tests := []struct {
		name     string
		file     string
		position uint64
	}{
		{name: "missing file", position: 4},
		{name: "unsafe file", file: "../mysql-bin.000002", position: 4},
		{name: "not numbered", file: "mysql-bin-current", position: 4},
		{name: "zero position", file: "mysql-bin.000002"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			archives := archive.New()
			root := t.TempDir()
			seedArchive(t, archives, root, testBackupAt.Add(-time.Hour), "mysql-bin.000001", 4)
			seedArchive(t, archives, root, testBackupAt, test.file, test.position)
			binlogDir := t.TempDir()
			writePrivateFile(t, filepath.Join(binlogDir, "mysql-bin.000001"), "binlog")
			fake := &testutil.FakeRunner{}
			service := NewService(fake, privateTempFactory(t))
			service.Archives = archives

			_, err := service.Preview(context.Background(), Request{
				Database: testDatabase(), BackupRoot: root,
				From: testFrom, To: testTo, BinlogDir: binlogDir,
			})
			if err == nil {
				t.Fatal("Preview() error = nil, want selected-coordinate rejection")
			}
			if len(fake.Calls) != 0 {
				t.Fatalf("runner calls = %#v, want no fallback execution", fake.Calls)
			}
		})
	}
}

func TestPreviewRejectsMissingValidBackupAndCanceledContext(t *testing.T) {
	root := t.TempDir()
	binlogDir := t.TempDir()
	fake := &testutil.FakeRunner{}
	service := NewService(fake, privateTempFactory(t))
	request := Request{Database: testDatabase(), BackupRoot: root, From: testFrom, To: testTo, BinlogDir: binlogDir}

	if _, err := service.Preview(context.Background(), request); err == nil {
		t.Fatal("Preview(no backup) error = nil, want rejection")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := service.Preview(ctx, request); !errors.Is(err, context.Canceled) {
		t.Fatalf("Preview(canceled) error = %v, want context.Canceled", err)
	}
	if len(fake.Calls) != 0 {
		t.Fatalf("runner calls = %#v, want none", fake.Calls)
	}
}

func TestPreviewEnumeratesCanonicalContinuousBinlogsNumerically(t *testing.T) {
	archives := archive.New()
	root := t.TempDir()
	seedArchive(t, archives, root, testBackupAt, "mysql-bin.000008", 88)
	realDir := t.TempDir()
	for _, name := range []string{
		"mysql-bin.000010", "mysql-bin.000008", "mysql-bin.000009",
		"mysql-bin.00007", "mysql-bin.000011.extra", "other.000011", "README",
	} {
		writePrivateFile(t, filepath.Join(realDir, name), "binlog")
	}
	linkParent := t.TempDir()
	linkedDir := filepath.Join(linkParent, "binlogs")
	if err := os.Symlink(realDir, linkedDir); err != nil {
		t.Fatalf("os.Symlink(binlog directory) error = %v", err)
	}
	fake := &testutil.FakeRunner{Result: runner.Result{Stdout: "COMMIT/*!*/;\n"}}
	service := NewService(fake, privateTempFactory(t))
	service.Archives = archives

	_, err := service.Preview(context.Background(), Request{
		Database: testDatabase(), BackupRoot: root,
		From: testFrom, To: testTo, BinlogDir: linkedDir,
	})
	if err != nil {
		t.Fatalf("Preview() error = %v", err)
	}
	canonicalRealDir := canonicalPath(t, realDir)
	want := []string{
		filepath.Join(canonicalRealDir, "mysql-bin.000008"),
		filepath.Join(canonicalRealDir, "mysql-bin.000009"),
		filepath.Join(canonicalRealDir, "mysql-bin.000010"),
	}
	if got := filesAfterTerminator(t, onlyCall(t, fake).Args); !reflect.DeepEqual(got, want) {
		t.Fatalf("binlog files = %#v, want canonical numeric sequence %#v", got, want)
	}
}

func TestPreviewRejectsMissingGapAndNonRegularMatchingBinlogs(t *testing.T) {
	tests := []struct {
		name  string
		setup func(t *testing.T, directory string)
	}{
		{
			name: "start missing",
			setup: func(t *testing.T, directory string) {
				writePrivateFile(t, filepath.Join(directory, "mysql-bin.000009"), "binlog")
			},
		},
		{
			name: "gap",
			setup: func(t *testing.T, directory string) {
				writePrivateFile(t, filepath.Join(directory, "mysql-bin.000008"), "binlog")
				writePrivateFile(t, filepath.Join(directory, "mysql-bin.000010"), "binlog")
			},
		},
		{
			name: "symlink",
			setup: func(t *testing.T, directory string) {
				writePrivateFile(t, filepath.Join(directory, "mysql-bin.000008"), "binlog")
				target := filepath.Join(directory, "unrelated")
				writePrivateFile(t, target, "binlog")
				if err := os.Symlink(target, filepath.Join(directory, "mysql-bin.000009")); err != nil {
					t.Fatalf("os.Symlink() error = %v", err)
				}
			},
		},
		{
			name: "FIFO",
			setup: func(t *testing.T, directory string) {
				writePrivateFile(t, filepath.Join(directory, "mysql-bin.000008"), "binlog")
				if err := syscall.Mkfifo(filepath.Join(directory, "mysql-bin.000009"), 0o600); err != nil {
					t.Fatalf("syscall.Mkfifo() error = %v", err)
				}
			},
		},
		{
			name: "directory",
			setup: func(t *testing.T, directory string) {
				writePrivateFile(t, filepath.Join(directory, "mysql-bin.000008"), "binlog")
				if err := os.Mkdir(filepath.Join(directory, "mysql-bin.000009"), 0o700); err != nil {
					t.Fatalf("os.Mkdir() error = %v", err)
				}
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			archives := archive.New()
			root := t.TempDir()
			seedArchive(t, archives, root, testBackupAt, "mysql-bin.000008", 4)
			binlogDir := t.TempDir()
			test.setup(t, binlogDir)
			fake := &testutil.FakeRunner{}
			service := NewService(fake, privateTempFactory(t))
			service.Archives = archives

			_, err := service.Preview(context.Background(), Request{
				Database: testDatabase(), BackupRoot: root,
				From: testFrom, To: testTo, BinlogDir: binlogDir,
			})
			if err == nil {
				t.Fatal("Preview() error = nil, want binlog rejection")
			}
			if len(fake.Calls) != 0 {
				t.Fatalf("runner calls = %#v, want none", fake.Calls)
			}
		})
	}
}

func TestPreviewKeepsLeadingDashBinlogBasenameAfterTerminator(t *testing.T) {
	archives := archive.New()
	root := t.TempDir()
	seedArchive(t, archives, root, testBackupAt, "-mysql.000001", 4)
	binlogDir := t.TempDir()
	writePrivateFile(t, filepath.Join(binlogDir, "-mysql.000001"), "binlog")
	fake := &testutil.FakeRunner{Result: runner.Result{Stdout: "COMMIT/*!*/;\n"}}
	service := NewService(fake, privateTempFactory(t))
	service.Archives = archives

	if _, err := service.Preview(context.Background(), Request{
		Database: testDatabase(), BackupRoot: root,
		From: testFrom, To: testTo, BinlogDir: binlogDir,
	}); err != nil {
		t.Fatalf("Preview() error = %v", err)
	}
	command := onlyCall(t, fake)
	files := filesAfterTerminator(t, command.Args)
	if len(files) != 1 || filepath.Base(files[0]) != "-mysql.000001" || !filepath.IsAbs(files[0]) {
		t.Fatalf("binlog file args = %#v, want absolute leading-dash basename after terminator", files)
	}
}

func TestPreviewCountsLongLinesNoFinalNewlineAndOnlyCommitBoundaries(t *testing.T) {
	longLine := strings.Repeat("x", 2<<20)
	sql := strings.Join([]string{
		longLine,
		" commit ; ",
		"COMMIT/*!*/;",
		"commit /*!*/;",
		"-- COMMIT;",
		"COMMIT WORK;",
		"INSERT INTO t VALUES ('COMMIT')",
	}, "\n")
	fixture := newPreviewFixture(t, sql)

	result, err := fixture.service.Preview(context.Background(), fixture.request)
	if err != nil {
		t.Fatalf("Preview() error = %v", err)
	}
	if result.Lines != 7 || result.Transactions != 3 || result.SQLSHA256 != digestString(sql) {
		t.Fatalf("Preview() = %#v, want 7 lines, 3 transactions, SHA %s", result, digestString(sql))
	}
}

func TestPreviewCommandFailureAndCancellationRetainPartialPrivateSQL(t *testing.T) {
	tests := []struct {
		name string
		run  func(t *testing.T, fixture previewFixture) error
	}{
		{
			name: "command failure",
			run: func(t *testing.T, fixture previewFixture) error {
				cause := errors.New("mysqlbinlog failed")
				fixture.fake.Err = cause
				_, err := fixture.service.Preview(context.Background(), fixture.request)
				if !errors.Is(err, cause) {
					t.Fatalf("Preview() error = %v, want cause", err)
				}
				return err
			},
		},
		{
			name: "context cancellation",
			run: func(t *testing.T, fixture previewFixture) error {
				ctx, cancel := context.WithCancel(context.Background())
				fixture.fake.Hook = func(_ context.Context, command runner.Command) (runner.Result, error) {
					if _, err := io.WriteString(command.Stdout, "partial\n"); err != nil {
						return runner.Result{}, err
					}
					cancel()
					return runner.Result{}, context.Canceled
				}
				_, err := fixture.service.Preview(ctx, fixture.request)
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("Preview() error = %v, want context.Canceled", err)
				}
				return err
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fixture := newPreviewFixture(t, "partial generated SQL\n")
			err := test.run(t, fixture)
			var failure *Failure
			if !errors.As(err, &failure) || failure.Stage != "generate SQL" || failure.SQLFile == "" {
				t.Fatalf("Preview() failure = %#v, want generate stage with retained SQL", failure)
			}
			info, statErr := os.Lstat(failure.SQLFile)
			if statErr != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
				t.Fatalf("retained SQL info = %#v, %v, want private regular file", info, statErr)
			}
		})
	}
}

func TestPreviewErrorsAndEnvironmentDoNotExposeCredentials(t *testing.T) {
	password := "preview-environment-secret"
	credential := "/secure/preview-sensitive-client.cnf"
	t.Setenv("MYSQL_PWD", password)
	t.Setenv("DUMPGUARD_DB_PASSWORD", "dumpguard-"+password)
	fixture := newPreviewFixture(t, "partial\n")
	fixture.service.Client.CredentialFile = credential
	cause := errors.New("failure mentions " + password + " and " + credential)
	fixture.fake.Err = cause

	_, err := fixture.service.Preview(context.Background(), fixture.request)
	if !errors.Is(err, cause) {
		t.Fatalf("Preview() error = %v, want preserved cause", err)
	}
	for _, secret := range []string{password, "dumpguard-" + password, credential} {
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("Preview() diagnostic leaked %q: %v", secret, err)
		}
	}
	assertSafeEnvironment(t, onlyCall(t, fixture.fake).Env)
}

func TestPreviewFailureRedactsCommandTimeSecretsAfterEnvironmentChanges(t *testing.T) {
	oldPassword := "preview-old-environment-secret"
	oldDumpguardPassword := "preview-old-dumpguard-secret"
	oldCredential := "/secure/preview-old-client.cnf"
	t.Setenv("MYSQL_PWD", oldPassword)
	t.Setenv("DUMPGUARD_DB_PASSWORD", oldDumpguardPassword)
	fixture := newPreviewFixture(t, "")
	fixture.service.Client.CredentialFile = oldCredential
	cause := errors.New(strings.Join([]string{oldPassword, oldDumpguardPassword, oldCredential}, " "))
	fixture.fake.Hook = func(_ context.Context, _ runner.Command) (runner.Result, error) {
		if err := os.Setenv("MYSQL_PWD", "preview-new-environment-secret"); err != nil {
			return runner.Result{}, err
		}
		if err := os.Setenv("DUMPGUARD_DB_PASSWORD", "preview-new-dumpguard-secret"); err != nil {
			return runner.Result{}, err
		}
		fixture.service.Client.CredentialFile = "/secure/preview-new-client.cnf"
		return runner.Result{}, cause
	}

	_, err := fixture.service.Preview(context.Background(), fixture.request)
	if !errors.Is(err, cause) {
		t.Fatalf("Preview() error = %v, want preserved cause", err)
	}
	for _, secret := range []string{oldPassword, oldDumpguardPassword, oldCredential} {
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("Preview() diagnostic leaked command-time secret %q: %v", secret, err)
		}
	}
}

func TestPreviewValidatesDatabasePathsAndOffsetConversionBeforeRunner(t *testing.T) {
	fixture := newPreviewFixture(t, "COMMIT/*!*/;\n")
	tests := []struct {
		name   string
		mutate func(*Request)
	}{
		{name: "unsafe database", mutate: func(request *Request) { request.Database.Name = "app/db" }},
		{name: "relative backup root", mutate: func(request *Request) { request.BackupRoot = "backups" }},
		{name: "relative binlog directory", mutate: func(request *Request) { request.BinlogDir = "binlogs" }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := fixture.request
			test.mutate(&request)
			if _, err := fixture.service.Preview(context.Background(), request); err == nil {
				t.Fatal("Preview() error = nil, want validation failure")
			}
			if len(fixture.fake.Calls) != 0 {
				t.Fatalf("runner calls = %#v, want none", fixture.fake.Calls)
			}
		})
	}

	fixture.request.From = "2026-07-15T17:00:00+08:00"
	fixture.request.To = "2026-07-15T19:30:00+08:00"
	if _, err := fixture.service.Preview(context.Background(), fixture.request); err != nil {
		t.Fatalf("Preview(offset window) error = %v", err)
	}
	command := onlyCall(t, fixture.fake)
	if got := argWithPrefix(command.Args, "--start-datetime="); got != "--start-datetime=2026-07-15 09:00:00" {
		t.Fatalf("start datetime = %q, want UTC conversion", got)
	}
	if got := argWithPrefix(command.Args, "--stop-datetime="); got != "--stop-datetime=2026-07-15 11:30:00" {
		t.Fatalf("stop datetime = %q, want UTC conversion", got)
	}
	for _, arg := range command.Args {
		if strings.Contains(arg, "remote-server") {
			t.Fatalf("mysqlbinlog args contain forbidden remote option %q", arg)
		}
	}
}

func TestPreviewValidatesCustomTempDirectoryAndFactoryErrors(t *testing.T) {
	factoryErr := errors.New("temporary storage unavailable")
	tests := []struct {
		name    string
		factory func(t *testing.T) TempDirFactory
		wantIs  error
	}{
		{
			name: "factory error",
			factory: func(t *testing.T) TempDirFactory {
				return func() (string, error) { return "", factoryErr }
			},
			wantIs: factoryErr,
		},
		{
			name: "relative directory",
			factory: func(t *testing.T) TempDirFactory {
				return func() (string, error) { return "relative", nil }
			},
		},
		{
			name: "symlink directory",
			factory: func(t *testing.T) TempDirFactory {
				target := privateTempDirectory(t)
				link := filepath.Join(t.TempDir(), "pitr-temp")
				if err := os.Symlink(target, link); err != nil {
					t.Fatalf("os.Symlink() error = %v", err)
				}
				return func() (string, error) { return link, nil }
			},
		},
		{
			name: "public directory",
			factory: func(t *testing.T) TempDirFactory {
				directory := t.TempDir()
				if err := os.Chmod(directory, 0o755); err != nil {
					t.Fatalf("os.Chmod() error = %v", err)
				}
				return func() (string, error) { return directory, nil }
			},
		},
		{
			name: "regular file",
			factory: func(t *testing.T) TempDirFactory {
				path := filepath.Join(t.TempDir(), "not-a-directory")
				writePrivateFile(t, path, "file")
				return func() (string, error) { return path, nil }
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fixture := newPreviewFixture(t, "COMMIT/*!*/;\n")
			fixture.service.TempFactory = test.factory(t)
			_, err := fixture.service.Preview(context.Background(), fixture.request)
			if err == nil {
				t.Fatal("Preview() error = nil, want temporary directory rejection")
			}
			if test.wantIs != nil && !errors.Is(err, test.wantIs) {
				t.Fatalf("Preview() error = %v, want errors.Is(%v)", err, test.wantIs)
			}
			if len(fixture.fake.Calls) != 0 {
				t.Fatalf("runner calls = %#v, want none", fixture.fake.Calls)
			}
		})
	}
}

func TestPreviewDefaultTempFactoryCreatesPrivateDirectoryAndSQL(t *testing.T) {
	fixture := newPreviewFixture(t, "COMMIT/*!*/;\n")
	fixture.service.TempFactory = defaultTempDirFactory

	result, err := fixture.service.Preview(context.Background(), fixture.request)
	if err != nil {
		t.Fatalf("Preview() error = %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(filepath.Dir(result.SQLFile)) })
	assertMode(t, filepath.Dir(result.SQLFile), 0o700)
	assertMode(t, result.SQLFile, 0o600)
}

func TestPreviewJoinsCommandWriteSyncAndCloseFailuresAndRetainsSQL(t *testing.T) {
	runErr := errors.New("mysqlbinlog primary failure")
	writeErr := errors.New("SQL write failure")
	syncErr := errors.New("SQL sync failure")
	closeErr := errors.New("SQL close failure")
	tests := []struct {
		name      string
		runnerErr error
		writeErr  error
		syncErr   error
		closeErr  error
		want      []error
	}{
		{name: "write", writeErr: writeErr, want: []error{runner.ErrOutput}},
		{name: "sync", syncErr: syncErr, want: []error{syncErr}},
		{name: "close", closeErr: closeErr, want: []error{closeErr}},
		{
			name:      "primary and finalization",
			runnerErr: runErr, syncErr: syncErr, closeErr: closeErr,
			want: []error{runErr, syncErr, closeErr},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fixture := newPreviewFixture(t, "partial SQL\n")
			fixture.fake.Err = test.runnerErr
			originalCreate := fixture.service.ops.createTemp
			fixture.service.ops.createTemp = func(directory, pattern string) (writeSyncCloser, error) {
				file, err := originalCreate(directory, pattern)
				if err != nil {
					return nil, err
				}
				return &failingWriteFile{
					writeSyncCloser: file,
					writeErr:        test.writeErr,
					syncErr:         test.syncErr,
					closeErr:        test.closeErr,
				}, nil
			}

			_, err := fixture.service.Preview(context.Background(), fixture.request)
			if err == nil {
				t.Fatal("Preview() error = nil, want injected failure")
			}
			for _, want := range test.want {
				if !errors.Is(err, want) {
					t.Fatalf("Preview() error = %v, want errors.Is(%v)", err, want)
				}
			}
			var failure *Failure
			if !errors.As(err, &failure) || failure.SQLFile == "" {
				t.Fatalf("Preview() failure = %#v, want retained SQL", failure)
			}
			assertMode(t, failure.SQLFile, 0o600)
		})
	}
}

func TestPreviewDoesNotClaimReplacedOrPublicSQLCanBeRetained(t *testing.T) {
	tests := []struct {
		name    string
		replace func(t *testing.T, path string)
	}{
		{
			name: "symlink",
			replace: func(t *testing.T, path string) {
				target := filepath.Join(t.TempDir(), "target.sql")
				writePrivateFile(t, target, "replacement")
				if err := os.Remove(path); err != nil {
					t.Fatalf("os.Remove() error = %v", err)
				}
				if err := os.Symlink(target, path); err != nil {
					t.Fatalf("os.Symlink() error = %v", err)
				}
			},
		},
		{
			name: "public regular file",
			replace: func(t *testing.T, path string) {
				if err := os.Chmod(path, 0o644); err != nil {
					t.Fatalf("os.Chmod() error = %v", err)
				}
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fixture := newPreviewFixture(t, "")
			cause := errors.New("mysqlbinlog failed after replacement")
			fixture.fake.Hook = func(_ context.Context, command runner.Command) (runner.Result, error) {
				file, ok := command.Stdout.(interface{ Name() string })
				if !ok {
					t.Fatalf("stdout = %T, want named file", command.Stdout)
				}
				test.replace(t, file.Name())
				return runner.Result{}, cause
			}

			_, err := fixture.service.Preview(context.Background(), fixture.request)
			if !errors.Is(err, cause) {
				t.Fatalf("Preview() error = %v, want cause", err)
			}
			var failure *Failure
			if !errors.As(err, &failure) || failure.SQLFile != "" {
				t.Fatalf("Preview() failure = %#v, want no unsafe retained path", failure)
			}
		})
	}
}

func TestApplyRequiresValidExpectedHashBeforeOpeningOrRunningMySQL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preview.sql")
	writePrivateFile(t, path, "COMMIT/*!*/;\n")
	tests := []string{"", "abc", strings.Repeat("g", 64), strings.Repeat("a", 63), strings.Repeat("a", 65), " " + strings.Repeat("a", 64)}
	for _, hash := range tests {
		t.Run(fmt.Sprintf("%q", hash), func(t *testing.T) {
			fake := &testutil.FakeRunner{}
			service := NewService(fake, nil)
			if _, err := service.Apply(context.Background(), Request{
				Database: testDatabase(), SQLFile: path, ExpectedSQLSHA256: hash,
			}); err == nil {
				t.Fatal("Apply() error = nil, want hash rejection")
			}
			if len(fake.Calls) != 0 {
				t.Fatalf("mysql calls = %#v, want none", fake.Calls)
			}
		})
	}
}

func TestApplyRejectsHashMismatchWithoutMySQL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preview.sql")
	writePrivateFile(t, path, "COMMIT/*!*/;\n")
	fake := &testutil.FakeRunner{}
	service := NewService(fake, nil)

	_, err := service.Apply(context.Background(), Request{
		Database: testDatabase(), SQLFile: path, ExpectedSQLSHA256: strings.Repeat("0", 64),
	})
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "sha-256") {
		t.Fatalf("Apply() error = %v, want SHA-256 mismatch", err)
	}
	if len(fake.Calls) != 0 {
		t.Fatalf("mysql calls = %#v, want none", fake.Calls)
	}
}

func TestApplyRejectsUnsafeSQLKindsAndPermissionsWithoutMySQL(t *testing.T) {
	tests := []struct {
		name  string
		setup func(t *testing.T) string
	}{
		{
			name:  "relative",
			setup: func(t *testing.T) string { return "preview.sql" },
		},
		{
			name: "symlink",
			setup: func(t *testing.T) string {
				dir := t.TempDir()
				target := filepath.Join(dir, "target.sql")
				writePrivateFile(t, target, "COMMIT/*!*/;\n")
				link := filepath.Join(dir, "preview.sql")
				if err := os.Symlink(target, link); err != nil {
					t.Fatalf("os.Symlink() error = %v", err)
				}
				return link
			},
		},
		{
			name: "FIFO",
			setup: func(t *testing.T) string {
				path := filepath.Join(t.TempDir(), "preview.sql")
				if err := syscall.Mkfifo(path, 0o600); err != nil {
					t.Fatalf("syscall.Mkfifo() error = %v", err)
				}
				return path
			},
		},
		{
			name:  "directory",
			setup: func(t *testing.T) string { return t.TempDir() },
		},
		{
			name: "group readable",
			setup: func(t *testing.T) string {
				path := filepath.Join(t.TempDir(), "preview.sql")
				writePrivateFile(t, path, "COMMIT/*!*/;\n")
				if err := os.Chmod(path, 0o640); err != nil {
					t.Fatalf("os.Chmod() error = %v", err)
				}
				return path
			},
		},
		{
			name: "world accessible",
			setup: func(t *testing.T) string {
				path := filepath.Join(t.TempDir(), "preview.sql")
				writePrivateFile(t, path, "COMMIT/*!*/;\n")
				if err := os.Chmod(path, 0o604); err != nil {
					t.Fatalf("os.Chmod() error = %v", err)
				}
				return path
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			path := test.setup(t)
			fake := &testutil.FakeRunner{}
			service := NewService(fake, nil)
			_, err := service.Apply(context.Background(), Request{
				Database: testDatabase(), SQLFile: path, ExpectedSQLSHA256: strings.Repeat("0", 64),
			})
			if err == nil {
				t.Fatal("Apply() error = nil, want unsafe SQL rejection")
			}
			if len(fake.Calls) != 0 {
				t.Fatalf("mysql calls = %#v, want none", fake.Calls)
			}
		})
	}
}

func TestApplyUsesVerifiedSnapshotDescriptorAsMySQLStdin(t *testing.T) {
	sql := "BEGIN\nCOMMIT/*!*/;\n"
	path := filepath.Join(t.TempDir(), "preview.sql")
	writePrivateFile(t, path, sql)
	fake := &testutil.FakeRunner{}
	service := NewService(fake, nil)
	var opened readSeekStatCloser
	originalOpen := service.ops.openRead
	service.ops.openRead = func(path string) (readSeekStatCloser, error) {
		file, err := originalOpen(path)
		opened = file
		return file, err
	}
	fake.Hook = func(_ context.Context, command runner.Command) (runner.Result, error) {
		if command.Stdin == opened {
			t.Fatalf("mysql stdin = original descriptor %T %p, want private snapshot", command.Stdin, command.Stdin)
		}
		contents, err := io.ReadAll(command.Stdin)
		if err != nil {
			t.Fatalf("io.ReadAll(mysql stdin) error = %v", err)
		}
		if got := string(contents); got != sql {
			t.Fatalf("mysql stdin = %q, want %q", got, sql)
		}
		return runner.Result{}, nil
	}

	result, err := service.Apply(context.Background(), Request{
		Database: testDatabase(), SQLFile: path, ExpectedSQLSHA256: digestString(sql),
	})
	if err != nil {
		t.Fatalf("Apply() error = %v", err)
	}
	if result.Lines != 2 || result.Transactions != 1 || result.SQLSHA256 != digestString(sql) {
		t.Fatalf("Apply() = %#v, want matching streamed summary", result)
	}
}

func TestApplyUsesUnlinkedSnapshotWhenOriginalIsModifiedDuringMySQLRun(t *testing.T) {
	trustedSQL := "BEGIN\nCOMMIT/*!*/;\n"
	replacementSQL := "DROP DATABASE app;\n"
	directory := t.TempDir()
	path := filepath.Join(directory, "preview.sql")
	writePrivateFile(t, path, trustedSQL)
	fake := &testutil.FakeRunner{}
	service := NewService(fake, privateTempFactory(t))
	var appliedSQL string
	var snapshotPathStillExists bool
	fake.Hook = func(_ context.Context, command runner.Command) (runner.Result, error) {
		named, ok := command.Stdin.(interface{ Name() string })
		if !ok {
			return runner.Result{}, fmt.Errorf("mysql stdin %T has no Name method", command.Stdin)
		}
		_, statErr := os.Lstat(named.Name())
		snapshotPathStillExists = statErr == nil
		if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
			return runner.Result{}, statErr
		}
		if err := os.WriteFile(path, []byte(replacementSQL), 0o600); err != nil {
			return runner.Result{}, err
		}
		contents, err := io.ReadAll(command.Stdin)
		appliedSQL = string(contents)
		return runner.Result{}, err
	}

	_, err := service.Apply(context.Background(), Request{
		Database: testDatabase(), SQLFile: path, ExpectedSQLSHA256: digestString(trustedSQL),
	})
	if appliedSQL != trustedSQL {
		t.Fatalf("mysql stdin = %q, want verified snapshot %q", appliedSQL, trustedSQL)
	}
	if snapshotPathStillExists {
		t.Fatal("mysql snapshot path still exists during execution, want unlinked descriptor")
	}
	var failure *Failure
	if !errors.As(err, &failure) || failure.Stage != "validate applied SQL" || failure.SQLFile != "" {
		t.Fatalf("Apply() error/failure = %v / %#v, want changed original path rejection", err, failure)
	}
	if got := string(readFile(t, path)); got != replacementSQL {
		t.Fatalf("original SQL after injected write = %q, want %q", got, replacementSQL)
	}
}

func TestApplyCleansPrivateSnapshotAfterMySQLFailure(t *testing.T) {
	sql := "COMMIT/*!*/;\n"
	path := filepath.Join(t.TempDir(), "preview.sql")
	writePrivateFile(t, path, sql)
	snapshotDirectory := privateTempDirectory(t)
	cause := errors.New("injected mysql failure")
	fake := &testutil.FakeRunner{Err: cause}
	service := NewService(fake, func() (string, error) { return snapshotDirectory, nil })

	_, err := service.Apply(context.Background(), Request{
		Database: testDatabase(), SQLFile: path, ExpectedSQLSHA256: digestString(sql),
	})
	if !errors.Is(err, cause) {
		t.Fatalf("Apply() error = %v, want mysql failure", err)
	}
	if _, statErr := os.Stat(snapshotDirectory); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("snapshot directory stat error = %v, want removal", statErr)
	}
	if got := string(readFile(t, path)); got != sql {
		t.Fatalf("original SQL = %q, want retained %q", got, sql)
	}
}

func TestApplyRejectsSnapshotDirectoryContainingOriginalSQL(t *testing.T) {
	sql := "COMMIT/*!*/;\n"
	directory := privateTempDirectory(t)
	path := filepath.Join(directory, "preview.sql")
	writePrivateFile(t, path, sql)
	fake := &testutil.FakeRunner{}
	service := NewService(fake, func() (string, error) { return directory, nil })

	_, err := service.Apply(context.Background(), Request{
		Database: testDatabase(), SQLFile: path, ExpectedSQLSHA256: digestString(sql),
	})
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "contains the original") {
		t.Fatalf("Apply() error = %v, want unsafe snapshot-directory rejection", err)
	}
	if len(fake.Calls) != 0 {
		t.Fatalf("mysql calls = %#v, want none", fake.Calls)
	}
	if got := string(readFile(t, path)); got != sql {
		t.Fatalf("original SQL = %q, want retained %q", got, sql)
	}
}

func TestApplySnapshotCleanupErrorsArePreserved(t *testing.T) {
	sql := "COMMIT/*!*/;\n"
	path := filepath.Join(t.TempDir(), "preview.sql")
	writePrivateFile(t, path, sql)

	t.Run("unlink failure prevents mysql", func(t *testing.T) {
		unlinkErr := errors.New("injected snapshot unlink failure")
		fake := &testutil.FakeRunner{}
		service := NewService(fake, privateTempFactory(t))
		service.ops.remove = func(string) error { return unlinkErr }

		_, err := service.Apply(context.Background(), Request{
			Database: testDatabase(), SQLFile: path, ExpectedSQLSHA256: digestString(sql),
		})
		if !errors.Is(err, unlinkErr) {
			t.Fatalf("Apply() error = %v, want unlink error", err)
		}
		if len(fake.Calls) != 0 {
			t.Fatalf("mysql calls = %#v, want none", fake.Calls)
		}
		var failure *Failure
		if !errors.As(err, &failure) || failure.SQLFile != path {
			t.Fatalf("Apply() failure = %#v, want retained original SQL", failure)
		}
	})

	t.Run("directory cleanup joins mysql failure", func(t *testing.T) {
		mysqlErr := errors.New("injected mysql failure")
		cleanupErr := errors.New("injected snapshot directory cleanup failure")
		fake := &testutil.FakeRunner{Err: mysqlErr}
		service := NewService(fake, privateTempFactory(t))
		service.ops.removeAll = func(string) error { return cleanupErr }

		_, err := service.Apply(context.Background(), Request{
			Database: testDatabase(), SQLFile: path, ExpectedSQLSHA256: digestString(sql),
		})
		if !errors.Is(err, mysqlErr) || !errors.Is(err, cleanupErr) {
			t.Fatalf("Apply() error = %v, want mysql and cleanup errors", err)
		}
		var failure *Failure
		if !errors.As(err, &failure) || failure.SQLFile != path {
			t.Fatalf("Apply() failure = %#v, want retained original SQL", failure)
		}
	})
}

func TestApplyRejectsPathIdentityReplacement(t *testing.T) {
	trustedSQL := "COMMIT/*!*/;\n"
	directory := t.TempDir()
	path := filepath.Join(directory, "preview.sql")
	replacement := filepath.Join(directory, "replacement.sql")
	writePrivateFile(t, path, trustedSQL)
	writePrivateFile(t, replacement, "DROP DATABASE app;\n")
	fake := &testutil.FakeRunner{}
	service := NewService(fake, nil)
	originalOpen := service.ops.openRead
	service.ops.openRead = func(openPath string) (readSeekStatCloser, error) {
		if err := os.Rename(openPath, openPath+".trusted"); err != nil {
			return nil, err
		}
		if err := os.Rename(replacement, openPath); err != nil {
			return nil, err
		}
		return originalOpen(openPath)
	}

	_, err := service.Apply(context.Background(), Request{
		Database: testDatabase(), SQLFile: path, ExpectedSQLSHA256: digestString(trustedSQL),
	})
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "identity") {
		t.Fatalf("Apply() error = %v, want identity replacement rejection", err)
	}
	if len(fake.Calls) != 0 {
		t.Fatalf("mysql calls = %#v, want none", fake.Calls)
	}
}

func TestApplyRejectsPathReplacementDuringMySQLRun(t *testing.T) {
	sql := "COMMIT/*!*/;\n"
	directory := t.TempDir()
	path := filepath.Join(directory, "preview.sql")
	writePrivateFile(t, path, sql)
	fake := &testutil.FakeRunner{}
	service := NewService(fake, nil)
	fake.Hook = func(_ context.Context, command runner.Command) (runner.Result, error) {
		if _, err := io.Copy(io.Discard, command.Stdin); err != nil {
			return runner.Result{}, err
		}
		if err := os.Rename(path, path+".trusted"); err != nil {
			return runner.Result{}, err
		}
		if err := os.WriteFile(path, []byte("different private SQL\n"), 0o600); err != nil {
			return runner.Result{}, err
		}
		return runner.Result{}, nil
	}

	_, err := service.Apply(context.Background(), Request{
		Database: testDatabase(), SQLFile: path, ExpectedSQLSHA256: digestString(sql),
	})
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "verified file") {
		t.Fatalf("Apply() error = %v, want post-run identity replacement rejection", err)
	}
	var failure *Failure
	if !errors.As(err, &failure) || failure.Stage != "validate applied SQL" || failure.SQLFile != "" {
		t.Fatalf("Apply() failure = %#v, want validation stage without stale path", failure)
	}
}

func TestApplyMySQLFailureAndCancellationRetainOriginalSQL(t *testing.T) {
	sql := "COMMIT/*!*/;\n"
	tests := []struct {
		name string
		err  error
	}{
		{name: "mysql failure", err: errors.New("mysql failed")},
		{name: "context cancellation", err: context.Canceled},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "preview.sql")
			writePrivateFile(t, path, sql)
			fake := &testutil.FakeRunner{Err: test.err}
			service := NewService(fake, nil)

			_, err := service.Apply(context.Background(), Request{
				Database: testDatabase(), SQLFile: path, ExpectedSQLSHA256: digestString(sql),
			})
			if !errors.Is(err, test.err) {
				t.Fatalf("Apply() error = %v, want %v", err, test.err)
			}
			var failure *Failure
			if !errors.As(err, &failure) || failure.Stage != "apply SQL" || failure.SQLFile != path {
				t.Fatalf("Apply() failure = %#v, want apply stage and original SQL", failure)
			}
			if got := string(readFile(t, path)); got != sql {
				t.Fatalf("retained SQL = %q, want %q", got, sql)
			}
		})
	}
}

func TestApplyPreCanceledContextReturnsFailureWithTrustedSQL(t *testing.T) {
	sql := "COMMIT/*!*/;\n"
	path := filepath.Join(t.TempDir(), "preview.sql")
	writePrivateFile(t, path, sql)
	fake := &testutil.FakeRunner{}
	service := NewService(fake, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := service.Apply(ctx, Request{
		Database: testDatabase(), SQLFile: path, ExpectedSQLSHA256: digestString(sql),
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Apply() error = %v, want context.Canceled", err)
	}
	var failure *Failure
	if !errors.As(err, &failure) || failure.Stage != "verify SQL" || failure.SQLFile != path {
		t.Fatalf("Apply() failure = %#v, want verify stage and trusted SQL", failure)
	}
	if len(fake.Calls) != 0 {
		t.Fatalf("mysql calls = %#v, want none", fake.Calls)
	}
}

func TestApplyJoinsCloseFailureAndRedactsCredentials(t *testing.T) {
	sql := "COMMIT/*!*/;\n"
	path := filepath.Join(t.TempDir(), "preview.sql")
	writePrivateFile(t, path, sql)
	closeErr := errors.New("injected SQL close failure")
	password := "apply-environment-password"
	credential := "/secure/apply-sensitive-client.cnf"
	t.Setenv("MYSQL_PWD", password)
	t.Setenv("DUMPGUARD_DB_PASSWORD", "dumpguard-"+password)
	fake := &testutil.FakeRunner{Err: errors.New("mysql mentions " + password + " and " + credential)}
	service := NewService(fake, nil)
	service.Client.CredentialFile = credential
	originalOpen := service.ops.openRead
	service.ops.openRead = func(path string) (readSeekStatCloser, error) {
		file, err := originalOpen(path)
		if err != nil {
			return nil, err
		}
		return &closeErrorReadFile{readSeekStatCloser: file, closeErr: closeErr}, nil
	}

	_, err := service.Apply(context.Background(), Request{
		Database: testDatabase(), SQLFile: path, ExpectedSQLSHA256: digestString(sql),
	})
	if !errors.Is(err, fake.Err) || !errors.Is(err, closeErr) {
		t.Fatalf("Apply() error = %v, want mysql and close errors", err)
	}
	var failure *Failure
	if !errors.As(err, &failure) || failure.SQLFile != path {
		t.Fatalf("Apply() failure = %#v, want retained SQL", failure)
	}
	for _, secret := range []string{password, "dumpguard-" + password, credential} {
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("Apply() diagnostic leaked %q: %v", secret, err)
		}
	}
	assertSafeEnvironment(t, onlyCall(t, fake).Env)
}

func TestApplyFailureRedactsCommandTimeSecretsAfterEnvironmentChanges(t *testing.T) {
	sql := "COMMIT/*!*/;\n"
	path := filepath.Join(t.TempDir(), "preview.sql")
	writePrivateFile(t, path, sql)
	oldPassword := "apply-old-environment-secret"
	oldDumpguardPassword := "apply-old-dumpguard-secret"
	oldCredential := "/secure/apply-old-client.cnf"
	t.Setenv("MYSQL_PWD", oldPassword)
	t.Setenv("DUMPGUARD_DB_PASSWORD", oldDumpguardPassword)
	fake := &testutil.FakeRunner{}
	service := NewService(fake, nil)
	service.Client.CredentialFile = oldCredential
	cause := errors.New(strings.Join([]string{oldPassword, oldDumpguardPassword, oldCredential}, " "))
	fake.Hook = func(_ context.Context, _ runner.Command) (runner.Result, error) {
		if err := os.Setenv("MYSQL_PWD", "apply-new-environment-secret"); err != nil {
			return runner.Result{}, err
		}
		if err := os.Setenv("DUMPGUARD_DB_PASSWORD", "apply-new-dumpguard-secret"); err != nil {
			return runner.Result{}, err
		}
		service.Client.CredentialFile = "/secure/apply-new-client.cnf"
		return runner.Result{}, cause
	}

	_, err := service.Apply(context.Background(), Request{
		Database: testDatabase(), SQLFile: path, ExpectedSQLSHA256: digestString(sql),
	})
	if !errors.Is(err, cause) {
		t.Fatalf("Apply() error = %v, want preserved cause", err)
	}
	for _, secret := range []string{oldPassword, oldDumpguardPassword, oldCredential} {
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("Apply() diagnostic leaked command-time secret %q: %v", secret, err)
		}
	}
}

func TestNewServiceProvidesDefaultsAndReportsMissingInjectedDependencies(t *testing.T) {
	service := NewService(nil, nil)
	if service == nil || service.Runner == nil || service.Client == nil || service.Client.Runner == nil || service.Archives == nil || service.TempFactory == nil {
		t.Fatalf("NewService(nil, nil) = %#v, want production defaults", service)
	}

	fixture := newPreviewFixture(t, "COMMIT/*!*/;\n")
	fixture.service.Runner = nil
	if _, err := fixture.service.Preview(context.Background(), fixture.request); err == nil || !strings.Contains(err.Error(), "runner") {
		t.Fatalf("Preview(nil runner) error = %v, want clear dependency error", err)
	}
	fixture = newPreviewFixture(t, "COMMIT/*!*/;\n")
	fixture.service.Client = nil
	if _, err := fixture.service.Preview(context.Background(), fixture.request); err == nil || !strings.Contains(strings.ToLower(err.Error()), "client") {
		t.Fatalf("Preview(nil client) error = %v, want clear dependency error", err)
	}
	fixture = newPreviewFixture(t, "COMMIT/*!*/;\n")
	fixture.service.Archives = nil
	if _, err := fixture.service.Preview(context.Background(), fixture.request); err == nil || !strings.Contains(strings.ToLower(err.Error()), "archive") {
		t.Fatalf("Preview(nil archives) error = %v, want clear dependency error", err)
	}

	sql := "COMMIT/*!*/;\n"
	path := filepath.Join(t.TempDir(), "preview.sql")
	writePrivateFile(t, path, sql)
	fake := &testutil.FakeRunner{}
	service = NewService(fake, nil)
	service.TempFactory = nil
	if _, err := service.Apply(context.Background(), Request{
		Database: testDatabase(), SQLFile: path, ExpectedSQLSHA256: digestString(sql),
	}); err == nil || !strings.Contains(strings.ToLower(err.Error()), "temporary directory factory") {
		t.Fatalf("Apply(nil temp factory) error = %v, want clear dependency error", err)
	}
	if len(fake.Calls) != 0 {
		t.Fatalf("mysql calls = %#v, want none after dependency error", fake.Calls)
	}
}

type previewFixture struct {
	service *Service
	fake    *testutil.FakeRunner
	request Request
}

func newPreviewFixture(t *testing.T, sql string) previewFixture {
	t.Helper()
	archives := archive.New()
	root := t.TempDir()
	seedArchive(t, archives, root, testBackupAt, "mysql-bin.000001", 4)
	binlogDir := t.TempDir()
	writePrivateFile(t, filepath.Join(binlogDir, "mysql-bin.000001"), "binlog")
	fake := &testutil.FakeRunner{Result: runner.Result{Stdout: sql}}
	service := NewService(fake, privateTempFactory(t))
	service.Archives = archives
	service.Client.CredentialFile = testCredential
	return previewFixture{
		service: service,
		fake:    fake,
		request: Request{
			Database: testDatabase(), BackupRoot: root,
			From: testFrom, To: testTo, BinlogDir: binlogDir,
		},
	}
}

func testDatabase() mysql.Database {
	return mysql.Database{Host: "db.internal", Port: 3307, User: "backup", Name: "app"}
}

func privateTempFactory(t *testing.T) TempDirFactory {
	t.Helper()
	return func() (string, error) { return privateTempDirectory(t), nil }
}

func privateTempDirectory(t *testing.T) string {
	t.Helper()
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatalf("os.Chmod(%q) error = %v", directory, err)
	}
	return directory
}

func canonicalPath(t *testing.T, path string) string {
	t.Helper()
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatalf("filepath.EvalSymlinks(%q) error = %v", path, err)
	}
	return canonical
}

func seedArchive(t *testing.T, service *archive.Service, root string, at time.Time, binlogFile string, position uint64) archive.Result {
	t.Helper()
	result, err := service.Finalize(root, "app", strings.NewReader("CREATE TABLE widgets (id INT);\n"), archive.Manifest{
		ServerVersion:  "8.0.42",
		BinlogFile:     binlogFile,
		BinlogPosition: position,
	}, at)
	if err != nil {
		t.Fatalf("archive.Finalize() error = %v", err)
	}
	return result
}

func writePrivateFile(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatalf("os.WriteFile(%q) error = %v", path, err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatalf("os.Chmod(%q) error = %v", path, err)
	}
}

func appendFile(t *testing.T, path, contents string) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatalf("os.OpenFile(%q) error = %v", path, err)
	}
	_, writeErr := io.WriteString(file, contents)
	closeErr := file.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		t.Fatalf("append %q error = %v", path, err)
	}
}

func digestString(value string) string {
	digest := sha256.Sum256([]byte(value))
	return fmt.Sprintf("%x", digest)
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("os.ReadFile(%q) error = %v", path, err)
	}
	return contents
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

func onlyCall(t *testing.T, fake *testutil.FakeRunner) runner.Command {
	t.Helper()
	if len(fake.Calls) != 1 {
		t.Fatalf("runner calls = %d, want 1: %#v", len(fake.Calls), fake.Calls)
	}
	return fake.Calls[0]
}

func argWithPrefix(args []string, prefix string) string {
	for _, arg := range args {
		if strings.HasPrefix(arg, prefix) {
			return arg
		}
	}
	return ""
}

func filesAfterTerminator(t *testing.T, args []string) []string {
	t.Helper()
	for index, arg := range args {
		if arg == "--" {
			return args[index+1:]
		}
	}
	t.Fatalf("args = %#v, want option terminator", args)
	return nil
}

func assertSafeEnvironment(t *testing.T, environment []string) {
	t.Helper()
	tzCount := 0
	for _, value := range environment {
		name, _, _ := strings.Cut(value, "=")
		switch name {
		case "MYSQL_PWD", "DUMPGUARD_DB_PASSWORD":
			t.Fatalf("environment leaked sensitive variable %q", value)
		case "TZ":
			tzCount++
			if value != "TZ=UTC" {
				t.Fatalf("environment TZ = %q, want TZ=UTC", value)
			}
		}
	}
	if tzCount != 1 {
		t.Fatalf("environment TZ entries = %d, want exactly 1", tzCount)
	}
}

type failingWriteFile struct {
	writeSyncCloser
	writeErr error
	syncErr  error
	closeErr error
}

func (file *failingWriteFile) Write(contents []byte) (int, error) {
	if file.writeErr != nil {
		return 0, file.writeErr
	}
	return file.writeSyncCloser.Write(contents)
}

func (file *failingWriteFile) Sync() error {
	return errors.Join(file.writeSyncCloser.Sync(), file.syncErr)
}

func (file *failingWriteFile) Close() error {
	return errors.Join(file.writeSyncCloser.Close(), file.closeErr)
}

type closeErrorReadFile struct {
	readSeekStatCloser
	closeErr error
}

func (file *closeErrorReadFile) Close() error {
	return errors.Join(file.readSeekStatCloser.Close(), file.closeErr)
}

var (
	_ writeSyncCloser    = (*failingWriteFile)(nil)
	_ readSeekStatCloser = (*closeErrorReadFile)(nil)
)
