package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"gopkg.in/yaml.v3"
)

const (
	tunRuleBootstrapReadyWait = 15 * time.Second
	tunRuleBootstrapStopWait  = 5 * time.Second
)

type tunRuleDownloadSession interface {
	proxy() *url.URL
	Close(context.Context) error
}

type tunRuleBootstrapStart func(context.Context, string, []byte) (tunRuleDownloadSession, error)

var errTunRuleBootstrapPending = errors.New("尚未确认临时规则下载内核已退出；请等待本次进程退出后手动连接")

type tunRuleBootstrapExitPending struct{ done <-chan struct{} }

func (e *tunRuleBootstrapExitPending) Error() string { return errTunRuleBootstrapPending.Error() }
func (e *tunRuleBootstrapExitPending) Unwrap() error { return errTunRuleBootstrapPending }

// Independent from adapter/route cleanup: only this owned process completion
// may release the gate. A network recheck can never unlock a live downloader.
func (a *Application) tunRuleBootstrapCleanupPendingLocked() bool {
	if a.tunRuleBootstrapPending == nil {
		return false
	}
	select {
	case <-a.tunRuleBootstrapPending:
		a.tunRuleBootstrapPending = nil
		return false
	default:
		return true
	}
}

func (a *Application) retainTunRuleBootstrapCleanup(err error) {
	var pending *tunRuleBootstrapExitPending
	if !errors.As(err, &pending) || pending.done == nil {
		return
	}
	a.mu.Lock()
	a.tunRuleBootstrapPending = pending.done
	a.mu.Unlock()
	go func() {
		<-pending.done
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.tunRuleBootstrapPending == pending.done {
			a.tunRuleBootstrapPending = nil
			if a.events != nil {
				a.broadcastLocked()
			}
		}
	}()
}

// A short-lived ordinary-privilege child, never Application.core. Its only
// listener is loopback mixed-port. No TUN, control API or proxy recovery record
// exists. The job is attached AT creation, before any child code can execute.
// Closing this disposable downloader terminates only its owned job; no console
// signal is broadcast and no existing process is found or killed by PID.
type tunRuleBootstrapProcess struct {
	pid  int
	port int
	done chan struct{}

	mu  sync.Mutex
	job windows.Handle // protected until wait completes; never a stale handle

	cleanupErr error // published by closing done
}

// Resource URLs/paths must not reach the core. Preflight validates all original
// references; a resource-free preview uses the SAME typed proxy/group boundary
// as TUN. Rule mode is essential: GLOBAL's default selection can be DIRECT and
// would ignore MATCH,统一代理.
func renderTunRuleBootstrap(content []byte, port int) ([]byte, error) {
	if port < 1 || port > 65535 {
		return nil, errors.New("临时规则下载端口无效")
	}
	if err := preflightTunResourceConfig(content); err != nil {
		return nil, err
	}
	root, err := tunBundleDocument(content)
	if err != nil {
		return nil, err
	}
	aliasExists := false
	if groups := mappingValue(root, "proxy-groups"); groups != nil {
		for _, group := range groups.Content {
			if name := mappingValue(group, "name"); name != nil && name.Value == unifiedProxyName {
				aliasExists = true
			}
		}
	}
	if !aliasExists {
		if err := ensureTunUnifiedProxy(root); err != nil {
			return nil, err
		}
	}
	// The download phase has no resource snapshots yet. Suspend only business
	// nameserver-policy entries that depend on those resources. Node-resolution
	// policies may NOT be silently changed: reject a circular rule-set dependency.
	if dns := mappingValue(root, "dns"); dns != nil {
		for _, field := range []string{"nameserver-policy", "proxy-server-nameserver-policy"} {
			if policy := mappingValue(dns, field); policy != nil {
				var retained []*yaml.Node
				for i := 0; i < len(policy.Content); i += 2 {
					if strings.HasPrefix(strings.ToLower(policy.Content[i].Value), "rule-set:") {
						if field == "proxy-server-nameserver-policy" {
							return nil, errors.New("临时规则下载的节点 DNS 依赖尚未取得的规则集；请先在本实例提供有效缓存")
						}
						continue
					}
					retained = append(retained, policy.Content[i], policy.Content[i+1])
				}
				policy.Content = retained
			}
		}
		for _, field := range []string{"fake-ip-filter", "fake-ip-filter-mode", "fake-ip-ttl"} {
			deleteMapping(dns, field)
		}
	}
	deleteMapping(root, "rule-providers")
	setMapping(root, "rules", &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Content: []*yaml.Node{tunBundleString("MATCH," + unifiedProxyName)}})
	preview, err := yaml.Marshal(root)
	if err != nil {
		return nil, errTunResourceBundle
	}
	projected, err := renderTunProfile(preview, "MihomoLite-0123456789ab")
	if err != nil {
		return nil, err
	}
	// Keep the typed renderer's ordered DNS policies as nodes, not a Go map.
	config, err := tunBundleDocument(projected)
	if err != nil {
		return nil, err
	}
	deleteMapping(config, "tun")
	setScalar(config, "mode", "rule")
	setScalar(config, "log-level", "silent")
	setScalar(config, "mixed-port", strconv.Itoa(port), "!!int")
	setScalar(config, "bind-address", "127.0.0.1")
	setScalar(config, "external-controller", "")
	setScalar(config, "external-ui", "")
	setScalar(config, "find-process-mode", "off")
	dns := mappingValue(config, "dns")
	setScalar(dns, "enable", "true", "!!bool")
	setScalar(dns, "ipv6", "false", "!!bool")
	setScalar(dns, "use-system-hosts", "false", "!!bool")
	setScalar(dns, "enhanced-mode", "redir-host")
	for _, field := range []string{"listen", "listen-routing-mark", "fake-ip-range", "fake-ip-range6", "fake-ip-filter", "fake-ip-filter-mode", "fake-ip-ttl"} {
		deleteMapping(dns, field)
	}
	out, err := yaml.Marshal(config)
	if err != nil || len(out) > tunMaxProfileBytes {
		return nil, errTunResourceBundle
	}
	return out, nil
}

