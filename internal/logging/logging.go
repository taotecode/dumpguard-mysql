// Package logging writes structured, redacted application logs.
package logging

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/taotecode/dumpguard-mysql/internal/runner"
)

// Logger writes either text or newline-delimited JSON entries.
type Logger struct {
	mu              sync.Mutex
	writer          io.Writer
	format          string
	sensitiveValues []string
}

// New constructs a Logger. Any format other than json uses text output.
func New(writer io.Writer, format string, sensitiveValues []string) *Logger {
	if writer == nil {
		writer = io.Discard
	}
	return &Logger{
		writer:          writer,
		format:          strings.ToLower(format),
		sensitiveValues: append([]string(nil), sensitiveValues...),
	}
}

// Info writes an informational log entry and reports write failures.
func (logger *Logger) Info(message string, fields map[string]any) error {
	return logger.log("INFO", message, fields)
}

// Error writes an error log entry and reports write failures.
func (logger *Logger) Error(message string, fields map[string]any) error {
	return logger.log("ERROR", message, fields)
}

func (logger *Logger) log(level, message string, fields map[string]any) error {
	message = runner.RedactText(message, logger.sensitiveValues)
	fields = logger.sanitizeFields(fields)

	var entry []byte
	if logger.format == "json" {
		entry = logger.jsonEntry(level, message, fields)
	} else {
		entry = textEntry(level, message, fields)
	}

	logger.mu.Lock()
	defer logger.mu.Unlock()
	written, err := logger.writer.Write(entry)
	if err != nil {
		return err
	}
	if written != len(entry) {
		return io.ErrShortWrite
	}
	return nil
}

func (logger *Logger) jsonEntry(level, message string, fields map[string]any) []byte {
	payload := make(map[string]any, len(fields)+2)
	for name, value := range fields {
		payload[name] = value
	}
	payload["level"] = level
	payload["message"] = message
	entry, err := json.Marshal(payload)
	if err != nil {
		entry, _ = json.Marshal(map[string]any{
			"level":   level,
			"message": message,
		})
	}
	return append(entry, '\n')
}

func textEntry(level, message string, fields map[string]any) []byte {
	var entry bytes.Buffer
	_, _ = fmt.Fprintf(&entry, "level=%s message=%s", level, strconv.Quote(message))

	names := make([]string, 0, len(fields))
	for name := range fields {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		encoded, err := json.Marshal(fields[name])
		if err != nil {
			encoded = []byte(strconv.Quote(fmt.Sprint(fields[name])))
		}
		_, _ = fmt.Fprintf(&entry, " %s=%s", name, encoded)
	}
	_ = entry.WriteByte('\n')
	return entry.Bytes()
}

func (logger *Logger) sanitizeFields(fields map[string]any) map[string]any {
	sanitized := make(map[string]any, len(fields))
	for name, value := range fields {
		name = runner.RedactText(name, logger.sensitiveValues)
		sanitized[name] = logger.sanitizeValue(value)
	}
	return sanitized
}

func (logger *Logger) sanitizeValue(value any) any {
	switch typed := value.(type) {
	case nil:
		return nil
	case string:
		return runner.RedactText(typed, logger.sensitiveValues)
	case error:
		return runner.RedactText(typed.Error(), logger.sensitiveValues)
	case fmt.Stringer:
		return runner.RedactText(typed.String(), logger.sensitiveValues)
	case map[string]any:
		return logger.sanitizeFields(typed)
	case []any:
		sanitized := make([]any, len(typed))
		for index, item := range typed {
			sanitized[index] = logger.sanitizeValue(item)
		}
		return sanitized
	case bool,
		int, int8, int16, int32, int64,
		uint, uint8, uint16, uint32, uint64,
		float32, float64:
		return value
	}

	encoded, err := json.Marshal(value)
	if err != nil {
		return runner.RedactText(fmt.Sprint(value), logger.sensitiveValues)
	}
	var normalized any
	if err := json.Unmarshal(encoded, &normalized); err != nil {
		return runner.RedactText(fmt.Sprint(value), logger.sensitiveValues)
	}
	return logger.sanitizeValue(normalized)
}
