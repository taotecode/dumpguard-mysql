package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	appconfig "github.com/taotecode/dumpguard-mysql/internal/config"
	"github.com/taotecode/dumpguard-mysql/internal/runner"
	versioninfo "github.com/taotecode/dumpguard-mysql/internal/version"
)

func TestRootRegistersPublicCommands(t *testing.T) {
	root := NewRoot(Config{Out: io.Discard, Err: io.Discard})
	for _, path := range [][]string{
		{"config"}, {"config", "init"}, {"backup"}, {"list"}, {"verify"},
		{"restore"}, {"pitr"}, {"pitr", "preview"}, {"pitr", "apply"}, {"version"},
	} {
		command, _, err := root.Find(path)
		if err != nil || command == nil || command.Name() != path[len(path)-1] {
			t.Fatalf("root.Find(%v) = %v, %v, want registered command", path, command, err)
		}
	}
}

func TestVersionHasStableJSONOutput(t *testing.T) {
	var output bytes.Buffer
	root := NewRoot(Config{
		Out:       outputWriter{Writer: &output},
		Err:       io.Discard,
		BuildInfo: versioninfo.Info("v0.1.0", "abc123", "2026-07-15T00:00:00Z"),
	})
	root.SetArgs([]string{"--json", "version"})

	if err := root.Execute(); err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	want := "{\"schema_version\":1,\"command\":\"version\",\"version\":\"v0.1.0\",\"commit\":\"abc123\",\"build_date\":\"2026-07-15T00:00:00Z\"}\n"
	if got := output.String(); got != want {
		t.Fatalf("version JSON = %q, want %q", got, want)
	}
}

func TestDestructiveCommandsRequireYesBeforeLoadingConfig(t *testing.T) {
	for _, args := range [][]string{
		{"restore", "--backup", "/backups/app.sql.gz"},
		{"pitr", "apply", "--sql-file", "/tmp/replay.sql", "--sha256", strings.Repeat("a", 64)},
	} {
		t.Run(strings.Join(args[:2], "_"), func(t *testing.T) {
			loaded := false
			root := NewRoot(Config{
				Out: io.Discard,
				Err: io.Discard,
				LoadConfig: func(string) (appconfig.Config, error) {
					loaded = true
					return appconfig.Config{}, errors.New("must not load")
				},
			})
			root.SetArgs(args)

			err := root.Execute()
			if !errors.Is(err, ErrConfirmationRequired) {
				t.Fatalf("Execute() error = %v, want ErrConfirmationRequired", err)
			}
			if loaded {
				t.Fatal("configuration loaded before confirmation")
			}
		})
	}
}

func TestConfigInitCreatesPrivateConfigWithoutOverwriting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dumpguard.yaml")
	var output bytes.Buffer
	newCommand := func() *cobra.Command {
		return NewRoot(Config{
			Out:   outputWriter{Writer: &output},
			Err:   io.Discard,
			Getwd: func() (string, error) { return t.TempDir(), nil },
		})
	}

	first := newCommand()
	first.SetArgs([]string{"--config", path, "config", "init"})
	if err := first.Execute(); err != nil {
		t.Fatalf("first config init error = %v", err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("Lstat(config) error = %v", err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("config mode = %04o, want 0600", got)
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(config) error = %v", err)
	}
	if strings.Contains(strings.ToLower(string(contents)), "password") {
		t.Fatalf("generated config contains password field: %s", contents)
	}
	decoded, err := appconfig.LoadBytes(contents)
	if err != nil {
		t.Fatalf("generated config decode error = %v", err)
	}
	if decoded.Credentials.File != "" || !filepath.IsAbs(decoded.Backup.Root) {
		t.Fatalf("generated config = %#v, want empty credential and absolute backup root", decoded)
	}

	before := append([]byte(nil), contents...)
	second := newCommand()
	second.SetArgs([]string{"--config", path, "config", "init"})
	if err := second.Execute(); !errors.Is(err, ErrConfigExists) {
		t.Fatalf("second config init error = %v, want ErrConfigExists", err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(config after second init) error = %v", err)
	}
	if !bytes.Equal(after, before) {
		t.Fatal("second config init changed existing file")
	}
}

func TestBackupDryRunDoesNotConstructOrCallServices(t *testing.T) {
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
	root.SetArgs([]string{"backup", "--dry-run"})

	if err := root.Execute(); err != nil {
		t.Fatalf("backup dry-run error = %v", err)
	}
	if constructed {
		t.Fatal("backup dry-run constructed services")
	}
}

func validCLIConfig(t *testing.T) appconfig.Config {
	t.Helper()
	cfg := appconfig.Default()
	cfg.Database.Host = "db.internal"
	cfg.Database.User = "backup"
	cfg.Database.Name = "app"
	cfg.Backup.Root = filepath.Join(t.TempDir(), "backups")
	cfg.PITR.BinlogDir = filepath.Join(t.TempDir(), "binlogs")
	return cfg
}

type outputWriter struct{ io.Writer }
