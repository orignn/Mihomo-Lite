package main

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	coreLiveLogCapacity      = 1000
	coreLiveLogMaxPayload    = 4096
	coreLiveLogDefaultLimit  = 500
	tunLogStreamMaxLineBytes = 64 << 10
)

type coreLiveLogEntry struct {
	Seq     uint64 `json:"seq"`
	Time    string `json:"time"`
	Level   string `json:"level"`
	Payload string `json:"payload"`
}

type coreLiveLogBuffer struct {
	mu       sync.Mutex
	capacity int
	nextSeq  uint64
	entries  []coreLiveLogEntry
}

func newCoreLiveLogBuffer(capacity int) *coreLiveLogBuffer {
	if capacity <= 0 {
		capacity = coreLiveLogCapacity
	}
	return &coreLiveLogBuffer{capacity: capacity}
}

func (b *coreLiveLogBuffer) Reset() {
	b.mu.Lock()
	b.nextSeq = 0
	b.entries = nil
	b.mu.Unlock()
}

func normalizeCoreLiveLogLevel(level string) string {
	switch strings.ToUpper(strings.TrimSpace(level)) {
	case "WARNING", "WARN":
		return "WARN"
	case "ERROR", "FATAL", "PANIC":
		return strings.ToUpper(strings.TrimSpace(level))
	case "DEBUG", "TRACE":
		return strings.ToUpper(strings.TrimSpace(level))
	case "INFO", "OK":
		return "INFO"
	default:
		return "INFO"
	}
}

func sanitizeCoreLiveLogPayload(raw string) string {
	cleaned := strings.TrimRight(raw, "\r\n")
	if cleaned == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(min(len(cleaned), coreLiveLogMaxPayload))
	for _, r := range cleaned {
		switch {
		case r == '\t':
			b.WriteByte(' ')
		case r == '\r' || r == '\n':
			b.WriteByte(' ')
		case r < 0x20 || r == 0x7f:
			continue
		default:
			if b.Len()+utf8.RuneLen(r) > coreLiveLogMaxPayload {
				b.WriteString("…")
				return b.String()
			}
			b.WriteRune(r)
		}
	}
	return b.String()
}

func (b *coreLiveLogBuffer) Append(t time.Time, level, payload string) {
	msg := sanitizeCoreLiveLogPayload(payload)
	if msg == "" {
		return
	}
	if t.IsZero() {
		t = time.Now()
	}
	lvl := normalizeCoreLiveLogLevel(level)
	b.mu.Lock()
	b.nextSeq++
	entry := coreLiveLogEntry{
		Seq:     b.nextSeq,
		Time:    t.Format(logClockFormat),
		Level:   lvl,
		Payload: msg,
	}
	if len(b.entries) < b.capacity {
		b.entries = append(b.entries, entry)
	} else {
		copy(b.entries, b.entries[1:])
		b.entries[len(b.entries)-1] = entry
	}
	b.mu.Unlock()
}

func (b *coreLiveLogBuffer) Snapshot(since uint64, limit int) (entries []coreLiveLogEntry, latestSeq uint64, reset bool) {
	if limit <= 0 {
		limit = coreLiveLogDefaultLimit
	}
	if limit > b.capacity {
		limit = b.capacity
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	latestSeq = b.nextSeq
	if len(b.entries) == 0 {
		return []coreLiveLogEntry{}, latestSeq, since > 0 && since > latestSeq
	}
	oldestSeq := b.entries[0].Seq
	var start int
	switch {
	case since == 0:
		start = max(0, len(b.entries)-limit)
	case since > latestSeq:
		reset = true
		start = max(0, len(b.entries)-limit)
	case since < oldestSeq-1:
		reset = true
		start = max(0, len(b.entries)-limit)
	default:
		start = len(b.entries)
		for i, e := range b.entries {
			if e.Seq > since {
				start = i
				break
			}
		}
		if len(b.entries)-start > limit {
			start = len(b.entries) - limit
			reset = true
		}
	}
	out := make([]coreLiveLogEntry, len(b.entries)-start)
	copy(out, b.entries[start:])
	return out, latestSeq, reset
}

func (a *Application) liveLogBuffer() *coreLiveLogBuffer {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.liveLogs == nil {
		a.liveLogs = newCoreLiveLogBuffer(coreLiveLogCapacity)
	}
	return a.liveLogs
}

func (s *coreSession) stopLogCollector() {
	if s == nil || s.logCancel == nil {
		return
	}
	s.logCancel()
}

func (s *coreSession) waitLogCollector(timeout time.Duration) {
	if s == nil {
		return
	}
	if s.logDone != nil {
		select {
		case <-s.logDone:
		case <-time.After(timeout):
		}
	}
	if s.logFile != nil {
		_ = s.logFile.Close()
	}
}

var tunLogStreamClient = &http.Client{
	Transport: &http.Transport{
		Proxy:                 nil,
		ResponseHeaderTimeout: 5 * time.Second,
	},
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

func (a *Application) startTunLogCollector(session *coreSession, upstream nodesUpstream) {
	if session == nil || upstream.port == 0 || upstream.secret == "" {
		return
	}
	var logFile *rotatingLog
	if a.logsDir != "" {
		if logSession, err := a.sessionLogs().start("mihomo"); err == nil {
			if err := writeLogHeader(logSession.current, "Core", time.Now()); err == nil {
				logFile = logSession.current
			} else {
				_ = logSession.current.Close()
			}
		} else if a.logger != nil {
			a.logger.Warn("无法打开 TUN 内核日志文件，仅保留内存实时日志")
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	session.logCancel = cancel
	session.logDone = done
	session.logFile = logFile
	buf := a.liveLogBuffer()
	go func() {
		defer close(done)
		defer func() {
			if logFile != nil {
				_ = logFile.Close()
			}
		}()
		backoff := 400 * time.Millisecond
		for {
			if ctx.Err() != nil {
				return
			}
			if session.tun != nil {
				select {
				case <-session.tun.done:
					return
				default:
				}
			}
			received := consumeTunLogStream(ctx, upstream, buf, logFile)
			if ctx.Err() != nil {
				return
			}
			if received {
				backoff = 400 * time.Millisecond
			}
			timer := time.NewTimer(backoff)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			if backoff < 2*time.Second {
				backoff *= 2
				if backoff > 2*time.Second {
					backoff = 2 * time.Second
				}
			}
		}
	}()
}

func consumeTunLogStream(ctx context.Context, upstream nodesUpstream, buf *coreLiveLogBuffer, logFile *rotatingLog) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+loopbackAddr(upstream.port)+"/logs?level=info", nil)
	if err != nil {
		return false
	}
	req.Header.Set("Authorization", "Bearer "+upstream.secret)
	resp, err := tunLogStreamClient.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 4096), tunLogStreamMaxLineBytes)
	received := false
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var record struct {
			Type    string `json:"type"`
			Payload string `json:"payload"`
		}
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			continue
		}
		msg := sanitizeCoreLiveLogPayload(record.Payload)
		if msg == "" {
			continue
		}
		received = true
		now := time.Now()
		level := normalizeCoreLiveLogLevel(record.Type)
		buf.Append(now, level, msg)
		if logFile != nil {
			_ = writeLogText(logFile, alignedLogRecord(now, level, msg)+"\r\n")
		}
	}
	return received
}
