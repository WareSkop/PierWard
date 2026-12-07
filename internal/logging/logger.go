package logging

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"runtime/debug"
	"strings"
	"time"
)

// Config configures structured multi-level logging to console and/or rotating log files.
type Config struct {
	Level      string    // debug | info | warn | error
	Format     string    // text | json
	FilePath   string    // empty or "none" disables file logging
	MaxSizeMB  int       // defaults to 10 MB
	MaxBackups int       // defaults to 5
	Component  string    // e.g. "hub" | "agent"
	Console    io.Writer // defaults to os.Stderr
}

// Logger wraps a configured slog.Logger with dynamic level control and file cleanup.
type Logger struct {
	slog     *slog.Logger
	levelVar *slog.LevelVar
	file     *RotatingFileWriter
}

// ParseLevel parses a log level string into a slog.Level.
func ParseLevel(s string) (slog.Level, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "info":
		return slog.LevelInfo, nil
	case "debug":
		return slog.LevelDebug, nil
	case "warn", "warning":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return slog.LevelInfo, fmt.Errorf("unknown log level %q (valid: debug, info, warn, error)", s)
	}
}

// Setup creates a structured slog logger with secret redaction and optional rotating file output.
func Setup(cfg Config) (*Logger, error) {
	lvl, err := ParseLevel(cfg.Level)
	if err != nil {
		return nil, err
	}
	levelVar := &slog.LevelVar{}
	levelVar.Set(lvl)

	console := cfg.Console
	if console == nil {
		console = os.Stderr
	}

	writers := []io.Writer{console}
	var rot *RotatingFileWriter
	fp := strings.TrimSpace(cfg.FilePath)
	if fp != "" && !strings.EqualFold(fp, "none") {
		maxBytes := int64(cfg.MaxSizeMB) * 1024 * 1024
		rot, err = NewRotatingFileWriter(fp, maxBytes, cfg.MaxBackups)
		if err != nil {
			return nil, err
		}
		writers = append(writers, rot)
	}

	out := io.MultiWriter(writers...)
	opts := &slog.HandlerOptions{
		Level: levelVar,
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			if IsSecretKey(a.Key) {
				a.Value = slog.StringValue("[REDACTED]")
				return a
			}
			if a.Value.Kind() == slog.KindString {
				a.Value = slog.StringValue(RedactString(a.Value.String()))
			}
			return a
		},
	}

	var handler slog.Handler
	switch strings.ToLower(strings.TrimSpace(cfg.Format)) {
	case "json":
		handler = slog.NewJSONHandler(out, opts)
	case "", "text":
		handler = slog.NewTextHandler(out, opts)
	default:
		if rot != nil {
			_ = rot.Close()
		}
		return nil, fmt.Errorf("unknown log format %q (valid: text, json)", cfg.Format)
	}

	sl := slog.New(handler)
	if strings.TrimSpace(cfg.Component) != "" {
		sl = sl.With("component", strings.TrimSpace(cfg.Component))
	}
	slog.SetDefault(sl)

	return &Logger{
		slog:     sl,
		levelVar: levelVar,
		file:     rot,
	}, nil
}

// Slog returns the underlying *slog.Logger.
func (l *Logger) Slog() *slog.Logger {
	if l == nil || l.slog == nil {
		return slog.Default()
	}
	return l.slog
}

// SetLevel updates the active log level at runtime.
func (l *Logger) SetLevel(level string) error {
	if l == nil || l.levelVar == nil {
		return errors.New("logger not initialized")
	}
	lvl, err := ParseLevel(level)
	if err != nil {
		return err
	}
	l.levelVar.Set(lvl)
	return nil
}

// Level returns the active log level name in lowercase.
func (l *Logger) Level() string {
	if l == nil || l.levelVar == nil {
		return "info"
	}
	switch l.levelVar.Level() {
	case slog.LevelDebug:
		return "debug"
	case slog.LevelWarn:
		return "warn"
	case slog.LevelError:
		return "error"
	default:
		return "info"
	}
}

// Close closes any open rotating log file.
func (l *Logger) Close() error {
	if l == nil || l.file == nil {
		return nil
	}
	return l.file.Close()
}

// SafeGo executes fn in a goroutine with panic recovery so background tasks never crash the process.
func SafeGo(logger *slog.Logger, name string, fn func()) {
	if logger == nil {
		logger = slog.Default()
	}
	go func() {
		defer func() {
			if rec := recover(); rec != nil {
				logger.Error("goroutine panic recovered",
					"goroutine", name,
					"panic", RedactString(fmt.Sprint(rec)),
					"stack", RedactString(string(debug.Stack())),
				)
			}
		}()
		fn()
	}()
}

// RecoverMiddleware catches panics in HTTP handlers and responds with HTTP 500 JSON.
func RecoverMiddleware(logger *slog.Logger, next http.Handler) http.Handler {
	if logger == nil {
		logger = slog.Default()
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				logger.Error("http handler panic recovered",
					"method", r.Method,
					"path", r.URL.Path,
					"panic", RedactString(fmt.Sprint(rec)),
					"stack", RedactString(string(debug.Stack())),
				)
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"error":{"code":"INTERNAL_ERROR","message":"Internal server error"}}`))
			}
		}()
		next.ServeHTTP(w, r)
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (sr *statusRecorder) WriteHeader(code int) {
	sr.status = code
	sr.ResponseWriter.WriteHeader(code)
}

func (sr *statusRecorder) Flush() {
	if f, ok := sr.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (sr *statusRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h, ok := sr.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("hijacker not supported")
	}
	return h.Hijack()
}

// RequestLoggerMiddleware logs HTTP requests at debug/warn/error depending on response status.
func RequestLoggerMiddleware(logger *slog.Logger, next http.Handler) http.Handler {
	if logger == nil {
		logger = slog.Default()
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		durMs := time.Since(start).Milliseconds()

		attrs := []any{
			"method", r.Method,
			"path", r.URL.Path,
			"status", rec.status,
			"duration_ms", durMs,
			"remote", r.RemoteAddr,
		}
		if r.URL.RawQuery != "" {
			attrs = append(attrs, "query", RedactString(r.URL.RawQuery))
		}

		switch {
		case rec.status >= 500:
			logger.Error("http request failed", attrs...)
		case rec.status >= 400:
			logger.Warn("http request client error", attrs...)
		default:
			logger.Debug("http request completed", attrs...)
		}
	})
}
