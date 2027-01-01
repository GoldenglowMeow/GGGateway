// Package browserproc owns a Chromium process tree and its disposable profile.
package browserproc

import (
	"log"
	"os"
	"os/exec"
	"sync"
	"time"
)

// Child owns the process and waits for it exactly once, including on an
// unexpected exit. Done closes after the profile cleanup attempt.
type Child struct {
	cmd       *exec.Cmd
	done      chan struct{}
	mu        sync.Mutex
	tree      *processTree
	released  chan struct{}
	connected chan struct{}
	launcher  LauncherState
}

// LauncherState is about the owned job at the time its root exited. A
// surviving process can also just be a crash reporter, so the control
// connection remains the only readiness signal.
type LauncherState uint8

const (
	NoHandoff LauncherState = iota
	JobEmpty
	JobQueryFailed
	JobHasChildren
	ChildrenExited
)

type processTree struct {
	stop     func() error
	hasChild func() (bool, error)
}

// Start takes ownership of a directory created by os.MkdirTemp, even on failure.
func Start(cmd *exec.Cmd, profile string) (*Child, error) {
	return start(cmd, profile, false)
}

// StartBrowser allows the Windows launcher to hand off to another member of
// its own job. The caller owns the control channel and must call Stop on every
// exit path. Login helpers instead have a result pipe owned by the root process.
func StartBrowser(cmd *exec.Cmd, profile string) (*Child, error) {
	return start(cmd, profile, true)
}

func start(cmd *exec.Cmd, profile string, follow bool) (*Child, error) {
	// A crashed browser can leave children holding a copy of the stderr pipe.
	cmd.WaitDelay = time.Second
	tree, err := startTree(cmd)
	if err != nil {
		RemoveProfile(profile)
		return nil, err
	}
	c := &Child{cmd: cmd, done: make(chan struct{}), tree: tree, released: make(chan struct{}), connected: make(chan struct{})}
	go func() {
		defer close(c.done)
		_ = cmd.Wait()
		if follow && tree.hasChild != nil && cmd.ProcessState != nil && cmd.ProcessState.Success() && c.hasSuccessor() {
			// The owner observes either the startup deadline or the browser
			// connection closing. Never tear down its profile on launcher exit.
			c.waitForHandoff()
		}
		c.terminate()
		RemoveProfile(profile)
	}()
	return c, nil
}

func (c *Child) Done() <-chan struct{} { return c.done }

// Connected is called once, after the control socket has been established.
func (c *Child) Connected() { close(c.connected) }

func (c *Child) waitForHandoff() {
	for {
		select {
		case <-c.released:
			return
		case <-c.connected:
			<-c.released
			return
		case <-time.After(time.Second):
			// Don't burn the whole startup budget if the remaining processes
			// also exited before the control socket appeared.
			if !c.hasSuccessor() {
				return
			}
		}
	}
}

// Query and close are serialized so the kernel cannot reuse the job handle
// during an overlapping cancellation.
func (c *Child) hasSuccessor() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.tree == nil {
		return false
	}
	active, err := c.tree.hasChild()
	switch {
	case err != nil:
		c.launcher = JobQueryFailed
	case !active && c.launcher == JobHasChildren:
		c.launcher = ChildrenExited
	case !active:
		c.launcher = JobEmpty
	default:
		c.launcher = JobHasChildren
		return true
	}
	return false
}

func (c *Child) LauncherStatus() LauncherState {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.launcher
}

func (c *Child) terminate() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.tree == nil {
		return
	}
	if err := c.tree.stop(); err != nil {
		log.Printf("浏览器进程组清理失败：%v", err)
		_ = c.cmd.Process.Kill()
	}
	c.tree = nil
	close(c.released)
}

// Stop waits for a clean exit before forcing termination of the owned tree.
func (c *Child) Stop(grace time.Duration) {
	if grace > 0 {
		select {
		case <-c.done:
			return
		case <-time.After(grace):
		}
	}
	c.terminate()
	select {
	case <-c.done:
	case <-time.After(4 * time.Second):
		log.Print("浏览器退出超时，将在退出后清理临时目录")
	}
}

func RemoveProfile(path string) {
	for _, delay := range []time.Duration{0, 50 * time.Millisecond, 150 * time.Millisecond, 400 * time.Millisecond, 800 * time.Millisecond} {
		if delay > 0 {
			time.Sleep(delay)
		}
		if os.RemoveAll(path) == nil {
			return
		}
	}
	// Avoid logging the profile path or Chromium's temporary file names.
	log.Print("浏览器临时目录清理失败，文件可能仍被占用")
}
