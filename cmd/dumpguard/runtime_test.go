package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/taotecode/dumpguard-mysql/internal/archive"
	"github.com/taotecode/dumpguard-mysql/internal/backup"
	appconfig "github.com/taotecode/dumpguard-mysql/internal/config"
	"github.com/taotecode/dumpguard-mysql/internal/pitr"
	"github.com/taotecode/dumpguard-mysql/internal/restore"
	"github.com/taotecode/dumpguard-mysql/internal/runner"
)

func TestResolveCredentialUsesDocumentedPrecedence(t *testing.T) {
	directory := t.TempDir()
	flagFile := privateOptionFile(t, directory, "flag.cnf")
	configFile := privateOptionFile(t, directory, "config.cnf")

	for _, test := range []struct {
		name          string
		flag          string
		config        string
		environmentOK bool
		terminal      bool
		wantPath      string
		wantContents  string
	}{
		{name: "flag before all", flag: flagFile, config: configFile, environmentOK: true, terminal: true, wantPath: flagFile},
		{name: "config before environment", config: configFile, environmentOK: true, terminal: true, wantPath: configFile},
		{name: "environment before terminal", environmentOK: true, terminal: true, wantContents: "environment-secret"},
		{name: "terminal fallback", terminal: true, wantContents: "terminal-secret"},
	} {
		t.Run(test.name, func(t *testing.T) {
			readPasswordCalls := 0
			app := &application{config: normalizeConfig(Config{
				Out: io.Discard,
				Err: io.Discard,
				LookupEnv: func(name string) (string, bool) {
					if name == "DUMPGUARD_DB_PASSWORD" && test.environmentOK {
						return "environment-secret", true
					}
					return "", false
				},
				IsTerminal: func() bool { return test.terminal },
				ReadPassword: func() ([]byte, error) {
					readPasswordCalls++
					return []byte("terminal-secret"), nil
				},
			})}
			app.options.defaultsExtraFile = test.flag
			cfg := appconfig.Default()
			cfg.Credentials.File = test.config

			selected, err := app.resolveCredential(cfg, false)
			if err != nil {
				t.Fatalf("resolveCredential() error = %v", err)
			}
			t.Cleanup(func() { _ = selected.cleanup() })
			if test.wantPath != "" && selected.path != test.wantPath {
				t.Fatalf("credential path = %q, want %q", selected.path, test.wantPath)
			}
			if test.wantContents != "" {
				contents, readErr := os.ReadFile(selected.path)
				if readErr != nil {
					t.Fatalf("ReadFile(temporary credential) error = %v", readErr)
				}
				if !strings.Contains(string(contents), test.wantContents) {
					t.Fatalf("temporary credential = %q, want selected password", contents)
				}
			}
			wantReadCalls := 0
			if test.name == "terminal fallback" {
				wantReadCalls = 1
			}
			if readPasswordCalls != wantReadCalls {
				t.Fatalf("ReadPassword calls = %d, want %d", readPasswordCalls, wantReadCalls)
			}
		})
	}
}

func TestResolveCredentialDoesNotReadNonTTYInput(t *testing.T) {
	read := false
	app := &application{config: normalizeConfig(Config{
		Out:        io.Discard,
		Err:        io.Discard,
		LookupEnv:  func(string) (string, bool) { return "", false },
		IsTerminal: func() bool { return false },
		ReadPassword: func() ([]byte, error) {
			read = true
			return nil, errors.New("must not read")
		},
	})}

	_, err := app.resolveCredential(appconfig.Default(), false)
	if !errors.Is(err, ErrCredentialsRequired) {
		t.Fatalf("resolveCredential() error = %v, want ErrCredentialsRequired", err)
	}
	if read {
		t.Fatal("resolveCredential() read password from non-TTY input")
	}
}

func TestCredentialValidationErrorsAreClassified(t *testing.T) {
	app := &application{config: normalizeConfig(Config{Out: io.Discard, Err: io.Discard})}
	app.options.defaultsExtraFile = filepath.Join(t.TempDir(), "missing.cnf")

	_, err := app.resolveCredential(appconfig.Default(), false)
	if !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("resolveCredential() error = %v, want ErrInvalidCredentials", err)
	}
}

