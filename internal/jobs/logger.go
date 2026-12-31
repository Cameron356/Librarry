// Package jobs implements the in-process job manager, worker, scheduler and handlers.
package jobs

import (
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"github.com/Cameron356/librarry/internal/store"
)

// LogCap is the maximum captured job log size (keep the tail).
const LogCap = 64 * 1024

// Logger appends job log lines to an in-memory capped buffer and to slog.
type Logger struct {
	mu  sync.Mutex
	buf []byte
	log *slog.Logger
	job string
}

func NewLogger(log *slog.Logger, job string) *Logger {
	return &Logger{log: log, job: job}
}

// Log appends one line.
func (l *Logger) Log(msg string) {
	line := store.Now() + " " + msg + "\n"
	l.mu.Lock()
	l.buf = append(l.buf, line...)
	if len(l.buf) > LogCap {
		l.buf = l.buf[len(l.buf)-LogCap:]
	}
	l.mu.Unlock()
	if l.log != nil {
		l.log.Info(msg, "job", l.job)
	}
}

// Logf formats and appends one line.
func (l *Logger) Logf(format string, args ...any) {
	l.Log(fmt.Sprintf(format, args...))
}

// String returns the captured log tail.
func (l *Logger) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	s := strings.ToValidUTF8(string(l.buf), "")
	if len(s) > LogCap {
		s = s[len(s)-LogCap:]
	}
	return s
}

// Callback returns a func(string) compatible with libgen/watch logging helpers.
func (l *Logger) Callback() func(string) {
	return func(m string) { l.Log(m) }
}

// Entry returns a slog logger tagged with the job name.
func (l *Logger) Entry() *slog.Logger {
	if l.log != nil {
		return l.log
	}
	return slog.Default()
}
