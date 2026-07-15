// Package runner executes external commands without invoking a shell.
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
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const redactionMarker = "[REDACTED]"

const commandWaitDelay = 750 * time.Millisecond

var (
	// ErrNotFound identifies a command executable that could not be found.
	ErrNotFound = errors.New("command not found")
	// ErrOutput identifies a failure writing command output to a caller writer.
	ErrOutput = errors.New("command output failed")
)

var credentialPrefixes = []string{
	"--password=",
	"--defaults-extra-file=",
	"MYSQL_PWD=",
}

var separatedCredentialOptions = []string{
	"--password",
	"--defaults-extra-file",
}

// Command describes one external process invocation.
type Command struct {
	Name            string
	Args            []string
	Env             []string
	Dir             string
	Stdin           io.Reader
	Stdout          io.Writer
	Stderr          io.Writer
	SensitiveValues []string
}

// Result contains the observable outcome of a command invocation.
type Result struct {
	Stdout   string
	Stderr   string
	ExitCode int
	Duration time.Duration
}

// Executor runs external commands.
type Executor interface {
	Run(context.Context, Command) (Result, error)
}

// ExitError reports a process that started but returned a non-zero exit code.
// Stderr is redacted; the unmodified process output remains available in Result.
type ExitError struct {
	ExitCode int
	Stderr   string
}

func (e *ExitError) Error() string {
	if e.Stderr == "" {
		return fmt.Sprintf("command exited with code %d", e.ExitCode)
	}
	return fmt.Sprintf("command exited with code %d: %s", e.ExitCode, e.Stderr)
}

type executor struct{}

// New returns an Executor backed by exec.CommandContext.
func New() Executor {
	return executor{}
}

func (executor) Run(ctx context.Context, command Command) (Result, error) {
	result := Result{ExitCode: -1}
	sensitiveValues := commandSensitiveValues(command)
	cmd := exec.CommandContext(ctx, command.Name, command.Args...)
	configureProcessGroup(cmd)
	cmd.WaitDelay = commandWaitDelay
	cmd.Env = command.Env
	cmd.Dir = command.Dir
	cmd.Stdin = command.Stdin

	var stdout bytes.Buffer
	var stdoutWriter *checkedWriter
	if command.Stdout == nil {
		cmd.Stdout = &stdout
	} else {
		stdoutWriter = &checkedWriter{writer: command.Stdout}
		cmd.Stdout = stdoutWriter
	}
	var stderr bytes.Buffer
	var stderrWriter *checkedWriter
	if command.Stderr == nil {
		cmd.Stderr = &stderr
	} else {
		stderrWriter = &checkedWriter{writer: command.Stderr}
		cmd.Stderr = stderrWriter
	}

	started := time.Now()
	err := cmd.Run()
	result.Duration = time.Since(started)
	result.Stdout = stdout.String()
	result.Stderr = stderr.String()
	if cmd.ProcessState != nil {
		result.ExitCode = cmd.ProcessState.ExitCode()
	}
	if err == nil {
		return result, nil
	}

	if ctxErr := ctx.Err(); ctxErr != nil {
		return result, fmt.Errorf("command %q interrupted: %w", safeCommandName(command, sensitiveValues), ctxErr)
	}
	if outputWriteFailed(stdoutWriter) || outputWriteFailed(stderrWriter) {
		return result, fmt.Errorf("%w for command %q", ErrOutput, safeCommandName(command, sensitiveValues))
	}

	var processError *exec.ExitError
	if errors.As(err, &processError) {
		return result, &ExitError{
			ExitCode: result.ExitCode,
			Stderr:   strings.TrimSpace(RedactText(result.Stderr, sensitiveValues)),
		}
	}

	if isCommandNotFound(err, command.Dir) {
		return result, fmt.Errorf("%w: %q", ErrNotFound, safeCommandName(command, sensitiveValues))
	}
	return result, fmt.Errorf(
		"could not start command %q: %s",
		safeCommandName(command, sensitiveValues),
		RedactText(err.Error(), sensitiveValues),
	)
}

func safeCommandName(command Command, sensitiveValues []string) string {
	name := filepath.Base(command.Name)
	if command.Name == "" || name == "." {
		name = "<empty>"
	}
	return RedactText(name, sensitiveValues)
}

func isCommandNotFound(err error, workingDirectory string) bool {
	var lookupError *exec.Error
	if errors.As(err, &lookupError) && errors.Is(lookupError.Err, exec.ErrNotFound) {
		return true
	}
	if workingDirectory != "" {
		info, statErr := os.Stat(workingDirectory)
		if statErr != nil || !info.IsDir() {
			return false
		}
	}

	var pathError *os.PathError
	return errors.As(err, &pathError) &&
		pathError.Op == "fork/exec" &&
		errors.Is(pathError.Err, os.ErrNotExist)
}

func commandSensitiveValues(command Command) []string {
	values := append([]string(nil), command.SensitiveValues...)
	for index, arg := range command.Args {
		switch {
		case strings.HasPrefix(arg, "--password="):
			values = append(values, strings.TrimPrefix(arg, "--password="))
		case strings.HasPrefix(arg, "--defaults-extra-file="):
			values = append(values, strings.TrimPrefix(arg, "--defaults-extra-file="))
		case (arg == "--password" || arg == "--defaults-extra-file") && index+1 < len(command.Args):
			values = append(values, command.Args[index+1])
		}
	}
	for _, value := range command.Env {
		if strings.HasPrefix(value, "MYSQL_PWD=") {
			values = append(values, strings.TrimPrefix(value, "MYSQL_PWD="))
		}
	}
	return values
}

