package mysql

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/taotecode/dumpguard-mysql/internal/runner"
	"github.com/taotecode/dumpguard-mysql/internal/testutil"
)

func TestNewUsesOfficialMySQLCommandDefaults(t *testing.T) {
	fake := &testutil.FakeRunner{}

	client := New(fake)

	if client.Runner != fake {
		t.Fatalf("New().Runner = %#v, want provided executor", client.Runner)
	}
	if got, want := client.MySQLCommand, "mysql"; got != want {
		t.Fatalf("New().MySQLCommand = %q, want %q", got, want)
	}
	if got, want := client.DumpCommand, "mysqldump"; got != want {
		t.Fatalf("New().DumpCommand = %q, want %q", got, want)
	}
	if got, want := client.BinlogCommand, "mysqlbinlog"; got != want {
		t.Fatalf("New().BinlogCommand = %q, want %q", got, want)
	}
}

func TestValidateIdentifierAllowsOnlyUnicodeLettersDigitsAndUnderscore(t *testing.T) {
	valid := []string{
		"app",
		"app_2026",
		"_",
		"数据库_2026",
		"Équipe42",
		"用户_١",
	}

	for _, name := range valid {
		t.Run(name, func(t *testing.T) {
			if err := ValidateIdentifier(name); err != nil {
				t.Fatalf("ValidateIdentifier(%q) error = %v", name, err)
			}
		})
	}
}

func TestValidateIdentifierRejectsUnsafeValues(t *testing.T) {
	invalid := []string{
		"",
		" ",
		"app db",
		"app\tdb",
		"app\ndb",
		"app\x00db",
		"app\x7fdb",
		"app/db",
		`app\db`,
		`"app"`,
		"'app'",
		"`app`",
		"app;DROP_DATABASE",
		"app--comment",
		"app/*comment*/",
		"app OR 1=1",
		"app.name",
		"app-归档",
		"app💥",
		"app𠀀",
	}

	for _, name := range invalid {
		t.Run(fmt.Sprintf("%q", name), func(t *testing.T) {
			if err := ValidateIdentifier(name); err == nil {
				t.Fatalf("ValidateIdentifier(%q) error = nil, want rejection", name)
			}
		})
	}
}

func TestQuoteIdentifierWrapsValidatedIdentifier(t *testing.T) {
	got, err := QuoteIdentifier("数据库_2026")
	if err != nil {
		t.Fatalf("QuoteIdentifier() error = %v", err)
	}
	if want := "`数据库_2026`"; got != want {
		t.Fatalf("QuoteIdentifier() = %q, want %q", got, want)
	}
}

func TestQuoteIdentifierRejectsUnvalidatedIdentifier(t *testing.T) {
	if got, err := QuoteIdentifier("app` UNION SELECT 1"); err == nil || got != "" {
		t.Fatalf("QuoteIdentifier() = %q, %v, want empty value and error", got, err)
	}
}

func TestReplicationMetadataArgSelectsFlagByToolVersion(t *testing.T) {
	tests := []struct {
		name    string
		version string
		want    string
	}{
		{name: "mysql 5.7", version: "5.7.44", want: "--master-data=2"},
		{name: "before rename", version: "8.0.25", want: "--master-data=2"},
		{name: "rename boundary", version: "8.0.26", want: "--source-data=2"},
		{name: "trimmed semver", version: "  8.0.26 \t", want: "--source-data=2"},
		{name: "mysql 8.4", version: "8.4.2", want: "--source-data=2"},
		{name: "future major", version: "9.0.0", want: "--source-data=2"},
		{
			name:    "mysqldump distribution output",
			version: "mysqldump  Ver 10.13 Distrib 8.0.42, for Linux (x86_64)",
			want:    "--source-data=2",
		},
		{
			name:    "official mysql 8.4 output without distribution",
			version: "mysqldump  Ver 8.4.2 for Linux on x86_64",
			want:    "--source-data=2",
		},
		{
			name:    "official mysql 8.0 output without distribution",
			version: "mysqldump  Ver 8.0.42 for Linux on x86_64",
			want:    "--source-data=2",
		},
		{
			name:    "official output is anchored after trimming",
			version: " \tmysqldump Ver 8.4.2 for Linux on x86_64\r\n",
			want:    "--source-data=2",
		},
		{
			name:    "official output embedded in noise",
			version: "wrapper: mysqldump Ver 8.4.2 for Linux on x86_64",
			want:    "--master-data=2",
		},
		{
			name:    "unknown distribution does not reuse client version",
			version: "mysqldump  Ver 10.13 Distrib unknown",
			want:    "--master-data=2",
		},
		{
			name:    "numeric MariaDB distribution",
			version: "mysqldump  Ver 10.19 Distrib 10.11.6-MariaDB, for debian-linux-gnu (x86_64)",
			want:    "--master-data=2",
		},
		{
			name:    "MariaDB marker blocks official-format fallback",
			version: "mysqldump Ver 11.4.2 for Linux on x86_64 (MariaDB)",
			want:    "--master-data=2",
		},
		{name: "version embedded in noise", version: "prefix 8.0.42 suffix", want: "--master-data=2"},
		{name: "client version without distribution", version: "mysqldump Ver 10.13", want: "--master-data=2"},
		{name: "incomplete semver", version: "9.0", want: "--master-data=2"},
		{name: "unparseable", version: "unknown", want: "--master-data=2"},
		{name: "empty", version: "", want: "--master-data=2"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := ReplicationMetadataArg(test.version); got != test.want {
				t.Fatalf("ReplicationMetadataArg(%q) = %q, want %q", test.version, got, test.want)
			}
		})
	}
}

