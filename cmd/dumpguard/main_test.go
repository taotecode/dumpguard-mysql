package main

import (
	"bytes"
	"errors"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

func TestExecuteWritesDefaultBuildInfo(t *testing.T) {
	var stdout bytes.Buffer
	var stderr bytes.Buffer

	exitCode := execute(&stdout, &stderr, buildVersion, buildCommit, buildDate)

	if exitCode != 0 {
		t.Fatalf("exit code = %d, want 0", exitCode)
	}
	if got, want := stdout.String(), "dumpguard dev (commit unknown, built unknown)\n"; got != want {
		t.Fatalf("stdout = %q, want %q", got, want)
	}
	if got := stderr.String(); got != "" {
		t.Fatalf("stderr = %q, want empty", got)
	}
}

func TestExecuteWritesInjectedBuildInfo(t *testing.T) {
	var stdout bytes.Buffer
	var stderr bytes.Buffer

	exitCode := execute(
		&stdout,
		&stderr,
		"v0.1.0",
		"abc123",
		"2026-07-15T00:00:00Z",
	)

	if exitCode != 0 {
		t.Fatalf("exit code = %d, want 0", exitCode)
	}
	if got, want := stdout.String(), "dumpguard v0.1.0 (commit abc123, built 2026-07-15T00:00:00Z)\n"; got != want {
		t.Fatalf("stdout = %q, want %q", got, want)
	}
	if got := stderr.String(); got != "" {
		t.Fatalf("stderr = %q, want empty", got)
	}
}

func TestExecuteReportsWriteFailure(t *testing.T) {
	var stderr bytes.Buffer
	writeErr := errors.New("write failed")

	exitCode := execute(errorWriter{err: writeErr}, &stderr, buildVersion, buildCommit, buildDate)

	if exitCode == 0 {
		t.Fatal("exit code = 0, want non-zero")
	}
	if got, want := stderr.String(), "dumpguard: write failed\n"; got != want {
		t.Fatalf("stderr = %q, want %q", got, want)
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

	output, err := exec.Command(binary).CombinedOutput()
	if err != nil {
		t.Fatalf("built CLI failed: %v\n%s", err, output)
	}
	if got, want := string(output), "dumpguard v0.1.0 (commit abc123, built 2026-07-15T00:00:00Z)\n"; got != want {
		t.Fatalf("output = %q, want %q", got, want)
	}
}

type errorWriter struct {
	err error
}

func (w errorWriter) Write([]byte) (int, error) {
	return 0, w.err
}
