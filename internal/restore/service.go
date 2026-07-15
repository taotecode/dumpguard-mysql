// Package restore coordinates verified full logical restores.
package restore

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/taotecode/dumpguard-mysql/internal/archive"
	"github.com/taotecode/dumpguard-mysql/internal/backup"
	"github.com/taotecode/dumpguard-mysql/internal/lock"
	"github.com/taotecode/dumpguard-mysql/internal/mysql"
	"github.com/taotecode/dumpguard-mysql/internal/runner"
)

const defaultMySQLCommand = "mysql"

var (
	// ErrPreRestoreBackup identifies a requested protective backup that did not
	// complete. The underlying backup error remains available through errors.Is.
	ErrPreRestoreBackup = errors.New("pre-restore backup failed")
)

// Request describes one verified full-archive restore.
type Request struct {
	Archive         string
	Database        mysql.Database
	CreatePreBackup bool
	PreBackupRoot   string
	At              time.Time
}

// Result reports the protective backup and post-restore database state. A
// successful restore never exposes a temporary SQL path; failures expose a
// retained path through Failure instead.
type Result struct {
	PreBackup    []archive.Item
	Verification mysql.Verification
	SQLFile      string
}

// Failure reports the stage that failed and, once extraction has started, the
// private SQL file retained for diagnosis or retry.
type Failure struct {
	Stage   string
	SQLFile string
	Err     error

	sensitiveValues []string
}

// Error returns a credential-redacted diagnostic.
func (failure *Failure) Error() string {
	if failure == nil {
		return "restore failed"
	}
	message := "restore failed"
	if failure.Stage != "" {
		message = fmt.Sprintf("restore failed at %s", failure.Stage)
	}
	if failure.SQLFile != "" {
		message += fmt.Sprintf("; SQL retained at %q", failure.SQLFile)
	}
	if failure.Err != nil {
		message += ": " + failure.Err.Error()
	}
	return runner.RedactText(message, failure.sensitiveValues)
}

// Unwrap preserves errors.Is and errors.As for the underlying operation.
func (failure *Failure) Unwrap() error {
	if failure == nil {
		return nil
	}
	return failure.Err
}

// PreBackupper is the subset of backup.Service used for a protective backup.
type PreBackupper interface {
	Backup(context.Context, backup.Request) (backup.Result, error)
}

// Service coordinates archive verification, optional protective backup,
// private extraction, MySQL import, and post-restore verification.
type Service struct {
	Runner       runner.Executor
	Client       *mysql.Client
	Archives     *archive.Service
	PreBackupper PreBackupper
	TempRoot     string
	Locker       lock.Locker
	LockRoot     string

	ops                fileOps
	defaultLockRootErr error
}

type syncedFile interface {
	io.Writer
	Name() string
	Sync() error
	Close() error
}

type statReadCloser interface {
	io.ReadCloser
	Stat() (os.FileInfo, error)
}

type fileOps struct {
	mkdirTemp   func(string, string) (string, error)
	mkdirAll    func(string, os.FileMode) error
	createTemp  func(string, string) (syncedFile, error)
	createFile  func(string) (syncedFile, error)
	openRead    func(string) (statReadCloser, error)
	openFile    func(string) (io.ReadCloser, error)
	openPrivate func(string) (io.ReadCloser, error)
	openSQL     func(string) (io.ReadCloser, error)
	chmod       func(string, os.FileMode) error
	lstat       func(string) (os.FileInfo, error)
	stat        func(string) (os.FileInfo, error)
	removeAll   func(string) error
}

// NewService constructs a restore service and supplies production defaults for
// omitted dependencies. The default protective backup shares the same MySQL
// client so command and credential configuration stay consistent.
func NewService(executor runner.Executor, archives *archive.Service) *Service {
	if executor == nil {
		executor = runner.New()
	}
	if archives == nil {
		archives = archive.New()
	}
	client := mysql.New(executor)
	preBackup := backup.NewService(executor, archives, lock.New())
	preBackup.Client = client
	lockRoot, lockRootErr := defaultRestoreLockRoot()
	return &Service{
		Runner:             executor,
		Client:             client,
		Archives:           archives,
		PreBackupper:       preBackup,
		Locker:             lock.New(),
		LockRoot:           lockRoot,
		defaultLockRootErr: lockRootErr,
		ops:                defaultFileOps(),
	}
}

