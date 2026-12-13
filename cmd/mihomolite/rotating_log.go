package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"sync"
)

const logMaxBytes int64 = 5 << 20
const logBackups = 3

var errRotationDeferred = errors.New("log rotation deferred because a managed slot is locked")

// rotatingLog is deliberately an io.Writer, not an *os.File: exec.Cmd must
// copy core output through Write so long-running sessions rotate as well.
// The bounded tail belongs to this writer/session, independently of renames.
type rotatingLog struct {
	mu       sync.Mutex
	path     string
	file     *os.File
	size     int64
	maxBytes int64
	backups  int
	flags    int
	tail     []byte
	closed   bool
}

func openRotatingLog(path string, maxBytes int64, backups int) (*rotatingLog, error) {
	return openRotatingLogFlags(path, maxBytes, backups, os.O_CREATE|os.O_APPEND|os.O_WRONLY)
}

func openRotatingSession(path string, maxBytes int64, backups int) (*rotatingLog, error) {
	// Refuse pre-existing numbered slots too: rotation may only touch files
	// associated with the newly allocated session, never an unrelated file.
	for i := 1; i <= backups; i++ {
		if _, err := os.Lstat(path + "." + strconv.Itoa(i)); err == nil {
			return nil, os.ErrExist
		} else if !os.IsNotExist(err) {
			return nil, err
		}
	}
	return openRotatingLogFlags(path, maxBytes, backups, os.O_CREATE|os.O_EXCL|os.O_WRONLY)
}

func openRotatingLogFlags(path string, maxBytes int64, backups int, flags int) (*rotatingLog, error) {
	if maxBytes <= 0 || backups < 1 {
		return nil, errors.New("invalid log limits")
	}
	w := &rotatingLog{path: path, maxBytes: maxBytes, backups: backups, flags: flags}
	if err := w.open(); err != nil {
		return nil, err
	}
	// A session path is exclusive only for its first creation. Reopening after
	// an interrupted rotation must append to its own still-present current file.
	if flags&os.O_EXCL != 0 {
		w.flags = os.O_CREATE | os.O_APPEND | os.O_WRONLY
	}
	// Rotate an oversized legacy log before writing any new output.
	if w.size >= maxBytes {
		if err := w.rotate(); err != nil {
			if errors.Is(err, errRotationDeferred) {
				return w, nil
			}
			_ = w.Close()
			return nil, err
		}
	}
	return w, nil
}

func (w *rotatingLog) open() error {
	f, err := os.OpenFile(w.path, w.flags, 0600)
	if err != nil {
		return err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return err
	}
	w.file, w.size = f, info.Size()
	return nil
}

func (w *rotatingLog) rotate() error {
	// Go's ordinary Windows file handle denies delete sharing, so close our
	// writer before checking whether an external reader blocks a managed slot.
	if w.file != nil {
		if err := w.file.Close(); err != nil {
			w.file = nil
			return err
		}
		w.file = nil
	}
	release, err := acquireLogRotationHandles(w.path, w.backups)
	if err != nil {
		if reopenErr := w.open(); reopenErr != nil {
			return fmt.Errorf("reopen current log: %w", reopenErr)
		}
		return err
	}
	defer release()
	// Only the explicitly numbered slots are managed; unrelated logs are untouched.
	for i := w.backups; i >= 1; i-- {
		dst := w.path + "." + strconv.Itoa(i)
		src := w.path
		if i > 1 {
			src += "." + strconv.Itoa(i-1)
		}
		if _, err := os.Stat(src); os.IsNotExist(err) {
			continue
		} else if err != nil {
			return err
		}
		if i == w.backups {
			if err := os.Remove(dst); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
		if err := os.Rename(src, dst); err != nil {
			return err
		}
	}
	return w.open()
}

func (w *rotatingLog) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return 0, os.ErrClosed
	}
	// Keep the latest output even if persistence fails; never log it elsewhere.
	const tailLimit = 64 << 10
	if len(p) >= tailLimit {
		w.tail = append(w.tail[:0], p[len(p)-tailLimit:]...)
	} else {
		if excess := len(w.tail) + len(p) - tailLimit; excess > 0 {
			w.tail = w.tail[excess:]
		}
		w.tail = append(w.tail, p...)
	}
	written := 0
	for len(p) > 0 {
		if w.file == nil {
			if err := w.open(); err != nil {
				return written, err
			}
		}
		if w.size >= w.maxBytes {
			if err := w.rotate(); err != nil {
				if !errors.Is(err, errRotationDeferred) {
					return written, fmt.Errorf("rotate log: %w", err)
				}
				// Keep the output stream alive while a Windows reader temporarily
				// denies delete sharing. Permit at most one file-size of overflow;
				// retries on later writes rotate as soon as the handle is released.
				overflow := w.size - w.maxBytes
				remaining := w.maxBytes - overflow
				if remaining <= 0 {
					return written, fmt.Errorf("rotate log: %w", err)
				}
				count := min(int64(len(p)), remaining)
				n, writeErr := w.file.Write(p[:int(count)])
				w.size += int64(n)
				written += n
				p = p[n:]
				if writeErr != nil {
					return written, writeErr
				}
				if n == 0 {
					return written, io.ErrShortWrite
				}
				if len(p) > 0 {
					return written, fmt.Errorf("rotate log: %w", err)
				}
				continue
			}
		}
		count := min(int64(len(p)), w.maxBytes-w.size)
		n, err := w.file.Write(p[:int(count)])
		w.size += int64(n)
		written += n
		p = p[n:]
		if err != nil {
			return written, err
		}
		if n == 0 {
			return written, io.ErrShortWrite
		}
	}
	return written, nil
}

func (w *rotatingLog) Tail() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return string(w.tail)
}

func (w *rotatingLog) isClosed() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.closed
}

func (w *rotatingLog) readTail(limit int64) (string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return readFileTail(w.path, limit)
}

func (w *rotatingLog) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil
	}
	w.closed = true
	if w.file != nil {
		return w.file.Close()
	}
	return nil
}
