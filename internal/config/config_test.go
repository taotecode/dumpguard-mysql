package config

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func TestDefault(t *testing.T) {
	got := Default()

	if got.Database.Port != 3306 {
		t.Errorf("database.port = %d, want 3306", got.Database.Port)
	}
	if got.Backup.RetentionDays != 365 {
		t.Errorf("backup.retention_days = %d, want 365", got.Backup.RetentionDays)
	}
	if !got.Restore.CreatePreBackup {
		t.Error("restore.create_pre_backup = false, want true")
	}
	if got.Commands.MySQL != "mysql" {
		t.Errorf("commands.mysql = %q, want %q", got.Commands.MySQL, "mysql")
	}
	if got.Commands.MySQLDump != "mysqldump" {
		t.Errorf("commands.mysqldump = %q, want %q", got.Commands.MySQLDump, "mysqldump")
	}
	if got.Commands.MySQLBinlog != "mysqlbinlog" {
		t.Errorf("commands.mysqlbinlog = %q, want %q", got.Commands.MySQLBinlog, "mysqlbinlog")
	}
	if got.Logging.Level != "info" {
		t.Errorf("logging.level = %q, want %q", got.Logging.Level, "info")
	}
}

func TestCredentialsContainsOnlyFileAndNoPassword(t *testing.T) {
	typ := reflect.TypeOf(Default().Credentials)

	if typ.NumField() != 1 {
		t.Fatalf("Credentials has %d fields, want exactly 1", typ.NumField())
	}
	field := typ.Field(0)
	if field.Name != "File" || field.Type.Kind() != reflect.String {
		t.Fatalf("Credentials field = %s %s, want File string", field.Name, field.Type)
	}
	if _, exists := typ.FieldByName("Password"); exists {
		t.Fatal("Credentials must not contain a Password field")
	}
}

func TestLoadBytesParsesAllSections(t *testing.T) {
	got, err := LoadBytes([]byte(`
database:
  host: db.internal
  port: 3307
  user: dumpguard
  name: application
credentials:
  file: /run/secrets/mysql.cnf
backup:
  root: /srv/dumpguard/backups
  retention_days: 14
restore:
  create_pre_backup: false
pitr:
  binlog_dir: /srv/mysql/binlogs
commands:
  mysql: /usr/local/bin/mysql
  mysqldump: /usr/local/bin/mysqldump
  mysqlbinlog: /usr/local/bin/mysqlbinlog
logging:
  level: debug
`))
	if err != nil {
		t.Fatalf("LoadBytes() error = %v", err)
	}

	want := Default()
	want.Database.Host = "db.internal"
	want.Database.Port = 3307
	want.Database.User = "dumpguard"
	want.Database.Name = "application"
	want.Credentials.File = "/run/secrets/mysql.cnf"
	want.Backup.Root = "/srv/dumpguard/backups"
	want.Backup.RetentionDays = 14
	want.Restore.CreatePreBackup = false
	want.PITR.BinlogDir = "/srv/mysql/binlogs"
	want.Commands.MySQL = "/usr/local/bin/mysql"
	want.Commands.MySQLDump = "/usr/local/bin/mysqldump"
	want.Commands.MySQLBinlog = "/usr/local/bin/mysqlbinlog"
	want.Logging.Level = "debug"

	if !reflect.DeepEqual(got, want) {
		t.Fatalf("LoadBytes() = %#v, want %#v", got, want)
	}
}

func TestLoadBytesPreservesDefaultsForOmittedFields(t *testing.T) {
	got, err := LoadBytes([]byte(`
database:
  host: db.internal
  user: dumpguard
backup:
  root: /srv/dumpguard/backups
`))
	if err != nil {
		t.Fatalf("LoadBytes() error = %v", err)
	}

	want := Default()
	want.Database.Host = "db.internal"
	want.Database.User = "dumpguard"
	want.Backup.Root = "/srv/dumpguard/backups"
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("LoadBytes() = %#v, want %#v", got, want)
	}
}

func TestLoadReadsYAMLFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	contents := []byte("database:\n  host: db.internal\n  user: dumpguard\nbackup:\n  root: /srv/backups\n")
	if err := os.WriteFile(path, contents, 0o600); err != nil {
		t.Fatalf("os.WriteFile() error = %v", err)
	}

	got, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if got.Database.Host != "db.internal" {
		t.Errorf("database.host = %q, want %q", got.Database.Host, "db.internal")
	}
	if got.Database.Port != 3306 {
		t.Errorf("database.port = %d, want 3306", got.Database.Port)
	}
}

func TestLoadBytesRejectsUnknownFieldsWithoutLeakingValues(t *testing.T) {
	tests := map[string]struct {
		yaml   string
		secret string
	}{
		"top level": {
			yaml: "database: {}\nunexpected: true\n",
		},
		"nested": {
			yaml: "database:\n  host: db.internal\n  unexpected: true\n",
		},
		"password": {
			yaml:   "credentials:\n  password: should-not-leak\n",
			secret: "should-not-leak",
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := LoadBytes([]byte(tt.yaml))
			if err == nil {
				t.Fatal("LoadBytes() error = nil, want unknown-field error")
			}
			if tt.secret != "" && strings.Contains(err.Error(), tt.secret) {
				t.Fatalf("LoadBytes() error leaked secret value: %v", err)
			}
		})
	}
}

