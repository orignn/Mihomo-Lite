package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const logClockFormat = "15:04:05.000"

func writeLogHeader(w io.Writer, source string, now time.Time) error {
	return writeLogText(w, fmt.Sprintf("----- Mihomo Lite %s | %-8s | %s -----\r\n",
		AppVersion, source, now.Format("2006-01-02 15:04:05 -07:00")))
}

func writeLogText(w io.Writer, text string) error {
	n, err := io.WriteString(w, text)
	if err == nil && n != len(text) {
		return io.ErrShortWrite
	}
	return err
}

func plainLogMessage(s string) bool {
	return utf8.ValidString(s) && strings.IndexFunc(s, func(r rune) bool {
		return unicode.IsControl(r) || r == '\u2028' || r == '\u2029'
	}) < 0
}

type prettyFileHandler struct {
	w     io.Writer
	mu    *sync.Mutex
	level slog.Leveler
	group string
	attrs string
}

func newPrettyFileHandler(w io.Writer, level slog.Leveler) *prettyFileHandler {
	if level == nil {
		level = slog.LevelInfo
	}
	return &prettyFileHandler{w: w, mu: &sync.Mutex{}, level: level}
}

func (h *prettyFileHandler) Enabled(_ context.Context, level slog.Level) bool {
	return level >= h.level.Level()
}

func (h *prettyFileHandler) Handle(_ context.Context, r slog.Record) error {
	var attrs strings.Builder
	attrs.WriteString(h.attrs)
	r.Attrs(func(attr slog.Attr) bool {
		appendLogAttr(&attrs, h.group, attr)
		return true
	})
	message := r.Message
	if !plainLogMessage(message) {
		message = strconv.Quote(message)
	}
	if attrs.Len() != 0 {
		message += " | " + attrs.String()
	}
	line := alignedLogRecord(r.Time.Local(), r.Level.String(), message)
	h.mu.Lock()
	defer h.mu.Unlock()
	return writeLogText(h.w, line+"\r\n")
}

func (h *prettyFileHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	clone := *h
	var b strings.Builder
	b.WriteString(h.attrs)
	for _, attr := range attrs {
		appendLogAttr(&b, h.group, attr)
	}
	clone.attrs = b.String()
	return &clone
}

func (h *prettyFileHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	clone := *h
	clone.group += name + "."
	return &clone
}

func appendLogAttr(b *strings.Builder, group string, attr slog.Attr) {
	value := attr.Value.Resolve()
	if value.Kind() == slog.KindGroup {
		if attr.Key != "" {
			group += attr.Key + "."
		}
		for _, child := range value.Group() {
			appendLogAttr(b, group, child)
		}
		return
	}
	if attr.Key == "" && value.Equal(slog.Value{}) {
		return
	}
	if b.Len() != 0 {
		b.WriteByte(' ')
	}
	b.WriteString(quoteLogField(group + attr.Key))
	b.WriteByte('=')
	b.WriteString(quoteLogField(value.String()))
}

func quoteLogField(s string) string {
	if s == "" || strings.ContainsAny(s, "=\"\\") || strings.IndexFunc(s, unicode.IsSpace) >= 0 || !plainLogMessage(s) {
		return strconv.Quote(s)
	}
	return s
}

func alignedLogRecord(t time.Time, level, message string) string {
	return fmt.Sprintf("%s  %-5s  %s", t.Format(logClockFormat), level, message)
}

// Accept only complete, unambiguous Mihomo text records. Unknown fields,
// invalid escaping, control characters and stack traces stay byte-for-byte raw.
var coreLogfmt = regexp.MustCompile(`^time=("[^"\\]+"|[^\s"\\]+)[ \t]+level=([a-zA-Z]+)[ \t]+msg=("(?:[^"\\]|\\.)*"|[^\s"\\]*)$`)
var alignedCoreFailure = regexp.MustCompile(`(?m)^\d{2}:\d{2}:\d{2}\.\d{3}  (?:ERROR|FATAL|PANIC)  `)

