package logger

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Level represents log level
type Level int

const (
	LevelDebug Level = iota
	LevelInfo
	LevelWarn
	LevelError
)

// Logger is a simple structured logger
type Logger struct {
	level       Level
	auditFile   *os.File
	auditMu     sync.Mutex
	auditFormat string
}

// New creates a new logger
func New(level string) *Logger {
	l := &Logger{
		level: parseLevel(level),
	}
	return l
}

// SetAuditLog configures audit logging
func (l *Logger) SetAuditLog(path string, format string) error {
	// Expand ~ to home directory
	if strings.HasPrefix(path, "~") {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		path = filepath.Join(home, path[1:])
	}

	// Ensure directory exists
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}

	// Open audit file
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}

	l.auditMu.Lock()
	l.auditFile = f
	l.auditFormat = format
	l.auditMu.Unlock()

	return nil
}

// Close closes the logger
func (l *Logger) Close() {
	l.auditMu.Lock()
	defer l.auditMu.Unlock()

	if l.auditFile != nil {
		l.auditFile.Close()
	}
}

// Debug logs a debug message
func (l *Logger) Debug(format string, args ...interface{}) {
	if l.level <= LevelDebug {
		l.log("DEBUG", format, args...)
	}
}

// Info logs an info message
func (l *Logger) Info(format string, args ...interface{}) {
	if l.level <= LevelInfo {
		l.log("INFO", format, args...)
	}
}

// Warn logs a warning message
func (l *Logger) Warn(format string, args ...interface{}) {
	if l.level <= LevelWarn {
		l.log("WARN", format, args...)
	}
}

// Error logs an error message
func (l *Logger) Error(format string, args ...interface{}) {
	if l.level <= LevelError {
		l.log("ERROR", format, args...)
	}
}

// Audit writes an audit log entry
func (l *Logger) Audit(entry AuditEntry) {
	l.auditMu.Lock()
	defer l.auditMu.Unlock()

	if l.auditFile == nil {
		return
	}

	entry.Timestamp = time.Now().UTC()

	var line []byte
	var err error

	if l.auditFormat == "json" {
		line, err = json.Marshal(entry)
		if err != nil {
			l.Error("Failed to marshal audit entry: %v", err)
			return
		}
		line = append(line, '\n')
	} else {
		line = []byte(fmt.Sprintf("[%s] query_id=%s user=%s status=%s tables=%v rows=%d ms=%d\n",
			entry.Timestamp.Format(time.RFC3339),
			entry.QueryID,
			entry.UserEmail,
			entry.Status,
			entry.TablesAccessed,
			entry.RowsReturned,
			entry.ExecutionMs,
		))
	}

	l.auditFile.Write(line)
}

func (l *Logger) log(level, format string, args ...interface{}) {
	timestamp := time.Now().Format("2006-01-02 15:04:05")
	msg := fmt.Sprintf(format, args...)
	fmt.Printf("[%s] %-5s %s\n", timestamp, level, msg)
}

func parseLevel(level string) Level {
	switch strings.ToLower(level) {
	case "debug":
		return LevelDebug
	case "info":
		return LevelInfo
	case "warn", "warning":
		return LevelWarn
	case "error":
		return LevelError
	default:
		return LevelInfo
	}
}

// AuditEntry represents an audit log entry
type AuditEntry struct {
	Timestamp      time.Time `json:"timestamp"`
	QueryID        string    `json:"query_id"`
	UserEmail      string    `json:"user_email"`
	SQL            string    `json:"sql"`
	TablesAccessed []string  `json:"tables_accessed"`
	RowsReturned   int       `json:"rows_returned"`
	ExecutionMs    int64     `json:"execution_time_ms"`
	Status         string    `json:"status"` // success, error, blocked
	ErrorMessage   string    `json:"error_message,omitempty"`
	Reason         string    `json:"reason,omitempty"`
}
