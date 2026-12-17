package pigcodex

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	maxExecSessions          = 64
	maxExecOutputBytes       = 1024 * 1024 // 1 MiB cap per session
	defaultYieldTimeMs       = 10000
	minExecYieldTimeMs       = 250
	maxExecYieldTimeMs       = 30000
	defaultWriteStdinYieldMs = 250
	defaultPollStdinYieldMs  = 5000
	maxPollStdinYieldMs      = 300000
	execDrainPollWindow      = 10 * time.Millisecond
)

// ExecSessionInfo describes a managed exec_command session for /ps listings.
type ExecSessionInfo struct {
	ID        int       `json:"session_id"`
	Command   string    `json:"command"`
	Workdir   string    `json:"workdir"`
	Running   bool      `json:"running"`
	ExitCode  int       `json:"exit_code"`
	StartedAt time.Time `json:"started_at"`
}

// ExecOutputResult is the structured result returned by exec_command and write_stdin.
type ExecOutputResult struct {
	SessionID          int     `json:"session_id,omitempty"`
	Output             string  `json:"output"`
	Running            bool    `json:"running"`
	ExitCode           int     `json:"exit_code"`
	Truncated          bool    `json:"truncated,omitempty"`
	WallTimeSeconds    float64 `json:"wall_time_seconds"`
	OriginalTokenCount int     `json:"original_token_count,omitempty"`
}

// ExecStartOptions holds optional shell launch parameters for exec_command.
type ExecStartOptions struct {
	Shell     string
	Login     *bool
	TTY       bool
	Sandbox   *ExecSandboxConfig
	EnvPolicy *ShellEnvironmentPolicy
}
type execSession struct {
	id        int
	command   string
	workdir   string
	startedAt time.Time

	cmd   *exec.Cmd
	stdin io.WriteCloser

	mu        sync.Mutex
	buf       bytes.Buffer
	readOff   int
	truncated bool
	exited    bool
	exitCode  int
	doneCh    chan struct{}
	notifyCh  chan struct{}
}

func (es *execSession) writeOutput(p []byte) (int, error) {
	origLen := len(p)
	es.mu.Lock()
	remain := maxExecOutputBytes - es.buf.Len()
	if remain <= 0 {
		es.truncated = true
	} else if len(p) > remain {
		_, _ = es.buf.Write(p[:remain])
		es.truncated = true
	} else {
		_, _ = es.buf.Write(p)
	}
	notify := es.notifyCh
	es.notifyCh = make(chan struct{})
	es.mu.Unlock()
	close(notify)
	return origLen, nil
}

type execOutputWriter struct {
	es *execSession
}

func (w execOutputWriter) Write(p []byte) (int, error) {
	return w.es.writeOutput(p)
}

func (es *execSession) readDelta(maxTokens int) (string, bool, bool, int) {
	es.mu.Lock()
	defer es.mu.Unlock()

	all := es.buf.Bytes()
	var delta []byte
	if es.readOff < len(all) {
		delta = make([]byte, len(all)-es.readOff)
		copy(delta, all[es.readOff:])
		es.readOff = len(all)
	}
	truncated := es.truncated
	text := string(delta)
	if maxTokens > 0 {
		maxBytes := maxTokens * 4
		if len(text) > maxBytes {
			text = text[:maxBytes]
			truncated = true
		}
	}
	return text, !es.exited, truncated, es.exitCode
}

func (es *execSession) waitForYield(ctx context.Context, yield time.Duration) {
	if yield <= 0 {
		return
	}
	timer := time.NewTimer(yield)
	defer timer.Stop()

	select {
	case <-es.doneCh:
		return
	case <-ctx.Done():
		return
	case <-timer.C:
		// Check if doneCh closed concurrently with timer expiry.
		select {
		case <-es.doneCh:
		default:
		}
		return
	}
}

// waitForOutputOrYield waits until either new unread output arrives (plus a short
// coalesce window for the rest of the burst), the process exits, or yield expires.
func (es *execSession) waitForOutputOrYield(ctx context.Context, yield time.Duration) {
	if yield <= 0 {
		return
	}
	deadline := time.NewTimer(yield)
	defer deadline.Stop()

	for {
		es.mu.Lock()
		hasUnread := es.readOff < es.buf.Len()
		exited := es.exited
		notify := es.notifyCh
		es.mu.Unlock()
		if exited {
			return
		}
		if hasUnread {
			coalesce := time.NewTimer(execDrainPollWindow)
			select {
			case <-es.doneCh:
				coalesce.Stop()
				return
			case <-ctx.Done():
				coalesce.Stop()
				return
			case <-deadline.C:
				coalesce.Stop()
				return
			case <-coalesce.C:
				return
			}
		}
		select {
		case <-es.doneCh:
			return
		case <-ctx.Done():
			return
		case <-deadline.C:
			return
		case <-notify:
		}
	}
}

