package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/spf13/cobra"

	"github.com/taotecode/dumpguard-mysql/internal/archive"
	"github.com/taotecode/dumpguard-mysql/internal/backup"
	appconfig "github.com/taotecode/dumpguard-mysql/internal/config"
	"github.com/taotecode/dumpguard-mysql/internal/mysql"
	"github.com/taotecode/dumpguard-mysql/internal/pitr"
	"github.com/taotecode/dumpguard-mysql/internal/restore"
)

var cliHashPattern = regexp.MustCompile(`^[0-9A-Fa-f]{64}$`)

type resultRecord struct {
	SchemaVersion int             `json:"schema_version"`
	Command       string          `json:"command"`
	DryRun        bool            `json:"dry_run,omitempty"`
	ConfigPath    string          `json:"config_path,omitempty"`
	Version       string          `json:"version,omitempty"`
	Commit        string          `json:"commit,omitempty"`
	BuildDate     string          `json:"build_date,omitempty"`
	Archive       string          `json:"archive,omitempty"`
	Database      string          `json:"database,omitempty"`
	TableCount    int             `json:"table_count,omitempty"`
	Items         []archiveRecord `json:"items,omitempty"`
	Pruned        []archiveRecord `json:"pruned,omitempty"`
	SQLFile       string          `json:"sql_file,omitempty"`
	SQLSHA256     string          `json:"sql_sha256,omitempty"`
	Lines         int64           `json:"lines,omitempty"`
	Transactions  int64           `json:"transactions,omitempty"`
}

type archiveRecord struct {
	Archive       string `json:"archive"`
	Checksum      string `json:"checksum,omitempty"`
	Manifest      string `json:"manifest,omitempty"`
	Database      string `json:"database,omitempty"`
	CreatedAt     string `json:"created_at,omitempty"`
	ChecksumValid bool   `json:"checksum_valid"`
	SHA256        string `json:"sha256,omitempty"`
}

func (app *application) newConfigCommand() *cobra.Command {
	command := &cobra.Command{Use: "config", Short: "Manage DumpGuard configuration", Args: cobra.NoArgs}
	command.AddCommand(&cobra.Command{
		Use:   "init",
		Short: "Create a private example configuration",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			path, err := filepath.Abs(app.options.configPath)
			if err != nil {
				return fmt.Errorf("resolve configuration path: %w", err)
			}
			workingDirectory, err := app.config.Getwd()
			if err != nil {
				return fmt.Errorf("resolve working directory: %w", err)
			}
			cfg := defaultGeneratedConfig(workingDirectory)
			if err := appconfig.ValidateStructure(cfg); err != nil {
				return fmt.Errorf("validate generated configuration: %w", err)
			}
			if !app.options.dryRun {
				if err := writeConfigExclusive(path, cfg); err != nil {
					return err
				}
			}
			return app.writeResult(resultRecord{SchemaVersion: 1, Command: "config init", DryRun: app.options.dryRun, ConfigPath: path})
		},
	})
	return command
}

func (app *application) newBackupCommand() *cobra.Command {
	var databases, excluded []string
	command := &cobra.Command{
		Use:   "backup",
		Short: "Create verified logical backups",
		Args:  cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			cfg, runtimeServices, credential, err := app.prepareRuntime(app.options.dryRun, func(cfg appconfig.Config) []string {
				return []string{cfg.Commands.MySQL, cfg.Commands.MySQLDump}
			})
			if err != nil {
				return err
			}
			return withCredential(credential, func() error {
				if app.options.dryRun {
					return app.writeResult(resultRecord{SchemaVersion: 1, Command: "backup", DryRun: true})
				}
				if runtimeServices.backup == nil {
					return errors.New("backup service is unavailable")
				}
				result, err := runtimeServices.backup.Backup(command.Context(), backup.Request{
					Root: cfg.Backup.Root, Connection: databaseFromConfig(cfg), Databases: databases,
					ExcludeDatabases: excluded, RetentionDays: cfg.Backup.RetentionDays, At: app.config.Now(),
				})
				if err != nil {
					return err
				}
				return app.writeResult(resultRecord{
					SchemaVersion: 1, Command: "backup", Items: archiveItems(result.Items), Pruned: archiveResults(result.Pruned),
				})
			})
		},
	}
	command.Flags().StringSliceVar(&databases, "database", nil, "database to back up (repeatable)")
	command.Flags().StringSliceVar(&excluded, "exclude-database", nil, "database to exclude (repeatable)")
	return command
}