func TestDumpArgsKeepsCredentialFirstAndNeverPassesPassword(t *testing.T) {
	client := testClient(&testutil.FakeRunner{})
	database := testDatabase("app")

	got, err := client.DumpArgs(database)
	if err != nil {
		t.Fatalf("DumpArgs() error = %v", err)
	}
	want := []string{
		"--defaults-extra-file=/secure/dumpguard-client.cnf",
		"--host", "db.internal",
		"--port", "3307",
		"--user", "backup",
		"--single-transaction",
		"--routines",
		"--events",
		"--triggers",
		"--hex-blob",
		"--set-gtid-purged=OFF",
		"--master-data=2",
		"--databases", "app",
	}
	assertArgs(t, got, want)
	for _, arg := range got {
		if strings.Contains(strings.ToLower(arg), "password") {
			t.Fatalf("DumpArgs() contains password option %q", arg)
		}
		if strings.Contains(arg, "correct-horse-battery-staple") {
			t.Fatalf("DumpArgs() leaked a password value in %q", arg)
		}
	}
}

func TestDumpArgsRejectsUnsafeDatabaseName(t *testing.T) {
	client := testClient(&testutil.FakeRunner{})
	database := testDatabase("app; DROP DATABASE app")

	if args, err := client.DumpArgs(database); err == nil || args != nil {
		t.Fatalf("DumpArgs() = %#v, %v, want nil args and error", args, err)
	}
}

func TestMysqlArgsAddsDatabaseOnlyWhenPresent(t *testing.T) {
	client := testClient(&testutil.FakeRunner{})

	withDatabase, err := client.MysqlArgs(testDatabase("销售_2026"))
	if err != nil {
		t.Fatalf("MysqlArgs(database) error = %v", err)
	}
	assertArgs(t, withDatabase, []string{
		"--defaults-extra-file=/secure/dumpguard-client.cnf",
		"--host", "db.internal",
		"--port", "3307",
		"--user", "backup",
		"--database=销售_2026",
	})

	withoutDatabase, err := client.MysqlArgs(testDatabase(""))
	if err != nil {
		t.Fatalf("MysqlArgs(no database) error = %v", err)
	}
	assertArgs(t, withoutDatabase, []string{
		"--defaults-extra-file=/secure/dumpguard-client.cnf",
		"--host", "db.internal",
		"--port", "3307",
		"--user", "backup",
	})
}

func TestMysqlArgsRejectsUnsafeDatabaseName(t *testing.T) {
	client := testClient(&testutil.FakeRunner{})
	if args, err := client.MysqlArgs(testDatabase("app db")); err == nil || args != nil {
		t.Fatalf("MysqlArgs() = %#v, %v, want nil args and error", args, err)
	}
}

