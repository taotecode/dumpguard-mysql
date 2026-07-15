// Package backup coordinates logical MySQL dumps and the archive lifecycle.
package backup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/taotecode/dumpguard-mysql/internal/archive"
	"github.com/taotecode/dumpguard-mysql/internal/lock"
	"github.com/taotecode/dumpguard-mysql/internal/mysql"
	"github.com/taotecode/dumpguard-mysql/internal/runner"
)

const defaultDumpCommand = "mysqldump"

// Request describes one backup run. An explicit Databases list takes
// precedence over Connection.Name; when both are empty, all server databases
// are discovered through SHOW DATABASES.
type Request struct {
	Root             string
	Connection       mysql.Database
	Databases        []string
	ExcludeDatabases []string
	RetentionDays    int
	At               time.Time
}

// Result contains newly committed archives and any archives pruned after all
// requested databases were backed up successfully.
type Result struct {
	Items  []archive.Item
	Pruned []archive.Result
}

// Service coordinates the MySQL tools, archive service, and process lock.
type Service struct {
	Runner   runner.Executor
	Client   *mysql.Client
	Archives *archive.Service
	Locker   lock.Locker
}

// NewService constructs a backup service, supplying production defaults for
// dependencies omitted by the caller.
func NewService(executor runner.Executor, archives *archive.Service, locker lock.Locker) *Service {
	if executor == nil {
		executor = runner.New()
	}
	if archives == nil {
		archives = archive.New()
	}
	if locker == nil {
		locker = lock.New()
	}
	return &Service{
		Runner:   executor,
		Client:   mysql.New(executor),
		Archives: archives,
		Locker:   locker,
	}
}

// Backup creates and verifies one archive per selected database, then applies
// the optional retention policy. The lock is non-blocking.
func (service *Service) Backup(ctx context.Context, request Request) (result Result, retErr error) {
	executor, client, archives, locker, err := service.dependencies()
	if err != nil {
		return result, err
	}
	if err := validateRequest(request); err != nil {
		return result, err
	}

	at := request.At
	if at.IsZero() {
		at = time.Now().UTC()
	} else {
		at = at.UTC()
	}

	handle, err := locker.Acquire(filepath.Join(request.Root, ".dumpguard.lock"))
	if err != nil {
		return result, fmt.Errorf("acquire backup lock: %w", err)
	}
	if handle == nil {
		return result, errors.New("acquire backup lock: locker returned a nil handle")
	}
	defer func() {
		if err := handle.Release(); err != nil {
			retErr = errors.Join(retErr, fmt.Errorf("release backup lock: %w", err))
		}
	}()

	databases, err := resolveDatabases(ctx, client, request)
	if err != nil {
		return result, safeError("resolve backup databases", err, client.CredentialFile)
	}
	if len(databases) == 0 {
		return result, errors.New("no databases selected for backup")
	}

	result.Items = make([]archive.Item, 0, len(databases))
	for _, databaseName := range databases {
		item, err := backupDatabase(ctx, executor, client, archives, request, databaseName, at)
		if err != nil {
			return result, err
		}
		result.Items = append(result.Items, item)
	}

	if request.RetentionDays > 0 {
		cutoff := at.AddDate(0, 0, -request.RetentionDays)
		pruned, err := archives.Prune(request.Root, cutoff)
		result.Pruned = pruned
		if err != nil {
			return result, fmt.Errorf("prune backup archives: %w", err)
		}
	}
	return result, nil
}

// List returns the archives for one database.
func (service *Service) List(root, database string) ([]archive.Item, error) {
	archives := archive.New()
	if service != nil && service.Archives != nil {
		archives = service.Archives
	}
	items, err := archives.List(root, database)
	if err != nil {
		return items, fmt.Errorf("list backup archives: %w", err)
	}
	return items, nil
}

// Verify validates one committed archive triplet.
func (service *Service) Verify(path string) (archive.Item, error) {
	archives := archive.New()
	if service != nil && service.Archives != nil {
		archives = service.Archives
	}
	item, err := archives.Verify(path)
	if err != nil {
		return item, fmt.Errorf("verify backup archive: %w", err)
	}
	return item, nil
}

func (service *Service) dependencies() (runner.Executor, *mysql.Client, *archive.Service, lock.Locker, error) {
	if service == nil {
		return nil, nil, nil, nil, errors.New("backup service is nil")
	}
	if service.Runner == nil {
		return nil, nil, nil, nil, errors.New("backup runner is nil")
	}
	if service.Client == nil {
		return nil, nil, nil, nil, errors.New("backup MySQL client is nil")
	}
	if service.Client.Runner == nil {
		return nil, nil, nil, nil, errors.New("backup MySQL client runner is nil")
	}
	if service.Archives == nil {
		return nil, nil, nil, nil, errors.New("backup archive service is nil")
	}
	if service.Locker == nil {
		return nil, nil, nil, nil, errors.New("backup locker is nil")
	}
	return service.Runner, service.Client, service.Archives, service.Locker, nil
}

func validateRequest(request Request) error {
	if !filepath.IsAbs(request.Root) {
		return errors.New("backup root must be an absolute path")
	}
	if request.RetentionDays < 0 {
		return errors.New("backup retention days must not be negative")
	}
	if !request.At.IsZero() {
		year := request.At.UTC().Year()
		if year < 1 || year > 9999 {
			return fmt.Errorf("backup time UTC year must be between 1 and 9999, got %d", year)
		}
	}
	for _, database := range request.Databases {
		if err := mysql.ValidateIdentifier(database); err != nil {
			return fmt.Errorf("validate backup database %q: %w", database, err)
		}
	}
	if len(request.Databases) == 0 && request.Connection.Name != "" {
		if err := mysql.ValidateIdentifier(request.Connection.Name); err != nil {
			return fmt.Errorf("validate backup database %q: %w", request.Connection.Name, err)
		}
	}
	for _, database := range request.ExcludeDatabases {
		if err := mysql.ValidateIdentifier(database); err != nil {
			return fmt.Errorf("validate excluded database %q: %w", database, err)
		}
	}
	return nil
}