func (app *application) newListCommand() *cobra.Command {
	var database string
	command := &cobra.Command{
		Use:   "list",
		Short: "List committed backup archives",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			cfg, err := app.config.LoadConfig(app.options.configPath)
			if err != nil {
				return classify(ErrInvalidConfiguration, err)
			}
			if !filepath.IsAbs(cfg.Backup.Root) {
				return classify(ErrInvalidConfiguration, errors.New("backup.root must be an absolute path"))
			}
			if database == "" {
				database = cfg.Database.Name
			}
			runtimeServices := app.config.NewServices(cfg, app.executor(), "")
			if runtimeServices.backup == nil {
				return errors.New("backup service is unavailable")
			}
			items, err := runtimeServices.backup.List(cfg.Backup.Root, database)
			if err != nil {
				return err
			}
			return app.writeResult(resultRecord{SchemaVersion: 1, Command: "list", Items: archiveItems(items)})
		},
	}
	command.Flags().StringVar(&database, "database", "", "database to list")
	return command
}

func (app *application) newVerifyCommand() *cobra.Command {
	var archivePath string
	command := &cobra.Command{
		Use:   "verify",
		Short: "Verify a backup archive triplet",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			if !filepath.IsAbs(archivePath) {
				return newUsageError("--backup must be an absolute path")
			}
			cfg := appconfig.Default()
			runtimeServices := app.config.NewServices(cfg, app.executor(), "")
			if runtimeServices.backup == nil {
				return errors.New("backup service is unavailable")
			}
			item, err := runtimeServices.backup.Verify(archivePath)
			if err != nil {
				return err
			}
			return app.writeResult(resultRecord{SchemaVersion: 1, Command: "verify", Items: archiveItems([]archive.Item{item})})
		},
	}
	command.Flags().StringVar(&archivePath, "backup", "", "absolute backup archive path")
	return command
}

func (app *application) newRestoreCommand() *cobra.Command {
	var archivePath string
	command := &cobra.Command{
		Use:   "restore",
		Short: "Restore a verified full backup",
		Args:  cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			if !app.options.yes && !app.options.dryRun {
				return ErrConfirmationRequired
			}
			if !filepath.IsAbs(archivePath) {
				return newUsageError("--backup must be an absolute path")
			}
			cfg, runtimeServices, credential, err := app.prepareRuntime(app.options.dryRun, func(cfg appconfig.Config) []string {
				commands := []string{cfg.Commands.MySQL}
				if cfg.Restore.CreatePreBackup {
					commands = append(commands, cfg.Commands.MySQLDump)
				}
				return commands
			})
			if err != nil {
				return err
			}
			return withCredential(credential, func() error {
				if app.options.dryRun {
					if _, err := archive.New().Verify(archivePath); err != nil {
						return err
					}
					return app.writeResult(resultRecord{SchemaVersion: 1, Command: "restore", DryRun: true, Archive: archivePath})
				}
				if runtimeServices.restore == nil {
					return errors.New("restore service is unavailable")
				}
				result, err := runtimeServices.restore.Restore(command.Context(), restore.Request{
					Archive: archivePath, Database: databaseFromConfig(cfg), CreatePreBackup: cfg.Restore.CreatePreBackup,
					PreBackupRoot: cfg.Backup.Root, At: app.config.Now(),
				})
				if err != nil {
					return err
				}
				return app.writeResult(resultRecord{
					SchemaVersion: 1, Command: "restore", Archive: archivePath, Database: cfg.Database.Name,
					TableCount: result.Verification.TableCount, Items: archiveItems(result.PreBackup),
				})
			})
		},
	}
	command.Flags().StringVar(&archivePath, "backup", "", "absolute backup archive path")
	return command
}