func TestBinlogArgsIncludesTimeBoundsAndEachFileAsAnArgument(t *testing.T) {
	client := testClient(&testutil.FakeRunner{})
	files := []string{"/var/lib/mysql/mysql-bin.000041", "/var/lib/mysql/archive 42.bin"}

	got, err := client.BinlogArgs(
		testDatabase("app"),
		BinlogOptions{
			StartPosition: 456,
			StartTime:     "2026-07-15 01:02:03",
			StopTime:      "2026-07-15 04:05:06",
			Files:         files,
		},
	)
	if err != nil {
		t.Fatalf("BinlogArgs() error = %v", err)
	}
	want := []string{
		"--defaults-extra-file=/secure/dumpguard-client.cnf",
		"--host", "db.internal",
		"--port", "3307",
		"--user", "backup",
		"--start-position=456",
		"--start-datetime=2026-07-15 01:02:03",
		"--stop-datetime=2026-07-15 04:05:06",
		"--database=app",
		"--base64-output=AUTO",
		"--verbose",
		"--",
		"/var/lib/mysql/mysql-bin.000041",
		"/var/lib/mysql/archive 42.bin",
	}
	assertArgs(t, got, want)
}

func TestBinlogArgsKeepsLeadingDashFilenameAfterOptionTerminator(t *testing.T) {
	client := testClient(&testutil.FakeRunner{})
	files := []string{"--read-from-remote-server", "mysql-bin.000041"}

	got, err := client.BinlogArgs(
		testDatabase("app"),
		BinlogOptions{
			StartPosition: 4,
			StartTime:     "2026-07-15 01:02:03",
			StopTime:      "2026-07-15 04:05:06",
			Files:         files,
		},
	)
	if err != nil {
		t.Fatalf("BinlogArgs() error = %v", err)
	}
	if gotFiles := got[len(got)-len(files)-1:]; !reflect.DeepEqual(gotFiles, []string{"--", "--read-from-remote-server", "mysql-bin.000041"}) {
		t.Fatalf("BinlogArgs() trailing file args = %#v, want option terminator before files", gotFiles)
	}
}

func TestBinlogArgsRejectsUnsafeDatabaseAndMissingFiles(t *testing.T) {
	client := testClient(&testutil.FakeRunner{})

	tests := []struct {
		name     string
		database string
		files    []string
	}{
		{name: "empty database", database: "", files: []string{"mysql-bin.000001"}},
		{name: "unsafe database", database: "app/db", files: []string{"mysql-bin.000001"}},
		{name: "nil files", database: "app", files: nil},
		{name: "empty files", database: "app", files: []string{}},
		{name: "blank file", database: "app", files: []string{""}},
		{name: "nul in file", database: "app", files: []string{"mysql-bin.000001\x00ignored"}},
		{name: "newline in file", database: "app", files: []string{"mysql-bin.000001\n--read-from-remote-server"}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if args, err := client.BinlogArgs(
				testDatabase(test.database),
				BinlogOptions{
					StartPosition: 4,
					StartTime:     "2026-07-15 01:02:03",
					StopTime:      "2026-07-15 04:05:06",
					Files:         test.files,
				},
			); err == nil || args != nil {
				t.Fatalf("BinlogArgs() = %#v, %v, want nil args and error", args, err)
			}
		})
	}
}

func TestBinlogArgsRejectsInvalidTimeBounds(t *testing.T) {
	tests := []struct {
		name string
		from string
		to   string
	}{
		{name: "invalid calendar date", from: "2026-02-30 01:02:03", to: "2026-03-01 04:05:06"},
		{name: "invalid hour", from: "2026-07-15 24:02:03", to: "2026-07-16 04:05:06"},
		{name: "non-padded date", from: "2026-7-15 01:02:03", to: "2026-07-15 04:05:06"},
		{name: "fractional seconds", from: "2026-07-15 01:02:03.5", to: "2026-07-15 04:05:06"},
		{name: "surrounding whitespace", from: " 2026-07-15 01:02:03", to: "2026-07-15 04:05:06"},
		{name: "RFC3339 requires PITR conversion", from: "2026-07-15T01:02:03Z", to: "2026-07-15 04:05:06"},
		{name: "equal bounds", from: "2026-07-15 01:02:03", to: "2026-07-15 01:02:03"},
		{name: "reversed bounds", from: "2026-07-15 04:05:06", to: "2026-07-15 01:02:03"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			client := testClient(&testutil.FakeRunner{})
			args, err := client.BinlogArgs(testDatabase("app"), BinlogOptions{
				StartPosition: 4,
				StartTime:     test.from,
				StopTime:      test.to,
				Files:         []string{"mysql-bin.000001"},
			})
			if err == nil || args != nil {
				t.Fatalf("BinlogArgs(%q, %q) = %#v, %v, want nil args and time-bound error", test.from, test.to, args, err)
			}
		})
	}
}

