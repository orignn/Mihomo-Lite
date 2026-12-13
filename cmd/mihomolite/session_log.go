package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const logRetainedSessionsPerKind = 5

var sessionLogFilename = regexp.MustCompile(`^(launcher|mihomo)-(\d{4}-\d{2}-\d{2}_\d{2}-\d{2}-\d{2})(?:-(\d{3}))?\.log$`)

// sessionLogSet keeps each launcher run and core connection in its own file.
// Only recognized timestamped sessions and their own rotation slots are pruned.
type sessionLogSet struct {
	mu       sync.RWMutex
	dir      string
	now      func() time.Time
	launcher *sessionLog
	core     *sessionLog
}

type sessionLog struct {
	path    string
	current *rotatingLog
}

type retainedSessionLog struct {
	stem     string
	started  time.Time
	sequence int
	files    []string
	unsafe   bool
}

func sessionLogFileIdentity(name string) (stem, kind string, started time.Time, sequence int, rotation int, ok bool) {
	base := name
	ext := filepath.Ext(name)
	if ext == ".1" || ext == ".2" || ext == ".3" {
		rotation, _ = strconv.Atoi(strings.TrimPrefix(ext, "."))
		base = strings.TrimSuffix(name, ext)
	} else if ext != ".log" {
		return "", "", time.Time{}, 0, 0, false
	}
	match := sessionLogFilename.FindStringSubmatch(base)
	if match == nil {
		return "", "", time.Time{}, 0, 0, false
	}
	if match[3] != "" {
		sequence, _ = strconv.Atoi(match[3])
		if sequence < 1 || sequence > 127 || fmt.Sprintf("%03d", sequence) != match[3] {
			return "", "", time.Time{}, 0, 0, false
		}
	}
	started, err := time.ParseInLocation("2006-01-02_15-04-05", match[2], time.Local)
	if err != nil {
		return "", "", time.Time{}, 0, 0, false
	}
	return base, match[1], started, sequence, rotation, true
}

func pruneSessionLogs(dir, kind string, keep int, protectedPath string) error {
	if kind != "launcher" && kind != "mihomo" || keep < 0 || checkBackupPath(dir) != nil {
		return errors.New("invalid log retention target")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	groups := make(map[string]*retainedSessionLog)
	for _, entry := range entries {
		stem, fileKind, started, sequence, _, ok := sessionLogFileIdentity(entry.Name())
		if !ok || fileKind != kind {
			continue
		}
		group := groups[stem]
		if group == nil {
			group = &retainedSessionLog{stem: stem, started: started, sequence: sequence}
			groups[stem] = group
		}
		path := filepath.Join(dir, entry.Name())
		info, infoErr := entry.Info()
		if infoErr != nil || checkBackupPath(path) != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			group.unsafe = true
			continue
		}
		group.files = append(group.files, path)
	}
	ordered := make([]*retainedSessionLog, 0, len(groups))
	for _, group := range groups {
		ordered = append(ordered, group)
	}
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].started.Equal(ordered[j].started) {
			return ordered[i].sequence < ordered[j].sequence
		}
		return ordered[i].started.Before(ordered[j].started)
	})
	protected := filepath.Base(protectedPath)
	remove := len(ordered) - keep
	for _, group := range ordered {
		if remove <= 0 {
			break
		}
		if group.stem == protected || group.unsafe {
			continue
		}
		groupRemoved := true
		for _, path := range group.files {
			if checkBackupPath(path) != nil {
				return errors.New("log retention path changed")
			}
			info, err := os.Lstat(path)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
				return errors.New("log retention target changed")
			}
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				// An editor or scanner may hold an old session without delete
				// sharing. Keep that remainder and try the next-oldest group;
				// retention must not prevent a newly opened session from starting.
				groupRemoved = false
				break
			}
		}
		if groupRemoved {
			remove--
		}
	}
	return nil
}

func diskFullError(err error) bool {
	return errors.Is(err, syscall.Errno(112)) || errors.Is(err, syscall.Errno(39))
}