func TestDryRunWithoutCredentialDoesNotReadNonTTYInput(t *testing.T) {
	read := false
	root := NewRoot(Config{
		Out:        io.Discard,
		Err:        io.Discard,
		LoadConfig: func(string) (appconfig.Config, error) { return validCLIConfig(t), nil },
		LookupEnv:  func(string) (string, bool) { return "", false },
		LookPath:   func(name string) (string, error) { return "/tools/" + name, nil },
		IsTerminal: func() bool { return false },
		ReadPassword: func() ([]byte, error) {
			read = true
			return nil, errors.New("must not read")
		},
	})
	root.SetArgs([]string{"backup", "--dry-run"})

	if err := root.Execute(); err != nil {
		t.Fatalf("backup dry-run error = %v", err)
	}
	if read {
		t.Fatal("dry-run read password from non-TTY input")
	}
}

func TestTemporaryCredentialEscapesOptionFileValuesAndCleansUp(t *testing.T) {
	password := "a\\b\"c\nd\re\tf"
	selected, err := createTemporaryCredential(password)
	if err != nil {
		t.Fatalf("createTemporaryCredential() error = %v", err)
	}
	info, err := os.Lstat(selected.path)
	if err != nil {
		t.Fatalf("Lstat(credential) error = %v", err)
	}
	if info.Mode().Perm() != 0o600 || !info.Mode().IsRegular() {
		t.Fatalf("credential mode = %v, want private regular file", info.Mode())
	}
	contents, err := os.ReadFile(selected.path)
	if err != nil {
		t.Fatalf("ReadFile(credential) error = %v", err)
	}
	want := "[client]\npassword=\"a\\\\b\\\"c\\nd\\re\\tf\"\n"
	if got := string(contents); got != want {
		t.Fatalf("credential contents = %q, want %q", got, want)
	}
	if err := selected.cleanup(); err != nil {
		t.Fatalf("credential cleanup error = %v", err)
	}
	if _, err := os.Lstat(selected.path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("temporary credential remains after cleanup: %v", err)
	}
}

func TestTemporaryCredentialIsCleanedWhenServiceIsUnavailable(t *testing.T) {
	var credentialPath string
	root := NewRoot(Config{
		Out:        io.Discard,
		Err:        io.Discard,
		LoadConfig: func(string) (appconfig.Config, error) { return validCLIConfig(t), nil },
		LookupEnv:  func(string) (string, bool) { return "temporary-secret", true },
		LookPath:   func(name string) (string, error) { return "/tools/" + name, nil },
		NewServices: func(_ appconfig.Config, _ runner.Executor, path string) services {
			credentialPath = path
			return services{}
		},
	})
	root.SetArgs([]string{"backup"})

	if err := root.Execute(); err == nil || !strings.Contains(err.Error(), "unavailable") {
		t.Fatalf("backup error = %v, want unavailable service", err)
	}
	if credentialPath == "" {
		t.Fatal("service did not receive temporary credential path")
	}
	if _, err := os.Lstat(credentialPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("temporary credential was not removed: %v", err)
	}
}

func TestWithCredentialPreservesOperationAndCleanupErrors(t *testing.T) {
	operationErr := errors.New("operation failed")
	cleanupErr := errors.New("cleanup failed")
	err := withCredential(credential{cleanup: func() error { return cleanupErr }}, func() error { return operationErr })
	if !errors.Is(err, operationErr) || !errors.Is(err, cleanupErr) {
		t.Fatalf("withCredential() error = %v, want both failures", err)
	}
}

func TestCommandExecutorSanitizesEnvironmentAndUsesFreshTimeout(t *testing.T) {
	var mu sync.Mutex
	deadlines := make([]time.Time, 0, 2)
	commands := make([]runner.Command, 0, 2)
	underlying := executorFunc(func(ctx context.Context, command runner.Command) (runner.Result, error) {
		deadline, ok := ctx.Deadline()
		if !ok {
			return runner.Result{}, errors.New("missing deadline")
		}
		mu.Lock()
		deadlines = append(deadlines, deadline)
		commands = append(commands, command)
		mu.Unlock()
		return runner.Result{}, nil
	})
	executor := commandExecutor{
		next:    underlying,
		timeout: time.Second,
		environment: func() []string {
			return []string{"PATH=/bin", "MYSQL_PWD=legacy-secret", "DUMPGUARD_DB_PASSWORD=selected-secret"}
		},
	}

	for range 2 {
		if _, err := executor.Run(context.Background(), runner.Command{Name: "mysql"}); err != nil {
			t.Fatalf("Run() error = %v", err)
		}
		time.Sleep(time.Millisecond)
	}
	if len(deadlines) != 2 || !deadlines[1].After(deadlines[0]) {
		t.Fatalf("deadlines = %v, want a fresh deadline per command", deadlines)
	}
	for _, command := range commands {
		if !reflect.DeepEqual(command.Env, []string{"PATH=/bin"}) {
			t.Fatalf("sanitized environment = %#v, want PATH only", command.Env)
		}
		joinedSensitive := strings.Join(command.SensitiveValues, " ")
		for _, secret := range []string{"legacy-secret", "selected-secret"} {
			if !strings.Contains(joinedSensitive, secret) {
				t.Fatalf("sensitive values %q do not include removed %q", joinedSensitive, secret)
			}
		}
	}
}