func startNativeTunRuleBootstrap(ctx context.Context, core string, content []byte) (tunRuleDownloadSession, error) {
	if err := checkTunLauncherPrivilege(); err != nil {
		return nil, err
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	base := filepath.Dir(filepath.Dir(core))
	if !filepath.IsAbs(core) || filepath.Base(filepath.Dir(core)) != "runtime" || filepath.Base(core) != coreExecutable || checkBackupPath(core) != nil {
		return nil, errors.New("临时规则下载内核路径无效")
	}
	// This bootstrap uses only the pinned core, not a program located through
	// PATH or a proxy belonging to another installation.
	file, err := os.Open(core)
	if err != nil {
		return nil, errors.New("无法读取临时规则下载内核")
	}
	hash := sha256.New()
	_, hashErr := io.Copy(hash, file)
	info, statErr := file.Stat()
	_ = file.Close()
	if hashErr != nil || statErr != nil || !info.Mode().IsRegular() || hex.EncodeToString(hash.Sum(nil)) != tunCoreSHA256 {
		return nil, errors.New("临时规则下载内核 SHA-256 校验失败")
	}
	listener, err := net.Listen("tcp4", loopbackAddr(0))
	if err != nil {
		return nil, errors.New("无法分配临时规则下载回环端口")
	}
	defer listener.Close()
	port := listener.Addr().(*net.TCPAddr).Port
	config, err := renderTunRuleBootstrap(content, port)
	if err != nil {
		return nil, err
	}
	stageRoot := filepath.Join(base, ".cache", "tun-rule-download")
	if checkBackupPath(stageRoot) != nil || os.MkdirAll(stageRoot, 0700) != nil {
		return nil, errors.New("无法创建临时规则下载目录")
	}
	stage, err := os.MkdirTemp(stageRoot, "run-")
	if err != nil {
		return nil, errors.New("无法创建临时规则下载目录")
	}
	if err := os.WriteFile(filepath.Join(stage, "runtime.yaml"), config, 0600); err != nil {
		_ = removeTunRuleBootstrapStage(stage)
		return nil, errors.New("无法写入临时规则下载配置")
	}
	// Keep the reservation until immediately before CreateProcess. Readiness
	// also verifies the listener PID, so a port thief cannot become our route.
	_ = listener.Close()
	p, err := launchTunRuleBootstrap(core, stage, port)
	if err != nil {
		_ = removeTunRuleBootstrapStage(stage)
		return nil, errors.New("无法启动受约束的临时规则下载内核")
	}
	readyCtx, cancel := context.WithTimeout(ctx, tunRuleBootstrapReadyWait)
	defer cancel()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		if readyCtx.Err() == nil && checkCoreListener(port, p.pid) == nil {
			return p, nil
		}
		select {
		case <-p.done:
			return nil, errors.Join(errors.New("临时规则下载内核未能启动"), p.cleanupErr)
		case <-readyCtx.Done():
			closeCtx, cancelClose := context.WithTimeout(context.Background(), tunRuleBootstrapStopWait)
			closeErr := p.Close(closeCtx)
			cancelClose()
			if ctx.Err() != nil {
				return nil, errors.Join(ctx.Err(), closeErr)
			}
			return nil, errors.Join(errors.New("临时规则下载内核未能在 15 秒内就绪"), closeErr)
		case <-ticker.C:
		}
	}
}