func (es *execSession) kill() {
	es.mu.Lock()
	stdin := es.stdin
	exited := es.exited
	es.mu.Unlock()

	if stdin != nil {
		_ = stdin.Close()
	}
	if !exited {
		_ = killProcGroup(es.cmd)
	}
}

// execManager manages bounded background shell sessions for exec_command / write_stdin.
type execManager struct {
	mu       sync.Mutex
	nextID   atomic.Int64
	sessions map[int]*execSession
}

func newExecManager() *execManager {
	return &execManager{
		sessions: make(map[int]*execSession),
	}
}

func (m *execManager) start(ctx context.Context, workdir, command string, yieldMs, maxOutputTokens int, opts ...ExecStartOptions) (ExecOutputResult, error) {
	if strings.TrimSpace(command) == "" {
		return ExecOutputResult{}, errors.New("cmd must not be empty")
	}

	var opt ExecStartOptions
	if len(opts) > 0 {
		opt = opts[0]
	}

	m.mu.Lock()
	m.evictIfFullLocked()
	if len(m.sessions) >= maxExecSessions {
		m.mu.Unlock()
		return ExecOutputResult{}, fmt.Errorf("maximum concurrent exec sessions (%d) reached; use /stop to terminate running sessions", maxExecSessions)
	}
	id := int(m.nextID.Add(1))
	m.mu.Unlock()

	started := time.Now()
	innerArgv := resolveExecArgv(runtime.GOOS, opt.Shell, command, opt.Login, defaultUnixShellPath)
	var (
		cmd            *exec.Cmd
		sandboxCleanup func()
		extraFiles     []*os.File
	)
	if opt.Sandbox != nil {
		wrapped, sbErr := wrapCommandWithOSSandbox(*opt.Sandbox, innerArgv)
		if sbErr != nil {
			return ExecOutputResult{}, fmt.Errorf("prepare sandbox: %w", sbErr)
		}
		cmd = exec.Command(wrapped.Program, wrapped.Args...)
		if len(wrapped.ExtraFiles) > 0 {
			cmd.ExtraFiles = wrapped.ExtraFiles
			extraFiles = wrapped.ExtraFiles
		}
		sandboxCleanup = wrapped.Cleanup
	} else {
		cmd = exec.Command(innerArgv[0], innerArgv[1:]...)
	}
	if workdir != "" {
		cmd.Dir = workdir
	}
	policy := DefaultShellEnvironmentPolicy()
	if opt.EnvPolicy != nil {
		policy = *opt.EnvPolicy
	}
	cmd.Env = BuildShellEnv(policy)
	var (
		stdin     io.WriteCloser
		ptyMaster *os.File
		ptySlave  *os.File
	)
	if opt.TTY {
		mFile, sFile, ptyErr := openExecPTY()
		if ptyErr == nil {
			ptyMaster = mFile
			ptySlave = sFile
			configurePTYCmd(cmd, ptySlave)
			stdin = ptyMaster
		}
	}
	if ptyMaster == nil {
		configureProcGroup(cmd)
		cmd.Cancel = nil // Managed explicitly via killProcGroup on /stop or shutdown.
		pStdin, err := cmd.StdinPipe()
		if err != nil {
			if sandboxCleanup != nil {
				sandboxCleanup()
			}
			return ExecOutputResult{}, fmt.Errorf("open stdin pipe: %w", err)
		}
		stdin = pStdin
	}

	es := &execSession{
		id:        id,
		command:   command,
		workdir:   workdir,
		startedAt: time.Now(),
		cmd:       cmd,
		stdin:     stdin,
		doneCh:    make(chan struct{}),
		notifyCh:  make(chan struct{}),
	}
	if ptyMaster == nil {
		w := execOutputWriter{es: es}
		cmd.Stdout = w
		cmd.Stderr = w
	}

	if err := cmd.Start(); err != nil {
		if ptySlave != nil {
			_ = ptySlave.Close()
		}
		if stdin != nil {
			_ = stdin.Close()
		}
		if sandboxCleanup != nil {
			sandboxCleanup()
		}
		return ExecOutputResult{}, fmt.Errorf("start command: %w", err)
	}
	for _, f := range extraFiles {
		if f != nil {
			_ = f.Close()
		}
	}
	if ptySlave != nil {
		_ = ptySlave.Close()
	}

	var ptyReadDone chan struct{}
	if ptyMaster != nil {
		ptyReadDone = make(chan struct{})
		go func() {
			defer close(ptyReadDone)
			buf := make([]byte, 4096)
			for {
				n, rerr := ptyMaster.Read(buf)
				if n > 0 {
					_, _ = es.writeOutput(buf[:n])
				}
				if rerr != nil {
					return
				}
			}
		}()
	}

	m.mu.Lock()
	m.sessions[id] = es
	m.mu.Unlock()

	go func() {
		waitErr := cmd.Wait()
		if sandboxCleanup != nil {
			sandboxCleanup()
		}
		if ptyMaster != nil {
			// Give the reader a brief moment to drain final PTY bytes before closing.
			select {
			case <-ptyReadDone:
			case <-time.After(50 * time.Millisecond):
			}
			_ = ptyMaster.Close()
		}
		code := 0
		if waitErr != nil {
			var exitErr *exec.ExitError
			if errors.As(waitErr, &exitErr) {
				code = exitErr.ExitCode()
			} else {
				code = 1
			}
		}
		es.mu.Lock()
		es.exited = true
		es.exitCode = code
		es.mu.Unlock()
		close(es.doneCh)
	}()
	yield := clampExecYieldDuration(yieldMs)
	es.waitForYield(ctx, yield)

	out, running, truncated, exitCode := es.readDelta(maxOutputTokens)
	wallSec := time.Since(started).Seconds()
	if !running {
		m.mu.Lock()
		delete(m.sessions, id)
		m.mu.Unlock()
		return ExecOutputResult{
			Output:          out,
			Running:         false,
			ExitCode:        exitCode,
			Truncated:       truncated,
			WallTimeSeconds: wallSec,
		}, nil
	}

	return ExecOutputResult{
		SessionID:       id,
		Output:          out,
		Running:         true,
		ExitCode:        0,
		Truncated:       truncated,
		WallTimeSeconds: wallSec,
	}, nil
}