func TestDangerousDryRunsDoNotConstructServices(t *testing.T) {
	archiveResult, err := archive.Finalize(t.TempDir(), "app", bytes.NewBufferString("SELECT 1;\n"), archive.Manifest{}, time.Now().UTC())
	if err != nil {
		t.Fatalf("archive.Finalize() error = %v", err)
	}
	hash := strings.Repeat("a", 64)
	for _, test := range []struct {
		name string
		args []string
	}{
		{name: "backup", args: []string{"backup", "--dry-run"}},
		{name: "restore", args: []string{"restore", "--dry-run", "--backup", archiveResult.Archive}},
		{name: "pitr preview", args: []string{"pitr", "preview", "--dry-run", "--from", "2026-07-15T00:00:00Z", "--to", "2026-07-15T01:00:00Z"}},
		{name: "pitr apply", args: []string{"pitr", "apply", "--dry-run", "--sql-file", "/private/replay.sql", "--sha256", hash}},
	} {
		t.Run(test.name, func(t *testing.T) {
			constructed := false
			root := NewRoot(Config{
				Out:        io.Discard,
				Err:        io.Discard,
				LoadConfig: func(string) (appconfig.Config, error) { return validCLIConfig(t), nil },
				LookupEnv:  func(string) (string, bool) { return "dry-run-secret", true },
				LookPath:   func(name string) (string, error) { return "/tools/" + name, nil },
				NewServices: func(appconfig.Config, runner.Executor, string) services {
					constructed = true
					return services{}
				},
			})
			root.SetArgs(test.args)
			if err := root.Execute(); err != nil {
				t.Fatalf("dry-run error = %v", err)
			}
			if constructed {
				t.Fatal("dry-run constructed runtime services")
			}
		})
	}
}

func TestArchiveOnlyCommandsDoNotResolveDatabaseCredentials(t *testing.T) {
	credentialLookups := 0
	passwordReads := 0
	backupFake := &fakeBackupOperations{}
	for _, test := range []struct {
		name string
		args []string
	}{
		{name: "list", args: []string{"list"}},
		{name: "verify", args: []string{"verify", "--backup", "/backups/app.sql.gz"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := NewRoot(Config{
				Out:        io.Discard,
				Err:        io.Discard,
				LoadConfig: func(string) (appconfig.Config, error) { return validCLIConfig(t), nil },
				LookupEnv: func(string) (string, bool) {
					credentialLookups++
					return "", false
				},
				ReadPassword: func() ([]byte, error) {
					passwordReads++
					return nil, nil
				},
				NewServices: func(appconfig.Config, runner.Executor, string) services {
					return services{backup: backupFake}
				},
			})
			root.SetArgs(test.args)
			if err := root.Execute(); err != nil {
				t.Fatalf("archive command error = %v", err)
			}
		})
	}
	if credentialLookups != 0 || passwordReads != 0 {
		t.Fatalf("archive-only commands performed %d environment lookups and %d password reads", credentialLookups, passwordReads)
	}
}