func TestBinlogArgsRejectsZeroStartPosition(t *testing.T) {
	client := testClient(&testutil.FakeRunner{})

	args, err := client.BinlogArgs(testDatabase("app"), BinlogOptions{
		StartTime: "2026-07-15 01:02:03",
		StopTime:  "2026-07-15 04:05:06",
		Files:     []string{"mysql-bin.000001"},
	})
	if err == nil || args != nil {
		t.Fatalf("BinlogArgs(zero position) = %#v, %v, want nil args and error", args, err)
	}
}

func TestPingExecutesBatchSelectOneWithSensitiveCredential(t *testing.T) {
	fake := &testutil.FakeRunner{}
	client := testClient(fake)
	client.MySQLCommand = "/opt/mysql/bin/mysql-custom"

	if err := client.Ping(context.Background(), testDatabase("app")); err != nil {
		t.Fatalf("Ping() error = %v", err)
	}
	command := onlyCall(t, fake)
	if got, want := command.Name, "/opt/mysql/bin/mysql-custom"; got != want {
		t.Fatalf("Ping command name = %q, want %q", got, want)
	}
	assertArgs(t, command.Args, []string{
		"--defaults-extra-file=/secure/dumpguard-client.cnf",
		"--host", "db.internal",
		"--port", "3307",
		"--user", "backup",
		"--database=app",
		"--batch",
		"--skip-column-names",
		"--execute=SELECT 1",
	})
	assertSensitiveCredential(t, command, client.CredentialFile)
}

func TestServerVersionTrimsQueryOutput(t *testing.T) {
	fake := &testutil.FakeRunner{Result: runner.Result{Stdout: " \t8.0.42-commercial\r\n"}}
	client := testClient(fake)

	got, err := client.ServerVersion(context.Background(), testDatabase("app"))
	if err != nil {
		t.Fatalf("ServerVersion() error = %v", err)
	}
	if want := "8.0.42-commercial"; got != want {
		t.Fatalf("ServerVersion() = %q, want %q", got, want)
	}
	command := onlyCall(t, fake)
	if got := command.Args[len(command.Args)-1]; got != "--execute=SELECT VERSION()" {
		t.Fatalf("ServerVersion query arg = %q", got)
	}
	assertSensitiveCredential(t, command, client.CredentialFile)
}

func TestServerVersionRejectsEmptyOutput(t *testing.T) {
	fake := &testutil.FakeRunner{Result: runner.Result{Stdout: " \r\n\t"}}
	client := testClient(fake)

	if got, err := client.ServerVersion(context.Background(), testDatabase("app")); err == nil || got != "" {
		t.Fatalf("ServerVersion() = %q, %v, want empty value and error", got, err)
	}
}

func TestDumpToolVersionRunsConfiguredMysqldumpAndTrimsOutput(t *testing.T) {
	fake := &testutil.FakeRunner{Result: runner.Result{Stdout: " mysqldump  Ver 10.13 Distrib 8.0.42 \n"}}
	client := testClient(fake)
	client.DumpCommand = "/opt/mysql/bin/mysqldump-custom"

	got, err := client.DumpToolVersion(context.Background())
	if err != nil {
		t.Fatalf("DumpToolVersion() error = %v", err)
	}
	if want := "mysqldump  Ver 10.13 Distrib 8.0.42"; got != want {
		t.Fatalf("DumpToolVersion() = %q, want %q", got, want)
	}
	command := onlyCall(t, fake)
	if got, want := command.Name, "/opt/mysql/bin/mysqldump-custom"; got != want {
		t.Fatalf("DumpToolVersion command name = %q, want %q", got, want)
	}
	assertArgs(t, command.Args, []string{"--version"})
	assertSensitiveCredential(t, command, client.CredentialFile)
}

func TestListDatabasesRemovesLineEndingsKeepsSystemDatabasesAndIgnoresBlanks(t *testing.T) {
	fake := &testutil.FakeRunner{Result: runner.Result{Stdout: "information_schema\r\nmysql\n\napp\n数据库_2026\r\n"}}
	client := testClient(fake)

	got, err := client.ListDatabases(context.Background(), testDatabase(""))
	if err != nil {
		t.Fatalf("ListDatabases() error = %v", err)
	}
	want := []string{"information_schema", "mysql", "app", "数据库_2026"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ListDatabases() = %#v, want %#v", got, want)
	}
	command := onlyCall(t, fake)
	assertArgs(t, command.Args, []string{
		"--defaults-extra-file=/secure/dumpguard-client.cnf",
		"--host", "db.internal",
		"--port", "3307",
		"--user", "backup",
		"--batch",
		"--skip-column-names",
		"--execute=SHOW DATABASES",
	})
	assertSensitiveCredential(t, command, client.CredentialFile)
}

