//go:build unix

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/d7z-team/mini-go/rpc"
	"github.com/d7z-team/mini-go/rpc/gateway"
	exechost "github.com/d7z-team/mini-go/stdlib/host/exec"
)

// TestExecFixture runs only in the explicitly selected child test binary.
func TestExecFixture(t *testing.T) {
	if len(os.Args) != 4 || os.Args[2] != "--" {
		return
	}
	switch os.Args[3] {
	case "emit":
		_, _ = os.Stdout.Write([]byte{'A', 0, 255})
		_, _ = os.Stderr.WriteString("B")
		_, _ = os.Stdout.WriteString("C")
	case "fail":
		_, _ = os.Stdout.WriteString("partial")
		_, _ = os.Stderr.WriteString(strings.Repeat("x", 70000))
		os.Exit(7)
	case "copy":
		_, _ = io.Copy(os.Stdout, os.Stdin)
	case "null":
		_, readErr := os.Stdout.Read(make([]byte, 1))
		_, writeErr := os.Stdin.Write([]byte("x"))
		_, _ = fmt.Fprintln(os.Stderr, errors.Is(readErr, syscall.EBADF), errors.Is(writeErr, syscall.EBADF))
	case "env":
		_, _ = os.Stdout.WriteString(os.Getenv("EXEC_MARKER") + "\n" + os.Getenv("PWD"))
	case "hold":
		time.Sleep(10 * time.Second)
	case "extra":
		_, _ = io.Copy(os.Stdout, os.NewFile(3, "input"))
	default:
		t.Fatalf("unknown helper %s", os.Args[3])
	}
	os.Exit(0)
}

func TestExecRouting(t *testing.T) {
	const dir = "testdata/process"
	helper, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("EXEC_MARKER", "cli-only")
	t.Setenv("PATH", filepath.Dir(helper))
	provider, err := exechost.NewProvider(exechost.Options{
		Directory: dir, Programs: []string{helper}, Environ: []string{"EXEC_MARKER=remote"},
	})
	if err != nil {
		t.Fatal(err)
	}
	binder, err := rpc.NewLocalBinder(rpc.LocalBinderOptions{}, provider)
	if err != nil {
		t.Fatal(err)
	}
	server, err := gateway.NewServer(binder, gateway.ServerOptions{})
	if err != nil {
		t.Fatal(err)
	}
	httpServer := httptest.NewServer(server)
	defer httpServer.Close()
	defer func() { _ = server.Shutdown(context.Background()) }()
	address := "ws" + strings.TrimPrefix(httpServer.URL, "http") + "/rpc"
	t.Setenv("HELPER_NAME", filepath.Base(helper))
	environment := testCommandEnvironment(t, dir)
	local := "cli-only\n" + environment.workingDir
	for _, test := range []struct {
		args []string
		want string
	}{
		{nil, local},
		{[]string{"-rpc", address}, local},
		{[]string{"-rpc", address, "-exec-remote"}, "remote\n"},
	} {
		var out bytes.Buffer
		err := runProgram(environment, append(test.args, "main.mgo"), &out, &out)
		if err != nil || out.String() != test.want {
			t.Fatalf("%v: got %q, %v", test.args, out.String(), err)
		}
	}
	t.Run("test", func(t *testing.T) {
		t.Setenv("MINIGO_EXEC_HELPER", helper)
		var out bytes.Buffer
		if err := runCLI([]string{"-C", dir, "test", "."}, &out, &out); err != nil || !strings.Contains(out.String(), "ok\t") {
			t.Fatalf("test: %v\n%s", err, out.String())
		}
	})
	t.Run("disconnect", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		endpoint, err := gateway.Dial(ctx, address, gateway.DialOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer endpoint.Close()
		client, err := exechost.BindProcessClient(ctx, endpoint, rpc.BindOptions{})
		if err != nil {
			t.Fatal(err)
		}
		child, f, err := client.Prepare(ctx)
		if err != nil || f.Code != "" {
			t.Fatal(f, err)
		}
		pid, f, err := child.Start(ctx, exechost.Spec{
			Path: helper, Args: []string{helper, "-test.run=^TestExecFixture$", "--", "hold"}, NullRead: 1, NullWrite: 6,
		}, nil, nil, nil)
		if err != nil || f.Code != "" || pid <= 0 {
			t.Fatal(pid, f, err)
		}
		// Drop the transport without releasing any of the remote resources.
		if err := endpoint.Shutdown(ctx); err != nil {
			t.Fatal(err)
		}
		for {
			err := syscall.Kill(int(pid), 0)
			if errors.Is(err, syscall.ESRCH) {
				break
			}
			if err != nil || ctx.Err() != nil {
				t.Fatalf("remote child %d after disconnect: %v %v", pid, err, ctx.Err())
			}
			time.Sleep(time.Millisecond)
		}
	})
}

func TestExecAgainstGo(t *testing.T) {
	dir := t.TempDir()
	helper, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("MINIGO_EXEC_HELPER", helper)
	t.Setenv("EXEC_MARKER", "inherited")
	if err := os.Symlink(helper, filepath.Join(dir, "helper")); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile("testdata/exec.mgo")
	if err != nil {
		t.Fatal(err)
	}
	writeCommandFile(t, dir, "main.go", string(data))
	writeCommandFile(t, dir, "main.mgo", string(data))
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	oracle := filepath.Join(dir, "reference")
	build := exec.CommandContext(ctx, "go", "build", "-o", oracle, "main.go")
	build.Dir = dir
	build.Env = append(os.Environ(), "GOWORK=off", "GOTOOLCHAIN=go1.27.5")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build Go reference: %v\n%s", err, out)
	}
	reference := exec.CommandContext(ctx, oracle)
	reference.Dir = dir
	expected, err := reference.CombinedOutput()
	if err != nil {
		t.Fatalf("Go reference: %v\n%s", err, expected)
	}
	var actual bytes.Buffer
	environment := testCommandEnvironment(t, dir)
	environment.ctx = ctx
	if err := runProgram(environment, []string{"main.mgo"}, &actual, &actual); err != nil {
		t.Fatalf("run: %v\n%s\nwant:\n%s", err, actual.String(), expected)
	}
	if !bytes.Equal(actual.Bytes(), expected) {
		t.Fatalf("got:\n%swant:\n%s", actual.String(), expected)
	}
}