func removeTunRuleBootstrapStage(stage string) error {
	// Only a freshly generated child of this dedicated staging root is removed.
	if !filepath.IsAbs(stage) || filepath.Base(filepath.Dir(stage)) != "tun-rule-download" || filepath.Base(filepath.Dir(filepath.Dir(stage))) != ".cache" || len(filepath.Base(stage)) < len("run-")+1 || filepath.Base(stage)[:4] != "run-" || checkBackupPath(stage) != nil {
		return errors.New("临时规则下载目录边界校验失败")
	}
	return os.RemoveAll(stage)
}

func launchTunRuleBootstrap(core, stage string, port int) (*tunRuleBootstrapProcess, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, err
	}
	success := false
	defer func() {
		if !success {
			_ = windows.CloseHandle(job)
		}
	}()
	var limits windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); err != nil {
		return nil, err
	}
	sa := windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), InheritHandle: 1}
	nulName, _ := windows.UTF16PtrFromString(tunNullDevice)
	nul, err := windows.CreateFile(nulName, windows.GENERIC_READ|windows.GENERIC_WRITE, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, &sa, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(nul)
	attrs, err := windows.NewProcThreadAttributeList(2)
	if err != nil {
		return nil, err
	}
	defer attrs.Delete()
	if err := attrs.Update(0x0002000d, unsafe.Pointer(&job), unsafe.Sizeof(job)); err != nil { // PROC_THREAD_ATTRIBUTE_JOB_LIST
		return nil, err
	}
	if err := attrs.Update(windows.PROC_THREAD_ATTRIBUTE_HANDLE_LIST, unsafe.Pointer(&nul), unsafe.Sizeof(nul)); err != nil {
		return nil, err
	}
	sys, err := windows.GetSystemDirectory()
	if err != nil {
		return nil, err
	}
	win, err := windows.GetWindowsDirectory()
	if err != nil {
		return nil, err
	}
	// No ambient proxy, Mihomo environment hooks, user data or loader PATH.
	var env []uint16
	for _, value := range []string{"APPDATA=" + stage, "LOCALAPPDATA=" + stage, "PATH=" + sys, "SystemDrive=" + filepath.VolumeName(win), "SystemRoot=" + win, "TEMP=" + stage, "TMP=" + stage, "USERPROFILE=" + stage, "WINDIR=" + win} {
		item, err := windows.UTF16FromString(value)
		if err != nil {
			return nil, err
		}
		env = append(env, item...)
	}
	env = append(env, 0)
	exe, err := windows.UTF16PtrFromString(core)
	if err != nil {
		return nil, err
	}
	command, err := windows.UTF16PtrFromString(windows.EscapeArg(core) + " -d " + windows.EscapeArg(stage) + " -f " + windows.EscapeArg(filepath.Join(stage, "runtime.yaml")))
	if err != nil {
		return nil, err
	}
	cwd, err := windows.UTF16PtrFromString(stage)
	if err != nil {
		return nil, err
	}
	si := windows.StartupInfoEx{ProcThreadAttributeList: attrs.List()}
	si.Cb = uint32(unsafe.Sizeof(si))
	si.Flags = windows.STARTF_USESTDHANDLES
	si.StdInput, si.StdOutput, si.StdErr = nul, nul, nul
	var process windows.ProcessInformation
	err = windows.CreateProcess(exe, command, nil, nil, true, windows.CREATE_NO_WINDOW|windows.EXTENDED_STARTUPINFO_PRESENT|windows.CREATE_UNICODE_ENVIRONMENT, &env[0], cwd, &si.StartupInfo, &process)
	runtime.KeepAlive(job)
	runtime.KeepAlive(nul)
	if err != nil {
		return nil, err
	}
	_ = windows.CloseHandle(process.Thread)
	p := &tunRuleBootstrapProcess{pid: int(process.ProcessId), port: port, done: make(chan struct{}), job: job}
	success = true
	go func() {
		status, waitErr := windows.WaitForSingleObject(process.Process, windows.INFINITE)
		_ = windows.CloseHandle(process.Process)
		p.mu.Lock()
		if p.job != 0 {
			_ = windows.CloseHandle(p.job)
			p.job = 0
		}
		p.mu.Unlock()
		p.completeWait(status, waitErr, func() error { return removeTunRuleBootstrapStage(stage) })
	}()
	return p, nil
}

// done means confirmed process exit, not merely that the waiter returned. An
// anomalous wait leaves it open: Close will return typed pending and the launcher
// conservatively keeps later connections blocked for its remaining lifetime.
func (p *tunRuleBootstrapProcess) completeWait(status uint32, waitErr error, removeStage func() error) {
	if waitErr != nil || status != windows.WAIT_OBJECT_0 {
		return
	}
	if err := removeStage(); err != nil {
		p.cleanupErr = errors.New("临时规则下载内核已退出，但临时目录尚未清理")
	}
	close(p.done)
}