func TestLoadBytesRejectsSecondDocumentWithoutLeakingValues(t *testing.T) {
	_, err := LoadBytes([]byte(`
database:
  host: first.example
---
database:
  host: should-not-leak
`))
	if err == nil {
		t.Fatal("LoadBytes() error = nil, want multiple-document error")
	}
	if !strings.Contains(err.Error(), "multiple documents") {
		t.Fatalf("LoadBytes() error = %q, want multiple-document diagnostic", err)
	}
	if strings.Contains(err.Error(), "should-not-leak") {
		t.Fatalf("LoadBytes() error leaked a value: %v", err)
	}
}

func TestLoadBytesRejectsExplicitEmptySecondDocument(t *testing.T) {
	_, err := LoadBytes([]byte(`
database:
  host: first.example
---
`))
	if err == nil {
		t.Fatal("LoadBytes() error = nil, want empty second-document error")
	}
	if !strings.Contains(err.Error(), "multiple documents") {
		t.Fatalf("LoadBytes() error = %q, want multiple-document diagnostic", err)
	}
}

func TestLoadBytesRejectsSyntaxErrorInSecondDocumentWithoutLeakingValues(t *testing.T) {
	_, err := LoadBytes([]byte(`
database:
  host: first.example
---
database:
  host: should-not-leak
  broken: [
`))
	if err == nil {
		t.Fatal("LoadBytes() error = nil, want second-document syntax error")
	}
	if !strings.Contains(err.Error(), "decode YAML") {
		t.Fatalf("LoadBytes() error = %q, want YAML decode diagnostic", err)
	}
	if strings.Contains(err.Error(), "should-not-leak") {
		t.Fatalf("LoadBytes() error leaked a value: %v", err)
	}
}

func TestLoadBytesAcceptsTrailingWhitespaceAndComments(t *testing.T) {
	got, err := LoadBytes([]byte(`
database:
  host: first.example

# trailing comment only

`))
	if err != nil {
		t.Fatalf("LoadBytes() error = %v, want nil", err)
	}
	if got.Database.Host != "first.example" {
		t.Fatalf("database.host = %q, want %q", got.Database.Host, "first.example")
	}
}

func TestValidateAcceptsValidConfig(t *testing.T) {
	cfg := validConfig()
	modeLookupCalled := false

	err := Validate(cfg, func(string) (uint32, error) {
		modeLookupCalled = true
		return 0, errors.New("unexpected mode lookup")
	})
	if err != nil {
		t.Fatalf("Validate() error = %v", err)
	}
	if modeLookupCalled {
		t.Fatal("Validate() called modeLookup with an empty credentials.file")
	}
}

func TestValidateRejectsEmptyDatabaseHostOrUser(t *testing.T) {
	tests := map[string]func(*Config){
		"empty host":      func(cfg *Config) { cfg.Database.Host = "" },
		"whitespace host": func(cfg *Config) { cfg.Database.Host = " \t" },
		"empty user":      func(cfg *Config) { cfg.Database.User = "" },
		"whitespace user": func(cfg *Config) { cfg.Database.User = " \t" },
	}

	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			cfg := validConfig()
			mutate(&cfg)
			if err := Validate(cfg, nil); err == nil {
				t.Fatal("Validate() error = nil, want database field error")
			}
		})
	}
}

func TestValidateRejectsPortOutsideValidRange(t *testing.T) {
	for _, port := range []int{-1, 0, 65536} {
		t.Run(strconv.Itoa(port), func(t *testing.T) {
			cfg := validConfig()
			cfg.Database.Port = port
			if err := Validate(cfg, nil); err == nil {
				t.Fatalf("Validate() error = nil for port %d, want range error", port)
			}
		})
	}
}

func TestValidateRejectsNonAbsoluteBackupRoot(t *testing.T) {
	for _, root := range []string{"", "relative/backups"} {
		t.Run(root, func(t *testing.T) {
			cfg := validConfig()
			cfg.Backup.Root = root
			if err := Validate(cfg, nil); err == nil {
				t.Fatalf("Validate() error = nil for backup.root %q, want absolute-path error", root)
			}
		})
	}
}

func TestValidateRejectsNegativeRetentionDays(t *testing.T) {
	cfg := validConfig()
	cfg.Backup.RetentionDays = -1

	if err := Validate(cfg, nil); err == nil {
		t.Fatal("Validate() error = nil, want retention_days error")
	}
}

func TestValidateRejectsEmptyCommands(t *testing.T) {
	tests := map[string]func(*Config){
		"mysql":       func(cfg *Config) { cfg.Commands.MySQL = "" },
		"mysqldump":   func(cfg *Config) { cfg.Commands.MySQLDump = " \t" },
		"mysqlbinlog": func(cfg *Config) { cfg.Commands.MySQLBinlog = "" },
	}

	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			cfg := validConfig()
			mutate(&cfg)
			if err := Validate(cfg, nil); err == nil {
				t.Fatal("Validate() error = nil, want command error")
			}
		})
	}
}

