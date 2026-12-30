// Package logx implements a full event-trace logger that writes alongside the
// executable. Every function entry/exit and decision point is recorded with the
// source file and line, so the log file is a readable trace of executed code.
package logx

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// Level controls which messages are written. Trace is the default and records
// every function entry, exit, branch and external interaction.
type Level int

const (
	LevelTrace Level = iota
	LevelDebug
	LevelInfo
	LevelWarn
	LevelError
)

func (l Level) String() string {
	switch l {
	case LevelTrace:
		return "TRACE"
	case LevelDebug:
		return "DEBUG"
	case LevelInfo:
		return "INFO"
	case LevelWarn:
		return "WARN"
	case LevelError:
		return "ERROR"
	default:
		return "UNKNOWN"
	}
}

func ParseLevel(s string) Level {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "debug":
		return LevelDebug
	case "info":
		return LevelInfo
	case "warn", "warning":
		return LevelWarn
	case "error":
		return LevelError
	default:
		return LevelTrace
	}
}

// Logger is a small, bounded, always-flushing trace logger.
type Logger struct {
	mu       sync.Mutex
	file     *os.File
	buf      *bufio.Writer
	path     string
	level    Level
	size     int64
	maxBytes int64
	backups  int
	closed   bool
	stop     chan struct{}
	done     chan struct{}
}

// Open creates (or appends to) logPath next to the running executable.
func Open(logPath string, level Level) (*Logger, error) {
	abs, err := filepath.Abs(logPath)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return nil, err
	}
	l := &Logger{
		path:     abs,
		level:    level,
		maxBytes: 4 << 20, // 4 MiB per file
		backups:  2,
		stop:     make(chan struct{}),
		done:     make(chan struct{}),
	}
	if err := l.openFile(false); err != nil {
		return nil, err
	}
	go l.flushLoop()
	return l, nil
}

func (l *Logger) openFile(rotate bool) error {
	if rotate {
		if l.file != nil {
			_ = l.file.Close()
			l.file = nil
			l.buf = nil
		}
		// Shift backups outward: path -> path.1 -> path.2 (oldest dropped).
		for i := l.backups; i >= 1; i-- {
			src := l.path
			if i > 1 {
				src = fmt.Sprintf("%s.%d", l.path, i-1)
			}
			dst := fmt.Sprintf("%s.%d", l.path, i)
			if _, err := os.Stat(src); err != nil {
				continue
			}
			_ = os.Remove(dst)
			_ = os.Rename(src, dst)
		}
	}
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return err
	}
	l.file = f
	l.buf = bufio.NewWriterSize(f, 16<<10)
	l.size = info.Size()
	return nil
}

func (l *Logger) flushLoop() {
	defer close(l.done)
	t := time.NewTicker(200 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			l.Flush()
		case <-l.stop:
			l.Flush()
			return
		}
	}
}

// Flush writes buffered trace lines to disk.
func (l *Logger) Flush() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.buf != nil {
		_ = l.buf.Flush()
	}
}

// Close flushes and releases the log file.
func (l *Logger) Close() {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return
	}
	l.closed = true
	close(l.stop)
	if l.buf != nil {
		_ = l.buf.Flush()
	}
	if l.file != nil {
		_ = l.file.Close()
		l.file = nil
	}
	l.mu.Unlock()
	<-l.done
}

func callerLocation(skip int) (string, int, string) {
	pc, file, line, ok := runtime.Caller(skip)
	if !ok {
		return "?", 0, "?"
	}
	fn := "?"
	if f := runtime.FuncForPC(pc); f != nil {
		fn = f.Name()
		if i := strings.LastIndex(fn, "."); i >= 0 {
			fn = fn[i+1:]
		}
	}
	if i := strings.LastIndexAny(file, `\/`); i >= 0 {
		file = file[i+1:]
	}
	return file, line, fn
}

func (l *Logger) write(level Level, skip int, format string, args ...any) {
	if l == nil || level < l.level {
		return
	}
	file, line, fn := callerLocation(skip + 1)
	msg := format
	if len(args) > 0 {
		msg = fmt.Sprintf(format, args...)
	}
	msg = strings.ReplaceAll(msg, "\r", `\r`)
	msg = strings.ReplaceAll(msg, "\n", `\n`)
	lineText := fmt.Sprintf("%s [%s] %s:%d %s(): %s\n",
		time.Now().Format("2006-01-02T15:04:05.000-07:00"), level, file, line, fn, msg)

	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed || l.buf == nil {
		return
	}
	n, err := l.buf.WriteString(lineText)
	if err != nil {
		return
	}
	l.size += int64(n)
	if l.size >= l.maxBytes {
		_ = l.rotate()
	}
}

func (l *Logger) rotate() error {
	_ = l.buf.Flush()
	return l.openFile(true)
}

// Trace records a trace-level line at the caller's source location.
func (l *Logger) Trace(format string, args ...any) {
	l.write(LevelTrace, 1, format, args...)
}

// Step is an alias for Trace used to annotate a specific executed line.
func (l *Logger) Step(format string, args ...any) {
	l.write(LevelTrace, 1, format, args...)
}

// Enter logs function entry with its arguments. Pair with defer log.Leave().
func (l *Logger) Enter(args ...any) {
	_, _, fn := callerLocation(1)
	if len(args) == 0 {
		l.write(LevelTrace, 1, "-> %s()", fn)
		return
	}
	var body string
	if f, ok := args[0].(string); ok && strings.Contains(f, "%") {
		body = fmt.Sprintf(f, args[1:]...)
	} else {
		parts := make([]string, len(args))
		for i, a := range args {
			parts[i] = fmt.Sprintf("%v", a)
		}
		body = strings.Join(parts, ", ")
	}
	l.write(LevelTrace, 1, "-> %s(%s)", fn, body)
}

// Leave logs function exit. Use as the first defer of a function.
func (l *Logger) Leave() {
	_, _, fn := callerLocation(1)
	l.write(LevelTrace, 1, "<- %s()", fn)
}

func (l *Logger) Debug(format string, args ...any) { l.write(LevelDebug, 1, format, args...) }
func (l *Logger) Info(format string, args ...any)  { l.write(LevelInfo, 1, format, args...) }
func (l *Logger) Warn(format string, args ...any)  { l.write(LevelWarn, 1, format, args...) }
func (l *Logger) Error(format string, args ...any) { l.write(LevelError, 1, format, args...) }

// Err logs an error return value with context.
func (l *Logger) Err(context string, err error) {
	if err == nil {
		l.write(LevelTrace, 1, "%s: ok", context)
		return
	}
	l.write(LevelError, 1, "%s: %v", context, err)
}

// SetLevel changes the minimum recorded level at runtime.
func (l *Logger) SetLevel(level Level) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.level = level
}

// Path returns the absolute log file path.
func (l *Logger) Path() string {
	if l == nil {
		return ""
	}
	return l.path
}