// Restore verifies and imports one full logical archive. It does not prompt or
// read standard input; confirmation belongs to the CLI layer.
func (service *Service) Restore(ctx context.Context, request Request) (result Result, retErr error) {
	if err := validateRequest(request); err != nil {
		return result, err
	}
	if service == nil {
		return result, errors.New("restore service is nil")
	}
	if service.Archives == nil {
		return result, errors.New("restore archive service is nil")
	}
	if err := service.validateDependencies(request.CreatePreBackup); err != nil {
		return result, err
	}
	if service.LockRoot == "" && service.defaultLockRootErr != nil {
		return result, fmt.Errorf("resolve restore lock root from user cache directory: %w", service.defaultLockRootErr)
	}
	ops := service.effectiveOps()
	tempRoot, err := resolveRestorePaths(request, service.TempRoot, ops)
	if err != nil {
		return result, err
	}
	lockPath, err := restoreLockPath(service.LockRoot, request.Database)
	if err != nil {
		return result, err
	}
	if ctx == nil {
		return result, errors.New("restore context is nil")
	}
	if err := ctx.Err(); err != nil {
		return result, service.failure("check context", "", err)
	}
	handle, err := service.Locker.Acquire(lockPath)
	if err != nil {
		return result, service.failure("acquire restore lock", "", fmt.Errorf("acquire restore lock: %w", err))
	}
	if handle == nil {
		return result, service.failure("acquire restore lock", "", errors.New("acquire restore lock: locker returned a nil handle"))
	}
	defer func() {
		if err := handle.Release(); err != nil {
			releaseErr := fmt.Errorf("release restore lock: %w", err)
			if retErr == nil {
				retErr = service.failure("release restore lock", "", releaseErr)
			} else {
				retErr = errors.Join(retErr, releaseErr)
			}
		}
	}()

	verified, err := service.Archives.VerifyContext(ctx, request.Archive)
	if err != nil {
		return result, service.failure("verify archive", "", err)
	}
	if !verified.ChecksumValid {
		return result, service.failure("verify archive", "", archive.ErrChecksumMismatch)
	}
	if verified.SHA256 == "" {
		return result, service.failure("verify archive", "", errors.New("verified archive SHA-256 is empty"))
	}
	if verified.Metadata.Database != request.Database.Name {
		return result, service.failure(
			"validate archive target",
			"",
			fmt.Errorf(
				"archive database %q does not match target database %q",
				verified.Metadata.Database,
				request.Database.Name,
			),
		)
	}

	if request.CreatePreBackup {
		backupResult, err := service.PreBackupper.Backup(ctx, backup.Request{
			Root:       request.PreBackupRoot,
			Connection: request.Database,
			At:         request.At,
		})
		result.PreBackup = backupResult.Items
		if err != nil {
			return result, service.failure(
				"create pre-restore backup",
				"",
				errors.Join(ErrPreRestoreBackup, err),
			)
		}
	}

	archivePath := verified.Result.Archive
	if archivePath == "" {
		archivePath = request.Archive
	}
	archiveIdentity, err := ops.lstat(archivePath)
	if err != nil {
		return result, service.failure("reverify archive", "", err)
	}
	if archiveIdentity.Mode()&os.ModeSymlink != 0 || !archiveIdentity.Mode().IsRegular() {
		return result, service.failure("reverify archive", "", fmt.Errorf("verified archive is not a regular file: %q", archivePath))
	}
	reverified, err := service.Archives.VerifyContext(ctx, archivePath)
	if err != nil {
		return result, service.failure("reverify archive", "", err)
	}
	if !reverified.ChecksumValid {
		return result, service.failure("reverify archive", "", archive.ErrChecksumMismatch)
	}
	if reverified.Metadata.Database != request.Database.Name {
		return result, service.failure(
			"validate archive target",
			"",
			fmt.Errorf(
				"archive database %q does not match target database %q",
				reverified.Metadata.Database,
				request.Database.Name,
			),
		)
	}
	source, err := ops.openRead(archivePath)
	if err != nil {
		return result, service.failure("open verified archive", "", err)
	}
	openedIdentity, statErr := source.Stat()
	if statErr != nil {
		closeErr := source.Close()
		return result, service.failure("open verified archive", "", errors.Join(statErr, closeErr))
	}
	if !os.SameFile(archiveIdentity, openedIdentity) {
		closeErr := source.Close()
		return result, service.failure(
			"open verified archive",
			"",
			errors.Join(errors.New("archive identity changed after verification"), closeErr),
		)
	}

	tempDirectory, err := ops.mkdirTemp(tempRoot, "dumpguard-restore-*")
	if err != nil {
		return result, service.failure("create temporary directory", "", errors.Join(err, source.Close()))
	}
	if err := ops.chmod(tempDirectory, 0o700); err != nil {
		closeErr := source.Close()
		cleanupErr := ops.removeAll(tempDirectory)
		return result, service.failure("secure temporary directory", "", errors.Join(err, closeErr, cleanupErr))
	}
	var (
		privateHierarchy string
		sqlPath          string
		retainSQL        bool
	)
	defer func() {
		retErr = service.cleanupTemporaryRestore(
			retErr,
			tempDirectory,
			privateHierarchy,
			sqlPath,
			retainSQL,
			ops,
		)
	}()

	privateResult, err := privateArchiveResult(tempDirectory, reverified.Result, reverified.Metadata)
	if err != nil {
		closeErr := source.Close()
		return result, service.failure(
			"create private archive snapshot",
			"",
			privateSnapshotError(tempDirectory, errors.Join(err, closeErr)),
		)
	}
	privateHierarchy = filepath.Join(tempDirectory, reverified.Metadata.Database)
	if err := createPrivateArchiveHierarchy(tempDirectory, filepath.Dir(privateResult.Archive), ops); err != nil {
		closeErr := source.Close()
		return result, service.failure(
			"create private archive snapshot",
			"",
			privateSnapshotError(tempDirectory, errors.Join(err, closeErr)),
		)
	}
	if err := copyPrivateArtifact(ctx, source, privateResult.Archive, archiveIdentity.Size(), 0, ops); err != nil {
		return result, service.failure(
			"create private archive snapshot",
			"",
			privateSnapshotError(tempDirectory, err),
		)
	}
	for _, artifact := range []struct {
		source      string
		destination string
		limit       int64
	}{
		{source: reverified.Result.Checksum, destination: privateResult.Checksum, limit: archive.MaxChecksumBytes},
		{source: reverified.Result.Manifest, destination: privateResult.Manifest, limit: archive.MaxManifestBytes},
	} {
		reader, expectedSize, openErr := openPrivateArtifact(artifact.source, artifact.limit, ops)
		if openErr != nil {
			return result, service.failure(
				"create private archive snapshot",
				"",
				privateSnapshotError(tempDirectory, openErr),
			)
		}
		if err := copyPrivateArtifact(ctx, reader, artifact.destination, expectedSize, artifact.limit, ops); err != nil {
			return result, service.failure(
				"create private archive snapshot",
				"",
				privateSnapshotError(tempDirectory, err),
			)
		}
	}

	privateItem, err := service.Archives.VerifyContext(ctx, privateResult.Archive)
	if err != nil {
		return result, service.failure(
			"verify private archive snapshot",
			"",
			privateSnapshotError(tempDirectory, err),
		)
	}
	if privateItem.Result != privateResult {
		return result, service.failure(
			"validate private archive snapshot",
			"",
			privateSnapshotError(tempDirectory, fmt.Errorf(
				"private archive result = %#v, want %#v",
				privateItem.Result,
				privateResult,
			)),
		)
	}
	if privateItem.SHA256 == "" || privateItem.SHA256 != verified.SHA256 {
		return result, service.failure(
			"validate private archive snapshot",
			"",
			privateSnapshotError(tempDirectory, fmt.Errorf(
				"private archive digest changed after initial verification: got %q, want %q",
				privateItem.SHA256,
				verified.SHA256,
			)),
		)
	}
	if !reflect.DeepEqual(privateItem.Metadata, verified.Metadata) {
		return result, service.failure(
			"validate private archive snapshot",
			"",
			privateSnapshotError(tempDirectory, errors.New("private archive metadata changed after initial verification")),
		)
	}

	sqlFile, err := ops.createTemp(tempDirectory, "restore-*.sql")
	if err != nil {
		return result, service.failure("create temporary SQL", "", privateSnapshotError(tempDirectory, err))
	}
	sqlPath = sqlFile.Name()
	if err := ops.chmod(sqlPath, 0o600); err != nil {
		closeErr := sqlFile.Close()
		return result, service.failure("secure temporary SQL", sqlPath, errors.Join(err, closeErr))
	}
	retainSQL = true

	privateSource, err := ops.openPrivate(privateItem.Result.Archive)
	if err != nil {
		syncErr := sqlFile.Sync()
		closeErr := sqlFile.Close()
		return result, service.failure("extract archive", sqlPath, errors.Join(err, syncErr, closeErr))
	}
	if err := extractArchive(ctx, privateSource, sqlFile); err != nil {
		return result, service.failure("extract archive", sqlPath, err)
	}

	quotedDatabase, err := mysql.QuoteIdentifier(request.Database.Name)
	if err != nil {
		return result, service.failure("quote target database", sqlPath, err)
	}
	serverDatabase := request.Database
	serverDatabase.Name = ""
	serverArgs, err := service.Client.MysqlArgs(serverDatabase)
	if err != nil {
		return result, service.failure("build create database command", sqlPath, err)
	}
	serverArgs = append(serverArgs, "--execute=CREATE DATABASE IF NOT EXISTS "+quotedDatabase)
	_, err = service.Runner.Run(ctx, runner.Command{
		Name:            mysqlCommandName(service.Client.MySQLCommand),
		Args:            serverArgs,
		SensitiveValues: []string{service.Client.CredentialFile},
	})
	if err != nil {
		return result, service.failure("create target database", sqlPath, err)
	}

	importArgs, err := service.Client.MysqlArgs(request.Database)
	if err != nil {
		return result, service.failure("build import command", sqlPath, err)
	}
	input, err := ops.openSQL(sqlPath)
	if err != nil {
		return result, service.failure("open temporary SQL", sqlPath, err)
	}
	_, runErr := service.Runner.Run(ctx, runner.Command{
		Name:            mysqlCommandName(service.Client.MySQLCommand),
		Args:            importArgs,
		Stdin:           input,
		SensitiveValues: []string{service.Client.CredentialFile},
	})
	closeErr := input.Close()
	if err := errors.Join(runErr, closeErr); err != nil {
		return result, service.failure("import SQL", sqlPath, err)
	}

	verification, err := service.Client.VerifyDatabase(ctx, request.Database)
	if err != nil {
		return result, service.failure("verify restored database", sqlPath, err)
	}
	result.Verification = verification

	return result, nil
}

