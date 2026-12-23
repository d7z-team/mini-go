package main

import (
	"context"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/d7z-team/mini-go/rpc"
	"github.com/d7z-team/mini-go/rpc/gateway"
)

func testCommandGateway(t *testing.T, provider rpc.Provider) string {
	t.Helper()
	binder, err := rpc.NewLocalBinder(rpc.LocalBinderOptions{}, provider)
	if err != nil {
		t.Fatal(err)
	}
	server, err := gateway.NewServer(binder, gateway.ServerOptions{})
	if err != nil {
		t.Fatal(err)
	}
	httpServer := httptest.NewServer(server)
	t.Cleanup(func() {
		if err := server.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
		httpServer.Close()
	})
	return "ws" + strings.TrimPrefix(httpServer.URL, "http") + "/rpc"
}

func runCLI(args []string, stdout, stderr io.Writer) error {
	return runCLIContext(context.Background(), args, stdout, stderr)
}

func writeCommandFile(t *testing.T, root, name, text string) {
	t.Helper()
	filename := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(filename), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filename, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func testCommandEnvironment(t *testing.T, directory string) commandEnvironment {
	t.Helper()
	environment, err := newCommandEnvironment(directory)
	if err != nil {
		t.Fatal(err)
	}
	environment.tempDir = t.TempDir()
	return environment
}
