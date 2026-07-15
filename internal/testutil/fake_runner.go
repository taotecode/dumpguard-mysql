// Package testutil contains reusable test doubles shared across packages.
package testutil

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"sync"

	"github.com/taotecode/dumpguard-mysql/internal/runner"
)

// FakeRunner is a configurable runner.Executor test double. Run, Called, and
// CallCount are safe for concurrent use after the exported configuration fields
// are set. Read Calls directly only when no Run call is active.
type FakeRunner struct {
	mu sync.Mutex

	Calls  []runner.Command
	Result runner.Result
	Err    error
	FailOn string
	Hook   func(context.Context, runner.Command) (runner.Result, error)
}

// Run records an immutable command snapshot and returns the configured result.
// Hook, when set, replaces the configured Result, Err, and FailOn behavior.
func (fake *FakeRunner) Run(ctx context.Context, command runner.Command) (runner.Result, error) {
	fake.mu.Lock()
	commandSnapshot := cloneCommand(command)
	fake.Calls = append(fake.Calls, commandSnapshot)
	result := fake.Result
	err := fake.Err
	failOn := fake.FailOn
	hook := fake.Hook
	fake.mu.Unlock()

	if ctxErr := ctx.Err(); ctxErr != nil {
		return result, ctxErr
	}
	if hook != nil {
		result, err = hook(ctx, commandSnapshot)
	} else if failOn != "" {
		if !sameCommandName(command.Name, failOn) {
			err = nil
		} else if err == nil {
			err = errors.New("fake runner: command configured to fail")
		}
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return result, ctxErr
	}

	result, outputErr := streamResult(result, command)
	if outputErr != nil {
		return result, outputErr
	}
	return result, err
}

// Called reports whether a command with the given basename was recorded.
func (fake *FakeRunner) Called(name string) bool {
	return fake.CallCount(name) > 0
}

// CallCount returns the number of calls matching the given command basename.
func (fake *FakeRunner) CallCount(name string) int {
	fake.mu.Lock()
	defer fake.mu.Unlock()

	count := 0
	for _, command := range fake.Calls {
		if sameCommandName(command.Name, name) {
			count++
		}
	}
	return count
}

func cloneCommand(command runner.Command) runner.Command {
	command.Args = append([]string(nil), command.Args...)
	command.Env = append([]string(nil), command.Env...)
	command.SensitiveValues = append([]string(nil), command.SensitiveValues...)
	return command
}

func sameCommandName(left, right string) bool {
	return filepath.Base(left) == filepath.Base(right)
}

func streamResult(result runner.Result, command runner.Command) (runner.Result, error) {
	var outputErr error
	if command.Stdout != nil {
		value := result.Stdout
		result.Stdout = ""
		if err := writeOutput(command.Stdout, value); err != nil {
			outputErr = fmt.Errorf("%w: stdout write failed", runner.ErrOutput)
		}
	}
	if command.Stderr != nil {
		value := result.Stderr
		result.Stderr = ""
		if err := writeOutput(command.Stderr, value); err != nil && outputErr == nil {
			outputErr = fmt.Errorf("%w: stderr write failed", runner.ErrOutput)
		}
	}
	return result, outputErr
}

func writeOutput(writer io.Writer, value string) error {
	if value == "" {
		return nil
	}
	written, err := io.WriteString(writer, value)
	if err != nil {
		return err
	}
	if written != len(value) {
		return io.ErrShortWrite
	}
	return nil
}

var _ runner.Executor = (*FakeRunner)(nil)