func (service *Service) cleanupTemporaryRestore(
	retErr error,
	tempDirectory string,
	privateHierarchy string,
	sqlPath string,
	retainSQL bool,
	ops fileOps,
) error {
	if retErr == nil {
		cleanupErr := ops.removeAll(tempDirectory)
		if cleanupErr == nil {
			return nil
		}
		privateCleanupErr := removePrivateHierarchy(privateHierarchy, ops)
		retainedPath, inspectErr := retainedRegularSQL(sqlPath, ops)
		return service.failure(
			"clean up temporary SQL",
			retainedPath,
			errors.Join(
				fmt.Errorf("remove temporary restore directory %q: %w", tempDirectory, cleanupErr),
				privateCleanupErr,
				inspectErr,
			),
		)
	}

	var cleanupErr error
	if retainSQL {
		cleanupErr = removePrivateHierarchy(privateHierarchy, ops)
	} else if err := ops.removeAll(tempDirectory); err != nil {
		cleanupErr = fmt.Errorf("remove failed temporary restore directory %q: %w", tempDirectory, err)
	}

	retainedPath := ""
	if retainSQL {
		var inspectErr error
		retainedPath, inspectErr = retainedRegularSQL(sqlPath, ops)
		cleanupErr = errors.Join(cleanupErr, inspectErr)
	}
	return joinRestoreCleanup(retErr, retainedPath, cleanupErr)
}

