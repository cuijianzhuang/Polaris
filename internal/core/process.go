package core

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Process supervises one core child process. Cores run out-of-process so a
// crash never takes the agent down, versions can be swapped independently and
// GPL-licensed cores stay licence-isolated from the agent.
type Process struct {
	Name     string
	Bin      string
	Args     []string
	Dir      string
	Env      []string
	UnsetEnv []string // child-only overrides, e.g. credential or log destinations
	Log      *slog.Logger
	// Filter sees every output line first; returning true consumes it, so
	// it is not kept in the log buffer (used for high-volume lines an adapter
	// only needs to count). Set before Start.
	Filter func(line string) bool
	// Persist, when set, tees every captured line into a disk
	// LogStore under PersistSource, and Logs then serves from the
	// store so history survives restarts and reaches past the ring
	// buffer's window. The store receives exactly the lines the ring
	// receives, in the same order, so the store's tail is the ring's
	// content plus everything the ring has already evicted — no
	// duplicates, no gaps. Set before Start.
	Persist       *LogStore
	PersistSource string
	// BindToParent kills the child if its owning process dies. Start and Wait
	// stay on one locked OS thread: Linux PDEATHSIG tracks the creating thread.
	BindToParent bool
	// Deadline is enforced by a separate supervisor process. Unlike a context
	// timer in the Agent it still expires while the Agent is SIGSTOP'ed.
	Deadline time.Time

	mu        sync.Mutex
	cmd       *exec.Cmd
	done      chan struct{}
	startedAt time.Time
	lastErr   error
	logs      *Ring
}

// NewProcess constructs a supervisor.
func NewProcess(name, bin, dir string, log *slog.Logger, args ...string) *Process {
	return &Process{Name: name, Bin: bin, Args: args, Dir: dir, Log: log, logs: NewRing(500)}
}

// Start launches the process if it is not running.
func (p *Process) Start(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	p.mu.Lock()
	if p.running() {
		p.mu.Unlock()
		return nil
	}
	if _, err := os.Stat(p.Bin); err != nil {
		p.mu.Unlock()
		return fmt.Errorf("%s binary: %w", p.Name, err)
	}
	cmd := exec.Command(p.Bin, p.Args...)
	if !p.Deadline.IsZero() {
		var err error
		cmd, err = leasedCommand(p.Bin, p.Args, p.Deadline)
		if err != nil {
			p.mu.Unlock()
			return err
		}
	}
	cmd.Dir = p.Dir
	if len(p.Env) > 0 || len(p.UnsetEnv) > 0 {
		cmd.Env = make([]string, 0, len(os.Environ())+len(p.Env))
		for _, entry := range os.Environ() {
			name, _, _ := strings.Cut(entry, "=")
			if !slices.Contains(p.UnsetEnv, name) {
				cmd.Env = append(cmd.Env, entry)
			}
		}
		cmd.Env = append(cmd.Env, p.Env...)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	pr, pw := io.Pipe()
	cmd.Stdout = pw
	cmd.Stderr = pw
	var wait func() error
	var startErr error
	if p.BindToParent {
		wait, startErr = startParentBound(cmd)
	} else {
		startErr = cmd.Start()
		wait = cmd.Wait
	}
	if err := startErr; err != nil {
		pr.Close()
		pw.Close()
		p.mu.Unlock()
		return fmt.Errorf("start %s: %w", p.Name, err)
	}
	done := make(chan struct{})
	p.cmd = cmd
	p.done = done
	p.startedAt = time.Now()
	p.lastErr = nil
	p.mu.Unlock()

	pumpDone := make(chan struct{})
	go func() { defer close(pumpDone); defer pr.Close(); p.pump(pr) }()
	go func() {
		err := wait()
		pw.Close()
		// A stopped process must not emit delayed log callbacks after the
		// caller activates a new credential/traffic ownership mapping.
		<-pumpDone
		p.mu.Lock()
		p.lastErr = err
		p.mu.Unlock()
		close(done)
		p.Log.Info("core exited", "core", p.Name, "err", err)
	}()

	// Fail fast if the process dies during startup (bad config, port in use).
	select {
	case <-done:
		return fmt.Errorf("%s exited during startup: %v; last log: %s", p.Name, p.LastError(), p.logs.Tail(5))
	case <-time.After(800 * time.Millisecond):
	case <-ctx.Done():
		_ = p.Stop(ctx)
		return ctx.Err()
	}
	return nil
}

func (p *Process) pump(r io.Reader) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		line := sc.Text()
		if p.Filter != nil && p.Filter(line) {
			continue
		}
		if p.Persist != nil {
			p.Persist.Append(p.PersistSource, line)
		}
		p.logs.Add(line)
	}
}

