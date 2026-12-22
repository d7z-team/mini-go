//go:build unix

package exechost

import (
	"context"
	"os"
	"syscall"
	"time"
)

// NativeSupported reports whether this platform provides native child processes.
const NativeSupported = true

const errBrokenPipe = syscall.EPIPE

func startNative(ctx context.Context, spec Spec, endpoints []*stream) (proc *os.Process, inherited bool, err error) {
	files := make([]*os.File, len(endpoints))
	for i, endpoint := range endpoints {
		if endpoint != nil {
			files[i] = endpoint.file
			continue
		}
		read, write := spec.NullRead&(1<<i) != 0, spec.NullWrite&(1<<i) != 0
		if !read && !write {
			continue
		}
		mode := os.O_RDONLY
		if read && write {
			mode = os.O_RDWR
		} else if write {
			mode = os.O_WRONLY
		}
		file, err := os.OpenFile(os.DevNull, mode, 0)
		if err != nil {
			return nil, false, err
		}
		defer file.Close()
		files[i] = file
	}
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	// StartProcess calls Fd even when the subsequent fork/exec fails.
	proc, err = os.StartProcess(spec.Path, spec.Args, &os.ProcAttr{
		Dir: spec.Dir, Env: spec.Env, Files: files,
		Sys: &syscall.SysProcAttr{Setsid: spec.Setsid, Setpgid: !spec.Setsid},
	})
	return proc, true, err
}

func signalNative(proc *os.Process, sig int32) error {
	switch syscall.Signal(sig) {
	case 0, syscall.SIGHUP, syscall.SIGINT, syscall.SIGKILL, syscall.SIGPIPE, syscall.SIGTERM:
		return proc.Signal(syscall.Signal(sig))
	}
	return os.ErrPermission
}

// Only the supervisor calls Wait. Process.Wait observes a cached immutable result.
func (c *child) supervise(ctx context.Context) {
	proc := c.proc
	group := watchGroup(proc)
	defer group.close()
	stopped := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(stopped)
		if !group.kill() && proc.Signal(syscall.Signal(0)) == nil {
			_ = syscall.Kill(-proc.Pid, syscall.SIGKILL)
		}
		_ = proc.Kill()
	})
	state, err := proc.Wait()
	var status Status
	if state != nil {
		status = Status{
			Pid: int64(state.Pid()), Code: int32(state.ExitCode()), Description: state.String(),
			UserTime: int64(state.UserTime()), SystemTime: int64(state.SystemTime()),
		}
		if ws, ok := state.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			status.Signal = int32(ws.Signal())
		}
	}
	c.status, c.fault = status, failure(err)
	// In the common case the next Start can reuse the slot as soon as Wait
	// returns. A surviving group still consumes its slot until cleanup.
	active := group.active()
	if !active {
		c.owner.processes.Add(-1)
	}
	close(c.done)
	if active {
		ticker := time.NewTicker(250 * time.Millisecond)
		defer ticker.Stop()
		for active {
			select {
			case <-ctx.Done():
				active = false
			case <-ticker.C:
				active = group.active()
			}
		}
		c.owner.processes.Add(-1)
	}
	if !stop() {
		<-stopped
	}
}