func removePrivateHierarchy(path string, ops fileOps) error {
	if path == "" {
		return nil
	}
	if err := ops.removeAll(path); err != nil {
		return fmt.Errorf("remove private archive snapshot %q: %w", path, err)
	}
	return nil
}

func retainedRegularSQL(path string, ops fileOps) (string, error) {
	if path == "" {
		return "", nil
	}
	info, err := ops.lstat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return "", nil
	case err != nil:
		return "", fmt.Errorf("inspect retained temporary SQL %q: %w", path, err)
	case info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular():
		return "", fmt.Errorf("temporary SQL is no longer a regular file: %q", path)
	default:
		return path, nil
	}
}

func joinRestoreCleanup(retErr error, retainedPath string, cleanupErr error) error {
	var failure *Failure
	if errors.As(retErr, &failure) {
		failure.SQLFile = retainedPath
		failure.Err = errors.Join(failure.Err, cleanupErr)
		return retErr
	}
	return errors.Join(retErr, cleanupErr)
}

func (service *Service) validateDependencies(requirePreBackup bool) error {
	if service.Runner == nil {
		return errors.New("restore runner is nil")
	}
	if service.Client == nil {
		return errors.New("restore MySQL client is nil")
	}
	if service.Client.Runner == nil {
		return errors.New("restore MySQL client runner is nil")
	}
	if service.Locker == nil {
		return errors.New("restore locker is nil")
	}
	if requirePreBackup && service.PreBackupper == nil {
		return errors.New("restore pre-backupper is nil")
	}
	return nil
}

