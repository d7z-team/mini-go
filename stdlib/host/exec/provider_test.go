//go:build unix

package exechost

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/d7z-team/mini-go/rpc"
)

func testClient(t *testing.T, options Options, limits rpc.Limits) (*ProcessClient, *provider) {
	t.Helper()
	if options.Directory == "" {
		options.Directory = t.TempDir()
	}
	api, err := NewProvider(options)
	if err != nil {
		t.Fatal(err)
	}
	binder, err := rpc.NewLocalBinder(rpc.LocalBinderOptions{Limits: limits}, api)
	if err != nil {
		t.Fatal(err)
	}
	client, err := BindProcessClient(t.Context(), binder, rpc.BindOptions{})
	if err != nil {
		t.Fatal(err)
	}
	p := api.(*provider)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := client.routes.Shutdown(ctx); err != nil {
			t.Error(err)
		}
		if p.processes.Load() != 0 || p.streams.Load() != 0 || p.totalWaits.Load() != 0 {
			t.Errorf("processes=%d streams=%d waits=%d", p.processes.Load(), p.streams.Load(), p.totalWaits.Load())
		}
	})
	return client, p
}

func testPipe(t *testing.T, client *ProcessClient) (*StreamClient, *StreamClient) {
	t.Helper()
	r, w, f, err := client.Pipe(t.Context())
	if err != nil || f.Code != "" {
		t.Fatal(f, err)
	}
	return r, w
}

func prepareChild(t *testing.T, client *ProcessClient) *ChildClient {
	t.Helper()
	child, f, err := client.Prepare(t.Context())
	if err != nil || f.Code != "" {
		t.Fatal(f, err)
	}
	return child
}

func waitChild(ctx context.Context, t *testing.T, child *ChildClient) Status {
	t.Helper()
	for {
		status, f, err := child.Wait(ctx)
		if err == nil && f.Code == "pending" {
			continue
		}
		if err != nil || f.Code != "" {
			t.Fatal(f, err)
		}
		return status
	}
}