func (p *Process) running() bool {
	if p.cmd == nil || p.done == nil {
		return false
	}
	select {
	case <-p.done:
		return false
	default:
		return true
	}
}

// Running reports whether the process is alive.
func (p *Process) Running() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.running()
}

// Stop terminates the process gracefully, killing it after a timeout.
func (p *Process) Stop(ctx context.Context) error {
	p.mu.Lock()
	if !p.running() {
		p.mu.Unlock()
		return nil
	}
	cmd, done := p.cmd, p.done
	p.mu.Unlock()
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		<-done
	case <-ctx.Done():
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		<-done
	}
	return nil
}

// Restart stops then starts the process.
func (p *Process) Restart(ctx context.Context) error {
	if err := p.Stop(ctx); err != nil {
		return err
	}
	return p.Start(ctx)
}

// Signal sends a signal to a running process.
func (p *Process) Signal(sig syscall.Signal) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.running() {
		return fmt.Errorf("%s is not running", p.Name)
	}
	return p.cmd.Process.Signal(sig)
}

// PID returns the process id or 0.
func (p *Process) PID() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.running() {
		return 0
	}
	return p.cmd.Process.Pid
}

// StartedAt returns when the process was started.
func (p *Process) StartedAt() time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.startedAt
}

// LastError returns the last exit error.
func (p *Process) LastError() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.lastErr
}

// Logs returns the most recent log lines. With a Persist store
// attached the store answers (its lines carry pump-side timestamps
// and reach back days, across restarts); the ring is only the
// fallback for a store that has nothing yet, e.g. its directory
// failed to open.
func (p *Process) Logs(n int) []string {
	if p.Persist != nil {
		if hist := p.Persist.Last(p.PersistSource, n); len(hist) > 0 {
			return hist
		}
	}
	return p.logs.Last(n)
}

// RunCheck runs a one-shot command (e.g. `xray run -test`) and returns its output on failure.
func RunCheck(bin string, args ...string) error {
	if _, err := os.Stat(bin); err != nil {
		return fmt.Errorf("binary %s not found: %w", filepath.Base(bin), err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%v: %s", err, tail(string(out), 2000))
	}
	return nil
}

// WriteTemp writes cfg to a temp file in dir and returns its path.
func WriteTemp(dir, pattern string, cfg []byte) (string, error) {
	if dir == "" {
		dir = os.TempDir()
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if _, err := f.Write(cfg); err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

// AtomicWrite replaces path with data via rename.
func AtomicWrite(path string, data []byte, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}

// Ring is a fixed-size line buffer.
type Ring struct {
	mu    sync.Mutex
	lines []string
	next  int
	full  bool
}

func NewRing(n int) *Ring { return &Ring{lines: make([]string, n)} }

func (r *Ring) Add(s string) {
	r.mu.Lock()
	r.lines[r.next] = s
	r.next = (r.next + 1) % len(r.lines)
	if r.next == 0 {
		r.full = true
	}
	r.mu.Unlock()
}

func (r *Ring) Last(n int) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var all []string
	if r.full {
		all = append(all, r.lines[r.next:]...)
	}
	all = append(all, r.lines[:r.next]...)
	if n > 0 && len(all) > n {
		all = all[len(all)-n:]
	}
	return all
}

func (r *Ring) Tail(n int) string {
	out := ""
	for _, l := range r.Last(n) {
		out += l + "\n"
	}
	return out
}

// AtomicWriteDurable syncs the contents and rename before reporting success.
// Callers must treat any error as uncommitted, including directory sync errors.
func AtomicWriteDurable(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".durable-*")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	if err = f.Chmod(perm); err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	if err = os.Rename(name, path); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
