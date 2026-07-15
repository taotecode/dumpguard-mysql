package logging

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestTextLoggerRedactsEveryString(t *testing.T) {
	var output bytes.Buffer
	logger := New(&output, "text", []string{"top-secret", "custom-secret", "/tmp/credentials.cnf"})

	logger.Info("connecting with top-secret", sensitiveFields())
	logger.Error("failed for custom-secret", map[string]any{
		"error": errors.New("database rejected top-secret"),
	})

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

	logger.Info("connecting with top-secret", sensitiveFields())
	logger.Error("failed for custom-secret", map[string]any{
		"error": errors.New("database rejected top-secret"),
	})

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