func (p *tunRuleBootstrapProcess) proxy() *url.URL {
	if p == nil || p.port < 1 || p.port > 65535 {
		return nil
	}
	return &url.URL{Scheme: "http", Host: net.JoinHostPort("127.0.0.1", strconv.Itoa(p.port))}
}

func (p *tunRuleBootstrapProcess) Close(ctx context.Context) error {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	if p.job != 0 {
		_ = windows.TerminateJobObject(p.job, 1)
		// KILL_ON_JOB_CLOSE is also enforced when TerminateJobObject fails.
		// Clear under the mutex so the waiter never closes a recycled handle.
		_ = windows.CloseHandle(p.job)
		p.job = 0
	}
	p.mu.Unlock()
	select {
	case <-p.done:
		return p.cleanupErr
	default:
	}
	select {
	case <-p.done:
		return p.cleanupErr
	case <-ctx.Done():
		return &tunRuleBootstrapExitPending{done: p.done}
	}
}

func tunResourceContextError(ctx context.Context) error {
	if errors.Is(ctx.Err(), context.Canceled) {
		return errConnectionCancelled
	}
	return errors.New("TUN 规则资源准备超时，请检查网络或规则服务器后重试")
}

func (a *Application) prepareTunResources(ctx context.Context, content []byte) ([]byte, error) {
	a.mu.Lock()
	fakeBackend := a.tunStart != nil
	a.mu.Unlock()
	if !fakeBackend {
		if err := checkTunLauncherPrivilege(); err != nil {
			return nil, err
		}
	}
	return a.prepareTunResourcesWithBootstrap(ctx, content, a.fetchTunRuleResource, startNativeTunRuleBootstrap)
}

// Separate dependencies keep tests off the network and avoid fake native
// process handles. Only acquisition failures allow fallback, never invalid
// content, cancellation or exceeded safety limits.
func (a *Application) prepareTunResourcesWithBootstrap(ctx context.Context, content []byte, fetch func(context.Context, string) ([]byte, error), start tunRuleBootstrapStart) ([]byte, error) {
	a.mu.Lock()
	pending := a.tunRuleBootstrapCleanupPendingLocked()
	a.mu.Unlock()
	if pending {
		return nil, errTunRuleBootstrapPending
	}
	directBundle, directErr := prepareTunResourceBundleFromCache(ctx, content, fetch, a.dataDir)
	if ctx.Err() != nil {
		return nil, tunResourceContextError(ctx)
	}
	if directErr == nil {
		return directBundle, nil
	}
	var resourceErr *tunResourcePreparationError
	if !errors.As(directErr, &resourceErr) || !resourceErr.download {
		return nil, directErr
	}
	a.mu.Lock()
	busy := a.core != nil || a.shuttingDown || a.tunCleanupUnconfirmed || a.tunRuleBootstrapCleanupPendingLocked()
	a.mu.Unlock()
	if busy || errors.Is(directErr, errConnectionCancelled) {
		return nil, errConnectionCancelled
	}
	process, err := start(ctx, filepath.Join(a.baseDir, "runtime", coreExecutable), content)
	if err != nil {
		a.retainTunRuleBootstrapCleanup(err)
		if ctx.Err() != nil {
			return nil, errors.Join(tunResourceContextError(ctx), err)
		}
		return nil, errors.Join(directErr, err, errors.New("直连下载规则失败，且自有临时代理通道未能启动"))
	}
	proxy := process.proxy()
	var bundle []byte
	var retryErr error
	if proxy == nil {
		retryErr = errors.New("临时规则下载路线无效")
	} else {
		bundle, retryErr = prepareTunResourceBundleFromCache(ctx, content, func(ctx context.Context, address string) ([]byte, error) {
			return fetchTunRuleResourceRoute(ctx, address, proxy)
		}, a.dataDir)
	}
	// Always finish process + staging cleanup BEFORE the caller may start TUN,
	// including a failed fetch or canceled request. Cleanup gets its own deadline.
	closeCtx, cancelClose := context.WithTimeout(context.Background(), tunRuleBootstrapStopWait)
	closeErr := process.Close(closeCtx)
	cancelClose()
	if closeErr != nil {
		a.retainTunRuleBootstrapCleanup(closeErr)
		return nil, closeErr
	}
	if ctx.Err() != nil {
		return nil, tunResourceContextError(ctx)
	}
	if retryErr != nil {
		return nil, errors.Join(errors.New("直连和自有临时代理均未能备齐规则；未启动 TUN。请检查规则服务器或在本实例提供有效缓存"), retryErr)
	}
	return bundle, nil
}