func (service *Service) failure(stage, sqlPath string, err error) *Failure {
	var sensitive []string
	if service != nil && service.Client != nil {
		sensitive = []string{service.Client.CredentialFile}
	}
	return &Failure{
		Stage:           stage,
		SQLFile:         sqlPath,
		Err:             err,
		sensitiveValues: sensitive,
	}
}

func validateRequest(request Request) error {
	if strings.TrimSpace(request.Archive) == "" {
		return errors.New("restore archive path must not be empty")
	}
	if !filepath.IsAbs(request.Archive) {
		return errors.New("restore archive path must be absolute")
	}
	if err := mysql.ValidateIdentifier(request.Database.Name); err != nil {
		return fmt.Errorf("validate restore database identifier: %w", err)
	}
	if !request.At.IsZero() {
		year := request.At.UTC().Year()
		if year < 1 || year > 9999 {
			return fmt.Errorf("restore time UTC year must be between 1 and 9999, got %d", year)
		}
	}
	return nil
}

func resolveRestorePaths(request Request, root string, ops fileOps) (string, error) {
	if request.CreatePreBackup && !filepath.IsAbs(request.PreBackupRoot) {
		return "", errors.New("restore pre-backup root must be an absolute path")
	}
	if root == "" {
		return "", nil
	}
	if !filepath.IsAbs(root) {
		return "", errors.New("restore temporary root must be an absolute path")
	}
	canonical, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", fmt.Errorf("resolve restore temporary root: %w", err)
	}
	canonical, err = filepath.Abs(canonical)
	if err != nil {
		return "", fmt.Errorf("make restore temporary root absolute: %w", err)
	}
	canonical = filepath.Clean(canonical)
	info, err := ops.stat(canonical)
	if err != nil {
		return "", fmt.Errorf("inspect restore temporary root: %w", err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("restore temporary root is not a directory: %q", canonical)
	}
	return canonical, nil
}

