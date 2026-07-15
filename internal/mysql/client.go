// Package mysql builds and runs shell-free invocations of the official MySQL
// command-line tools.
package mysql

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/taotecode/dumpguard-mysql/internal/runner"
)

const (
	defaultMySQLCommand  = "mysql"
	defaultDumpCommand   = "mysqldump"
	defaultBinlogCommand = "mysqlbinlog"

	verifyDatabaseQuery = "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = DATABASE()"
)

var (
	distributionVersionPattern = regexp.MustCompile(`(?i)\bDistrib[[:space:]]+([0-9]+)\.([0-9]+)(?:\.([0-9]+))?`)
	genericVersionPattern      = regexp.MustCompile(`\b([0-9]+)\.([0-9]+)(?:\.([0-9]+))?`)
)

// Database identifies a MySQL server and an optional database on that server.
type Database struct {
	Host string
	Port int
	User string
	Name string
}

// Verification describes the database state observed by VerifyDatabase.
type Verification struct {
	DatabaseExists bool
	TableCount     int
}

// Client builds and executes official MySQL tool commands without a shell.
type Client struct {
	Runner         runner.Executor
	MySQLCommand   string
	DumpCommand    string
	BinlogCommand  string
	CredentialFile string
}

// New returns a Client using the official MySQL command names.
func New(executor runner.Executor) *Client {
	return &Client{
		Runner:        executor,
		MySQLCommand:  defaultMySQLCommand,
		DumpCommand:   defaultDumpCommand,
		BinlogCommand: defaultBinlogCommand,
	}
}

// ValidateIdentifier accepts non-empty identifiers made only from Unicode
// letters, Unicode digits, and underscores.
func ValidateIdentifier(name string) error {
	if name == "" {
		return errors.New("database identifier must not be empty")
	}
	for _, character := range name {
		if character != '_' && !unicode.IsLetter(character) && !unicode.IsDigit(character) {
			return fmt.Errorf("database identifier contains unsupported character %q", character)
		}
	}
	return nil
}

// QuoteIdentifier validates name before wrapping it in MySQL backticks.
func QuoteIdentifier(name string) (string, error) {
	if err := ValidateIdentifier(name); err != nil {
		return "", err
	}
	return "`" + name + "`", nil
}

// ReplicationMetadataArg returns the compatible option for embedding binary
// log coordinates in a logical dump. Unrecognised versions use the older flag.
func ReplicationMetadataArg(version string) string {
	major, minor, patch, ok := parseToolVersion(version)
	if !ok {
		return "--master-data=2"
	}
	if major > 8 || major == 8 && (minor > 0 || minor == 0 && patch >= 26) {
		return "--source-data=2"
	}
	return "--master-data=2"
}

// DumpArgs builds safe mysqldump arguments for a complete logical database
// backup. Credentials are referenced through an option file, never argv data.
func (client *Client) DumpArgs(database Database) ([]string, error) {
	if err := ValidateIdentifier(database.Name); err != nil {
		return nil, err
	}

	args := client.connectionArgs(database)
	args = append(args,
		"--single-transaction",
		"--routines",
		"--events",
		"--triggers",
		"--hex-blob",
		"--set-gtid-purged=OFF",
		ReplicationMetadataArg("5.7"),
		"--databases", database.Name,
	)
	return args, nil
}

// MysqlArgs builds safe mysql connection arguments. An empty database name
// intentionally leaves the connection at server scope.
func (client *Client) MysqlArgs(database Database) ([]string, error) {
	if database.Name != "" {
		if err := ValidateIdentifier(database.Name); err != nil {
			return nil, err
		}
	}

	args := client.connectionArgs(database)
	if database.Name != "" {
		args = append(args, "--database="+database.Name)
	}
	return args, nil
}

// BinlogArgs builds safe mysqlbinlog arguments for a database and time window.
func (client *Client) BinlogArgs(database Database, from, to string, files []string) ([]string, error) {
	if err := ValidateIdentifier(database.Name); err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, errors.New("at least one binary log file is required")
	}
	for _, file := range files {
		if file == "" {
			return nil, errors.New("binary log file must not be empty")
		}
	}

	args := client.connectionArgs(database)
	args = append(args,
		"--start-datetime="+from,
		"--stop-datetime="+to,
		"--database="+database.Name,
		"--base64-output=DECODE-ROWS",
		"--verbose",
	)
	args = append(args, files...)
	return args, nil
}

