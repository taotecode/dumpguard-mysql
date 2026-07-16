package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestRunCapturesStdout(t *testing.T) {
	result, err := New().Run(context.Background(), helperCommand("stdout"))
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if result.Stdout != "captured stdout" {
		t.Fatalf("Run() stdout = %q, want %q", result.Stdout, "captured stdout")
	}
	if result.ExitCode != 0 {
		t.Fatalf("Run() exit code = %d, want 0", result.ExitCode)
	}
	if result.Duration <= 0 {
		t.Fatalf("Run() duration = %v, want a positive duration", result.Duration)
	}
}

func TestRunNonZeroExitReturnsResultAndExitError(t *testing.T) {
	command := helperCommand("exit7")
	command.Args = append(command.Args, "--defaults-extra-file=/tmp/credentials.cnf")
	command.SensitiveValues = []string{"top-secret", "/tmp/credentials.cnf"}

	result, err := New().Run(context.Background(), command)
	if err == nil {
		t.Fatal("Run() error = nil, want non-nil")
	}
	if result.ExitCode != 7 {
		t.Fatalf("Run() exit code = %d, want 7", result.ExitCode)
	}
	if !strings.Contains(result.Stderr, "database rejected top-secret /tmp/credentials.cnf") {
		t.Fatalf("Run() stderr = %q, want captured process stderr", result.Stderr)
	}

	var exitErr *ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("Run() error type = %T, want *ExitError", err)
	}
	if exitErr.ExitCode != 7 {
		t.Fatalf("ExitError.ExitCode = %d, want 7", exitErr.ExitCode)
	}
	for _, secret := range command.SensitiveValues {
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("Run() error %q contains sensitive value %q", err, secret)
		}
	}
}

func TestRunErrorRedactsCredentialValuesDiscoveredFromCommand(t *testing.T) {
	command := helperCommand("exit7")
	command.Args = append(
		command.Args,
		"--password=top-secret",
		"--defaults-extra-file=/tmp/credentials.cnf",
	)

	_, err := New().Run(context.Background(), command)
	if err == nil {
		t.Fatal("Run() error = nil, want non-nil")
	}
	for _, credential := range []string{"top-secret", "/tmp/credentials.cnf"} {
		if strings.Contains(err.Error(), credential) {
			t.Fatalf("Run() error %q contains discovered credential %q", err, credential)
		}
	}
}

func TestRunErrorRedactsDiscoveredCredentialValuesContainingSpaces(t *testing.T) {
	command := helperCommand(
		"exit7-arguments",
		"--password=database PASSWORD_SUFFIX_MUST_NOT_LEAK",
		"--defaults-extra-file=/tmp/credentials PATH_SUFFIX_MUST_NOT_LEAK.cnf",
	)

	_, err := New().Run(context.Background(), command)
	if err == nil {
		t.Fatal("Run() error = nil, want non-nil")
	}
	for _, suffix := range []string{"PASSWORD_SUFFIX_MUST_NOT_LEAK", "PATH_SUFFIX_MUST_NOT_LEAK"} {
		if strings.Contains(err.Error(), suffix) {
			t.Fatalf("Run() error %q exposes credential suffix %q", err, suffix)
		}
	}
}

func TestRunErrorRedactsDiscoveredQuotedCredentialWithSuffix(t *testing.T) {
	command := helperCommand(
		"exit7-arguments",
		`--password="abc"QUOTED_SUFFIX_MUST_NOT_LEAK`,
	)

	_, err := New().Run(context.Background(), command)
	if err == nil {
		t.Fatal("Run() error = nil, want non-nil")
	}
	if strings.Contains(err.Error(), "QUOTED_SUFFIX_MUST_NOT_LEAK") {
		t.Fatalf("Run() error %q exposes quoted credential suffix", err)
	}
}

func TestRunDeadlineExceeded(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	_, err := New().Run(ctx, helperCommand("sleep"))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Run() error = %v, want context.DeadlineExceeded", err)
	}
}

func TestRunCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)

	_, err := New().Run(ctx, helperCommand("sleep"))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run() error = %v, want context.Canceled", err)
	}
}

func TestRunStreamsToProvidedWriters(t *testing.T) {
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	command := helperCommand("streams")
	command.Stdout = &stdout
	command.Stderr = &stderr

	result, err := New().Run(context.Background(), command)
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if stdout.String() != "streamed stdout" {
		t.Fatalf("streamed stdout = %q, want %q", stdout.String(), "streamed stdout")
	}
	if stderr.String() != "streamed stderr" {
		t.Fatalf("streamed stderr = %q, want %q", stderr.String(), "streamed stderr")
	}
	if result.Stdout != "" || result.Stderr != "" {
		t.Fatalf("Run() captured output = (%q, %q), want empty for streamed writers", result.Stdout, result.Stderr)
	}
}