func (m *execManager) writeStdin(ctx context.Context, sessionID int, chars string, yieldMs, maxOutputTokens int) (ExecOutputResult, error) {
	m.mu.Lock()
	es, ok := m.sessions[sessionID]
	m.mu.Unlock()
	if !ok {
		return ExecOutputResult{}, fmt.Errorf("unknown or already exited session_id %d", sessionID)
	}

	started := time.Now()
	if chars != "" {
		es.mu.Lock()
		exited := es.exited
		stdin := es.stdin
		es.mu.Unlock()
		if exited {
			return ExecOutputResult{}, fmt.Errorf("session %d has already exited", sessionID)
		}
		if _, err := io.WriteString(stdin, chars); err != nil {
			return ExecOutputResult{}, fmt.Errorf("write stdin to session %d: %w", sessionID, err)
		}
	}

	yield := clampWriteStdinYieldDuration(chars != "", yieldMs)
	es.waitForOutputOrYield(ctx, yield)

	out, running, truncated, exitCode := es.readDelta(maxOutputTokens)
	wallSec := time.Since(started).Seconds()
	if !running {
		m.mu.Lock()
		delete(m.sessions, sessionID)
		m.mu.Unlock()
		return ExecOutputResult{
			Output:          out,
			Running:         false,
			ExitCode:        exitCode,
			Truncated:       truncated,
			WallTimeSeconds: wallSec,
		}, nil
	}

	return ExecOutputResult{
		SessionID:       sessionID,
		Output:          out,
		Running:         true,
		ExitCode:        0,
		Truncated:       truncated,
		WallTimeSeconds: wallSec,
	}, nil
}

func (m *execManager) list() []ExecSessionInfo {
	m.mu.Lock()
	defer m.mu.Unlock()

	infos := make([]ExecSessionInfo, 0, len(m.sessions))
	for _, es := range m.sessions {
		es.mu.Lock()
		running := !es.exited
		exitCode := es.exitCode
		es.mu.Unlock()
		infos = append(infos, ExecSessionInfo{
			ID:        es.id,
			Command:   es.command,
			Workdir:   es.workdir,
			Running:   running,
			ExitCode:  exitCode,
			StartedAt: es.startedAt,
		})
	}
	sort.Slice(infos, func(i, j int) bool {
		return infos[i].ID < infos[j].ID
	})
	return infos
}