func (app *application) newPITRCommand() *cobra.Command {
	command := &cobra.Command{Use: "pitr", Short: "Point-in-time recovery", Args: cobra.NoArgs}
	command.AddCommand(app.newPITRPreviewCommand(), app.newPITRApplyCommand())
	return command
}

func (app *application) newPITRPreviewCommand() *cobra.Command {
	var from, to string
	command := &cobra.Command{
		Use:   "preview",
		Short: "Generate replayable SQL from local binary logs",
		Args:  cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			if err := pitr.ValidateWindow(from, to); err != nil {
				return newUsageError(err.Error())
			}
			cfg, runtimeServices, credential, err := app.prepareRuntime(app.options.dryRun, func(cfg appconfig.Config) []string {
				return []string{cfg.Commands.MySQLBinlog}
			})
			if err != nil {
				return err
			}
			return withCredential(credential, func() error {
				request := pitr.Request{
					Database: databaseFromConfig(cfg), BackupRoot: cfg.Backup.Root, From: from, To: to, BinlogDir: cfg.PITR.BinlogDir,
				}
				if app.options.dryRun {
					if err := mysql.ValidateIdentifier(request.Database.Name); err != nil {
						return err
					}
					if !filepath.IsAbs(request.BackupRoot) || !filepath.IsAbs(request.BinlogDir) {
						return errors.New("PITR backup root and binlog directory must be absolute paths")
					}
					return app.writeResult(resultRecord{SchemaVersion: 1, Command: "pitr preview", DryRun: true})
				}
				if runtimeServices.pitr == nil {
					return errors.New("PITR service is unavailable")
				}
				result, err := runtimeServices.pitr.Preview(command.Context(), request)
				if err != nil {
					return err
				}
				return app.writePITRResult("pitr preview", result)
			})
		},
	}
	command.Flags().StringVar(&from, "from", "", "RFC3339 start time")
	command.Flags().StringVar(&to, "to", "", "RFC3339 stop time")
	return command
}

func (app *application) newPITRApplyCommand() *cobra.Command {
	var sqlFile, expectedHash string
	command := &cobra.Command{
		Use:   "apply",
		Short: "Apply previously previewed PITR SQL",
		Args:  cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			if !app.options.yes && !app.options.dryRun {
				return ErrConfirmationRequired
			}
			if !filepath.IsAbs(sqlFile) || !cliHashPattern.MatchString(expectedHash) {
				return newUsageError("--sql-file must be absolute and --sha256 must contain 64 hexadecimal characters")
			}
			cfg, runtimeServices, credential, err := app.prepareRuntime(app.options.dryRun, func(cfg appconfig.Config) []string {
				return []string{cfg.Commands.MySQL}
			})
			if err != nil {
				return err
			}
			return withCredential(credential, func() error {
				request := pitr.Request{Database: databaseFromConfig(cfg), SQLFile: sqlFile, ExpectedSQLSHA256: expectedHash}
				if app.options.dryRun {
					if err := mysql.ValidateIdentifier(request.Database.Name); err != nil {
						return err
					}
					return app.writeResult(resultRecord{SchemaVersion: 1, Command: "pitr apply", DryRun: true, SQLFile: sqlFile, SQLSHA256: strings.ToLower(expectedHash)})
				}
				if runtimeServices.pitr == nil {
					return errors.New("PITR service is unavailable")
				}
				result, err := runtimeServices.pitr.Apply(command.Context(), request)
				if err != nil {
					return err
				}
				return app.writePITRResult("pitr apply", result)
			})
		},
	}
	command.Flags().StringVar(&sqlFile, "sql-file", "", "absolute preview SQL path")
	command.Flags().StringVar(&expectedHash, "sha256", "", "expected preview SQL SHA-256")
	return command
}