func TestRunUsesWorkingDirectory(t *testing.T) {
	wantDir := t.TempDir()
	command := helperCommand("working-directory")
	command.Dir = wantDir

	result, err := New().Run(context.Background(), command)
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	gotDir := strings.TrimSpace(result.Stdout)
	gotDir, err = filepath.EvalSymlinks(gotDir)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q): %v", gotDir, err)
	}
	wantDir, err = filepath.EvalSymlinks(wantDir)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q): %v", wantDir, err)
	}
	if gotDir != wantDir {
		t.Fatalf("process working directory = %q, want %q", gotDir, wantDir)
	}
}

func TestRunUsesEnvironment(t *testing.T) {
	command := helperCommand("environment")
	command.Env = append(command.Env, "RUNNER_TEST_VALUE=from-command-env")

	result, err := New().Run(context.Background(), command)
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if result.Stdout != "from-command-env" {
		t.Fatalf("process environment value = %q, want %q", result.Stdout, "from-command-env")
	}
}

func TestRunProvidesStdin(t *testing.T) {
	command := helperCommand("stdin")
	command.Stdin = strings.NewReader("input from caller")

	result, err := New().Run(context.Background(), command)
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if result.Stdout != "input from caller" {
		t.Fatalf("process stdin echo = %q, want %q", result.Stdout, "input from caller")
	}
}

func TestRunCommandNotFoundIsDiagnostic(t *testing.T) {
	command := Command{Name: "dumpguard-command-that-does-not-exist-7a18443b"}

	result, err := New().Run(context.Background(), command)
	if err == nil {
		t.Fatal("Run() error = nil, want command-not-found error")
	}
	if result.ExitCode != -1 {
		t.Fatalf("Run() exit code = %d, want -1 for command start failure", result.ExitCode)
	}
	if !strings.Contains(strings.ToLower(err.Error()), "not found") {
		t.Fatalf("Run() error = %q, want a not-found diagnostic", err)
	}
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("Run() error = %v, want errors.Is(err, ErrNotFound)", err)
	}
}

func TestRunMissingWorkingDirectoryIsNotReportedAsMissingCommand(t *testing.T) {
	command := helperCommand("stdout")
	command.Dir = filepath.Join(t.TempDir(), "missing")

	_, err := New().Run(context.Background(), command)
	if err == nil {
		t.Fatal("Run() error = nil, want working-directory error")
	}
	missingCommandMessage := fmt.Sprintf("command %q not found", filepath.Base(command.Name))
	if strings.Contains(err.Error(), missingCommandMessage) {
		t.Fatalf("Run() error = %q, incorrectly reports missing command", err)
	}
	if !strings.Contains(err.Error(), "could not start") {
		t.Fatalf("Run() error = %q, want command start diagnostic", err)
	}
}

func TestRunErrorChainDoesNotExposeSensitiveValues(t *testing.T) {
	const sensitive = "/tmp/private/mysql-credentials.cnf"
	command := helperCommand("stdout")
	command.Stdout = failingWriter{err: errors.New("write failed for " + sensitive)}
	command.SensitiveValues = []string{sensitive}

	_, err := New().Run(context.Background(), command)
	if err == nil {
		t.Fatal("Run() error = nil, want writer error")
	}
	if !errors.Is(err, ErrOutput) {
		t.Fatalf("Run() error = %v, want errors.Is(err, ErrOutput)", err)
	}
	for current := err; current != nil; current = errors.Unwrap(current) {
		if strings.Contains(current.Error(), sensitive) {
			t.Fatalf("Run() error chain exposes sensitive value: %v", current)
		}
	}
}

func TestRedactArgs(t *testing.T) {
	args := []string{
		"--user=root",
		"--password=database-secret",
		"--defaults-extra-file=/tmp/mysql-credentials.cnf",
		"--token=custom-secret",
	}
	want := []string{
		"--user=root",
		"--password=[REDACTED]",
		"--defaults-extra-file=[REDACTED]",
		"--token=[REDACTED]",
	}

	got := RedactArgs(args, []string{"custom-secret"})
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("RedactArgs() = %#v, want %#v", got, want)
	}
	if args[1] != "--password=database-secret" {
		t.Fatalf("RedactArgs() modified input: %#v", args)
	}
}