func parseCoreLogRecord(raw []byte) (time.Time, string, string, bool) {
	if !bytes.HasPrefix(raw, []byte("time=")) {
		return time.Time{}, "", "", false
	}
	fields := coreLogfmt.FindSubmatch(raw)
	if fields == nil {
		return time.Time{}, "", "", false
	}
	timestamp := strings.Trim(string(fields[1]), `"`)
	t, err := time.Parse(time.RFC3339Nano, timestamp)
	if err != nil {
		return time.Time{}, "", "", false
	}
	level := strings.ToUpper(string(fields[2]))
	switch level {
	case "WARNING":
		level = "WARN"
	case "TRACE", "DEBUG", "INFO", "WARN", "ERROR", "FATAL", "PANIC":
	default:
		return time.Time{}, "", "", false
	}
	message := string(fields[3])
	if strings.HasPrefix(message, `"`) {
		message, err = strconv.Unquote(message)
	}
	if err != nil || !plainLogMessage(message) {
		return time.Time{}, "", "", false
	}
	return t, level, message, true
}

func alignCoreLogRecord(raw []byte) (string, bool) {
	t, level, message, ok := parseCoreLogRecord(raw)
	if !ok {
		return "", false
	}
	return alignedLogRecord(t, level, message), true
}

const coreLogLineLimit = 64 << 10

// os/exec shares one copy goroutine when Stdout and Stderr have the same
// comparable writer. Flush is called only after Wait joins that goroutine.
// Oversize lines stream through until their delimiter; fragments of such a
// line must not be mistaken for a fresh logfmt record.
type coreLogWriter struct {
	w        io.Writer
	onEntry  func(time.Time, string, string)
	pending  []byte
	verbatim bool
}

func (w *coreLogWriter) Write(p []byte) (int, error) {
	accepted := 0
	for len(p) != 0 {
		nl := bytes.IndexByte(p, '\n')
		n := len(p)
		if nl >= 0 {
			n = nl + 1
		}
		part := p[:n]
		switch {
		case w.verbatim || n > coreLogLineLimit-len(w.pending):
			if len(w.pending) != 0 {
				pending := w.pending
				w.pending = w.pending[:0]
				if _, err := w.writeRaw(pending); err != nil {
					return accepted, err
				}
			}
			w.verbatim = nl < 0
			written, err := w.writeRaw(part)
			if err != nil {
				return accepted + written, err
			}
		case nl < 0:
			w.pending = append(w.pending, part...)
		default:
			line := part
			if len(w.pending) != 0 {
				line = append(w.pending, part...)
				w.pending = w.pending[:0]
			}
			if err := w.writeLine(line); err != nil {
				return accepted, err
			}
		}
		accepted += n
		p = p[n:]
	}
	return accepted, nil
}

func (w *coreLogWriter) writeRaw(p []byte) (int, error) {
	n, err := w.w.Write(p)
	if err == nil && n != len(p) {
		err = io.ErrShortWrite
	}
	return n, err
}

func (w *coreLogWriter) writeLine(line []byte) error {
	body, end := line, ""
	if bytes.HasSuffix(body, []byte{'\n'}) {
		body = bytes.TrimSuffix(body[:len(body)-1], []byte{'\r'})
		end = "\r\n"
	}
	if t, level, message, ok := parseCoreLogRecord(body); ok {
		if w.onEntry != nil {
			w.onEntry(t, level, message)
		}
		return writeLogText(w.w, alignedLogRecord(t, level, message)+end)
	}
	if w.onEntry != nil {
		if raw := strings.TrimSpace(string(body)); raw != "" {
			w.onEntry(time.Now(), "INFO", raw)
		}
	}
	_, err := w.writeRaw(line)
	return err
}

func (w *coreLogWriter) Flush() error {
	if len(w.pending) == 0 {
		return nil
	}
	line := w.pending
	w.pending = w.pending[:0]
	_, err := w.writeRaw(line)
	return err
}
