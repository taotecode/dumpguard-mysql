package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/taotecode/dumpguard-mysql/internal/pitr"
	"github.com/taotecode/dumpguard-mysql/internal/restore"
	versioninfo "github.com/taotecode/dumpguard-mysql/internal/version"
)

var (
	buildVersion = "dev"
	buildCommit  = "unknown"
	buildDate    = "unknown"
)

type errorRecord struct {
	SchemaVersion int    `json:"schema_version"`
	Code          int    `json:"code"`
	Message       string `json:"message"`
	Stage         string `json:"stage,omitempty"`
	SQLFile       string `json:"sql_file,omitempty"`
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(executeArgs(ctx, os.Stdout, os.Stderr, os.Args[1:], buildVersion, buildCommit, buildDate))
}

func executeArgs(ctx context.Context, stdout, stderr io.Writer, args []string, version, commit, date string) int {
	root := NewRoot(Config{
		Out:       stdout,
		Err:       stderr,
		BuildInfo: versioninfo.Info(version, commit, date),
	})
	root.SetArgs(args)

	err := root.ExecuteContext(ctx)
	if err == nil {
		return 0
	}
	code := exitCode(err)
	if writeErr := writeCommandError(stderr, hasJSONFlag(args), err, code); writeErr != nil {
		_, _ = fmt.Fprintf(stderr, "dumpguard: write error: %v\n", writeErr)
		return 1
	}
	return code
}

func exitCode(err error) int {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return 124
	case errors.Is(err, context.Canceled):
		return 130
	case errors.Is(err, ErrConfirmationRequired),
		errors.Is(err, ErrCredentialsRequired),
		errors.Is(err, ErrConfigExists),
		errors.Is(err, ErrInvalidConfiguration),
		errors.Is(err, ErrInvalidCredentials):
		return 2
	}
	var invalidUsage *usageError
	if errors.As(err, &invalidUsage) {
		return 2
	}
	return 1
}

func writeCommandError(output io.Writer, asJSON bool, err error, code int) error {
	record := errorRecord{SchemaVersion: 1, Code: code, Message: err.Error()}
	var pitrFailure *pitr.Failure
	var restoreFailure *restore.Failure
	switch {
	case errors.As(err, &pitrFailure):
		record.Stage = pitrFailure.Stage
		record.SQLFile = pitrFailure.SQLFile
	case errors.As(err, &restoreFailure):
		record.Stage = restoreFailure.Stage
		record.SQLFile = restoreFailure.SQLFile
	}
	if asJSON {
		encoder := json.NewEncoder(output)
		encoder.SetEscapeHTML(false)
		return encoder.Encode(record)
	}
	_, writeErr := fmt.Fprintf(output, "dumpguard: %s\n", record.Message)
	return writeErr
}

func hasJSONFlag(args []string) bool {
	for _, arg := range args {
		if arg == "--json" || strings.HasPrefix(arg, "--json=") {
			return arg != "--json=false"
		}
	}
	return false
}