func TestRedactEnv(t *testing.T) {
	env := []string{
		"MYSQL_PWD=database-secret",
		"API_TOKEN=custom-secret",
		"NORMAL=value",
	}
	want := []string{
		"MYSQL_PWD=[REDACTED]",
		"API_TOKEN=[REDACTED]",
		"NORMAL=value",
	}

	got := RedactEnv(env, []string{"custom-secret"})
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("RedactEnv() = %#v, want %#v", got, want)
	}
	if env[0] != "MYSQL_PWD=database-secret" {
		t.Fatalf("RedactEnv() modified input: %#v", env)
	}
}

func TestRedactText(t *testing.T) {
	input := "connect --password=database-secret --defaults-extra-file=/tmp/mysql.cnf MYSQL_PWD=env-secret token=custom-secret"

	got := RedactText(input, []string{"custom-secret"})
	for _, secret := range []string{"database-secret", "/tmp/mysql.cnf", "env-secret", "custom-secret"} {
		if strings.Contains(got, secret) {
			t.Fatalf("RedactText() = %q, contains secret %q", got, secret)
		}
	}
	if strings.Count(got, "[REDACTED]") != 4 {
		t.Fatalf("RedactText() = %q, want four redaction markers", got)
	}
}

func TestRedactTextHidesQuotedCredentialValues(t *testing.T) {
	input := `connect --password="database secret" --defaults-extra-file='/tmp/mysql credentials.cnf' MYSQL_PWD="environment secret"`

	got := RedactText(input, nil)
	for _, secret := range []string{"database secret", "/tmp/mysql credentials.cnf", "environment secret"} {
		if strings.Contains(got, secret) {
			t.Fatalf("RedactText() = %q, contains quoted credential %q", got, secret)
		}
	}
}

func TestRedactTextHidesSeparatedCredentialOptions(t *testing.T) {
	input := `connect --password database-secret --defaults-extra-file "/tmp/mysql credentials.cnf" --user=root`

	got := RedactText(input, nil)
	for _, secret := range []string{"database-secret", "/tmp/mysql credentials.cnf"} {
		if strings.Contains(got, secret) {
			t.Fatalf("RedactText() = %q, contains separated credential %q", got, secret)
		}
	}
	if !strings.Contains(got, "--user=root") {
		t.Fatalf("RedactText() = %q, removed following non-sensitive option", got)
	}
}

func TestRedactTextHidesQuotedAssignmentTail(t *testing.T) {
	input := `connect --password="abc"tail-must-not-leak --user=root`

	got := RedactText(input, nil)
	if strings.Contains(got, "tail-must-not-leak") {
		t.Fatalf("RedactText() = %q, contains quoted credential tail", got)
	}
	if !strings.Contains(got, "--user=root") {
		t.Fatalf("RedactText() = %q, removed following non-sensitive option", got)
	}
}

func TestRedactTextRecognizesUnicodeWhitespace(t *testing.T) {
	input := "connect --password\u2003unicode-secret\u2003--user=root"

	got := RedactText(input, nil)
	if strings.Contains(got, "unicode-secret") {
		t.Fatalf("RedactText() = %q, contains credential after Unicode whitespace", got)
	}
	if !strings.Contains(got, "--user=root") {
		t.Fatalf("RedactText() = %q, removed text after Unicode whitespace", got)
	}
}

func TestRedactTextHidesCredentialValuesContainingPunctuation(t *testing.T) {
	input := `connect --password=abc,def MYSQL_PWD=a;b --defaults-extra-file=/tmp/credentials"name.cnf`

	got := RedactText(input, nil)
	for _, secret := range []string{",def", ";b", `"name.cnf`} {
		if strings.Contains(got, secret) {
			t.Fatalf("RedactText() = %q, contains credential suffix %q", got, secret)
		}
	}
}

func TestRedactArgsHidesCredentialValuesContainingSpaces(t *testing.T) {
	args := []string{
		"--password=database secret",
		"--defaults-extra-file=/tmp/mysql credentials.cnf",
	}

	got := RedactArgs(args, nil)
	want := []string{
		"--password=[REDACTED]",
		"--defaults-extra-file=[REDACTED]",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("RedactArgs() = %#v, want %#v", got, want)
	}
}

func TestRedactArgsHidesSensitiveValuesOverlappingCredentialNames(t *testing.T) {
	got := RedactArgs([]string{"--password=database-secret"}, []string{"password"})

	if strings.Contains(got[0], "password") || strings.Contains(got[0], "database-secret") {
		t.Fatalf("RedactArgs() = %#v, contains credential or sensitive value", got)
	}
}

