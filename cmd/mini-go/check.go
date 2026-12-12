package main

import (
	"errors"
	"io"
)

func runCheck(environment commandEnvironment, args []string, stderr io.Writer) error {
	options, operands, err := parseBuildOptions("check", args, stderr)
	if err != nil {
		return err
	}
	build, err := loadBuildContext(environment, options, operands)
	if err != nil {
		return err
	}
	session, err := build.openCompiler()
	if err != nil {
		return err
	}
	defer session.Close()
	checked, err := session.CheckPackagesContext(environment.context(), build.roots)
	if err != nil {
		return err
	}
	if !checked.OK() {
		writeDiagnostics(stderr, checked.Diagnostics)
		return errors.New("compilation failed")
	}
	return nil
}
