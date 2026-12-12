package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"
)

func TestCommandRequiresValidSubcommandInputs(t *testing.T) {
	tests := []struct {
		args []string
		want string
	}{
		{nil, "check|build|run|test"},
		{[]string{"unknown"}, "unknown command"},
		{[]string{"test", "-module", "example", "-run", "["}, "invalid -run expression"},
		{[]string{"test", "-module", "example", "-skip", "["}, "invalid -skip expression"},
		{[]string{"test", "-module", "example", "-count", "0"}, "-count must be at least 1"},
	}
	for _, test := range tests {
		var stdout, stderr bytes.Buffer
		err := runCLI(test.args, &stdout, &stderr)
		if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Fatalf("runCLI(%q) error = %v, want substring %q", test.args, err, test.want)
		}
		if stdout.Len() != 0 {
			t.Fatalf("runCLI(%q) wrote stdout %q", test.args, stdout.String())
		}
	}
}

func TestCommandsCanceledAfterSourceDiscovery(t *testing.T) {
	dir := t.TempDir()
	writeCommandFile(t, dir, "value.mgo", "package example\n")
	writeCommandFile(t, dir, "value_test.mgo", "package example\nimport \"testing\"\nfunc TestValue(t *testing.T) {}\n")
	writeCommandFile(t, dir, "child/value.mgo", "package child\n")
	for _, args := range [][]string{{"check"}, {"test"}, {"test", "./child"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			env := testCommandEnvironment(t, dir)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			env.ctx = ctx
			// Cache settings are read after loading the workspace, before compilation.
			env.getenv = func(string) string {
				cancel()
				return ""
			}
			var stdout, stderr bytes.Buffer
			var err error
			if args[0] == "check" {
				err = runCheck(env, args[1:], &stderr)
			} else {
				err = runTestsContext(env, args[1:], &stdout, &stderr)
			}
			if !errors.Is(err, context.Canceled) || stdout.Len() != 0 || stderr.Len() != 0 {
				t.Fatalf("after cancellation: err=%v stdout=%q stderr=%q", err, stdout.String(), stderr.String())
			}
		})
	}
}

func TestPackageTestDiagnosticsIncludeSourcePosition(t *testing.T) {
	dir := t.TempDir()
	writeCommandFile(t, dir, "value.mgo", "package example\n")
	writeCommandFile(t, dir, "value_test.mgo", "package example\nimport \"testing\"\nfunc TestValue(t *testing.T) { missing() }\n")
	var stderr bytes.Buffer
	err := runCLI([]string{"-C", dir, "test", "."}, io.Discard, &stderr)
	if err == nil || !strings.Contains(stderr.String(), "value_test.mgo:3:") {
		t.Fatalf("test compilation: err=%v stderr=%q", err, stderr.String())
	}
}

func TestPackageTestSelection(t *testing.T) {
	dir := t.TempDir()
	writeCommandFile(t, dir, "value.mgo", "package example\n")
	writeCommandFile(t, dir, "empty/value.mgo", "package empty\n")
	writeCommandFile(t, dir, "value_test.mgo", `package example
import "testing"
func TestAlpha(t *testing.T) { t.Fatal("must be filtered") }
func TestBeta(t *testing.T) {}
`)
	t.Setenv(envCacheRoot, t.TempDir())
	for _, tc := range []struct {
		name     string
		args     []string
		output   string
		wantFail bool
	}{
		{"repeat selected", []string{"-run", "^TestBeta$", "-count", "2", "."}, "ok\texample\nok\texample\n", false},
		{"recursive", []string{"-run", "^TestBeta$", "./..."}, "?\texample/empty\t[no test files]\nok\texample\n", false},
		{"changed test", []string{"-run", "^TestBeta$", "-changed-file", "value_test.mgo", "./..."}, "ok\texample\n", false},
		{"skip selected", []string{"-run", "^TestAlpha$", "-skip", "Alpha", "."}, "ok\texample\n", false},
		{"unfiltered", []string{"."}, "FAIL\texample", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			err := runCLI(append([]string{"-C", dir, "test", "-module", "example"}, tc.args...), &stdout, &stderr)
			if tc.wantFail {
				if err == nil || !strings.Contains(stderr.String(), tc.output) {
					t.Fatalf("test error=%v stderr=%q", err, stderr.String())
				}
			} else if err != nil || stdout.String() != tc.output {
				t.Fatalf("test error=%v stdout=%q stderr=%q", err, stdout.String(), stderr.String())
			}
		})
	}
}

func TestCheckAndRunWorkspace(t *testing.T) {
	dir := t.TempDir()
	commandDir := filepath.Join(dir, "cmd", "hello")
	writeCommandFile(t, commandDir, "main.mgo", "package main\nfunc main() {}\n")
	writeCommandFile(t, commandDir, "child/value.mgo", "package child\nfunc Value() int { return 1 }\n")
	var stdout, stderr bytes.Buffer
	t.Setenv(envCacheRoot, t.TempDir())
	if err := runCLI([]string{"-C", commandDir, "check", "./..."}, &stdout, &stderr); err != nil {
		t.Fatalf("check failed: %v; stderr=%s", err, stderr.String())
	}
	if stdout.Len() != 0 {
		t.Fatalf("successful check wrote %q", stdout.String())
	}
	stdout.Reset()
	stderr.Reset()
	if err := runCLI([]string{"-C", commandDir, "run"}, &stdout, &stderr); err != nil {
		t.Fatalf("run failed: %v; stderr=%s", err, stderr.String())
	}
	if stdout.Len() != 0 {
		t.Fatalf("run output = %q", stdout.String())
	}
}