func newSessionLogSet(dir string) *sessionLogSet {
	return &sessionLogSet{dir: dir, now: time.Now}
}

func (s *sessionLogSet) launcherWriter() (*rotatingLog, *sessionLog, error) {
	session, err := s.start("launcher")
	if err != nil {
		return nil, nil, err
	}
	return session.current, session, nil
}

func (s *sessionLogSet) start(kind string) (*sessionLog, error) {
	if s == nil || (kind != "launcher" && kind != "mihomo") {
		return nil, errors.New("invalid log session type")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	previous := s.launcher
	if kind == "mihomo" {
		previous = s.core
	}
	if previous != nil && !previous.current.isClosed() {
		return nil, errors.New("log session already active")
	}
	if s.dir == "" {
		return nil, errors.New("missing log directory")
	}
	if err := checkBackupPath(s.dir); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(s.dir, 0700); err != nil {
		return nil, err
	}
	if err := checkBackupPath(s.dir); err != nil {
		return nil, err
	}
	// Keep the local start time readable. Same-second starts and clock/DST
	// repeats use numbered suffixes with exclusive creation. After opening the
	// new file, retain only the newest five recognized sessions of this kind.
	stem := kind + "-" + s.now().Local().Format("2006-01-02_15-04-05")
	prunedForSpace := false
	for attempt := 0; attempt < 128; attempt++ {
		name := stem
		if attempt > 0 {
			name += fmt.Sprintf("-%03d", attempt)
		}
		path := filepath.Join(s.dir, name+".log")
		if err := checkBackupPath(path); err != nil {
			return nil, err
		}
		writer, err := openRotatingSession(path, logMaxBytes, logBackups)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil && !prunedForSpace && diskFullError(err) {
			if pruneErr := pruneSessionLogs(s.dir, kind, logRetainedSessionsPerKind-1, ""); pruneErr != nil {
				return nil, pruneErr
			}
			prunedForSpace = true
			writer, err = openRotatingSession(path, logMaxBytes, logBackups)
			if errors.Is(err, os.ErrExist) {
				continue
			}
		}
		if err != nil {
			return nil, err
		}
		if err := pruneSessionLogs(s.dir, kind, logRetainedSessionsPerKind, path); err != nil {
			_ = writer.Close()
			_ = os.Remove(path)
			return nil, err
		}
		session := &sessionLog{path: path, current: writer}
		if kind == "launcher" {
			s.launcher = session
		} else {
			s.core = session
		}
		return session, nil
	}
	return nil, errors.New("cannot allocate unique log session filename")
}

func (s *sessionLogSet) stop(session *sessionLog) {
	if s == nil || session == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = session.current.Close()
	// Keep the last connection readable after exit/failure. Starting a new
	// session replaces it only after the new exclusive file is successfully open.
}

func (s *sessionLogSet) path(kind string) string {
	if s == nil || (kind != "launcher" && kind != "mihomo") {
		return ""
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	session := s.launcher
	if kind == "mihomo" {
		session = s.core
	}
	if session == nil {
		return ""
	}
	return session.path
}

func (s *sessionLogSet) tail(kind string) (string, error) {
	text, _, err := s.snapshot(kind)
	return text, err
}

func (s *sessionLogSet) snapshot(kind string) (string, string, error) {
	if s == nil || (kind != "launcher" && kind != "mihomo") {
		return "", "", nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	session := s.launcher
	if kind == "mihomo" {
		session = s.core
	}
	if session == nil {
		return "", "", nil
	}
	// Serialize disk reads with writes/rotation; a rename must not briefly make
	// the current endpoint look empty or leak data from a different connection.
	text, err := session.current.readTail(256 << 10)
	return text, filepath.Base(session.path), err
}

// sessionLogs is also used by isolated fixtures that construct Application
// directly. Publication and lazy initialization both synchronize on a.mu.
func (a *Application) sessionLogs() *sessionLogSet {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.logs == nil {
		a.logs = newSessionLogSet(a.logsDir)
	}
	return a.logs
}