// Ping confirms that mysql can connect and execute a minimal query.
func (client *Client) Ping(ctx context.Context, database Database) error {
	_, err := client.runMySQLQuery(ctx, database, "SELECT 1", "ping database")
	return err
}

// ServerVersion returns the server's trimmed VERSION() output.
func (client *Client) ServerVersion(ctx context.Context, database Database) (string, error) {
	output, err := client.runMySQLQuery(ctx, database, "SELECT VERSION()", "query server version")
	if err != nil {
		return "", err
	}
	version := strings.TrimSpace(output)
	if version == "" {
		return "", errors.New("query server version: empty output")
	}
	return version, nil
}

// DumpToolVersion returns the trimmed output of mysqldump --version.
func (client *Client) DumpToolVersion(ctx context.Context) (string, error) {
	result, err := client.run(ctx, runner.Command{
		Name: client.commandName(client.DumpCommand, defaultDumpCommand),
		Args: []string{"--version"},
	}, "query dump tool version")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(result.Stdout), nil
}

// VerifyDatabase confirms that the target database can be selected and counts
// its tables through information_schema.
func (client *Client) VerifyDatabase(ctx context.Context, database Database) (Verification, error) {
	if err := ValidateIdentifier(database.Name); err != nil {
		return Verification{}, err
	}

	output, err := client.runMySQLQuery(ctx, database, verifyDatabaseQuery, "verify database")
	if err != nil {
		return Verification{}, err
	}
	value := strings.TrimSpace(output)
	if value == "" {
		return Verification{}, errors.New("verify database: empty table count")
	}
	tableCount, err := strconv.Atoi(value)
	if err != nil || tableCount < 0 {
		return Verification{}, errors.New("verify database: invalid table count")
	}
	return Verification{DatabaseExists: true, TableCount: tableCount}, nil
}

// ListDatabases returns every non-empty database name reported by the server.
// Policy decisions such as excluding system databases belong to the caller.
func (client *Client) ListDatabases(ctx context.Context, database Database) ([]string, error) {
	output, err := client.runMySQLQuery(ctx, database, "SHOW DATABASES", "list databases")
	if err != nil {
		return nil, err
	}

	databases := make([]string, 0)
	for _, line := range strings.Split(output, "\n") {
		name := strings.TrimSpace(line)
		if name != "" {
			databases = append(databases, name)
		}
	}
	return databases, nil
}

func (client *Client) connectionArgs(database Database) []string {
	args := make([]string, 0, 7)
	if client != nil && client.CredentialFile != "" {
		args = append(args, "--defaults-extra-file="+client.CredentialFile)
	}
	return append(args,
		"--host", database.Host,
		"--port", strconv.Itoa(database.Port),
		"--user", database.User,
	)
}

func (client *Client) runMySQLQuery(ctx context.Context, database Database, query, operation string) (string, error) {
	args, err := client.MysqlArgs(database)
	if err != nil {
		return "", err
	}
	args = append(args,
		"--batch",
		"--skip-column-names",
		"--execute="+query,
	)
	result, err := client.run(ctx, runner.Command{
		Name: client.commandName(client.MySQLCommand, defaultMySQLCommand),
		Args: args,
	}, operation)
	if err != nil {
		return "", err
	}
	return result.Stdout, nil
}

func (client *Client) run(ctx context.Context, command runner.Command, operation string) (runner.Result, error) {
	if client == nil || client.Runner == nil {
		return runner.Result{}, fmt.Errorf("%s: runner is nil", operation)
	}
	command.SensitiveValues = []string{client.CredentialFile}
	result, err := client.Runner.Run(ctx, command)
	if err != nil {
		message := runner.RedactText(err.Error(), command.SensitiveValues)
		return result, fmt.Errorf("%s: %s", operation, message)
	}
	return result, nil
}

func (client *Client) commandName(configured, fallback string) string {
	if strings.TrimSpace(configured) == "" {
		return fallback
	}
	return configured
}

func parseToolVersion(version string) (major, minor, patch int, ok bool) {
	match := distributionVersionPattern.FindStringSubmatch(version)
	if match == nil {
		match = genericVersionPattern.FindStringSubmatch(version)
	}
	if match == nil {
		return 0, 0, 0, false
	}

	major, majorErr := strconv.Atoi(match[1])
	minor, minorErr := strconv.Atoi(match[2])
	patch = 0
	var patchErr error
	if match[3] != "" {
		patch, patchErr = strconv.Atoi(match[3])
	}
	if majorErr != nil || minorErr != nil || patchErr != nil {
		return 0, 0, 0, false
	}
	return major, minor, patch, true
}