// RedactArgs returns a redacted copy of args suitable for diagnostics.
func RedactArgs(args []string, sensitiveValues []string) []string {
	redacted := make([]string, len(args))
	for index, arg := range args {
		switch {
		case strings.HasPrefix(arg, "--password="):
			redacted[index] = "--password=" + redactionMarker
		case strings.HasPrefix(arg, "--defaults-extra-file="):
			redacted[index] = "--defaults-extra-file=" + redactionMarker
		case index > 0 && (args[index-1] == "--password" || args[index-1] == "--defaults-extra-file"):
			redacted[index] = redactionMarker
		default:
			redacted[index] = RedactText(arg, sensitiveValues)
		}
		redacted[index] = redactSensitiveValues(redacted[index], sensitiveValues)
	}
	return redacted
}

// RedactEnv returns a redacted copy of environment assignments.
func RedactEnv(env []string, sensitiveValues []string) []string {
	redacted := make([]string, len(env))
	for index, value := range env {
		if strings.HasPrefix(value, "MYSQL_PWD=") {
			redacted[index] = "MYSQL_PWD=" + redactionMarker
		} else {
			redacted[index] = RedactText(value, sensitiveValues)
		}
		redacted[index] = redactSensitiveValues(redacted[index], sensitiveValues)
	}
	return redacted
}

// RedactText removes credential flags, MYSQL_PWD values, and caller-supplied
// sensitive values from text intended for diagnostics or logs.
func RedactText(value string, sensitiveValues []string) string {
	redacted := value
	for _, prefix := range credentialPrefixes {
		redacted = redactAssignments(redacted, prefix, sensitiveValues)
	}
	for _, option := range separatedCredentialOptions {
		redacted = redactSeparatedOptions(redacted, option, sensitiveValues)
	}
	return redactSensitiveValues(redacted, sensitiveValues)
}

func redactAssignments(value, prefix string, sensitiveValues []string) string {
	var redacted strings.Builder
	for {
		index := strings.Index(value, prefix)
		if index < 0 {
			redacted.WriteString(value)
			return redacted.String()
		}

		valueStart := index + len(prefix)
		redacted.WriteString(value[:valueStart])
		redacted.WriteString(redactionMarker)
		value = value[valueStart:]
		value = value[credentialValueLength(value, sensitiveValues):]
	}
}

func credentialValueLength(value string, sensitiveValues []string) int {
	if value == "" {
		return 0
	}

	length := len(value)
	if value[0] == '\'' || value[0] == '"' {
		quote := value[0]
		closingQuote := -1
		for index := 1; index < len(value); index++ {
			if value[index] == '\\' && index+1 < len(value) {
				index++
				continue
			}
			if value[index] == quote {
				closingQuote = index
				break
			}
		}
		if closingQuote >= 0 {
			for index := closingQuote + 1; index < len(value); {
				r, size := utf8.DecodeRuneInString(value[index:])
				if unicode.IsSpace(r) {
					length = index
					break
				}
				index += size
			}
		}
	} else {
		for index := 0; index < len(value); {
			r, size := utf8.DecodeRuneInString(value[index:])
			if unicode.IsSpace(r) {
				length = index
				break
			}
			index += size
		}
	}
	for _, sensitive := range normalizedSensitiveValues(sensitiveValues) {
		if strings.HasPrefix(value, sensitive) && len(sensitive) > length {
			length = len(sensitive)
		}
	}
	return length
}

func redactSeparatedOptions(value, option string, sensitiveValues []string) string {
	var redacted strings.Builder
	for {
		index := strings.Index(value, option)
		if index < 0 {
			redacted.WriteString(value)
			return redacted.String()
		}

		optionEnd := index + len(option)
		if optionEnd >= len(value) {
			redacted.WriteString(value)
			return redacted.String()
		}
		r, _ := utf8.DecodeRuneInString(value[optionEnd:])
		if !unicode.IsSpace(r) {
			redacted.WriteString(value[:optionEnd])
			value = value[optionEnd:]
			continue
		}

		valueStart := optionEnd
		for valueStart < len(value) {
			r, size := utf8.DecodeRuneInString(value[valueStart:])
			if !unicode.IsSpace(r) {
				break
			}
			valueStart += size
		}
		redacted.WriteString(value[:valueStart])
		redacted.WriteString(redactionMarker)
		value = value[valueStart:]
		value = value[credentialValueLength(value, sensitiveValues):]
	}
}

type checkedWriter struct {
	mu     sync.Mutex
	writer io.Writer
	err    error
}

func (writer *checkedWriter) Write(value []byte) (int, error) {
	written, err := writer.writer.Write(value)
	if err == nil && written != len(value) {
		err = io.ErrShortWrite
	}
	if err != nil {
		writer.mu.Lock()
		if writer.err == nil {
			writer.err = err
		}
		writer.mu.Unlock()
	}
	return written, err
}

func (writer *checkedWriter) failed() bool {
	writer.mu.Lock()
	defer writer.mu.Unlock()
	return writer.err != nil
}

func outputWriteFailed(writer *checkedWriter) bool {
	return writer != nil && writer.failed()
}

func redactSensitiveValues(value string, sensitiveValues []string) string {
	redacted := value
	for _, sensitive := range normalizedSensitiveValues(sensitiveValues) {
		redacted = strings.ReplaceAll(redacted, sensitive, redactionMarker)
	}
	return redacted
}

func normalizedSensitiveValues(values []string) []string {
	normalized := make([]string, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		if value == "" {
			continue
		}
		if _, exists := seen[value]; exists {
			continue
		}
		seen[value] = struct{}{}
		normalized = append(normalized, value)
	}
	sort.Slice(normalized, func(i, j int) bool {
		return len(normalized[i]) > len(normalized[j])
	})
	return normalized
}
