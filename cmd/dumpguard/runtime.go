package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/taotecode/dumpguard-mysql/internal/archive"
	"github.com/taotecode/dumpguard-mysql/internal/backup"
	appconfig "github.com/taotecode/dumpguard-mysql/internal/config"
	"github.com/taotecode/dumpguard-mysql/internal/lock"
	"github.com/taotecode/dumpguard-mysql/internal/mysql"
	"github.com/taotecode/dumpguard-mysql/internal/pitr"
	"github.com/taotecode/dumpguard-mysql/internal/restore"
	"github.com/taotecode/dumpguard-mysql/internal/runner"
)

var (
	ErrConfirmationRequired = errors.New("destructive operation requires --yes")
	ErrCredentialsRequired  = errors.New("MySQL credentials are required in non-interactive mode")
	ErrConfigExists         = errors.New("configuration file already exists")
	ErrInvalidConfiguration = errors.New("invalid configuration")
	ErrInvalidCredentials   = errors.New("invalid credentials")
)

type classifiedError struct {
	kind  error
	cause error
}

func (err *classifiedError) Error() string   { return err.cause.Error() }
func (err *classifiedError) Unwrap() []error { return []error{err.kind, err.cause} }

func classify(kind, cause error) error {
	if cause == nil {
		return nil
	}
	return &classifiedError{kind: kind, cause: cause}
}

type usageError struct{ message string }

func (err *usageError) Error() string    { return err.message }
func newUsageError(message string) error { return &usageError{message: message} }

type backupOperations interface {
	Backup(context.Context, backup.Request) (backup.Result, error)
	List(string, string) ([]archive.Item, error)
	Verify(string) (archive.Item, error)
}

type restoreOperations interface {
	Restore(context.Context, restore.Request) (restore.Result, error)
}

type pitrOperations interface {
	Preview(context.Context, pitr.Request) (pitr.Result, error)
	Apply(context.Context, pitr.Request) (pitr.Result, error)
}

type services struct {
	backup  backupOperations
	restore restoreOperations
	pitr    pitrOperations
}

func newServices(cfg appconfig.Config, executor runner.Executor, credentialFile string) services {
	archives := archive.New()
	backupService := backup.NewService(executor, archives, lock.New())
	configureMySQLClient(backupService.Client, cfg, credentialFile)

	restoreService := restore.NewService(executor, archives)
	configureMySQLClient(restoreService.Client, cfg, credentialFile)

	pitrService := pitr.NewService(executor, nil)
	pitrService.Archives = archives
	configureMySQLClient(pitrService.Client, cfg, credentialFile)
	return services{backup: backupService, restore: restoreService, pitr: pitrService}
}

func configureMySQLClient(client *mysql.Client, cfg appconfig.Config, credentialFile string) {
	client.CredentialFile = credentialFile
	client.MySQLCommand = cfg.Commands.MySQL
	client.DumpCommand = cfg.Commands.MySQLDump
	client.BinlogCommand = cfg.Commands.MySQLBinlog
}

func databaseFromConfig(cfg appconfig.Config) mysql.Database {
	return mysql.Database{
		Host: cfg.Database.Host,
		Port: cfg.Database.Port,
		User: cfg.Database.User,
		Name: cfg.Database.Name,
	}
}

type commandExecutor struct {
	next        runner.Executor
	timeout     time.Duration
	environment func() []string
}

func (executor commandExecutor) Run(ctx context.Context, command runner.Command) (runner.Result, error) {
	environment := command.Env
	if environment == nil {
		environment = executor.environment()
	}
	command.Env, command.SensitiveValues = sanitizeEnvironment(environment, command.SensitiveValues)
	if executor.timeout <= 0 {
		return executor.next.Run(ctx, command)
	}
	commandContext, cancel := context.WithTimeout(ctx, executor.timeout)
	defer cancel()
	return executor.next.Run(commandContext, command)
}

func sanitizeEnvironment(environment, sensitive []string) ([]string, []string) {
	safe := make([]string, 0, len(environment))
	values := append([]string(nil), sensitive...)
	for _, assignment := range environment {
		name, value, found := strings.Cut(assignment, "=")
		if name == "MYSQL_PWD" || name == "DUMPGUARD_DB_PASSWORD" {
			if found && value != "" {
				values = append(values, value)
			}
			continue
		}
		safe = append(safe, assignment)
	}
	return safe, values
}