func TestListDatabasesReturnsEmptySliceForEmptyOutput(t *testing.T) {
	fake := &testutil.FakeRunner{Result: runner.Result{Stdout: "\r\n\n"}}
	client := testClient(fake)

	got, err := client.ListDatabases(context.Background(), testDatabase(""))
	if err != nil {
		t.Fatalf("ListDatabases() error = %v", err)
	}
	if got == nil || len(got) != 0 {
		t.Fatalf("ListDatabases() = %#v, want non-nil empty slice", got)
	}
}

func TestListDatabasesRejectsPaddedOrInvalidReturnedNames(t *testing.T) {
	tests := []struct {
		name   string
		output string
	}{
		{name: "leading padding", output: " app\n"},
		{name: "trailing padding", output: "app \n"},
		{name: "unsupported punctuation", output: "app-name\n"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fake := &testutil.FakeRunner{Result: runner.Result{Stdout: test.output}}
			client := testClient(fake)

			got, err := client.ListDatabases(context.Background(), testDatabase(""))
			if err == nil {
				t.Fatalf("ListDatabases() = %#v, nil error; want invalid-name error", got)
			}
			if got != nil {
				t.Fatalf("ListDatabases() = %#v, want nil result on invalid returned name", got)
			}
		})
	}
}

func TestVerifyDatabaseCountsInformationSchemaTables(t *testing.T) {
	fake := &testutil.FakeRunner{Result: runner.Result{Stdout: " 7\r\n"}}
	client := testClient(fake)

	got, err := client.VerifyDatabase(context.Background(), testDatabase("app"))
	if err != nil {
		t.Fatalf("VerifyDatabase() error = %v", err)
	}
	want := Verification{DatabaseExists: true, TableCount: 7}
	if got != want {
		t.Fatalf("VerifyDatabase() = %#v, want %#v", got, want)
	}
	command := onlyCall(t, fake)
	assertArgs(t, command.Args, []string{
		"--defaults-extra-file=/secure/dumpguard-client.cnf",
		"--host", "db.internal",
		"--port", "3307",
		"--user", "backup",
		"--database=app",
		"--batch",
		"--skip-column-names",
		"--execute=SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = DATABASE()",
	})
	assertSensitiveCredential(t, command, client.CredentialFile)
}

func TestVerifyDatabaseAcceptsExistingDatabaseWithNoTables(t *testing.T) {
	fake := &testutil.FakeRunner{Result: runner.Result{Stdout: "0\n"}}
	client := testClient(fake)

	got, err := client.VerifyDatabase(context.Background(), testDatabase("空库"))
	if err != nil {
		t.Fatalf("VerifyDatabase() error = %v", err)
	}
	if got != (Verification{DatabaseExists: true, TableCount: 0}) {
		t.Fatalf("VerifyDatabase() = %#v, want existing empty database", got)
	}
}

func TestVerifyDatabaseRejectsEmptyMalformedAndNegativeCounts(t *testing.T) {
	tests := []struct {
		name   string
		output string
	}{
		{name: "empty", output: " \r\n"},
		{name: "malformed", output: "seven\n"},
		{name: "multiple values", output: "7\n8\n"},
		{name: "negative", output: "-1\n"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fake := &testutil.FakeRunner{Result: runner.Result{Stdout: test.output}}
			client := testClient(fake)
			if got, err := client.VerifyDatabase(context.Background(), testDatabase("app")); err == nil || got != (Verification{}) {
				t.Fatalf("VerifyDatabase() = %#v, %v, want zero verification and error", got, err)
			}
		})
	}
}

func TestVerifyDatabaseRejectsUnsafeOrEmptyDatabaseWithoutRunningCommand(t *testing.T) {
	for _, name := range []string{"", "app/db"} {
		t.Run(fmt.Sprintf("%q", name), func(t *testing.T) {
			fake := &testutil.FakeRunner{}
			client := testClient(fake)
			if got, err := client.VerifyDatabase(context.Background(), testDatabase(name)); err == nil || got != (Verification{}) {
				t.Fatalf("VerifyDatabase() = %#v, %v, want zero verification and error", got, err)
			}
			if len(fake.Calls) != 0 {
				t.Fatalf("VerifyDatabase() recorded %d calls for invalid database, want zero", len(fake.Calls))
			}
		})
	}
}

