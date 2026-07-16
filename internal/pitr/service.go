// Package pitr generates and applies replayable point-in-time recovery SQL.
package pitr

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/taotecode/dumpguard-mysql/internal/archive"
	"github.com/taotecode/dumpguard-mysql/internal/mysql"
	"github.com/taotecode/dumpguard-mysql/internal/runner"
)

const (
	binlogTimeLayout          = "2006-01-02 15:04:05"
	defaultMySQLCommand       = "mysql"
	defaultMySQLBinlogCommand = "mysqlbinlog"
	commitCandidateLimit      = 256
)

var (
	rfc3339SecondPattern = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(?:Z|[+-][0-9]{2}:[0-9]{2})$`)
	hashPattern          = regexp.MustCompile(`^[0-9A-Fa-f]{64}$`)
	commitPattern        = regexp.MustCompile(`(?i)^commit(?:[[:space:]]*;|[[:space:]]*/\*!\*/[[:space:]]*;?)?$`)
)

// Request describes either a preview or an apply operation. Preview uses the
// archive and binlog fields; Apply uses SQLFile and ExpectedSQLSHA256.
type Request struct {
	Database          mysql.Database
	BackupRoot        string
	From              string
	To                string
	BinlogDir         string
	SQLFile           string
	ExpectedSQLSHA256 string
}

// Result identifies retained replay SQL and its streaming summary.
type Result struct {
	SQLFile      string
	SQLSHA256    string
	Lines        int64
	Transactions int64
}

// TempDirFactory creates an isolated directory for retained preview SQL.
type TempDirFactory func() (string, error)

// Failure reports a failed stage and a retained private SQL file when one is
// still safely addressable.
type Failure struct {
	Stage   string
	SQLFile string
	Err     error

	sensitiveValues []string
}

// Error returns a credential-redacted diagnostic.
func (failure *Failure) Error() string {
	if failure == nil {
		return "PITR failed"
	}
	message := "PITR failed"
	if failure.Stage != "" {
		message = fmt.Sprintf("PITR failed at %s", failure.Stage)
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

// Service coordinates verified archive selection and shell-free MySQL tools.
type Service struct {
	Runner      runner.Executor
	Client      *mysql.Client
	Archives    *archive.Service
	TempFactory TempDirFactory

	ops fileOps
}

type writeSyncCloser interface {
	io.Writer
	Name() string
	Sync() error
	Close() error
}

type readSeekStatCloser interface {
	io.Reader
	io.Seeker
	Stat() (os.FileInfo, error)
	Close() error
}

type fileOps struct {
	evalSymlinks   func(string) (string, error)
	lstat          func(string) (os.FileInfo, error)
	readDir        func(string) ([]os.DirEntry, error)
	createTemp     func(string, string) (writeSyncCloser, error)
	createSnapshot func(string, string) (privateSnapshotFile, error)
	openRead       func(string) (readSeekStatCloser, error)
	chmod          func(string, os.FileMode) error
	remove         func(string) error
	removeAll      func(string) error
}

type window struct {
	from        time.Time
	to          time.Time
	binlogFrom  string
	binlogUntil string
}

type binlogCandidate struct {
	sequence uint64
	path     string
}

type sqlSummary struct {
	sha256       string
	lines        int64
	transactions int64
}

// NewService constructs a PITR service with production defaults for omitted
// dependencies.
func NewService(executor runner.Executor, tempFactory TempDirFactory) *Service {
	if executor == nil {
		executor = runner.New()
	}
	if tempFactory == nil {
		tempFactory = defaultTempDirFactory
	}
	return &Service{
		Runner:      executor,
		Client:      mysql.New(executor),
		Archives:    archive.New(),
		TempFactory: tempFactory,
		ops:         defaultFileOps(),
	}
}

// ValidateWindow requires canonical, timezone-qualified RFC3339 values with
// whole-second precision and a strictly increasing instant range.
func ValidateWindow(from, to string) error {
	_, err := parseWindow(from, to)
	return err
}

// Preview selects the latest eligible full backup and streams mysqlbinlog's
// replayable output into a retained private SQL file.
func (service *Service) Preview(ctx context.Context, request Request) (Result, error) {
	var result Result
	parsedWindow, err := validatePreviewRequest(request)
	if err != nil {
		return result, err
	}
	if ctx == nil {
		return result, errors.New("PITR preview context is nil")
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if err := service.validatePreviewDependencies(); err != nil {
		return result, err
	}

	items, err := service.Archives.ListContext(ctx, request.BackupRoot, request.Database.Name)
	if err != nil {
		return result, fmt.Errorf("list PITR base backups: %w", err)
	}
	base, err := selectBaseBackup(items, request.Database.Name, parsedWindow.from)
	if err != nil {
		return result, err
	}
	prefix, width, startSequence, err := splitBinlogName(base.Metadata.BinlogFile)
	if err != nil {
		return result, fmt.Errorf("validate selected backup binlog coordinate: %w", err)
	}
	if base.Metadata.BinlogPosition == 0 {
		return result, errors.New("selected backup has an empty binary log position")
	}

	ops := service.effectiveOps()
	files, err := enumerateBinlogs(ctx, request.BinlogDir, prefix, width, startSequence, ops)
	if err != nil {
		return result, err
	}
	args, err := service.Client.BinlogArgs(request.Database, mysql.BinlogOptions{
		StartPosition: base.Metadata.BinlogPosition,
		StartTime:     parsedWindow.binlogFrom,
		StopTime:      parsedWindow.binlogUntil,
		Files:         files,
	})
	if err != nil {
		return result, fmt.Errorf("build mysqlbinlog arguments: %w", err)
	}

	tempDirectory, err := service.TempFactory()
	if err != nil {
		return result, fmt.Errorf("create PITR temporary directory: %w", err)
	}
	tempDirectory, err = validateTempDirectory(tempDirectory, ops)
	if err != nil {
		return result, err
	}
	sqlFile, err := ops.createTemp(tempDirectory, "dumpguard-pitr-*.sql")
	if err != nil {
		return result, fmt.Errorf("create PITR SQL file: %w", err)
	}
	if sqlFile == nil {
		return result, errors.New("create PITR SQL file: factory returned a nil file")
	}
	sqlPath := sqlFile.Name()
	if !filepath.IsAbs(sqlPath) || filepath.Clean(filepath.Dir(sqlPath)) != tempDirectory {
		closeErr := sqlFile.Close()
		return result, service.failure("create SQL", "", errors.Join(errors.New("temporary SQL escaped its private directory"), closeErr))
	}
	if err := ops.chmod(sqlPath, 0o600); err != nil {
		closeErr := sqlFile.Close()
		retained, inspectErr := retainedPrivateSQL(sqlPath, nil, ops)
		return result, service.failure("secure SQL", retained, errors.Join(err, closeErr, inspectErr))
	}

	environment, environmentSecrets := safeCommandEnvironment(os.Environ())
	commandSensitiveValues := sensitiveValues(service.Client.CredentialFile, environmentSecrets)
	_, runErr := service.Runner.Run(ctx, runner.Command{
		Name:            commandName(service.Client.BinlogCommand, defaultMySQLBinlogCommand),
		Args:            args,
		Env:             environment,
		Stdout:          sqlFile,
		SensitiveValues: commandSensitiveValues,
	})
	syncErr := sqlFile.Sync()
	closeErr := sqlFile.Close()
	if operationErr := errors.Join(runErr, syncErr, closeErr); operationErr != nil {
		stage := "generate SQL"
		if runErr == nil {
			stage = "finalize SQL"
		}
		retained, inspectErr := retainedPrivateSQL(sqlPath, nil, ops)
		return result, service.failure(stage, retained, errors.Join(operationErr, inspectErr), commandSensitiveValues...)
	}

	summary, identity, err := summarizeSQLPath(ctx, sqlPath, ops)
	if err != nil {
		retained, inspectErr := retainedPrivateSQL(sqlPath, identity, ops)
		return result, service.failure("summarize SQL", retained, errors.Join(err, inspectErr))
	}
	retained, err := retainedPrivateSQL(sqlPath, identity, ops)
	if err != nil {
		return result, service.failure("validate retained SQL", "", err)
	}
	return resultFromSummary(retained, summary), nil
}

// Apply copies a retained preview into an unlinked private snapshot, verifies
// that snapshot by hash, and streams the same snapshot descriptor to mysql.
func (service *Service) Apply(ctx context.Context, request Request) (Result, error) {
	var result Result
	expectedHash, err := validateApplyRequest(request)
	if err != nil {
		return result, err
	}
	if ctx == nil {
		return result, errors.New("PITR apply context is nil")
	}
	if err := service.validateApplyDependencies(); err != nil {
		return result, err
	}

	ops := service.effectiveOps()
	input, identity, err := openPrivateSQL(request.SQLFile, ops)
	if err != nil {
		return result, err
	}
	snapshot, snapshotErr := service.createApplySnapshot(ctx, input, request.SQLFile, expectedHash, ops)
	if snapshotErr != nil {
		retained, inspectErr := retainedPrivateSQL(request.SQLFile, identity, ops)
		return result, service.failure("verify SQL", retained, errors.Join(snapshotErr, inspectErr))
	}
	args, err := service.Client.MysqlArgs(request.Database)
	if err != nil {
		cleanupErr := finishApplySnapshot(snapshot, ops)
		retained, inspectErr := retainedPrivateSQL(request.SQLFile, identity, ops)
		return result, service.failure("build mysql arguments", retained, errors.Join(err, snapshot.sourceCloseErr, cleanupErr, inspectErr))
	}

	environment, environmentSecrets := safeCommandEnvironment(os.Environ())
	commandSensitiveValues := sensitiveValues(service.Client.CredentialFile, environmentSecrets)
	_, runErr := service.Runner.Run(ctx, runner.Command{
		Name:            commandName(service.Client.MySQLCommand, defaultMySQLCommand),
		Args:            args,
		Env:             environment,
		Stdin:           snapshot.file,
		SensitiveValues: commandSensitiveValues,
	})
	cleanupErr := finishApplySnapshot(snapshot, ops)
	if operationErr := errors.Join(runErr, snapshot.sourceCloseErr, cleanupErr); operationErr != nil {
		retained, inspectErr := retainedPrivateSQL(request.SQLFile, identity, ops)
		return result, service.failure("apply SQL", retained, errors.Join(operationErr, inspectErr), commandSensitiveValues...)
	}
	retained, err := validateAppliedSQL(ctx, request.SQLFile, identity, expectedHash, ops)
	if err != nil {
		return result, service.failure("validate applied SQL", "", err)
	}
	return resultFromSummary(retained, snapshot.summary), nil
}

func validatePreviewRequest(request Request) (window, error) {
	if err := mysql.ValidateIdentifier(request.Database.Name); err != nil {
		return window{}, fmt.Errorf("validate PITR database identifier: %w", err)
	}
	if !filepath.IsAbs(request.BackupRoot) {
		return window{}, errors.New("PITR backup root must be an absolute path")
	}
	if !filepath.IsAbs(request.BinlogDir) {
		return window{}, errors.New("PITR binlog directory must be an absolute path")
	}
	return parseWindow(request.From, request.To)
}

func validateApplyRequest(request Request) (string, error) {
	if err := mysql.ValidateIdentifier(request.Database.Name); err != nil {
		return "", fmt.Errorf("validate PITR database identifier: %w", err)
	}
	if !filepath.IsAbs(request.SQLFile) {
		return "", errors.New("PITR SQL file must be an absolute path")
	}
	if !hashPattern.MatchString(request.ExpectedSQLSHA256) {
		return "", errors.New("expected SQL SHA-256 must contain exactly 64 hexadecimal characters")
	}
	return strings.ToLower(request.ExpectedSQLSHA256), nil
}

func parseWindow(from, to string) (window, error) {
	fromTime, err := parseRFC3339Second(from)
	if err != nil {
		return window{}, fmt.Errorf("invalid PITR start time: %w", err)
	}
	toTime, err := parseRFC3339Second(to)
	if err != nil {
		return window{}, fmt.Errorf("invalid PITR stop time: %w", err)
	}
	if !fromTime.Before(toTime) {
		return window{}, errors.New("PITR start time must be before stop time")
	}
	return window{
		from:        fromTime,
		to:          toTime,
		binlogFrom:  fromTime.UTC().Format(binlogTimeLayout),
		binlogUntil: toTime.UTC().Format(binlogTimeLayout),
	}, nil
}

func parseRFC3339Second(value string) (time.Time, error) {
	if !rfc3339SecondPattern.MatchString(value) {
		return time.Time{}, errors.New("time must use RFC3339 with timezone and whole-second precision")
	}
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return time.Time{}, errors.New("time must be a valid RFC3339 timestamp")
	}
	return parsed, nil
}

func selectBaseBackup(items []archive.Item, database string, from time.Time) (archive.Item, error) {
	for _, item := range items {
		if !item.ChecksumValid || item.Metadata.Database != database || item.Metadata.CreatedAt.After(from) {
			continue
		}
		return item, nil
	}
	return archive.Item{}, fmt.Errorf("no checksum-valid backup for database %q exists at or before %s", database, from.Format(time.RFC3339))
}

func splitBinlogName(name string) (prefix string, width int, sequence uint64, err error) {
	if name == "" || name != filepath.Base(name) || name == "." || name == ".." || strings.ContainsAny(name, "\x00\r\n/\\") {
		return "", 0, 0, errors.New("binary log file must be a safe basename")
	}
	digitStart := len(name)
	for digitStart > 0 && name[digitStart-1] >= '0' && name[digitStart-1] <= '9' {
		digitStart--
	}
	if digitStart == 0 || digitStart == len(name) {
		return "", 0, 0, errors.New("binary log file must end in fixed-width decimal digits after a prefix")
	}
	sequence, err = strconv.ParseUint(name[digitStart:], 10, 64)
	if err != nil {
		return "", 0, 0, errors.New("binary log sequence is outside the supported range")
	}
	return name[:digitStart], len(name) - digitStart, sequence, nil
}

func enumerateBinlogs(ctx context.Context, directory, prefix string, width int, start uint64, ops fileOps) ([]string, error) {
	if ctx == nil {
		return nil, errors.New("binlog enumeration context is nil")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	canonicalDirectory, err := ops.evalSymlinks(directory)
	if err != nil {
		return nil, fmt.Errorf("canonicalize PITR binlog directory: %w", err)
	}
	canonicalDirectory, err = filepath.Abs(canonicalDirectory)
	if err != nil {
		return nil, fmt.Errorf("make PITR binlog directory absolute: %w", err)
	}
	canonicalDirectory = filepath.Clean(canonicalDirectory)
	info, err := ops.lstat(canonicalDirectory)
	if err != nil {
		return nil, fmt.Errorf("inspect PITR binlog directory: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil, fmt.Errorf("PITR binlog path is not a canonical directory: %q", canonicalDirectory)
	}
	entries, err := ops.readDir(canonicalDirectory)
	if err != nil {
		return nil, fmt.Errorf("read PITR binlog directory: %w", err)
	}
	candidates := make([]binlogCandidate, 0)
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		candidatePrefix, candidateWidth, sequence, parseErr := splitBinlogName(entry.Name())
		if parseErr != nil || candidatePrefix != prefix || candidateWidth != width || sequence < start {
			continue
		}
		path := filepath.Join(canonicalDirectory, entry.Name())
		identity, err := ops.lstat(path)
		if err != nil {
			return nil, fmt.Errorf("inspect matching binary log %q: %w", path, err)
		}
		if identity.Mode()&os.ModeSymlink != 0 || !identity.Mode().IsRegular() {
			return nil, fmt.Errorf("matching binary log is not a regular file: %q", path)
		}
		candidates = append(candidates, binlogCandidate{sequence: sequence, path: path})
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].sequence < candidates[j].sequence })
	if len(candidates) == 0 || candidates[0].sequence != start {
		return nil, fmt.Errorf("binary log start sequence %0*d is missing", width, start)
	}
	for index := 1; index < len(candidates); index++ {
		previous := candidates[index-1].sequence
		if previous == ^uint64(0) || candidates[index].sequence != previous+1 {
			return nil, fmt.Errorf("binary log sequence has a gap between %0*d and %0*d", width, previous, width, candidates[index].sequence)
		}
	}
	files := make([]string, len(candidates))
	for index, candidate := range candidates {
		files[index] = candidate.path
	}
	return files, nil
}

func validateTempDirectory(directory string, ops fileOps) (string, error) {
	if !filepath.IsAbs(directory) {
		return "", errors.New("PITR temporary directory must be an absolute path")
	}
	directory = filepath.Clean(directory)
	originalInfo, err := ops.lstat(directory)
	if err != nil {
		return "", fmt.Errorf("inspect PITR temporary directory: %w", err)
	}
	if originalInfo.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("PITR temporary directory must not be a symlink: %q", directory)
	}
	canonical, err := ops.evalSymlinks(directory)
	if err != nil {
		return "", fmt.Errorf("canonicalize PITR temporary directory: %w", err)
	}
	canonical, err = filepath.Abs(canonical)
	if err != nil {
		return "", fmt.Errorf("make PITR temporary directory absolute: %w", err)
	}
	canonical = filepath.Clean(canonical)
	info, err := ops.lstat(canonical)
	if err != nil {
		return "", fmt.Errorf("inspect canonical PITR temporary directory: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", fmt.Errorf("PITR temporary path is not a directory: %q", canonical)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("PITR temporary directory permissions %04o allow group or world access", info.Mode().Perm())
	}
	return canonical, nil
}

func openPrivateSQL(path string, ops fileOps) (readSeekStatCloser, os.FileInfo, error) {
	identity, err := ops.lstat(path)
	if err != nil {
		return nil, nil, fmt.Errorf("inspect PITR SQL file: %w", err)
	}
	if err := validatePrivateRegular(identity); err != nil {
		return nil, nil, fmt.Errorf("validate PITR SQL file: %w", err)
	}
	file, err := ops.openRead(path)
	if err != nil {
		return nil, nil, fmt.Errorf("open PITR SQL file: %w", err)
	}
	if file == nil {
		return nil, nil, errors.New("open PITR SQL file: opener returned a nil file")
	}
	openedIdentity, statErr := file.Stat()
	if statErr != nil {
		return nil, nil, errors.Join(fmt.Errorf("inspect opened PITR SQL file: %w", statErr), file.Close())
	}
	if err := validatePrivateRegular(openedIdentity); err != nil {
		return nil, nil, errors.Join(fmt.Errorf("validate opened PITR SQL file: %w", err), file.Close())
	}
	if !os.SameFile(identity, openedIdentity) {
		return nil, nil, errors.Join(errors.New("PITR SQL file identity changed while opening"), file.Close())
	}
	return file, identity, nil
}

func validatePrivateRegular(info os.FileInfo) error {
	if info == nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return errors.New("SQL file is not a regular file")
	}
	if info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("SQL file permissions %04o allow group or world access", info.Mode().Perm())
	}
	return nil
}

func summarizeSQLPath(ctx context.Context, path string, ops fileOps) (sqlSummary, os.FileInfo, error) {
	file, identity, err := openPrivateSQL(path, ops)
	if err != nil {
		return sqlSummary{}, identity, err
	}
	summary, summaryErr := summarizeSQL(ctx, file)
	closeErr := file.Close()
	return summary, identity, errors.Join(summaryErr, closeErr)
}

func summarizeSQL(ctx context.Context, reader io.Reader) (sqlSummary, error) {
	if ctx == nil {
		return sqlSummary{}, errors.New("SQL summary context is nil")
	}
	hasher := sha256.New()
	buffer := make([]byte, 32*1024)
	lineCandidate := make([]byte, 0, commitCandidateLimit)
	lineTooLong := false
	lineHasBytes := false
	var lines, transactions int64

	finishLine := func() {
		lines++
		if !lineTooLong && commitPattern.MatchString(strings.TrimSpace(string(lineCandidate))) {
			transactions++
		}
		lineCandidate = lineCandidate[:0]
		lineTooLong = false
		lineHasBytes = false
	}

	for {
		if err := ctx.Err(); err != nil {
			return sqlSummary{}, err
		}
		count, readErr := reader.Read(buffer)
		if count > 0 {
			_, _ = hasher.Write(buffer[:count])
			for _, character := range buffer[:count] {
				if character == '\n' {
					finishLine()
					continue
				}
				lineHasBytes = true
				if !lineTooLong {
					if len(lineCandidate) < commitCandidateLimit {
						lineCandidate = append(lineCandidate, character)
					} else {
						lineTooLong = true
					}
				}
			}
		}
		if readErr != nil {
			if !errors.Is(readErr, io.EOF) {
				return sqlSummary{}, readErr
			}
			break
		}
	}
	if lineHasBytes {
		finishLine()
	}
	return sqlSummary{
		sha256:       hex.EncodeToString(hasher.Sum(nil)),
		lines:        lines,
		transactions: transactions,
	}, nil
}

func retainedPrivateSQL(path string, expected os.FileInfo, ops fileOps) (string, error) {
	if path == "" {
		return "", nil
	}
	info, err := ops.lstat(path)
	if err != nil {
		return "", fmt.Errorf("inspect retained PITR SQL file: %w", err)
	}
	if err := validatePrivateRegular(info); err != nil {
		return "", fmt.Errorf("retained PITR SQL file is unsafe: %w", err)
	}
	if expected != nil && !os.SameFile(expected, info) {
		return "", errors.New("retained PITR SQL path no longer identifies the verified file")
	}
	return path, nil
}

func resultFromSummary(path string, summary sqlSummary) Result {
	return Result{
		SQLFile:      path,
		SQLSHA256:    summary.sha256,
		Lines:        summary.lines,
		Transactions: summary.transactions,
	}
}

func safeCommandEnvironment(environment []string) ([]string, []string) {
	safe := make([]string, 0, len(environment)+1)
	secrets := make([]string, 0, 2)
	for _, assignment := range environment {
		name, value, found := strings.Cut(assignment, "=")
		switch name {
		case "MYSQL_PWD", "DUMPGUARD_DB_PASSWORD":
			if found && value != "" {
				secrets = append(secrets, value)
			}
		case "TZ":
			continue
		default:
			safe = append(safe, assignment)
		}
	}
	safe = append(safe, "TZ=UTC")
	return safe, secrets
}

func sensitiveValues(credentialFile string, environmentSecrets []string) []string {
	values := make([]string, 0, 1+len(environmentSecrets))
	if credentialFile != "" {
		values = append(values, credentialFile)
	}
	values = append(values, environmentSecrets...)
	return values
}

func (service *Service) failure(stage, sqlPath string, err error, additionalSensitiveValues ...string) *Failure {
	var credential string
	if service != nil && service.Client != nil {
		credential = service.Client.CredentialFile
	}
	_, environmentSecrets := safeCommandEnvironment(os.Environ())
	redactionValues := sensitiveValues(credential, environmentSecrets)
	redactionValues = append(redactionValues, additionalSensitiveValues...)
	return &Failure{
		Stage:           stage,
		SQLFile:         sqlPath,
		Err:             err,
		sensitiveValues: redactionValues,
	}
}

func (service *Service) validatePreviewDependencies() error {
	if service == nil {
		return errors.New("PITR service is nil")
	}
	if err := service.validateApplyDependencies(); err != nil {
		return err
	}
	if service.Archives == nil {
		return errors.New("PITR archive service is nil")
	}
	return nil
}

func (service *Service) validateApplyDependencies() error {
	if service == nil {
		return errors.New("PITR service is nil")
	}
	if service.Runner == nil {
		return errors.New("PITR runner is nil")
	}
	if service.Client == nil {
		return errors.New("PITR MySQL client is nil")
	}
	if service.Client.Runner == nil {
		return errors.New("PITR MySQL client runner is nil")
	}
	if service.TempFactory == nil {
		return errors.New("PITR temporary directory factory is nil")
	}
	return nil
}

func (service *Service) effectiveOps() fileOps {
	defaults := defaultFileOps()
	if service == nil {
		return defaults
	}
	if service.ops.evalSymlinks == nil {
		service.ops.evalSymlinks = defaults.evalSymlinks
	}
	if service.ops.lstat == nil {
		service.ops.lstat = defaults.lstat
	}
	if service.ops.readDir == nil {
		service.ops.readDir = defaults.readDir
	}
	if service.ops.createTemp == nil {
		service.ops.createTemp = defaults.createTemp
	}
	if service.ops.createSnapshot == nil {
		service.ops.createSnapshot = defaults.createSnapshot
	}
	if service.ops.openRead == nil {
		service.ops.openRead = defaults.openRead
	}
	if service.ops.chmod == nil {
		service.ops.chmod = defaults.chmod
	}
	if service.ops.remove == nil {
		service.ops.remove = defaults.remove
	}
	if service.ops.removeAll == nil {
		service.ops.removeAll = defaults.removeAll
	}
	return service.ops
}

func defaultFileOps() fileOps {
	return fileOps{
		evalSymlinks: filepath.EvalSymlinks,
		lstat:        os.Lstat,
		readDir:      os.ReadDir,
		createTemp: func(directory, pattern string) (writeSyncCloser, error) {
			return os.CreateTemp(directory, pattern)
		},
		createSnapshot: func(directory, pattern string) (privateSnapshotFile, error) {
			return os.CreateTemp(directory, pattern)
		},
		openRead: func(path string) (readSeekStatCloser, error) {
			return os.Open(path)
		},
		chmod:     os.Chmod,
		remove:    os.Remove,
		removeAll: os.RemoveAll,
	}
}

func defaultTempDirFactory() (string, error) {
	directory, err := os.MkdirTemp("", "dumpguard-pitr-*")
	if err != nil {
		return "", err
	}
	if err := os.Chmod(directory, 0o700); err != nil {
		return "", errors.Join(err, os.RemoveAll(directory))
	}
	return directory, nil
}

func commandName(configured, fallback string) string {
	if strings.TrimSpace(configured) == "" {
		return fallback
	}
	return configured
}