func (app *application) newVersionCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Show build information",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			info := app.config.BuildInfo
			return app.writeResult(resultRecord{
				SchemaVersion: 1, Command: "version", Version: info.Version, Commit: info.Commit, BuildDate: info.BuildDate,
			})
		},
	}
}

func (app *application) prepareRuntime(dryRun bool, commands func(appconfig.Config) []string) (appconfig.Config, services, credential, error) {
	cfg, err := app.config.LoadConfig(app.options.configPath)
	if err != nil {
		return cfg, services{}, credential{}, classify(ErrInvalidConfiguration, err)
	}
	if err := appconfig.ValidateStructure(cfg); err != nil {
		return cfg, services{}, credential{}, classify(ErrInvalidConfiguration, err)
	}
	if err := app.preflight(commands(cfg)...); err != nil {
		return cfg, services{}, credential{}, err
	}
	selectedCredential, err := app.resolveCredential(cfg, dryRun)
	if err != nil {
		return cfg, services{}, credential{}, err
	}
	if dryRun {
		return cfg, services{}, selectedCredential, nil
	}
	return cfg, app.config.NewServices(cfg, app.executor(), selectedCredential.path), selectedCredential, nil
}

func (app *application) writePITRResult(command string, result pitr.Result) error {
	return app.writeResult(resultRecord{
		SchemaVersion: 1, Command: command, SQLFile: result.SQLFile, SQLSHA256: result.SQLSHA256,
		Lines: result.Lines, Transactions: result.Transactions,
	})
}

func (app *application) writeResult(record resultRecord) error {
	if app.options.json {
		encoder := json.NewEncoder(app.config.Out)
		encoder.SetEscapeHTML(false)
		return encoder.Encode(record)
	}
	fields := []struct {
		name    string
		value   any
		include bool
	}{
		{"schema_version", record.SchemaVersion, true}, {"command", record.Command, true},
		{"dry_run", record.DryRun, record.DryRun}, {"config_path", record.ConfigPath, record.ConfigPath != ""},
		{"version", record.Version, record.Version != ""}, {"commit", record.Commit, record.Commit != ""},
		{"build_date", record.BuildDate, record.BuildDate != ""}, {"archive", record.Archive, record.Archive != ""},
		{"database", record.Database, record.Database != ""}, {"table_count", record.TableCount, record.TableCount != 0},
		{"items", record.Items, record.Items != nil}, {"pruned", record.Pruned, record.Pruned != nil},
		{"sql_file", record.SQLFile, record.SQLFile != ""}, {"sql_sha256", record.SQLSHA256, record.SQLSHA256 != ""},
		{"lines", record.Lines, record.SQLFile != ""}, {"transactions", record.Transactions, record.SQLFile != ""},
	}
	for _, field := range fields {
		if !field.include {
			continue
		}
		value, err := json.Marshal(field.value)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(app.config.Out, "%s=%s\n", field.name, value); err != nil {
			return err
		}
	}
	return nil
}

func archiveItems(items []archive.Item) []archiveRecord {
	result := make([]archiveRecord, 0, len(items))
	for _, item := range items {
		result = append(result, archiveRecord{
			Archive: item.Result.Archive, Checksum: item.Result.Checksum, Manifest: item.Result.Manifest,
			Database: item.Metadata.Database, CreatedAt: item.Metadata.CreatedAt.UTC().Format("2006-01-02T15:04:05Z"),
			ChecksumValid: item.ChecksumValid, SHA256: item.SHA256,
		})
	}
	return result
}

func archiveResults(items []archive.Result) []archiveRecord {
	result := make([]archiveRecord, 0, len(items))
	for _, item := range items {
		result = append(result, archiveRecord{Archive: item.Archive, Checksum: item.Checksum, Manifest: item.Manifest})
	}
	return result
}
