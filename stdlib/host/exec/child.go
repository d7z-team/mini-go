package exechost

import (
	"context"
	"os"
	"sync"
	"time"

	"github.com/d7z-team/mini-go/stdlib/host/streamio"
)

type child struct {
	owner       *session
	mu          sync.Mutex
	preparation *time.Timer
	files       []*stream
	proc        *os.Process
	cancel      context.CancelFunc
	released    bool
	done        chan struct{}
	status      Status
	fault       Fault
}

func (s *session) Prepare(ctx context.Context) (ChildHandler, Fault, error) {
	if err := ctx.Err(); err != nil {
		return nil, Fault{}, err
	}
	if !reserve(&s.processes, 1, s.options.MaxProcesses) {
		return nil, exhausted, nil
	}
	c := &child{owner: s, files: make([]*stream, 3), done: make(chan struct{})}
	c.mu.Lock()
	c.preparation = time.AfterFunc(s.options.PrepareTimeout, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.preparation != nil {
			c.abandon()
		}
	})
	c.mu.Unlock()
	return c, Fault{}, nil
}

func (c *child) Attach(_ context.Context, index int32, handler StreamHandler) (Fault, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.preparation == nil || int(index) != len(c.files) {
		return failure(os.ErrInvalid), nil
	}
	if len(c.files)-3 >= c.owner.options.MaxExtraFiles {
		return exhausted, nil
	}
	file, err := c.retainStream(int(index), handler)
	if err != nil {
		return failure(err), nil
	}
	c.files = append(c.files, file)
	return Fault{}, nil
}

func (c *child) releaseFiles(inherited bool) {
	for _, file := range c.files {
		if file != nil {
			file.releaseRef(inherited)
		}
	}
	c.files = nil
}

func (c *child) abandon() {
	c.preparation.Stop()
	c.preparation = nil
	c.releaseFiles(false)
	c.owner.processes.Add(-1)
}

func (c *child) Start(ctx context.Context, spec Spec, stdin, stdout, stderr StreamHandler) (int64, Fault, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.preparation == nil {
		return 0, failure(os.ErrInvalid), nil
	}
	c.preparation.Stop()
	c.preparation = nil
	inherited := false
	defer func() {
		c.releaseFiles(inherited)
		if c.proc == nil {
			c.owner.processes.Add(-1)
		}
	}()
	// Reserve room for either a PID or the largest bounded fault before fork.
	if _, err := streamio.Capacity(ctx, false, reserveFault); err != nil {
		return 0, Fault{}, err
	}
	request := Request{Spec: spec, ExtraFiles: len(c.files) - 3}
	for i, handler := range [3]StreamHandler{stdin, stdout, stderr} {
		if handler == nil {
			continue
		}
		if (spec.NullRead|spec.NullWrite)&(1<<i) != 0 {
			return 0, failure(os.ErrInvalid), nil
		}
		endpoint, err := c.retainStream(i, handler)
		if err != nil {
			return 0, failure(err), nil
		}
		c.files[i] = endpoint
		request.Streams[i] = true
	}
	if err := c.owner.authorize(ctx, &request); err != nil {
		return 0, failure(err), nil
	}
	proc, inherited, err := startNative(ctx, request.Spec, c.files)
	if err != nil {
		if ctx.Err() != nil {
			return 0, Fault{}, ctx.Err()
		}
		return 0, failure(err), nil
	}
	c.proc = proc
	lifetime, cancel := context.WithTimeout(c.owner.ctx, c.owner.options.Timeout)
	c.cancel = cancel
	c.owner.jobs.Go(func() {
		defer cancel()
		c.supervise(lifetime)
	})
	if err := ctx.Err(); err != nil {
		cancel()
		return 0, Fault{}, err
	}
	return int64(proc.Pid), Fault{}, nil
}

func (c *child) Wait(ctx context.Context) (Status, Fault, error) {
	c.mu.Lock()
	valid := c.proc != nil && !c.released
	c.mu.Unlock()
	if !valid {
		return Status{}, failure(os.ErrInvalid), nil
	}
	select {
	case <-c.done:
		return c.status, c.fault, nil
	default:
	}
	if !c.owner.beginWait() {
		return Status{}, exhausted, nil
	}
	defer c.owner.endWait()
	select {
	case <-c.done:
		return c.status, c.fault, nil
	case <-ctx.Done():
		return Status{}, Fault{}, ctx.Err()
	case <-time.After(waitSlice):
		return Status{}, pending, nil
	}
}

func (c *child) Signal(_ context.Context, sig int32) (Fault, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.proc == nil || c.released {
		return failure(os.ErrProcessDone), nil
	}
	return failure(signalNative(c.proc, sig)), nil
}

func (c *child) Release(context.Context) (Fault, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.proc == nil {
		return failure(os.ErrInvalid), nil
	}
	c.released = true
	return Fault{}, nil
}

func (c *child) Close(context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.preparation != nil {
		c.abandon()
	} else if c.proc != nil && !c.released {
		select {
		case <-c.done:
		default:
			c.cancel()
			<-c.done
		}
	}
	return nil
}
