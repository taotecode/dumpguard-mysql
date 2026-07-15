package testutil

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/taotecode/dumpguard-mysql/internal/runner"
)

func TestFakeRunnerRecordsCallSnapshots(t *testing.T) {
	fake := &FakeRunner{}
	command := runner.Command{
		Name:            "/usr/local/bin/mysqldump",
		Args:            []string{"--host=database", "example"},
		Env:             []string{"MYSQL_PWD=secret"},
		SensitiveValues: []string{"secret"},
	}

	if _, err := fake.Run(context.Background(), command); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	command.Args[0] = "mutated"
	command.Env[0] = "mutated"
	command.SensitiveValues[0] = "mutated"

	if len(fake.Calls) != 1 {
		t.Fatalf("recorded calls = %d, want 1", len(fake.Calls))
	}
	if fake.Calls[0].Args[0] != "--host=database" {
		t.Fatalf("recorded args = %#v, want immutable snapshot", fake.Calls[0].Args)
	}
	if fake.Calls[0].Env[0] != "MYSQL_PWD=secret" {
		t.Fatalf("recorded env = %#v, want immutable snapshot", fake.Calls[0].Env)
	}
	if fake.Calls[0].SensitiveValues[0] != "secret" {
		t.Fatalf("recorded sensitive values = %#v, want immutable snapshot", fake.Calls[0].SensitiveValues)
	}
}

func TestFakeRunnerReturnsConfiguredResultAndError(t *testing.T) {
	wantErr := errors.New("configured failure")
	fake := &FakeRunner{
		Result: runner.Result{Stdout: "partial output", ExitCode: 12},
		Err:    wantErr,
	}

	result, err := fake.Run(context.Background(), runner.Command{Name: "mysql"})
	if !errors.Is(err, wantErr) {
		t.Fatalf("Run() error = %v, want configured error", err)
	}
	if result.Stdout != "partial output" || result.ExitCode != 12 {
		t.Fatalf("Run() result = %#v, want configured result", result)
	}
}

func TestFakeRunnerStreamsConfiguredOutput(t *testing.T) {
	fake := &FakeRunner{Result: runner.Result{
		Stdout: "streamed stdout",
		Stderr: "streamed stderr",
	}}
	var stdout bytes.Buffer
	var stderr bytes.Buffer

	result, err := fake.Run(context.Background(), runner.Command{
		Name:   "mysql",
		Stdout: &stdout,
		Stderr: &stderr,
	})
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if stdout.String() != "streamed stdout" || stderr.String() != "streamed stderr" {
		t.Fatalf("streamed output = (%q, %q)", stdout.String(), stderr.String())
	}
	if result.Stdout != "" || result.Stderr != "" {
		t.Fatalf("Run() result output = (%q, %q), want empty streamed fields", result.Stdout, result.Stderr)
	}
}

func TestFakeRunnerReturnsErrOutputForWriterFailure(t *testing.T) {
	fake := &FakeRunner{Result: runner.Result{Stdout: "output"}}

	_, err := fake.Run(context.Background(), runner.Command{
		Name:   "mysql",
		Stdout: fakeFailingWriter{err: errors.New("writer failed")},
	})
	if !errors.Is(err, runner.ErrOutput) {
		t.Fatalf("Run() error = %v, want runner.ErrOutput", err)
	}
}

func TestFakeRunnerDoesNotWriteEmptyOutput(t *testing.T) {
	fake := &FakeRunner{}

	_, err := fake.Run(context.Background(), runner.Command{
		Name:   "mysql",
		Stdout: fakeFailingWriter{err: errors.New("must not be called")},
	})
	if err != nil {
		t.Fatalf("Run() error = %v, want no write for empty output", err)
	}
}

func TestFakeRunnerReturnsErrOutputForShortWrite(t *testing.T) {
	fake := &FakeRunner{Result: runner.Result{Stderr: "output"}}

	_, err := fake.Run(context.Background(), runner.Command{
		Name:   "mysql",
		Stderr: fakeShortWriter{},
	})
	if !errors.Is(err, runner.ErrOutput) {
		t.Fatalf("Run() error = %v, want runner.ErrOutput", err)
	}
}

func TestFakeRunnerHonorsCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := (&FakeRunner{}).Run(ctx, runner.Command{Name: "mysql"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run() error = %v, want context.Canceled", err)
	}
}

func TestFakeRunnerPassesContextToHook(t *testing.T) {
	fake := &FakeRunner{
		Hook: func(ctx context.Context, _ runner.Command) (runner.Result, error) {
			<-ctx.Done()
			return runner.Result{}, ctx.Err()
		},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()

	_, err := fake.Run(ctx, runner.Command{Name: "mysql"})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Run() error = %v, want context.DeadlineExceeded", err)
	}
}

func TestFakeRunnerFailOnMatchesCommandBasename(t *testing.T) {
	wantErr := errors.New("mysqldump failed")
	fake := &FakeRunner{FailOn: "mysqldump", Err: wantErr}

	if _, err := fake.Run(context.Background(), runner.Command{Name: "/usr/local/bin/mysqldump"}); !errors.Is(err, wantErr) {
		t.Fatalf("mysqldump Run() error = %v, want configured failure", err)
	}
	if _, err := fake.Run(context.Background(), runner.Command{Name: "/usr/local/bin/mysql"}); err != nil {
		t.Fatalf("mysql Run() error = %v, want nil", err)
	}
}

func TestFakeRunnerCalledAndCallCountMatchBasenames(t *testing.T) {
	fake := &FakeRunner{}
	commands := []string{"/usr/bin/mysql", "/opt/mysql/bin/mysql", "/usr/bin/mysqldump"}
	for _, name := range commands {
		if _, err := fake.Run(context.Background(), runner.Command{Name: name}); err != nil {
			t.Fatalf("Run(%q) error = %v", name, err)
		}
	}

	if !fake.Called("mysql") {
		t.Fatal("Called(mysql) = false, want true")
	}
	if fake.Called("mysqlbinlog") {
		t.Fatal("Called(mysqlbinlog) = true, want false")
	}
	if got := fake.CallCount("mysql"); got != 2 {
		t.Fatalf("CallCount(mysql) = %d, want 2", got)
	}
}

func TestFakeRunnerIsSafeForConcurrentUse(t *testing.T) {
	fake := &FakeRunner{}
	const goroutines = 100

	var wait sync.WaitGroup
	wait.Add(goroutines)
	for i := 0; i < goroutines; i++ {
		go func(i int) {
			defer wait.Done()
			name := fmt.Sprintf("/usr/bin/command-%d", i%5)
			if _, err := fake.Run(context.Background(), runner.Command{Name: name}); err != nil {
				t.Errorf("Run(%q) error = %v", name, err)
			}
			_ = fake.Called("command-0")
			_ = fake.CallCount("command-1")
		}(i)
	}
	wait.Wait()

	if len(fake.Calls) != goroutines {
		t.Fatalf("recorded calls = %d, want %d", len(fake.Calls), goroutines)
	}
	for i := 0; i < 5; i++ {
		name := fmt.Sprintf("command-%d", i)
		if got := fake.CallCount(name); got != goroutines/5 {
			t.Fatalf("CallCount(%q) = %d, want %d", name, got, goroutines/5)
		}
	}
}

type fakeFailingWriter struct {
	err error
}

func (writer fakeFailingWriter) Write([]byte) (int, error) {
	return 0, writer.err
}

type fakeShortWriter struct{}

func (fakeShortWriter) Write(value []byte) (int, error) {
	return len(value) - 1, nil
}
