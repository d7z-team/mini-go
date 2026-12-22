package exechost

import (
	"context"
	"errors"
	"os"
	"sync"
	"time"

	"github.com/d7z-team/mini-go/stdlib/host/streamio"
)

type stream struct {
	owner       *session
	file        *os.File
	reader      bool
	remaining   int64
	mu          sync.Mutex
	refs        int
	busy        bool
	inherited   bool
	closed      bool
	interrupted bool
}

func (s *session) Pipe(ctx context.Context) (StreamHandler, StreamHandler, Fault, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, Fault{}, err
	}
	if !reserve(&s.streams, 2, s.options.MaxStreams) {
		return nil, nil, exhausted, nil
	}
	r, w, err := os.Pipe()
	if err != nil {
		s.streams.Add(-2)
		return nil, nil, failure(err), nil
	}
	return &stream{owner: s, file: r, reader: true, refs: 1, remaining: s.options.MaxOutputBytes},
		&stream{owner: s, file: w, refs: 1}, Fault{}, nil
}

// Hold a child reference through StartProcess, even if the caller closes
// the original ExtraFiles handle between Attach and Start.
func (c *child) retainStream(index int, handler StreamHandler) (*stream, error) {
	if handler == nil {
		return nil, nil
	}
	s, ok := handler.(*stream)
	if !ok || s == nil || s.owner != c.owner {
		return nil, os.ErrPermission
	}
	if index < 3 && s.reader != (index == 0) {
		return nil, os.ErrInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.interrupted {
		return nil, os.ErrClosed
	}
	if s.busy {
		return nil, os.ErrInvalid
	}
	s.refs++
	return s, nil
}

func (s *stream) releaseRef(inherited bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Only StartProcess calls Fd, which switches the endpoint into blocking
	// mode. Abandoning a prepared child leaves the parent's I/O usable.
	s.inherited = s.inherited || inherited
	s.refs--
	if s.refs == 0 {
		_ = s.file.Close()
		s.owner.streams.Add(-1)
	}
}

func (s *stream) Close(context.Context) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.mu.Unlock()
	s.releaseRef(false)
	return nil
}

func (s *stream) Interrupt(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.interrupted = true
	if s.busy {
		return s.file.SetDeadline(time.Now())
	}
	return nil
}

func (s *stream) begin(ctx context.Context, read bool) Fault {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.interrupted {
		return failure(os.ErrClosed)
	}
	if s.reader != read || s.refs > 1 || s.inherited || s.busy {
		return failure(os.ErrInvalid)
	}
	if !s.owner.beginWait() {
		return exhausted
	}
	deadline := time.Now().Add(waitSlice)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	if err := s.file.SetDeadline(deadline); err != nil {
		s.owner.endWait()
		return failure(err)
	}
	s.busy = true
	return Fault{}
}

func (s *stream) finish() {
	s.mu.Lock()
	s.busy = false
	s.mu.Unlock()
	s.owner.endWait()
}

func (s *stream) Read(ctx context.Context, size int64) ([]byte, Fault, error) {
	limit, err := streamio.Capacity(ctx, true, reserveFault)
	if err != nil {
		return nil, Fault{}, err
	}
	if size < 0 {
		return nil, failure(os.ErrInvalid), nil
	}
	if fault := s.begin(ctx, true); fault.Code != "" {
		return nil, fault, nil
	}
	defer s.finish()
	// Probe one byte at the boundary to distinguish an exact fit from overflow.
	data := make([]byte, min(size, int64(limit), max(s.remaining, 1)))
	n, err := s.file.Read(data)
	if int64(n) > s.remaining {
		_ = s.Close(ctx)
		return nil, exhausted, nil
	}
	s.remaining -= int64(n)
	if errors.Is(err, os.ErrDeadlineExceeded) {
		if n == 0 {
			return nil, pending, nil
		}
		err = nil
	}
	return data[:n], failure(err), nil
}

func (s *stream) Write(ctx context.Context, data []byte) (int64, Fault, error) {
	if _, err := streamio.Capacity(ctx, false, reserveFault); err != nil {
		return 0, Fault{}, err
	}
	if len(data) > streamio.Chunk {
		return 0, exhausted, nil
	}
	if fault := s.begin(ctx, false); fault.Code != "" {
		return 0, fault, nil
	}
	defer s.finish()
	n, err := s.file.Write(data)
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return int64(n), pending, nil
	}
	if errors.Is(err, errBrokenPipe) {
		return int64(n), Fault{Code: "broken_pipe"}, nil
	}
	return int64(n), failure(err), nil
}