func TestRedactEnvHidesSensitiveValuesOverlappingCredentialNames(t *testing.T) {
	got := RedactEnv([]string{"MYSQL_PWD=database-secret"}, []string{"MYSQL"})

	if strings.Contains(got[0], "MYSQL") || strings.Contains(got[0], "database-secret") {
		t.Fatalf("RedactEnv() = %#v, contains credential or sensitive value", got)
	}
}

func TestRunDoesNotRedactActualArguments(t *testing.T) {
	command := helperCommand("arguments", "--password=top-secret")
	command.SensitiveValues = []string{"top-secret"}
	before := append([]string(nil), command.Args...)

	result, err := New().Run(context.Background(), command)
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if result.Stdout != "--password=top-secret" {
		t.Fatalf("process argument = %q, want unmodified sensitive argument", result.Stdout)
	}
	if !reflect.DeepEqual(command.Args, before) {
		t.Fatalf("Run() modified command args: got %#v, want %#v", command.Args, before)
	}
}

func helperCommand(action string, values ...string) Command {
	args := []string{"-test.run=^TestRunnerHelperProcess$", "--", action}
	args = append(args, values...)
	return Command{
		Name: os.Args[0],
		Args: args,
		Env:  append(os.Environ(), "GO_WANT_RUNNER_HELPER=1"),
	}
}

func TestRunnerHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_RUNNER_HELPER") != "1" {
		return
	}

	separator := -1
	for i, arg := range os.Args {
		if arg == "--" {
			separator = i
			break
		}
	}
	if separator < 0 || separator+1 >= len(os.Args) {
		_, _ = fmt.Fprint(os.Stderr, "missing helper action")
		os.Exit(2)
	}

	action := os.Args[separator+1]
	values := os.Args[separator+2:]
	switch action {
	case "stdout":
		_, _ = fmt.Fprint(os.Stdout, "captured stdout")
	case "exit7":
		_, _ = fmt.Fprint(os.Stderr, "database rejected top-secret /tmp/credentials.cnf")
		os.Exit(7)
	case "exit7-arguments":
		_, _ = fmt.Fprint(os.Stderr, strings.Join(values, "\n"))
		os.Exit(7)
	case "sleep":
		time.Sleep(10 * time.Second)
	case "spawn-descendant-with-pipe":
		if len(values) != 1 {
			_, _ = fmt.Fprint(os.Stderr, "missing descendant pid file")
			os.Exit(2)
		}
		descendant := exec.Command(
			os.Args[0],
			"-test.run=^TestRunnerHelperProcess$",
			"--",
			"descendant-sleep",
		)
		descendant.Env = os.Environ()
		descendant.Stdout = os.Stdout
		descendant.Stderr = os.Stderr
		if err := descendant.Start(); err != nil {
			_, _ = fmt.Fprint(os.Stderr, err)
			os.Exit(2)
		}
		pidTemp := values[0] + ".tmp"
		if err := os.WriteFile(pidTemp, []byte(fmt.Sprint(descendant.Process.Pid)), 0o600); err != nil {
			_ = descendant.Process.Kill()
			_, _ = fmt.Fprint(os.Stderr, err)
			os.Exit(2)
		}
		if err := os.Rename(pidTemp, values[0]); err != nil {
			_ = descendant.Process.Kill()
			_ = os.Remove(pidTemp)
			_, _ = fmt.Fprint(os.Stderr, err)
			os.Exit(2)
		}
		time.Sleep(10 * time.Second)
	case "descendant-sleep":
		time.Sleep(10 * time.Second)
	case "streams":
		_, _ = fmt.Fprint(os.Stdout, "streamed stdout")
		_, _ = fmt.Fprint(os.Stderr, "streamed stderr")
	case "working-directory":
		dir, err := os.Getwd()
		if err != nil {
			_, _ = fmt.Fprint(os.Stderr, err)
			os.Exit(2)
		}
		_, _ = fmt.Fprint(os.Stdout, dir)
	case "environment":
		_, _ = fmt.Fprint(os.Stdout, os.Getenv("RUNNER_TEST_VALUE"))
	case "stdin":
		data, err := io.ReadAll(os.Stdin)
		if err != nil {
			_, _ = fmt.Fprint(os.Stderr, err)
			os.Exit(2)
		}
		_, _ = os.Stdout.Write(data)
	case "arguments":
		_, _ = fmt.Fprint(os.Stdout, strings.Join(values, " "))
	default:
		_, _ = fmt.Fprintf(os.Stderr, "unknown helper action %q", action)
		os.Exit(2)
	}
	os.Exit(0)
}

type failingWriter struct {
	err error
}

func (writer failingWriter) Write([]byte) (int, error) {
	return 0, writer.err
}