func (app *application) executor() runner.Executor {
	return commandExecutor{next: app.config.Runner, timeout: app.options.timeout, environment: os.Environ}
}

func (app *application) preflight(commandNames ...string) error {
	for _, name := range commandNames {
		if strings.TrimSpace(name) == "" {
			return errors.New("required command path is empty")
		}
		if _, err := app.config.LookPath(name); err != nil {
			return fmt.Errorf("required command %q is unavailable: %w", filepath.Base(name), err)
		}
	}
	return nil
}

type credential struct {
	path    string
	cleanup func() error
}

func withCredential(selected credential, operation func() error) error {
	operationErr := operation()
	if selected.cleanup == nil {
		return operationErr
	}
	return errors.Join(operationErr, selected.cleanup())
}

func (app *application) resolveCredential(cfg appconfig.Config, dryRun bool) (credential, error) {
	if app.options.defaultsExtraFile != "" {
		if err := appconfig.ValidateCredentialsFile(app.options.defaultsExtraFile); err != nil {
			return credential{}, classify(ErrInvalidCredentials, err)
		}
		return credential{path: app.options.defaultsExtraFile, cleanup: func() error { return nil }}, nil
	}
	if cfg.Credentials.File != "" {
		if err := appconfig.ValidateCredentialsFile(cfg.Credentials.File); err != nil {
			return credential{}, classify(ErrInvalidCredentials, err)
		}
		return credential{path: cfg.Credentials.File, cleanup: func() error { return nil }}, nil
	}
	if password, found := app.config.LookupEnv("DUMPGUARD_DB_PASSWORD"); found {
		if dryRun {
			return credential{cleanup: func() error { return nil }}, nil
		}
		return createTemporaryCredential(password)
	}
	if dryRun {
		return credential{cleanup: func() error { return nil }}, nil
	}
	if !app.config.IsTerminal() {
		return credential{}, ErrCredentialsRequired
	}
	if _, err := fmt.Fprint(app.config.Err, "MySQL password: "); err != nil {
		return credential{}, err
	}
	password, err := app.config.ReadPassword()
	if err != nil {
		return credential{}, fmt.Errorf("read MySQL password: %w", err)
	}
	_, _ = fmt.Fprintln(app.config.Err)
	return createTemporaryCredential(string(password))
}

func createTemporaryCredential(password string) (credential, error) {
	file, err := os.CreateTemp("", "dumpguard-client-*.cnf")
	if err != nil {
		return credential{}, fmt.Errorf("create temporary credential file: %w", err)
	}
	path := file.Name()
	cleanup := func() error { return os.Remove(path) }
	if err := os.Chmod(path, 0o600); err != nil {
		return credential{}, errors.Join(err, file.Close(), cleanup())
	}
	contents := "[client]\npassword=\"" + escapeOptionValue(password) + "\"\n"
	_, writeErr := io.WriteString(file, contents)
	syncErr := file.Sync()
	closeErr := file.Close()
	if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
		return credential{}, errors.Join(fmt.Errorf("write temporary credential file: %w", err), cleanup())
	}
	return credential{path: path, cleanup: cleanup}, nil
}

func escapeOptionValue(value string) string {
	replacer := strings.NewReplacer(
		"\\", "\\\\",
		"\"", "\\\"",
		"\n", "\\n",
		"\r", "\\r",
		"\t", "\\t",
	)
	return replacer.Replace(value)
}

func defaultGeneratedConfig(workingDirectory string) appconfig.Config {
	cfg := appconfig.Default()
	cfg.Database.Host = "localhost"
	cfg.Database.User = "dumpguard"
	cfg.Database.Name = "application"
	cfg.Credentials.File = ""
	cfg.Backup.Root = filepath.Join(workingDirectory, "backups")
	cfg.PITR.BinlogDir = "/var/lib/mysql"
	return cfg
}

func writeConfigExclusive(path string, cfg appconfig.Config) error {
	contents, err := yaml.Marshal(cfg)
	if err != nil {
		return fmt.Errorf("encode configuration: %w", err)
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return fmt.Errorf("%w: %q", ErrConfigExists, path)
	}
	if err != nil {
		return fmt.Errorf("create configuration: %w", err)
	}
	succeeded := false
	defer func() {
		if !succeeded {
			_ = os.Remove(path)
		}
	}()
	_, writeErr := file.Write(contents)
	syncErr := file.Sync()
	closeErr := file.Close()
	if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
		return fmt.Errorf("write configuration: %w", err)
	}
	succeeded = true
	return nil
}