func TestFinalAuthorizationAndIsolation(t *testing.T) {
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(path)
	env := []string{"PATH=" + dir, "PATH=.", "MARKER=service"}
	client, p := testClient(t, Options{
		Directory: dir, Programs: []string{path}, Environ: env, MaxProcesses: 1,
		Authorize: func(_ context.Context, r Request) error {
			if slices.Contains(r.Args, "denied") {
				return os.ErrPermission
			}
			return nil
		},
	}, rpc.Limits{})
	env[1] = "PATH="
	ctx := t.Context()
	pipes, _ := testClient(t, Options{Programs: []string{}}, rpc.Limits{})
	testPipe(t, pipes)
	if _, f, err := pipes.LookPath(ctx, path); err != nil || f.Code != "permission" {
		t.Fatalf("pipe-only configuration: %v %v", f, err)
	}
	emptyPath, _ := testClient(t, Options{Programs: []string{path}, Environ: env}, rpc.Limits{})
	if name, f, err := emptyPath.LookPath(ctx, filepath.Base(path)); err != nil || name != "" || f.Code != "not_found" {
		t.Fatalf("explicit empty PATH: %q %v %v", name, f, err)
	}
	name, f, err := client.LookPath(ctx, filepath.Base(path))
	if err != nil || name != filepath.Base(path) || f.Code != "dot" {
		t.Fatalf("LookPath %q %v %v", name, f, err)
	}
	for _, tc := range []struct {
		spec Spec
		code string
	}{
		{Spec{Path: path + ".other"}, "permission"},
		{Spec{Path: path, Dir: ".."}, "permission"},
		{Spec{Path: path, Args: []string{path, "-test.run=^$", "--", "denied"}}, "permission"},
		{Spec{Path: path, Env: []string{"MARKER=a\x00b"}}, "invalid"},
		{Spec{Path: path, Dir: "a\x00b"}, "invalid"},
		{Spec{Path: path, Args: []string{"a\x00b"}}, "invalid"},
		{Spec{Path: path, Setpgid: true, Setsid: true}, "invalid"},
		{Spec{Path: path, NullRead: 1 << 3}, "invalid"},
	} {
		child := prepareChild(t, client)
		if _, fault, err := client.Prepare(ctx); err != nil || fault.Code != "resource_exhausted" {
			t.Fatalf("prepare quota %v %v", fault, err)
		}
		pid, f, err := child.Start(ctx, tc.spec, nil, nil, nil)
		if err != nil || f.Code != tc.code || pid != 0 {
			t.Fatalf("Start(%v) = %d %v %v", tc.spec, pid, f, err)
		}
		if _, f, err := child.Start(ctx, Spec{Path: path}, nil, nil, nil); err != nil || f.Code != "invalid" {
			t.Fatalf("second Start = %v %v", f, err)
		}
		if err := child.Close(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if p.processes.Load() != 0 {
		t.Fatal("failed start retained a process slot")
	}
}

func TestPipeExportRollbackAndBudget(t *testing.T) {
	ctx := t.Context()
	limited, p := testClient(t, Options{MaxStreams: 2}, rpc.Limits{MaxResources: 1})
	if _, _, _, err := limited.Pipe(ctx); err == nil {
		t.Fatal("partial export succeeded")
	}
	if p.streams.Load() != 0 {
		t.Fatalf("partial export leaked %d streams", p.streams.Load())
	}

	client, p := testClient(t, Options{MaxOutputBytes: 3, MaxStreams: 2}, rpc.Limits{})
	r, w := testPipe(t, client)
	if _, _, fault, err := client.Pipe(ctx); err != nil || fault.Code != "resource_exhausted" {
		t.Fatal(fault, err)
	}
	if n, f, err := w.Write(ctx, []byte("abcd")); err != nil || f.Code != "" || n != 4 {
		t.Fatal(n, f, err)
	}
	if data, f, err := r.Read(ctx, 64); err != nil || f.Code != "" || string(data) != "abc" {
		t.Fatal(data, f, err)
	}
	if data, f, err := r.Read(ctx, 64); err != nil || f.Code != "resource_exhausted" || len(data) != 0 {
		t.Fatal(data, f, err)
	}
	if err := errors.Join(r.Close(ctx), w.Close(ctx)); err != nil || p.streams.Load() != 0 {
		t.Fatal(err, p.streams.Load())
	}
}

func TestWaitBudgetPerBinding(t *testing.T) {
	limits := rpc.Limits{MaxPendingCalls: 2}
	client, p := testClient(t, Options{}, limits)
	ctx := t.Context()
	bound, err := p.BindRPC(ctx, rpc.BindRequest{Contract: ProcessContract(), Limits: limits})
	if err != nil {
		t.Fatal(err)
	}
	defer bound.Close()
	// Reserve the first binding's only blocking slot without relying on I/O timing.
	s := bound.(*lease).session
	if !s.beginWait() {
		t.Fatal("first wait refused")
	}
	defer s.endWait()
	if s.beginWait() {
		s.endWait()
		t.Fatal("second wait used the slot reserved for control calls")
	}
	_, w := testPipe(t, client)
	if n, f, err := w.Write(ctx, []byte("x")); n != 1 || f.Code != "" || err != nil {
		t.Fatalf("independent binding: %d %v %v", n, f, err)
	}
}

func TestAbandonedAttachment(t *testing.T) {
	ctx := t.Context()
	client, p := testClient(t, Options{MaxProcesses: 1}, rpc.Limits{})
	r, w := testPipe(t, client)
	child := prepareChild(t, client)
	if f, err := child.Attach(ctx, 3, w); err != nil || f.Code != "" {
		t.Fatal(f, err)
	}
	if err := child.Close(ctx); err != nil || p.processes.Load() != 0 {
		t.Fatal(err, p.processes.Load())
	}
	// No descriptor was inherited. The caller still owns both ends.
	if n, f, err := w.Write(ctx, []byte("x")); err != nil || f.Code != "" || n != 1 {
		t.Fatal(n, f, err)
	}
	if data, f, err := r.Read(ctx, 1); err != nil || f.Code != "" || string(data) != "x" {
		t.Fatal(data, f, err)
	}
}

func TestPrepareTimeoutReturnsSlot(t *testing.T) {
	c, p := testClient(t, Options{PrepareTimeout: time.Millisecond, MaxProcesses: 1}, rpc.Limits{})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	child := prepareChild(t, c)
	for p.processes.Load() != 0 && ctx.Err() == nil {
		time.Sleep(time.Millisecond)
	}
	if f, err := child.Attach(ctx, 3, nil); err != nil || f.Code != "invalid" {
		t.Fatalf("expired child: %v %v", f, err)
	}
}

func TestNativeProcessFixture(t *testing.T) {
	if len(os.Args) != 4 || os.Args[2] != "--" {
		return
	}
	switch os.Args[3] {
	case "wait":
		_, _ = os.Stdout.WriteString("ready")
		_, _ = os.Stdin.Read(make([]byte, 1))
	case "environment":
		_, _ = os.Stdout.WriteString(os.Getenv("MARKER"))
	default:
		t.Fatalf("unknown child mode %s", os.Args[3])
	}
	os.Exit(0)
}

func startFixture(t *testing.T, c *ProcessClient, mode string, env []string) (*ChildClient, *StreamClient, *StreamClient, int64) {
	t.Helper()
	ctx := t.Context()
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	stdin, w := testPipe(t, c)
	r, stdout := testPipe(t, c)
	child := prepareChild(t, c)
	spec := Spec{Path: path, Args: []string{path, "-test.run=^TestNativeProcessFixture$", "--", mode}, Env: env, NullWrite: 1 << 2}
	pid, f, err := child.Start(ctx, spec, stdin, stdout, nil)
	if err != nil || f.Code != "" || pid <= 0 {
		t.Fatal(pid, f, err)
	}
	if err := errors.Join(stdin.Close(ctx), stdout.Close(ctx)); err != nil {
		t.Fatal(err)
	}
	return child, r, w, pid
}

func TestExecutionEnvironmentAndPolicy(t *testing.T) {
	t.Setenv("MARKER", "host")
	ctx := t.Context()
	defaults := []string{"MARKER=old", "MARKER=provider"}
	for _, tc := range []struct {
		defaults []string
		env      []string
		want     string
	}{
		{nil, nil, ""},
		{defaults, nil, "provider"},
		{defaults, []string{}, ""},
		{defaults, []string{"MARKER=\xff"}, "\xff"},
		{defaults, []string{"PWD=custom", "MARKER=caller"}, "caller"},
	} {
		wantEnv := tc.env
		if wantEnv == nil && tc.defaults != nil {
			wantEnv = []string{"MARKER=provider"}
		}
		c, _ := testClient(t, Options{Environ: tc.defaults, Authorize: func(_ context.Context, r Request) error {
			if r.Env == nil || !slices.Equal(r.Env, wantEnv) || !filepath.IsAbs(r.Dir) || !r.Streams[1] || r.ExtraFiles != 0 {
				return os.ErrPermission
			}
			// A policy gets a snapshot, not the argument vectors passed to the OS.
			r.Args[3] = "changed"
			clear(r.Env)
			return nil
		}}, rpc.Limits{})
		child, r, _, _ := startFixture(t, c, "environment", tc.env)
		var got []byte
		for {
			data, f, err := r.Read(ctx, 1024)
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, data...)
			if f.Code == "eof" {
				break
			}
			if f.Code != "" && f.Code != "pending" {
				t.Fatal(f)
			}
		}
		if string(got) != tc.want {
			t.Fatalf("environment %v: got %q, want %q", tc.env, got, tc.want)
		}
		if status := waitChild(ctx, t, child); status.Code != 0 {
			t.Fatal(status)
		}
	}
}

func TestChildTimeoutAndRelease(t *testing.T) {
	for _, release := range []bool{false, true} {
		timeout := 100 * time.Millisecond
		if release {
			timeout = time.Minute
		}
		c, _ := testClient(t, Options{Timeout: timeout}, rpc.Limits{})
		child, _, _, pid := startFixture(t, c, "wait", nil)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		if release {
			// Client.Close drains the binding. Existing resources remain usable.
			if err := c.Close(); err != nil {
				t.Fatal(err)
			}
			if f, err := child.Release(ctx); err != nil || f.Code != "" {
				t.Fatal(f, err)
			}
			if err := child.Close(ctx); err != nil {
				t.Fatal(err)
			}
			if err := syscall.Kill(int(pid), 0); err != nil {
				t.Fatalf("Release killed the child: %v", err)
			}
		} else if status := waitChild(ctx, t, child); status.Signal != int32(syscall.SIGKILL) || status.Code != -1 {
			t.Fatal(status)
		}
		if err := c.routes.Shutdown(ctx); err != nil {
			t.Fatal(err)
		}
		cancel()
		if err := syscall.Kill(int(pid), 0); !errors.Is(err, syscall.ESRCH) {
			t.Fatalf("pid %d after shutdown = %v", pid, err)
		}
	}
}

// Overlap blocked I/O and Wait with different terminal events.
// The barriers avoid relying on process startup or scheduler timing.
func TestProcessShutdownInterleavings(t *testing.T) {
	for _, event := range []string{"interrupt-and-kill", "close", "shutdown"} {
		t.Run(event, func(t *testing.T) {
			c, p := testClient(t, Options{}, rpc.Limits{MaxPendingCalls: 4})
			child, r, w, pid := startFixture(t, c, "wait", nil)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			_, blocked := testPipe(t, c)
			for {
				data, f, err := r.Read(ctx, 32)
				if err == nil && f.Code == "pending" {
					continue
				}
				if err != nil || !bytes.Equal(data, []byte("ready")) {
					t.Fatal(data, f, err)
				}
				break
			}
			var wg sync.WaitGroup
			wg.Go(func() {
				for {
					if _, f, err := r.Read(ctx, 8); err != nil || f.Code != "pending" {
						return
					}
				}
			})
			wg.Go(func() {
				block := make([]byte, 64<<10)
				for {
					if _, f, err := blocked.Write(ctx, block); err != nil || f.Code != "" && f.Code != "pending" {
						return
					}
				}
			})
			wg.Go(func() {
				for {
					if _, f, err := child.Wait(ctx); err != nil || f.Code != "pending" {
						return
					}
				}
			})
			for p.totalWaits.Load() < 3 && ctx.Err() == nil {
				time.Sleep(time.Millisecond)
			}
			if ctx.Err() != nil {
				t.Fatal("I/O barrier", ctx.Err())
			}
			switch event {
			case "interrupt-and-kill":
				if f, err := child.Signal(ctx, 0); err != nil || f.Code != "" {
					t.Fatal("control admission", f, err)
				}
				wg.Go(func() { _ = r.Interrupt(ctx) })
				wg.Go(func() { _, _ = child.Signal(ctx, int32(syscall.SIGKILL)) })
			case "close":
				wg.Go(func() { _ = w.Close(ctx) })
				wg.Go(func() { _ = child.Close(ctx) })
			}
			if err := c.routes.Shutdown(ctx); err != nil {
				t.Fatal(err)
			}
			wg.Wait()
			if err := syscall.Kill(int(pid), 0); !errors.Is(err, syscall.ESRCH) {
				t.Fatalf("pid %d after shutdown = %v", pid, err)
			}
		})
	}
}