func TestValidateAcceptsSupportedLoggingLevels(t *testing.T) {
	for _, level := range []string{"debug", "info", "warn", "error"} {
		t.Run(level, func(t *testing.T) {
			cfg := validConfig()
			cfg.Logging.Level = level
			if err := Validate(cfg, nil); err != nil {
				t.Fatalf("Validate() error = %v for logging.level %q", err, level)
			}
		})
	}
}

func TestValidateRejectsUnsupportedLoggingLevels(t *testing.T) {
	for _, level := range []string{"", "trace", "INFO"} {
		t.Run(level, func(t *testing.T) {
			cfg := validConfig()
			cfg.Logging.Level = level
			if err := Validate(cfg, nil); err == nil {
				t.Fatalf("Validate() error = nil for logging.level %q, want supported-level error", level)
			}
		})
	}
}

func TestValidateRejectsMissingCredentialsFile(t *testing.T) {
	cfg := validConfig()
	cfg.Credentials.File = filepath.Join(t.TempDir(), "missing.cnf")

	err := Validate(cfg, lookupFileMode)
	if err == nil {
		t.Fatal("Validate() error = nil, want missing credentials.file error")
	}
}

func TestValidateRequiresCredentialsFileMode0600(t *testing.T) {
	tests := []struct {
		name    string
		mode    os.FileMode
		wantErr bool
	}{
		{name: "0644 rejected", mode: 0o644, wantErr: true},
		{name: "0660 rejected", mode: 0o660, wantErr: true},
		{name: "0600 accepted", mode: 0o600, wantErr: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "mysql.cnf")
			if err := os.WriteFile(path, []byte("[client]\nuser=dumpguard\n"), 0o600); err != nil {
				t.Fatalf("os.WriteFile() error = %v", err)
			}
			if err := os.Chmod(path, tt.mode); err != nil {
				t.Fatalf("os.Chmod() error = %v", err)
			}

			cfg := validConfig()
			cfg.Credentials.File = path
			err := Validate(cfg, lookupFileMode)
			if tt.wantErr && err == nil {
				t.Fatalf("Validate() error = nil for mode %04o, want permission error", tt.mode)
			}
			if !tt.wantErr && err != nil {
				t.Fatalf("Validate() error = %v for mode %04o, want nil", err, tt.mode)
			}
		})
	}
}

func TestValidateCredentialsFileRejectsSymlink(t *testing.T) {
	directory := t.TempDir()
	target := filepath.Join(directory, "client.cnf")
	link := filepath.Join(directory, "client-link.cnf")
	if err := os.WriteFile(target, []byte("[client]\nuser=dumpguard\n"), 0o600); err != nil {
		t.Fatalf("os.WriteFile() error = %v", err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("os.Symlink() error = %v", err)
	}

	if err := ValidateCredentialsFile(link); err == nil || !strings.Contains(strings.ToLower(err.Error()), "symlink") {
		t.Fatalf("ValidateCredentialsFile() error = %v, want symlink rejection", err)
	}
}

func TestValidateProductionCredentialsAcceptsRegularFileMode0600(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mysql.cnf")
	if err := os.WriteFile(path, []byte("[client]\nuser=dumpguard\n"), 0o600); err != nil {
		t.Fatalf("os.WriteFile() error = %v", err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatalf("os.Chmod() error = %v", err)
	}

	cfg := validConfig()
	cfg.Credentials.File = path
	if err := Validate(cfg, nil); err != nil {
		t.Fatalf("Validate() error = %v, want nil", err)
	}
}

func TestValidateProductionCredentialsRejectsRegularFileMode0644(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mysql.cnf")
	if err := os.WriteFile(path, []byte("[client]\nuser=dumpguard\n"), 0o600); err != nil {
		t.Fatalf("os.WriteFile() error = %v", err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatalf("os.Chmod() error = %v", err)
	}

	cfg := validConfig()
	cfg.Credentials.File = path
	if err := Validate(cfg, nil); err == nil {
		t.Fatal("Validate() error = nil, want permission error")
	}
}

func TestValidateProductionCredentialsRejectsDirectoryMode0600(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mysql.cnf")
	if err := os.Mkdir(path, 0o600); err != nil {
		t.Fatalf("os.Mkdir() error = %v", err)
	}
	t.Cleanup(func() {
		_ = os.Chmod(path, 0o700)
	})

	cfg := validConfig()
	cfg.Credentials.File = path
	if err := Validate(cfg, nil); err == nil {
		t.Fatal("Validate() error = nil for directory, want regular-file error")
	}
}

func validConfig() Config {
	cfg := Default()
	cfg.Database.Host = "db.internal"
	cfg.Database.User = "dumpguard"
	cfg.Backup.Root = "/var/lib/dumpguard/backups"
	return cfg
}

func lookupFileMode(path string) (uint32, error) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	return uint32(info.Mode().Perm()), nil
}
