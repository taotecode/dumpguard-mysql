package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// Config contains all DumpGuard runtime configuration.
type Config struct {
	Database    DatabaseConfig    `yaml:"database"`
	Credentials CredentialsConfig `yaml:"credentials"`
	Backup      BackupConfig      `yaml:"backup"`
	Restore     RestoreConfig     `yaml:"restore"`
	PITR        PITRConfig        `yaml:"pitr"`
	Commands    CommandsConfig    `yaml:"commands"`
	Logging     LoggingConfig     `yaml:"logging"`
}

// DatabaseConfig identifies the MySQL database to back up.
type DatabaseConfig struct {
	Host string `yaml:"host"`
	Port int    `yaml:"port"`
	User string `yaml:"user"`
	Name string `yaml:"name"`
}

// CredentialsConfig points to a protected MySQL option file.
type CredentialsConfig struct {
	File string `yaml:"file"`
}

// BackupConfig controls backup storage and retention.
type BackupConfig struct {
	Root          string `yaml:"root"`
	RetentionDays int    `yaml:"retention_days"`
}

// RestoreConfig controls restore safeguards.
type RestoreConfig struct {
	CreatePreBackup bool `yaml:"create_pre_backup"`
}

// PITRConfig identifies the binary-log directory used for point-in-time recovery.
type PITRConfig struct {
	BinlogDir string `yaml:"binlog_dir"`
}

// CommandsConfig identifies required MySQL command-line tools.
type CommandsConfig struct {
	MySQL       string `yaml:"mysql"`
	MySQLDump   string `yaml:"mysqldump"`
	MySQLBinlog string `yaml:"mysqlbinlog"`
}

// LoggingConfig controls application logging.
type LoggingConfig struct {
	Level string `yaml:"level"`
}

// Default returns a configuration populated with safe operational defaults.
func Default() Config {
	return Config{
		Database: DatabaseConfig{
			Port: 3306,
		},
		Backup: BackupConfig{
			RetentionDays: 365,
		},
		Restore: RestoreConfig{
			CreatePreBackup: true,
		},
		Commands: CommandsConfig{
			MySQL:       "mysql",
			MySQLDump:   "mysqldump",
			MySQLBinlog: "mysqlbinlog",
		},
		Logging: LoggingConfig{
			Level: "info",
		},
	}
}

// Load reads and decodes a YAML configuration file.
func Load(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read config file: %w", err)
	}

	cfg, err := LoadBytes(data)
	if err != nil {
		return Config{}, fmt.Errorf("decode config file: %w", err)
	}
	return cfg, nil
}

// LoadBytes decodes one YAML document on top of Default and rejects unknown fields.
func LoadBytes(data []byte) (Config, error) {
	cfg := Default()
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)

	if err := decoder.Decode(&cfg); err != nil && !errors.Is(err, io.EOF) {
		return Config{}, fmt.Errorf("decode YAML: %w", err)
	}

	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return Config{}, errors.New("decode YAML: multiple documents are not allowed")
		}
		return Config{}, fmt.Errorf("decode YAML: %w", err)
	}

	return cfg, nil
}

// Validate checks required fields and the permission of an optional credentials file.
func Validate(cfg Config, modeLookup func(string) (uint32, error)) error {
	if err := ValidateStructure(cfg); err != nil {
		return err
	}

	if cfg.Credentials.File == "" {
		return nil
	}
	if modeLookup != nil {
		mode, err := modeLookup(cfg.Credentials.File)
		if err != nil {
			return errors.New("credentials.file must exist and be readable")
		}
		return validateCredentialsMode(mode)
	}
	return ValidateCredentialsFile(cfg.Credentials.File)
}

// ValidateStructure checks runtime fields without selecting or opening a
// credential source. Callers that implement credential precedence use this
// before validating the selected source.
func ValidateStructure(cfg Config) error {
	if strings.TrimSpace(cfg.Database.Host) == "" {
		return errors.New("database.host must not be empty")
	}
	if strings.TrimSpace(cfg.Database.User) == "" {
		return errors.New("database.user must not be empty")
	}
	if cfg.Database.Port < 1 || cfg.Database.Port > 65535 {
		return errors.New("database.port must be between 1 and 65535")
	}
	if !filepath.IsAbs(cfg.Backup.Root) {
		return errors.New("backup.root must be an absolute path")
	}
	if cfg.Backup.RetentionDays < 0 {
		return errors.New("backup.retention_days must not be negative")
	}
	if strings.TrimSpace(cfg.Commands.MySQL) == "" {
		return errors.New("commands.mysql must not be empty")
	}
	if strings.TrimSpace(cfg.Commands.MySQLDump) == "" {
		return errors.New("commands.mysqldump must not be empty")
	}
	if strings.TrimSpace(cfg.Commands.MySQLBinlog) == "" {
		return errors.New("commands.mysqlbinlog must not be empty")
	}
	if !validLogLevel(cfg.Logging.Level) {
		return errors.New("logging.level must be one of debug, info, warn, or error")
	}
	return nil
}

// ValidateCredentialsFile verifies a stable, private MySQL option file without
// following a final-path symlink.
func ValidateCredentialsFile(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return errors.New("credentials.file must exist and be readable")
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return errors.New("credentials.file must not be a symlink")
	}
	if !info.Mode().IsRegular() {
		return errors.New("credentials.file must be a regular file")
	}
	if err := validateCredentialsMode(uint32(info.Mode().Perm())); err != nil {
		return err
	}

	file, err := os.Open(path)
	if err != nil {
		return errors.New("credentials.file must be readable")
	}
	openedInfo, statErr := file.Stat()
	if statErr != nil {
		return errors.Join(errors.New("credentials.file could not be inspected"), file.Close())
	}
	if !openedInfo.Mode().IsRegular() || !os.SameFile(info, openedInfo) {
		return errors.Join(errors.New("credentials.file identity changed while opening"), file.Close())
	}
	if err := file.Close(); err != nil {
		return errors.New("credentials.file could not be closed")
	}

	return nil
}

func validateCredentialsMode(mode uint32) error {
	if mode != 0o600 {
		return fmt.Errorf("credentials.file permissions must be 0600, got %04o", mode)
	}
	return nil
}

func validLogLevel(level string) bool {
	switch level {
	case "debug", "info", "warn", "error":
		return true
	default:
		return false
	}
}
