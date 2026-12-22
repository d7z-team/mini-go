// Package exechost provides opt-in native child processes for Mini-Go.
// Programs run with the provider's OS privileges. Use a separate, confined
// provider for untrusted workloads.
package exechost

import (
	"cmp"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/d7z-team/mini-go/rpc"
	"github.com/d7z-team/mini-go/stdlib/host/streamio"
)

// Options fixes the execution policy and shared budgets of one provider.
// Zero limits select bounded defaults.
type Options struct {
	// Programs optionally restricts execution to the listed absolute paths
	// and working directories under Directory. Nil permits any program and
	// working directory. An empty list permits no programs.
	Programs []string
	// Directory is the base for relative paths. It defaults to the current directory.
	Directory string
	// Environ supplies the default environment and PATH. Nil means empty.
	// An explicit child environment replaces these entries.
	Environ []string
	// Authorize can reject a resolved invocation, including arguments and environment.
	Authorize      func(context.Context, Request) error
	MaxProcesses   int
	MaxStreams     int
	MaxExtraFiles  int
	MaxOutputBytes int64         // Cumulative limit per pipe reader.
	PrepareTimeout time.Duration // Time from Prepare to Start.
	Timeout        time.Duration // Lifetime after Start, including released children.
}

// Request describes the resolved invocation before process creation.
// Streams marks the attached standard pipes. Other slots are closed or null.
type Request struct {
	Spec
	Streams    [3]bool
	ExtraFiles int
}

type provider struct {
	options    Options
	programs   map[string]os.FileInfo
	searchPath []string // nil uses Programs in order, empty means PATH is explicitly empty
	processes  atomic.Int64
	streams    atomic.Int64
	totalWaits atomic.Int64
}

// NewProvider registers no global state. Each binding owns its children,
// including processes released by the caller before they exit.
func NewProvider(options Options) (rpc.Provider, error) {
	if !NativeSupported {
		return nil, errors.ErrUnsupported
	}
	if options.MaxProcesses < 0 || options.MaxStreams < 0 || options.MaxExtraFiles < 0 ||
		options.MaxOutputBytes < 0 || options.PrepareTimeout < 0 || options.Timeout < 0 {
		return nil, errors.New("invalid process limits")
	}
	options.MaxProcesses = cmp.Or(options.MaxProcesses, 16)
	options.MaxStreams = cmp.Or(options.MaxStreams, 128)
	options.MaxExtraFiles = cmp.Or(options.MaxExtraFiles, 16)
	options.MaxOutputBytes = cmp.Or(options.MaxOutputBytes, 64<<20)
	options.PrepareTimeout = cmp.Or(options.PrepareTimeout, 10*time.Second)
	options.Timeout = cmp.Or(options.Timeout, 5*time.Minute)

	p := &provider{options: options}
	if err := p.initPolicy(); err != nil {
		return nil, err
	}
	return p, nil
}

func (p *provider) RPCContract() rpc.Contract { return ProcessContract() }
func (p *provider) RPCProviderID() string     { return "std.process.v1::Process" }

// A pending reply releases the RPC borrow and worker between waits.
const (
	waitSlice          = 100 * time.Millisecond
	maxConcurrentWaits = 64
)

var (
	maxStreamFault = Fault{Code: "resource_exhausted", Message: strings.Repeat("x", streamio.DiagnosticBytes)}
	pending        = Fault{Code: "pending"}
	exhausted      = Fault{Code: "resource_exhausted", Message: "process service limit exceeded"}
)

func reserve(counter *atomic.Int64, n, limit int) bool {
	for used := counter.Load(); used <= int64(limit-n); used = counter.Load() {
		if counter.CompareAndSwap(used, used+int64(n)) {
			return true
		}
	}
	return false
}

type session struct {
	*provider
	ctx      context.Context
	cancel   context.CancelFunc
	jobs     sync.WaitGroup
	maxWaits int
	waits    atomic.Int64
}

func (s *session) beginWait() bool {
	if !reserve(&s.waits, 1, s.maxWaits) {
		return false
	}
	if !reserve(&s.totalWaits, 1, maxConcurrentWaits) {
		s.waits.Add(-1)
		return false
	}
	return true
}

func (s *session) endWait() {
	s.totalWaits.Add(-1)
	s.waits.Add(-1)
}

type lease struct {
	rpc.ProviderLease
	rpc.DeliveryPolicy
	rpc.EncodedProviderLease
	session *session
}

func (p *provider) BindRPC(ctx context.Context, request rpc.BindRequest) (rpc.ProviderLease, error) {
	// Leave room for Signal and Interrupt even on small route sets. A single
	// worker is shared by yielding pending reads, writes and waits.
	limit := rpc.NormalizeLimits(request.Limits).MaxPendingCalls
	s := &session{provider: p, maxWaits: max(1, limit-1)}
	service, err := NewProcessProvider(s)
	if err != nil {
		return nil, err
	}
	bound, err := service.BindRPC(ctx, request)
	if err != nil {
		return nil, err
	}
	s.ctx, s.cancel = context.WithCancel(context.Background())
	return &lease{bound, bound.(rpc.DeliveryPolicy), bound.(rpc.EncodedProviderLease), s}, nil
}

func (l *lease) Close() error {
	l.session.cancel()
	l.session.jobs.Wait()
	return l.ProviderLease.Close()
}

func reserveFault(w *rpc.ValueEncoder) error {
	return WriteFault(w, maxStreamFault)
}

func failure(err error) Fault {
	code := "io"
	switch {
	case err == nil:
		return Fault{}
	case errors.Is(err, os.ErrProcessDone):
		code = "done"
	case errors.Is(err, os.ErrClosed):
		code = "closed"
	case errors.Is(err, os.ErrInvalid):
		code = "invalid"
	case errors.Is(err, os.ErrPermission):
		code = "permission"
	case errors.Is(err, os.ErrNotExist):
		code = "not_exist"
	case errors.Is(err, errors.ErrUnsupported):
		code = "unsupported"
	case errors.Is(err, io.EOF):
		code = "eof"
	}
	return Fault{Code: code, Message: streamio.Diagnostic(err.Error())}
}