func TestProbeCommandFailuresDoNotLeakCredentialPath(t *testing.T) {
	tests := []struct {
		name string
		run  func(context.Context, *Client) error
	}{
		{name: "ping", run: func(ctx context.Context, client *Client) error {
			return client.Ping(ctx, testDatabase("app"))
		}},
		{name: "server version", run: func(ctx context.Context, client *Client) error {
			_, err := client.ServerVersion(ctx, testDatabase("app"))
			return err
		}},
		{name: "dump tool version", run: func(ctx context.Context, client *Client) error {
			_, err := client.DumpToolVersion(ctx)
			return err
		}},
		{name: "list databases", run: func(ctx context.Context, client *Client) error {
			_, err := client.ListDatabases(ctx, testDatabase(""))
			return err
		}},
		{name: "verify database", run: func(ctx context.Context, client *Client) error {
			_, err := client.VerifyDatabase(ctx, testDatabase("app"))
			return err
		}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fake := &testutil.FakeRunner{Err: errors.New("cannot read /secure/dumpguard-client.cnf")}
			client := testClient(fake)

			err := test.run(context.Background(), client)
			if err == nil {
				t.Fatal("probe error = nil, want runner failure")
			}
			if strings.Contains(err.Error(), client.CredentialFile) {
				t.Fatalf("probe error leaked credential path: %v", err)
			}
			command := onlyCall(t, fake)
			assertSensitiveCredential(t, command, client.CredentialFile)
		})
	}
}

func TestProbeErrorsStayRedactedAndPreserveClassification(t *testing.T) {
	credential := "/secure/dumpguard-client.cnf"
	exitCause := &runner.ExitError{ExitCode: 2, Stderr: "cannot read " + credential}
	tests := []struct {
		name   string
		cause  error
		assert func(*testing.T, error)
	}{
		{
			name:  "context canceled",
			cause: fmt.Errorf("open %s: %w", credential, context.Canceled),
			assert: func(t *testing.T, err error) {
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("errors.Is(%v, context.Canceled) = false", err)
				}
			},
		},
		{
			name:  "command not found",
			cause: fmt.Errorf("cannot run using %s: %w", credential, runner.ErrNotFound),
			assert: func(t *testing.T, err error) {
				if !errors.Is(err, runner.ErrNotFound) {
					t.Fatalf("errors.Is(%v, runner.ErrNotFound) = false", err)
				}
			},
		},
		{
			name:  "exit error",
			cause: exitCause,
			assert: func(t *testing.T, err error) {
				var got *runner.ExitError
				if !errors.As(err, &got) {
					t.Fatalf("errors.As(%v, *runner.ExitError) = false", err)
				}
				if got != exitCause {
					t.Fatalf("errors.As() cause = %#v, want original %#v", got, exitCause)
				}
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fake := &testutil.FakeRunner{Err: test.cause}
			client := testClient(fake)

			err := client.Ping(context.Background(), testDatabase("app"))
			if err == nil {
				t.Fatal("Ping() error = nil, want classified runner error")
			}
			if strings.Contains(err.Error(), credential) {
				t.Fatalf("Ping() error leaked credential path: %v", err)
			}
			test.assert(t, err)
		})
	}
}

func testClient(executor runner.Executor) *Client {
	client := New(executor)
	client.CredentialFile = "/secure/dumpguard-client.cnf"
	return client
}

func testDatabase(name string) Database {
	return Database{
		Host: "db.internal",
		Port: 3307,
		User: "backup",
		Name: name,
	}
}

func onlyCall(t *testing.T, fake *testutil.FakeRunner) runner.Command {
	t.Helper()
	if len(fake.Calls) != 1 {
		t.Fatalf("runner calls = %d, want 1", len(fake.Calls))
	}
	return fake.Calls[0]
}

func assertArgs(t *testing.T, got, want []string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("args = %#v, want %#v", got, want)
	}
}

func assertSensitiveCredential(t *testing.T, command runner.Command, credential string) {
	t.Helper()
	if !reflect.DeepEqual(command.SensitiveValues, []string{credential}) {
		t.Fatalf("SensitiveValues = %#v, want credential path", command.SensitiveValues)
	}
}
