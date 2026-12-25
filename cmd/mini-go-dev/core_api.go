package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"runtime"
	"slices"

	"github.com/d7z-team/mini-go/compiler/analysis"
	"github.com/d7z-team/mini-go/compiler/workspace"
	"github.com/d7z-team/mini-go/stdlib"
)

const (
	baselinePath = "cmd/mini-go-dev/testdata/" + goVersion + ".json.gz"
	schema       = "mini-go-core-api"
	version      = 1
	goVersion    = "go1.27.5"
)

type snapshot struct {
	Schema    string       `json:"schema"`
	Version   int          `json:"version"`
	GoVersion string       `json:"go_version"`
	Packages  []apiPackage `json:"packages"`
}

type apiPackage struct {
	Path         string           `json:"path"`
	Complete     bool             `json:"complete"`
	Declarations []apiDeclaration `json:"declarations"`
}

type (
	apiDeclaration = analysis.PublicDeclaration
	apiField       = analysis.PublicField
)

type difference struct {
	Package string `json:"package"`
	Name    string `json:"name"`
	Kind    string `json:"kind"`
	Code    string `json:"code"`
	Want    string `json:"want,omitempty"`
	Got     string `json:"got,omitempty"`
}

// These packages select individual Go files or depend on the guest VM or host.
var partialPackages = map[string]bool{
	"crypto/rand": true, "net": true, "net/textproto": true, "os": true,
	"reflect": true, "syscall": true, "testing": true, "testing/iotest": true, "unsafe": true,
}

var runnerDeclarations = map[string]bool{
	"func:Main":   true,
	"type:Report": true,
	"type:Result": true,
}

func trackedDeclaration(packagePath, kind, name string) bool {
	return packagePath != "testing" || !runnerDeclarations[kind+":"+name]
}

func runCoreAPI(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 || args[0] != "snapshot" && args[0] != "verify" {
		return errors.New("usage: mini-go-dev core-api snapshot|verify [-baseline path] (verify also accepts -json)")
	}
	flags := flag.NewFlagSet("mini-go-dev core-api "+args[0], flag.ContinueOnError)
	flags.SetOutput(stderr)
	var jsonOutput bool
	if args[0] == "verify" {
		flags.BoolVar(&jsonOutput, "json", false, "write machine-readable differences")
	}
	path := flags.String("baseline", baselinePath, "API baseline path")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("core-api %s: unexpected argument %q", args[0], flags.Arg(0))
	}
	if args[0] == "snapshot" {
		if runtime.Version() != goVersion+"-X:nojsonv2" {
			return fmt.Errorf("API baseline requires %s with GOEXPERIMENT=nojsonv2, got %s", goVersion, runtime.Version())
		}
		baseline, err := buildGoSnapshot()
		if err != nil {
			return err
		}
		if err := writeSnapshot(*path, baseline); err != nil {
			return err
		}
		_, err = fmt.Fprintf(stdout, "wrote %s\n", *path)
		return err
	}
	want, err := readSnapshot(*path)
	if err != nil {
		return err
	}
	got, err := buildMiniGoSnapshot()
	if err != nil {
		return err
	}
	differences := compareSnapshots(want, got)
	if jsonOutput {
		encoder := json.NewEncoder(stdout)
		encoder.SetIndent("", "  ")
		if err := encoder.Encode(differences); err != nil {
			return err
		}
	} else {
		for _, diff := range differences {
			fmt.Fprintf(stdout, "%s: %s %s: %s", diff.Package, diff.Kind, diff.Name, diff.Code)
			if diff.Want != "" || diff.Got != "" {
				fmt.Fprintf(stdout, " (want %q, got %q)", diff.Want, diff.Got)
			}
			fmt.Fprintln(stdout)
		}
	}
	if len(differences) != 0 {
		return fmt.Errorf("core API verification found %d differences", len(differences))
	}
	return nil
}

// The reference toolchain may provide packages absent from the host Go
// toolchain. Exclude only the private implementation and Mini-Go extensions.
func referenceSources() (workspace.SourceSet, []string, error) {
	sources, err := workspace.StandardLibrary(stdlib.Open())
	if err != nil {
		return nil, nil, err
	}
	paths, err := sources.PackagePaths()
	if err != nil {
		return nil, nil, err
	}
	paths = slices.DeleteFunc(paths, func(path string) bool {
		switch path {
		case "ffi", "math/floatbits", "reflect/inspect", "rpc", "strconv/literal", "vm/asm", "vm/asm/ops":
			return true
		}
		return workspace.IsPrivateStandardPath(path)
	})
	return sources, paths, nil
}