func defaultRestoreLockRoot() (string, error) {
	root, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("make user cache directory absolute: %w", err)
	}
	return filepath.Join(filepath.Clean(root), "dumpguard", "restore-locks"), nil
}

func restoreLockPath(root string, database mysql.Database) (string, error) {
	canonicalRoot, err := canonicalizeRestoreLockRoot(root)
	if err != nil {
		return "", err
	}
	host := normalizeRestoreHost(database.Host)
	port := database.Port
	if port == 0 {
		port = 3306
	}
	if port < 1 || port > 65535 {
		return "", fmt.Errorf("restore target port must be between 1 and 65535, got %d", database.Port)
	}
	identity := fmt.Sprintf("%s\x00%d\x00%s", host, port, database.Name)
	digest := sha256.Sum256([]byte(identity))
	return filepath.Join(canonicalRoot, fmt.Sprintf("%x.lock", digest)), nil
}

func normalizeRestoreHost(host string) string {
	host = strings.ToLower(strings.TrimSpace(host))
	host = strings.TrimSuffix(host, ".")
	if host == "" {
		return "localhost"
	}
	if host == "localhost" || host == "127.0.0.1" || host == "::1" || host == "[::1]" {
		return "localhost"
	}
	addressText := strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	if address, err := netip.ParseAddr(addressText); err == nil {
		if address.IsLoopback() {
			return "localhost"
		}
		return address.Unmap().String()
	}
	return host
}

func canonicalizeRestoreLockRoot(root string) (string, error) {
	if strings.TrimSpace(root) == "" {
		return "", errors.New("restore lock root must not be empty")
	}
	if !filepath.IsAbs(root) {
		return "", errors.New("restore lock root must be an absolute path")
	}
	root = filepath.Clean(root)
	ancestor := root
	for {
		info, err := os.Stat(ancestor)
		if err == nil {
			if !info.IsDir() {
				return "", fmt.Errorf("restore lock root ancestor is not a directory: %q", ancestor)
			}
			break
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("inspect restore lock root ancestor %q: %w", ancestor, err)
		}
		parent := filepath.Dir(ancestor)
		if parent == ancestor {
			return "", fmt.Errorf("find existing restore lock root ancestor for %q", root)
		}
		ancestor = parent
	}
	canonicalAncestor, err := filepath.EvalSymlinks(ancestor)
	if err != nil {
		return "", fmt.Errorf("canonicalize restore lock root ancestor: %w", err)
	}
	relative, err := filepath.Rel(ancestor, root)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("restore lock root escapes canonical ancestor: %q", root)
	}
	return filepath.Join(canonicalAncestor, relative), nil
}

func extractArchive(ctx context.Context, source io.ReadCloser, sqlFile syncedFile) error {
	zipReader, gzipOpenErr := gzip.NewReader(&contextReader{ctx: ctx, reader: source})
	var copyErr, gzipCloseErr error
	if gzipOpenErr == nil {
		_, copyErr = io.Copy(sqlFile, &contextReader{ctx: ctx, reader: zipReader})
		gzipCloseErr = zipReader.Close()
	}
	sourceCloseErr := source.Close()
	syncErr := sqlFile.Sync()
	sqlCloseErr := sqlFile.Close()
	return errors.Join(gzipOpenErr, copyErr, gzipCloseErr, sourceCloseErr, syncErr, sqlCloseErr)
}

