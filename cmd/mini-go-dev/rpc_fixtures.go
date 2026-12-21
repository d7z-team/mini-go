package main

import (
	"errors"
	"flag"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/d7z-team/mini-go/tooling/fileoutput"
	"github.com/d7z-team/mini-go/tooling/rpccheck"
)

func runRPCFixtures(args []string, stderr io.Writer) error {
	flags := flag.NewFlagSet("rpc-fixtures", flag.ContinueOnError)
	flags.SetOutput(stderr)
	root := flags.String("root", "testdata/rpc", "RPC fixture directory")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("rpc-fixtures accepts no positional arguments")
	}
	if strings.TrimSpace(*root) == "" {
		return errors.New("rpc-fixtures requires a root directory")
	}
	outputs, err := rpccheck.GenerateFixtures(os.DirFS(*root))
	if err != nil {
		return err
	}
	files := make([]fileoutput.File, 0, len(outputs))
	for _, name := range slices.Sorted(maps.Keys(outputs)) {
		files = append(files, fileoutput.File{Path: filepath.Join(*root, filepath.FromSlash(name)), Data: outputs[name]})
	}
	return fileoutput.WriteBatch(0o644, files...)
}
