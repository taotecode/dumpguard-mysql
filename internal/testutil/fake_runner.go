// Package testutil contains reusable test doubles shared across packages.
package testutil

import (
	"context"
	"errors"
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
}

// Run records an immutable command snapshot and returns the configured result.
func (fake *FakeRunner) Run(_ context.Context, command runner.Command) (runner.Result, error) {
	fake.mu.Lock()
	fake.Calls = append(fake.Calls, cloneCommand(command))
	result := fake.Result
	err := fake.Err
	failOn := fake.FailOn
	fake.mu.Unlock()

	if failOn == "" {
		return result, err
	}
	if !sameCommandName(command.Name, failOn) {
		return result, nil
	}
	if err == nil {
		err = errors.New("fake runner: command configured to fail")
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

var _ runner.Executor = (*FakeRunner)(nil)