func privateArchiveResult(directory string, source archive.Result, metadata archive.Manifest) (archive.Result, error) {
	archivePath := archive.Path(directory, metadata.Database, metadata.CreatedAt)
	if archivePath == "" {
		return archive.Result{}, errors.New("verified archive metadata does not produce a safe private path")
	}
	result := archive.Result{
		Archive:  archivePath,
		Checksum: archivePath + ".sha256",
		Manifest: strings.TrimSuffix(archivePath, ".sql.gz") + ".manifest.json",
	}
	for _, pair := range []struct {
		source      string
		destination string
	}{
		{source: source.Archive, destination: result.Archive},
		{source: source.Checksum, destination: result.Checksum},
		{source: source.Manifest, destination: result.Manifest},
	} {
		if pair.source == "" || filepath.Base(pair.source) != filepath.Base(pair.destination) {
			return archive.Result{}, fmt.Errorf(
				"verified archive basename %q does not match private basename %q",
				filepath.Base(pair.source),
				filepath.Base(pair.destination),
			)
		}
	}
	return result, nil
}

func createPrivateArchiveHierarchy(root, directory string, ops fileOps) error {
	relative, err := filepath.Rel(root, directory)
	if err != nil || relative == "." || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return errors.New("private archive hierarchy escapes the temporary directory")
	}
	if err := ops.mkdirAll(directory, 0o700); err != nil {
		return err
	}
	current := root
	for _, component := range strings.Split(relative, string(filepath.Separator)) {
		current = filepath.Join(current, component)
		if err := ops.chmod(current, 0o700); err != nil {
			return err
		}
	}
	return nil
}

func openPrivateArtifact(path string, limit int64, ops fileOps) (io.ReadCloser, int64, error) {
	identity, err := ops.lstat(path)
	if err != nil {
		return nil, 0, err
	}
	if identity.Mode()&os.ModeSymlink != 0 || !identity.Mode().IsRegular() {
		return nil, 0, fmt.Errorf("snapshot source artifact is not a regular file: %q", path)
	}
	reader, err := ops.openFile(path)
	if err != nil {
		return nil, 0, err
	}
	statter, ok := reader.(interface {
		Stat() (os.FileInfo, error)
	})
	if !ok {
		return nil, 0, errors.Join(errors.New("snapshot source does not support file identity checks"), reader.Close())
	}
	openedIdentity, statErr := statter.Stat()
	if statErr != nil {
		return nil, 0, errors.Join(statErr, reader.Close())
	}
	if openedIdentity.Mode()&os.ModeSymlink != 0 || !openedIdentity.Mode().IsRegular() || !os.SameFile(identity, openedIdentity) {
		return nil, 0, errors.Join(errors.New("snapshot source artifact identity changed before opening"), reader.Close())
	}
	if limit > 0 && openedIdentity.Size() > limit {
		return nil, 0, errors.Join(snapshotLimitError(path, limit), reader.Close())
	}
	return reader, identity.Size(), nil
}

