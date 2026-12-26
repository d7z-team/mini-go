package main

import (
	"strings"
	"testing"

	"github.com/d7z-team/mini-go/compiler/workspace"
	"github.com/d7z-team/mini-go/tooling/dap"
)

func TestDAPLaunchReportsMissingImportedMember(t *testing.T) {
	directory := t.TempDir()
	writeCommandFile(t, directory, "lib/lib.mgo", "package lib\n")
	writeCommandFile(t, directory, "main.mgo", "package main\nimport \"example.com/dap/lib\"\nfunc main() { lib.Missing() }\n")
	target, err := launchDAPTarget(t.Context(), testCommandEnvironment(t, directory), dap.LaunchConfig{Module: "example.com/dap"})
	if target.Cleanup != nil {
		defer target.Cleanup()
	}
	if err == nil || !strings.Contains(err.Error(), "main.mgo:3:") || !strings.Contains(err.Error(), "semantic.import.member.missing") || target.Program != nil {
		t.Fatalf("program loaded=%v, launch error=%v", target.Program != nil, err)
	}
}

func TestDAPLaunchesNamedSourceFile(t *testing.T) {
	directory := t.TempDir()
	writeCommandFile(t, directory, "main.mgo", "package main\nimport \"helper\"\nfunc main() { helper.Run() }\n")
	writeCommandFile(t, directory, "lib=local/lib.mgo", "package helper\nimport \"dep\"\nfunc Run() { dep.Run() }\n")
	writeCommandFile(t, directory, "dep/dep.mgo", "package dep\nfunc Run() {}\n")
	cfg := dap.LaunchConfig{Root: "main.mgo", Sources: []workspace.DirectorySource{
		{Module: "helper", Directory: "lib=local"},
		{Module: "dep", Directory: "dep"},
	}}
	target, err := launchDAPTarget(t.Context(), testCommandEnvironment(t, directory), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if target.Cleanup == nil {
		t.Fatal("target has no cleanup")
	}
	defer func() {
		if err := target.Cleanup(); err != nil {
			t.Error(err)
		}
	}()
	if _, ok := target.Locations.File(workspace.CommandLinePackage, "main.mgo"); !ok || target.Program == nil || target.RootPath != directory {
		t.Fatalf("target = %#v", target)
	}
	if cfg.Sources[1].Directory != "dep" {
		t.Fatalf("launch mutated source mappings: %+v", cfg.Sources)
	}
}

func TestLaunchDAPTargetCapturesConsoleOutput(t *testing.T) {
	directory := t.TempDir()
	writeCommandFile(t, directory, "main.mgo", "package main\nfunc main() { println(\"debug\") }\n")
	target, err := launchDAPTarget(t.Context(), testCommandEnvironment(t, directory), dap.LaunchConfig{})
	if err != nil {
		t.Fatal(err)
	}
	defer target.Cleanup()
	if _, err := target.Program.RunWithOptions(target.Options); err != nil {
		t.Fatal(err)
	}
	chunks := target.Output.Drain()
	if len(chunks) != 1 || chunks[0].Category != "stdout" || string(chunks[0].Data) != "debug\n" {
		t.Fatalf("output=%v", chunks)
	}
}