func TestCLIMapsBackupAndPITRFlagsToRequests(t *testing.T) {
	backupFake := &fakeBackupOperations{}
	restoreFake := &fakeRestoreOperations{}
	pitrFake := &fakePITROperations{
		previewResult: pitr.Result{SQLFile: "/private/replay.sql", SQLSHA256: strings.Repeat("b", 64)},
		applyResult:   pitr.Result{SQLFile: "/private/replay.sql", SQLSHA256: strings.Repeat("b", 64)},
	}
	newRoot := func() *commandHarness {
		root := NewRoot(Config{
			Out:        io.Discard,
			Err:        io.Discard,
			LoadConfig: func(string) (appconfig.Config, error) { return validCLIConfig(t), nil },
			LookupEnv:  func(string) (string, bool) { return "secret", true },
			LookPath:   func(name string) (string, error) { return "/tools/" + name, nil },
			NewServices: func(appconfig.Config, runner.Executor, string) services {
				return services{backup: backupFake, restore: restoreFake, pitr: pitrFake}
			},
		})
		return &commandHarness{setArgs: root.SetArgs, execute: root.Execute}
	}

	backupRoot := newRoot()
	backupRoot.setArgs([]string{"backup", "--database", "app", "--database", "audit", "--exclude-database", "tmp"})
	if err := backupRoot.execute(); err != nil {
		t.Fatalf("backup error = %v", err)
	}
	if !reflect.DeepEqual(backupFake.request.Databases, []string{"app", "audit"}) || !reflect.DeepEqual(backupFake.request.ExcludeDatabases, []string{"tmp"}) {
		t.Fatalf("backup request = %#v", backupFake.request)
	}

	restoreRoot := newRoot()
	restoreRoot.setArgs([]string{"restore", "--yes", "--backup", "/backups/app.sql.gz"})
	if err := restoreRoot.execute(); err != nil {
		t.Fatalf("restore error = %v", err)
	}
	if restoreFake.request.Archive != "/backups/app.sql.gz" || restoreFake.request.Database.Name != "app" || !restoreFake.request.CreatePreBackup {
		t.Fatalf("restore request = %#v", restoreFake.request)
	}

	previewRoot := newRoot()
	previewRoot.setArgs([]string{"pitr", "preview", "--from", "2026-07-15T00:00:00Z", "--to", "2026-07-15T01:00:00Z"})
	if err := previewRoot.execute(); err != nil {
		t.Fatalf("pitr preview error = %v", err)
	}
	if pitrFake.previewRequest.From != "2026-07-15T00:00:00Z" || pitrFake.previewRequest.To != "2026-07-15T01:00:00Z" {
		t.Fatalf("preview request = %#v", pitrFake.previewRequest)
	}

	applyRoot := newRoot()
	applyRoot.setArgs([]string{"pitr", "apply", "--yes", "--sql-file", "/private/replay.sql", "--sha256", strings.Repeat("A", 64)})
	if err := applyRoot.execute(); err != nil {
		t.Fatalf("pitr apply error = %v", err)
	}
	if pitrFake.applyRequest.SQLFile != "/private/replay.sql" || pitrFake.applyRequest.ExpectedSQLSHA256 != strings.Repeat("A", 64) {
		t.Fatalf("apply request = %#v", pitrFake.applyRequest)
	}
}

func privateOptionFile(t *testing.T, directory, name string) string {
	t.Helper()
	path := filepath.Join(directory, name)
	if err := os.WriteFile(path, []byte("[client]\nuser=dumpguard\n"), 0o600); err != nil {
		t.Fatalf("WriteFile(%s) error = %v", name, err)
	}
	return path
}

type executorFunc func(context.Context, runner.Command) (runner.Result, error)

func (function executorFunc) Run(ctx context.Context, command runner.Command) (runner.Result, error) {
	return function(ctx, command)
}

type commandHarness struct {
	setArgs func([]string)
	execute func() error
}

type fakeBackupOperations struct {
	request backup.Request
}

func (fake *fakeBackupOperations) Backup(_ context.Context, request backup.Request) (backup.Result, error) {
	fake.request = request
	return backup.Result{}, nil
}

func (*fakeBackupOperations) List(string, string) ([]archive.Item, error) { return nil, nil }
func (*fakeBackupOperations) Verify(string) (archive.Item, error)         { return archive.Item{}, nil }

type fakePITROperations struct {
	previewRequest pitr.Request
	applyRequest   pitr.Request
	previewResult  pitr.Result
	applyResult    pitr.Result
}

func (fake *fakePITROperations) Preview(_ context.Context, request pitr.Request) (pitr.Result, error) {
	fake.previewRequest = request
	return fake.previewResult, nil
}

func (fake *fakePITROperations) Apply(_ context.Context, request pitr.Request) (pitr.Result, error) {
	fake.applyRequest = request
	return fake.applyResult, nil
}

type fakeRestoreOperations struct {
	request restore.Request
}

func (fake *fakeRestoreOperations) Restore(_ context.Context, request restore.Request) (restore.Result, error) {
	fake.request = request
	return restore.Result{}, nil
}