func copyPrivateArtifact(
	ctx context.Context,
	source io.ReadCloser,
	destination string,
	expectedSize int64,
	limit int64,
	ops fileOps,
) error {
	if expectedSize < 0 {
		return errors.Join(
			fmt.Errorf("snapshot artifact %q has invalid expected size %d", filepath.Base(destination), expectedSize),
			source.Close(),
		)
	}
	if limit < 0 {
		return errors.Join(
			fmt.Errorf("snapshot artifact %q has invalid snapshot limit %d", filepath.Base(destination), limit),
			source.Close(),
		)
	}
	if ctx == nil {
		return errors.Join(errors.New("snapshot copy context is nil"), source.Close())
	}
	if err := ctx.Err(); err != nil {
		return errors.Join(err, source.Close())
	}
	file, createErr := ops.createFile(destination)
	if createErr != nil {
		return errors.Join(createErr, source.Close())
	}
	chmodErr := ops.chmod(destination, 0o600)
	var copyErr error
	if chmodErr == nil {
		reader := io.LimitReader(
			&contextReader{ctx: ctx, reader: source},
			snapshotCopyLimit(expectedSize, limit),
		)
		var copied int64
		copied, copyErr = io.Copy(file, reader)
		if copyErr == nil && limit > 0 && copied > limit {
			copyErr = snapshotLimitError(destination, limit)
		}
		if copyErr == nil && copied != expectedSize {
			copyErr = fmt.Errorf(
				"snapshot artifact %q size changed during private snapshot: copied %d bytes, expected %d",
				filepath.Base(destination),
				copied,
				expectedSize,
			)
		}
	}
	syncErr := file.Sync()
	fileCloseErr := file.Close()
	sourceCloseErr := source.Close()
	return errors.Join(chmodErr, copyErr, syncErr, fileCloseErr, sourceCloseErr)
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (reader *contextReader) Read(buffer []byte) (int, error) {
	if err := reader.ctx.Err(); err != nil {
		return 0, err
	}
	return reader.reader.Read(buffer)
}

func snapshotCopyLimit(expectedSize, safetyLimit int64) int64 {
	readLimit := onePast(expectedSize)
	if safetyLimit > 0 {
		readLimit = min(readLimit, onePast(safetyLimit))
	}
	return readLimit
}

func onePast(value int64) int64 {
	const maxInt64 = int64(^uint64(0) >> 1)
	if value == maxInt64 {
		return value
	}
	return value + 1
}

func snapshotLimitError(path string, limit int64) error {
	return fmt.Errorf("snapshot artifact %q exceeds snapshot limit of %d bytes", filepath.Base(path), limit)
}

func privateSnapshotError(directory string, err error) error {
	return fmt.Errorf("private archive snapshot failed in %q: %w", directory, err)
}

func defaultFileOps() fileOps {
	return fileOps{
		mkdirTemp: os.MkdirTemp,
		mkdirAll:  os.MkdirAll,
		createTemp: func(directory, pattern string) (syncedFile, error) {
			return os.CreateTemp(directory, pattern)
		},
		createFile: func(path string) (syncedFile, error) {
			return os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		},
		openRead: func(path string) (statReadCloser, error) {
			return os.Open(path)
		},
		openFile: func(path string) (io.ReadCloser, error) {
			return os.Open(path)
		},
		openPrivate: func(path string) (io.ReadCloser, error) {
			return os.Open(path)
		},
		openSQL: func(path string) (io.ReadCloser, error) {
			return os.Open(path)
		},
		chmod:     os.Chmod,
		lstat:     os.Lstat,
		stat:      os.Stat,
		removeAll: os.RemoveAll,
	}
}

func (service *Service) effectiveOps() fileOps {
	defaults := defaultFileOps()
	if service == nil {
		return defaults
	}
	ops := service.ops
	if ops.mkdirTemp == nil {
		ops.mkdirTemp = defaults.mkdirTemp
	}
	if ops.mkdirAll == nil {
		ops.mkdirAll = defaults.mkdirAll
	}
	if ops.createTemp == nil {
		ops.createTemp = defaults.createTemp
	}
	if ops.createFile == nil {
		ops.createFile = defaults.createFile
	}
	if ops.openRead == nil {
		ops.openRead = defaults.openRead
	}
	if ops.openFile == nil {
		ops.openFile = defaults.openFile
	}
	if ops.openPrivate == nil {
		ops.openPrivate = defaults.openPrivate
	}
	if ops.openSQL == nil {
		ops.openSQL = defaults.openSQL
	}
	if ops.chmod == nil {
		ops.chmod = defaults.chmod
	}
	if ops.lstat == nil {
		ops.lstat = defaults.lstat
	}
	if ops.stat == nil {
		ops.stat = defaults.stat
	}
	if ops.removeAll == nil {
		ops.removeAll = defaults.removeAll
	}
	return ops
}

func mysqlCommandName(configured string) string {
	if strings.TrimSpace(configured) == "" {
		return defaultMySQLCommand
	}
	return configured
}

var _ PreBackupper = (*backup.Service)(nil)
