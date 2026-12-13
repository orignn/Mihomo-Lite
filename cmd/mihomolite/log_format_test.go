package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestPrettyFileLog(t *testing.T) {
	stamp := time.Date(2026, 12, 11, 0, 30, 5, 789000000, time.Local)
	var out bytes.Buffer
	if err := writeLogHeader(&out, "Launcher", stamp); err != nil {
		t.Fatal(err)
	}
	if err := writeLogHeader(&out, "Core", stamp); err != nil {
		t.Fatal(err)
	}
	level := new(slog.LevelVar)
	parent := newPrettyFileHandler(&out, level)
	ctx := context.Background()
	if parent.Enabled(ctx, slog.LevelDebug) || !parent.Enabled(ctx, slog.LevelInfo) {
		t.Fatal("unexpected default file level")
	}
	h := parent.WithAttrs([]slog.Attr{slog.Int("pid", 123)}).WithGroup("outer").WithAttrs([]slog.Attr{slog.Group("", slog.String("name", "示例 名称")), slog.Group("empty")})
	r := slog.NewRecord(stamp, slog.LevelWarn, "一条测试警告", 0)
	r.AddAttrs(slog.String("path", `C:\Example folder\synthetic.txt`), slog.Any("error", errors.New("one\ntwo")))
	if err := h.Handle(ctx, r); err != nil {
		t.Fatal(err)
	}
	r = slog.NewRecord(stamp, slog.LevelError, "测试\n两行", 0)
	if err := parent.Handle(ctx, r); err != nil {
		t.Fatal(err)
	}
	level.Set(slog.LevelDebug)
	if !h.Enabled(ctx, slog.LevelDebug) || !parent.Enabled(ctx, slog.LevelDebug) {
		t.Fatal("cloned handler lost its level control")
	}
	headerTime := stamp.Format("2006-01-02 15:04:05 -07:00")
	want := fmt.Sprintf("----- Mihomo Lite %s | Launcher | %s -----\r\n----- Mihomo Lite %s | Core     | %s -----\r\n", AppVersion, headerTime, AppVersion, headerTime) +
		`00:30:05.789  WARN   一条测试警告 | pid=123 outer.name="示例 名称" outer.path="C:\\Example folder\\synthetic.txt" outer.error="one\ntwo"` + "\r\n" +
		`00:30:05.789  ERROR  "测试\n两行"` + "\r\n"
	if out.String() != want {
		t.Fatalf("unexpected aligned launcher output:\n%q\nwant:\n%q", out.String(), want)
	}
}

func TestPrettyFileConcurrentClones(t *testing.T) {
	var out bytes.Buffer
	base := slog.New(newPrettyFileHandler(&out, nil))
	var group sync.WaitGroup
	for i := 0; i < 8; i++ {
		group.Add(1)
		go func(i int) {
			defer group.Done()
			log := base.With("worker", i).WithGroup("fixture")
			for n := 0; n < 16; n++ {
				log.Info("synthetic", "i", n)
			}
		}(i)
	}
	group.Wait()
	lines := strings.Split(strings.TrimSuffix(out.String(), "\r\n"), "\r\n")
	if len(lines) != 128 {
		t.Fatal("file handler lost or interleaved records")
	}
	for _, line := range lines {
		if !strings.Contains(line, "  INFO   synthetic | worker=") || !strings.Contains(line, " fixture.i=") || strings.Count(line, "synthetic") != 1 {
			t.Fatalf("invalid record: %q", line)
		}
	}
}

func TestCoreLogWriterMixedChunks(t *testing.T) {
	const info = `time="2026-12-11T00:30:05.7891234+08:00" level=info msg="中文 \"quoted\" C:\\EXAMPLE"`
	const warn = `time=2026-12-11T00:30:07Z level=warning msg=untouched`
	const escaped = `time="2026-12-11T00:30:08Z" level=error msg="line\nbreak"`
	const extra = `time="2026-12-11T00:30:08Z" level=error msg="extra field" sample=keep`
	const invalid = `time="2026-12-11T00:30:08Z" level=info msg="bad \q"`
	const badTime = `time="2026-13-11T00:30:08Z" level=info msg="unknown time"`
	const stack = "panic: synthetic fixture\r\n\tstack line\n\n"
	oversize := strings.Repeat("x", coreLogLineLimit+17) + info
	data := info + "\n" + stack + warn + "\r\n" + escaped + "\n" + extra + "\n" + invalid + "\n" + badTime + "\n" + oversize + "\n" + info + "\n" + warn
	want := `00:30:05.789  INFO   中文 "quoted" C:\EXAMPLE` + "\r\n" + stack + "00:30:07.000  WARN   untouched\r\n" + escaped + "\n" + extra + "\n" + invalid + "\n" + badTime + "\n" + oversize + "\n" + `00:30:05.789  INFO   中文 "quoted" C:\EXAMPLE` + "\r\n" + warn
	for _, size := range []int{1, 7, coreLogLineLimit - 2, len(data)} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			var out bytes.Buffer
			w := &coreLogWriter{w: &out}
			for i := 0; i < len(data); i += size {
				chunk := data[i:min(i+size, len(data))]
				n, err := io.WriteString(w, chunk)
				if err != nil || n != len(chunk) || len(w.pending) > coreLogLineLimit {
					t.Fatalf("chunk not accepted or excessive buffer: %d/%d, %v", n, len(chunk), err)
				}
			}
			if err := w.Flush(); err != nil || out.String() != want {
				t.Fatalf("mixed output changed or incomplete (%d vs %d bytes): %v", out.Len(), len(want), err)
			}
			if err := w.Flush(); err != nil || out.Len() != len(want) {
				t.Fatal("repeat flush duplicated bytes")
			}
		})
	}
}

func TestCoreLogWriterChildStartupDiagnostics(t *testing.T) {
	if os.Getenv("MIHOMOLITE_LOG_FORMAT_CHILD") == "1" {
		fmt.Fprintln(os.Stdout, `time="2026-12-11T00:30:05+08:00" level=info msg="start fixture"`)
		fmt.Fprintln(os.Stderr, `time="2026-12-11T00:30:05.6+08:00" level=fatal msg="synthetic-private-marker"`)
		fmt.Fprint(os.Stderr, "last stack fragment")
		os.Exit(2)
	}
	var out bytes.Buffer
	writer := &coreLogWriter{w: &out}
	cmd := exec.Command(os.Args[0], "-test.run=^TestCoreLogWriterChildStartupDiagnostics$")
	cmd.Env = append(os.Environ(), "MIHOMOLITE_LOG_FORMAT_CHILD=1")
	cmd.Stdout, cmd.Stderr = writer, writer
	waitErr := cmd.Run()
	if exit, ok := waitErr.(*exec.ExitError); !ok || exit.ExitCode() != 2 {
		t.Fatalf("unexpected isolated child result: %v", waitErr)
	}
	if err := writer.Flush(); err != nil {
		t.Fatal(err)
	}
	const want = "00:30:05.000  INFO   start fixture\r\n00:30:05.600  FATAL  synthetic-private-marker\r\nlast stack fragment"
	if out.String() != want {
		t.Fatalf("child output differs: %q", out.String())
	}
	if err := startupExitErrorText(waitErr, out.String()); !errors.Is(err, errConnectionPolicyPermanent) || strings.Contains(err.Error(), "synthetic-private-marker") {
		t.Fatal("aligned fatal severity lost or leaked into public diagnostics")
	}
}