func resolveDatabases(ctx context.Context, client *mysql.Client, request Request) ([]string, error) {
	var candidates []string
	switch {
	case len(request.Databases) > 0:
		candidates = request.Databases
	case request.Connection.Name != "":
		candidates = []string{request.Connection.Name}
	default:
		discovered, err := client.ListDatabases(ctx, request.Connection)
		if err != nil {
			return nil, err
		}
		candidates = discovered
	}

	excluded := make(map[string]struct{}, len(request.ExcludeDatabases))
	for _, database := range request.ExcludeDatabases {
		excluded[database] = struct{}{}
	}
	seen := make(map[string]struct{}, len(candidates))
	databases := make([]string, 0, len(candidates))
	for _, database := range candidates {
		if err := mysql.ValidateIdentifier(database); err != nil {
			return nil, fmt.Errorf("validate selected database %q: %w", database, err)
		}
		if _, skip := excluded[database]; skip {
			continue
		}
		if _, duplicate := seen[database]; duplicate {
			continue
		}
		seen[database] = struct{}{}
		databases = append(databases, database)
	}
	return databases, nil
}

func backupDatabase(
	ctx context.Context,
	executor runner.Executor,
	client *mysql.Client,
	archives *archive.Service,
	request Request,
	databaseName string,
	at time.Time,
) (archive.Item, error) {
	database := request.Connection
	database.Name = databaseName
	sensitive := client.CredentialFile

	serverVersion, err := client.ServerVersion(ctx, database)
	if err != nil {
		return archive.Item{}, databaseError(databaseName, "query server version", err, sensitive)
	}
	dumpToolVersion, err := client.DumpToolVersion(ctx)
	if err != nil {
		return archive.Item{}, databaseError(databaseName, "query dump tool version", err, sensitive)
	}
	args, err := client.DumpArgs(database)
	if err != nil {
		return archive.Item{}, databaseError(databaseName, "build dump arguments", err, sensitive)
	}
	args, err = replaceReplicationMetadataArg(args, mysql.ReplicationMetadataArg(dumpToolVersion))
	if err != nil {
		return archive.Item{}, databaseError(databaseName, "build dump arguments", err, sensitive)
	}

	dumpCtx, cancelDump := context.WithCancel(ctx)
	defer cancelDump()
	reader, writer := io.Pipe()
	runDone := make(chan error, 1)
	go func() {
		_, runErr := executor.Run(dumpCtx, runner.Command{
			Name:            dumpCommandName(client.DumpCommand),
			Args:            args,
			Stdout:          writer,
			SensitiveValues: []string{client.CredentialFile},
		})
		_ = writer.CloseWithError(runErr)
		runDone <- runErr
	}()

	manifest := archive.Manifest{
		Database:        databaseName,
		CreatedAt:       at,
		ServerVersion:   serverVersion,
		DumpToolVersion: dumpToolVersion,
	}
	finalized, finalizeErr := archives.Finalize(request.Root, databaseName, reader, manifest, at)
	if finalizeErr != nil {
		cancelDump()
		_ = reader.CloseWithError(finalizeErr)
	} else {
		_ = reader.Close()
	}
	runErr := <-runDone
	cancelDump()

	if finalizeErr != nil {
		cause := finalizeErr
		stage := "finalize archive"
		if runErr != nil {
			cause = errors.Join(finalizeErr, runErr)
		}
		if runErr != nil && errors.Is(finalizeErr, runErr) {
			stage = "run mysqldump"
		}
		return archive.Item{}, databaseError(databaseName, stage, cause, sensitive)
	}
	if runErr != nil {
		return archive.Item{}, databaseError(databaseName, "run mysqldump", runErr, sensitive)
	}

	item, err := archives.Verify(finalized.Archive)
	if err != nil {
		return item, databaseError(databaseName, "verify archive", err, sensitive)
	}
	return item, nil
}

func replaceReplicationMetadataArg(args []string, replacement string) ([]string, error) {
	replaced := append([]string(nil), args...)
	matchCount := 0
	for index, arg := range replaced {
		if arg == "--master-data=2" || arg == "--source-data=2" {
			replaced[index] = replacement
			matchCount++
		}
	}
	if matchCount != 1 {
		return nil, fmt.Errorf("dump arguments contain %d replication metadata options, want 1", matchCount)
	}
	return replaced, nil
}

func dumpCommandName(configured string) string {
	if strings.TrimSpace(configured) == "" {
		return defaultDumpCommand
	}
	return configured
}

type safeOperationError struct {
	prefix          string
	cause           error
	sensitiveValues []string
}

func (err *safeOperationError) Error() string {
	message := err.prefix
	if err.cause != nil {
		message += ": " + err.cause.Error()
	}
	return runner.RedactText(message, err.sensitiveValues)
}

func (err *safeOperationError) Unwrap() error {
	return err.cause
}

func safeError(prefix string, cause error, sensitiveValues ...string) error {
	return &safeOperationError{
		prefix:          prefix,
		cause:           cause,
		sensitiveValues: append([]string(nil), sensitiveValues...),
	}
}

func databaseError(database, stage string, cause error, sensitiveValues ...string) error {
	return safeError(fmt.Sprintf("backup database %q: %s", database, stage), cause, sensitiveValues...)
}
