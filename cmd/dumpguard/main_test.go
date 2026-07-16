package main

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/taotecode/dumpguard-mysql/internal/pitr"
)

func TestExecuteArgsWritesInjectedVersion(t *testing.T) {
	var stdout bytes.Buffer
	var stderr bytes.Buffer

	exitCode := executeArgs(
		context.Background(),
		&stdout,
		&stderr,
		[]string{"version"},
		"v0.1.0",
		"abc123",
		"2026-07-15T00:00:00Z",
	)

	if exitCode != 0 {
		t.Fatalf("exit code = %d, want 0; stderr=%q", exitCode, stderr.String())
	}
	want := "schema_version=1\ncommand=\"version\"\nversion=\"v0.1.0\"\ncommit=\"abc123\"\nbuild_date=\"2026-07-15T00:00:00Z\"\n"
	if got := stdout.String(); got != want {
		t.Fatalf("stdout = %q, want %q", got, want)
	}
	if got := stderr.String(); got != "" {
		t.Fatalf("stderr = %q, want empty", got)
	}
}

func TestExecuteArgsReturnsStableUsageError(t *testing.T) {
	var stdout bytes.Buffer
	var stderr bytes.Buffer

	exitCode := executeArgs(context.Background(), &stdout, &stderr, []string{"restore", "--backup", "/tmp/a.sql.gz"}, buildVersion, buildCommit, buildDate)

	if exitCode != 2 {
		t.Fatalf("exit code = %d, want 2", exitCode)
	}
	if got, want := stderr.String(), "dumpguard: destructive operation requires --yes\n"; got != want {
		t.Fatalf("stderr = %q, want %q", got, want)
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want empty", stdout.String())
	}
}

func TestExecuteArgsClassifiesInvalidConfiguration(t *testing.T) {
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	missing := filepath.Join(t.TempDir(), "missing.yaml")

	exitCode := executeArgs(context.Background(), &stdout, &stderr, []string{"backup", "--dry-run", "--config", missing}, buildVersion, buildCommit, buildDate)

	if exitCode != 2 {
		t.Fatalf("exit code = %d, want 2; stderr=%q", exitCode, stderr.String())
	}
	if !strings.Contains(stderr.String(), "read config file") {
		t.Fatalf("stderr = %q, want configuration error", stderr.String())
	}
}

func TestWriteCommandErrorJSONIncludesRetainedSQL(t *testing.T) {
	var output bytes.Buffer
	err := &pitr.Failure{Stage: "apply SQL", SQLFile: "/private/replay.sql", Err: errors.New("mysql failed")}

	if writeCommandError(&output, true, err, 1) != nil {
		t.Fatal("writeCommandError() returned an error")
	}
	want := "{\"schema_version\":1,\"code\":1,\"message\":\"PITR failed at apply SQL; SQL retained at \\\"/private/replay.sql\\\": mysql failed\",\"stage\":\"apply SQL\",\"sql_file\":\"/private/replay.sql\"}\n"
	if got := output.String(); got != want {
		t.Fatalf("JSON error = %q, want %q", got, want)
	}
}

func TestExecuteArgsMapsContextErrors(t *testing.T) {
	for _, test := range []struct {
		name string
		err  error
		want int
	}{
		{name: "deadline", err: context.DeadlineExceeded, want: 124},
		{name: "canceled", err: context.Canceled, want: 130},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := exitCode(test.err); got != test.want {
				t.Fatalf("exitCode(%v) = %d, want %d", test.err, got, test.want)
			}
		})
	}
}

func TestLinkerFlagsInjectBuildInfo(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "dumpguard")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}

	build := exec.Command(
		"go",
		"build",
		"-o",
		binary,
		"-ldflags",
		"-X main.buildVersion=v0.1.0 -X main.buildCommit=abc123 -X main.buildDate=2026-07-15T00:00:00Z",
		".",
	)
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build failed: %v\n%s", err, output)
	}

	output, err := exec.Command(binary, "version").CombinedOutput()
	if err != nil {
		t.Fatalf("built CLI failed: %v\n%s", err, output)
	}
	for _, expected := range []string{"command=\"version\"", "version=\"v0.1.0\"", "commit=\"abc123\"", "build_date=\"2026-07-15T00:00:00Z\""} {
		if !strings.Contains(string(output), expected) {
			t.Fatalf("output %q does not contain %q", output, expected)
		}
	}
}
