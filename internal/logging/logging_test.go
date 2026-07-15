package logging

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestTextLoggerRedactsEveryString(t *testing.T) {
	var output bytes.Buffer
	logger := New(&output, "text", []string{"top-secret", "custom-secret", "/tmp/credentials.cnf"})

	if err := logger.Info("connecting with top-secret", sensitiveFields()); err != nil {
		t.Fatalf("Info() error = %v", err)
	}
	if err := logger.Error("failed for custom-secret", map[string]any{
		"error": errors.New("database rejected top-secret"),
	}); err != nil {
		t.Fatalf("Error() error = %v", err)
	}

	assertNoSensitiveText(t, output.String())
	if !strings.Contains(output.String(), "[REDACTED]") {
		t.Fatalf("text log = %q, want redaction marker", output.String())
	}
	if !strings.Contains(output.String(), "level=INFO") || !strings.Contains(output.String(), "level=ERROR") {
		t.Fatalf("text log = %q, want INFO and ERROR entries", output.String())
	}
}

func TestJSONLoggerRedactsEveryStringAndWritesValidLines(t *testing.T) {
	var output bytes.Buffer
	logger := New(&output, "json", []string{"top-secret", "custom-secret", "/tmp/credentials.cnf"})

	if err := logger.Info("connecting with top-secret", sensitiveFields()); err != nil {
		t.Fatalf("Info() error = %v", err)
	}
	if err := logger.Error("failed for custom-secret", map[string]any{
		"error": errors.New("database rejected top-secret"),
	}); err != nil {
		t.Fatalf("Error() error = %v", err)
	}

	assertNoSensitiveText(t, output.String())

	var entries []map[string]any
	scanner := bufio.NewScanner(strings.NewReader(output.String()))
	for scanner.Scan() {
		var entry map[string]any
		if err := json.Unmarshal(scanner.Bytes(), &entry); err != nil {
			t.Fatalf("json log line %q: %v", scanner.Text(), err)
		}
		entries = append(entries, entry)
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("scan JSON log: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("JSON log entries = %d, want 2", len(entries))
	}
	if entries[0]["level"] != "INFO" || entries[1]["level"] != "ERROR" {
		t.Fatalf("JSON log levels = (%v, %v), want (INFO, ERROR)", entries[0]["level"], entries[1]["level"])
	}
}

func TestLoggerReturnsWriterError(t *testing.T) {
	wantErr := errors.New("writer failed")
	logger := New(logFailingWriter{err: wantErr}, "text", nil)

	err := logger.Info("message", nil)
	if !errors.Is(err, wantErr) {
		t.Fatalf("Info() error = %v, want writer error", err)
	}
}

func TestLoggerReturnsErrShortWrite(t *testing.T) {
	logger := New(logShortWriter{}, "text", nil)

	err := logger.Error("message", nil)
	if !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("Error() error = %v, want io.ErrShortWrite", err)
	}
}

func TestJSONLoggerReportsTruncatedEntry(t *testing.T) {
	writer := &truncatingWriter{}
	logger := New(writer, "json", nil)

	err := logger.Info("message", map[string]any{"field": "value"})
	if !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("Info() error = %v, want io.ErrShortWrite", err)
	}
	if json.Valid(bytes.TrimSpace(writer.output.Bytes())) {
		t.Fatalf("truncated JSON %q unexpectedly remains valid", writer.output.String())
	}
}

func sensitiveFields() map[string]any {
	return map[string]any{
		"argument":          "--password=database-secret",
		"option":            "--defaults-extra-file=/tmp/credentials.cnf",
		"environment":       "MYSQL_PWD=environment-secret",
		"custom-secret-key": "safe value",
		"nested": []any{
			errors.New("nested top-secret failure"),
			map[string]any{"token": "custom-secret"},
		},
	}
}

func assertNoSensitiveText(t *testing.T, value string) {
	t.Helper()
	for _, secret := range []string{
		"top-secret",
		"custom-secret",
		"database-secret",
		"environment-secret",
		"/tmp/credentials.cnf",
	} {
		if strings.Contains(value, secret) {
			t.Fatalf("log output contains sensitive value %q: %s", secret, value)
		}
	}
}

type logFailingWriter struct {
	err error
}

func (writer logFailingWriter) Write([]byte) (int, error) {
	return 0, writer.err
}

type logShortWriter struct{}

func (logShortWriter) Write(value []byte) (int, error) {
	return len(value) - 1, nil
}

type truncatingWriter struct {
	output bytes.Buffer
}

func (writer *truncatingWriter) Write(value []byte) (int, error) {
	length := len(value) / 2
	_, _ = writer.output.Write(value[:length])
	return length, nil
}