func (m *execManager) stop(sessionID int) bool {
	m.mu.Lock()
	es, ok := m.sessions[sessionID]
	if ok {
		delete(m.sessions, sessionID)
	}
	m.mu.Unlock()
	if !ok {
		return false
	}
	es.kill()
	select {
	case <-es.doneCh:
	case <-time.After(2 * time.Second):
	}
	return true
}

func (m *execManager) stopAll() int {
	m.mu.Lock()
	all := make([]*execSession, 0, len(m.sessions))
	for id, es := range m.sessions {
		all = append(all, es)
		delete(m.sessions, id)
	}
	m.mu.Unlock()

	for _, es := range all {
		es.kill()
	}
	deadline := time.After(2 * time.Second)
	for _, es := range all {
		select {
		case <-es.doneCh:
		case <-deadline:
			return len(all)
		}
	}
	return len(all)
}

func (m *execManager) evictIfFullLocked() {
	if len(m.sessions) < maxExecSessions {
		return
	}
	// First evict any exited sessions.
	for id, es := range m.sessions {
		es.mu.Lock()
		exited := es.exited
		es.mu.Unlock()
		if exited {
			delete(m.sessions, id)
		}
	}
}

func clampExecYieldDuration(yieldMs int) time.Duration {
	if yieldMs <= 0 {
		yieldMs = defaultYieldTimeMs
	}
	if yieldMs < minExecYieldTimeMs {
		yieldMs = minExecYieldTimeMs
	}
	if yieldMs > maxExecYieldTimeMs {
		yieldMs = maxExecYieldTimeMs
	}
	return time.Duration(yieldMs) * time.Millisecond
}

func defaultUnixShellPath() string {
	if envShell := strings.TrimSpace(os.Getenv("SHELL")); envShell != "" {
		if _, err := os.Stat(envShell); err == nil {
			return envShell
		}
	}
	if _, err := os.Stat("/bin/bash"); err == nil {
		return "/bin/bash"
	}
	return "/bin/sh"
}

func detectShellType(shellPath string) string {
	base := strings.ToLower(filepath.Base(strings.TrimSpace(shellPath)))
	base = strings.TrimSuffix(base, ".exe")
	switch base {
	case "bash":
		return "bash"
	case "zsh":
		return "zsh"
	case "sh", "ash", "dash":
		return "sh"
	case "pwsh", "powershell":
		return "powershell"
	case "cmd":
		return "cmd"
	default:
		return base
	}
}

// resolveExecArgv builds the shell argv for exec_command, reusing the resolved
// session shell when a requested shell matches its shell type (codex-rs #66442).
func resolveExecArgv(goos, requestedShell, command string, login *bool, sessionShellFn func() string) []string {
	req := strings.TrimSpace(requestedShell)
	if goos == "windows" {
		if req == "" || detectShellType(req) == "cmd" {
			sh := req
			if sh == "" || !strings.ContainsAny(sh, `/\`) {
				sh = "cmd.exe"
			}
			if detectShellType(sh) == "cmd" {
				return []string{sh, "/C", command}
			}
		}
		return []string{req, "-Command", command}
	}
	sessionShell := ""
	if sessionShellFn != nil {
		sessionShell = strings.TrimSpace(sessionShellFn())
	}
	if sessionShell == "" {
		sessionShell = "/bin/sh"
	}
	shell := sessionShell
	if req != "" && detectShellType(req) != detectShellType(sessionShell) {
		shell = req
	}
	flag := "-lc"
	if login != nil && !*login {
		flag = "-c"
	}
	return []string{shell, flag, command}
}

func clampWriteStdinYieldDuration(hasWrite bool, yieldMs int) time.Duration {
	if hasWrite {
		if yieldMs <= 0 {
			yieldMs = defaultWriteStdinYieldMs
		}
		if yieldMs > maxExecYieldTimeMs {
			yieldMs = maxExecYieldTimeMs
		}
		return time.Duration(yieldMs) * time.Millisecond
	}
	if yieldMs <= 0 {
		yieldMs = defaultPollStdinYieldMs
	}
	if yieldMs > maxPollStdinYieldMs {
		yieldMs = maxPollStdinYieldMs
	}
	return time.Duration(yieldMs) * time.Millisecond
}
