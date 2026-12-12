package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"

	"github.com/d7z-team/mini-go/compiler"
	"github.com/d7z-team/mini-go/compiler/target"
	"github.com/d7z-team/mini-go/compiler/workspace"
	runtimepkg "github.com/d7z-team/mini-go/runtime"
)

type testCommandOptions struct {
	run          string
	skip         string
	count        int
	changedFiles stringList
}

func runTestsContext(environment commandEnvironment, args []string, stdout, stderr io.Writer) error {
	ctx := environment.context()
	options, operands, err := parseBuildOptions("test", args, stderr)
	if err != nil {
		return err
	}
	if options.tests.count < 1 {
		return errors.New("-count must be at least 1")
	}
	runPattern, err := regexp.Compile(options.tests.run)
	if err != nil {
		return fmt.Errorf("invalid -run expression: %w", err)
	}
	var skipPattern *regexp.Regexp
	if options.tests.skip != "" {
		skipPattern, err = regexp.Compile(options.tests.skip)
		if err != nil {
			return fmt.Errorf("invalid -skip expression: %w", err)
		}
	}
	build, err := loadBuildContext(environment, options, operands)
	if err != nil {
		return err
	}
	if build.module == nil || build.explicit {
		return errors.New("test accepts directory package patterns")
	}
	packagePaths, err := build.testPackagePaths(environment)
	if err != nil {
		return err
	}
	session, err := build.openCompiler()
	if err != nil {
		return err
	}
	defer session.Close()
	endpoint, err := build.openEndpoint(ctx)
	if err != nil {
		return err
	}
	if endpoint != nil {
		defer endpoint.Close()
	}
	testPackages := make([]string, 0, len(packagePaths))
	failed := false
	for _, modulePath := range packagePaths {
		pkg, exists, err := build.module.Sources.Package(modulePath)
		if err != nil || !exists {
			return fmt.Errorf("load package %q: exists=%v err=%v", modulePath, exists, err)
		}
		selected, diagnostics, err := workspace.SelectPackage(pkg, target.Target{Tags: options.tags})
		if err != nil {
			return err
		}
		if len(diagnostics) != 0 || len(selected.TestFiles) != 0 {
			testPackages = append(testPackages, modulePath)
			continue
		}
		compiled, err := session.CompileContext(ctx, modulePath)
		if err != nil {
			return err
		}
		if !compiled.OK() {
			writeDiagnostics(stderr, compiled.Diagnostics)
			failed = true
			continue
		}
		fmt.Fprintf(stdout, "?\t%s\t[no test files]\n", modulePath)
	}
	var preparedTests map[string]compiler.PrepareResult
	if len(testPackages) != 0 {
		preparedTests, err = session.PrepareTestsContext(ctx, testPackages)
		if err != nil {
			return err
		}
	}
	for _, modulePath := range testPackages {
		prepared := preparedTests[modulePath]
		if !prepared.Checked.OK() || prepared.Image == nil {
			writeDiagnostics(stderr, prepared.Checked.Diagnostics)
			failed = true
			continue
		}
		indexes := make([]runtimepkg.HostValue, 0, len(prepared.TestManifest))
		for _, test := range prepared.TestManifest {
			if runPattern.MatchString(test.Name) && (skipPattern == nil || !skipPattern.MatchString(test.Name)) {
				indexes = append(indexes, runtimepkg.HostInt("Int", int64(test.Index)))
			}
		}
		selection := runtimepkg.HostSlice("Slice<Int>", indexes...)
		program, err := loadCommandProgram(prepared, options.loadOptions)
		if err != nil {
			return err
		}
		for range options.tests.count {
			if err := ctx.Err(); err != nil {
				return err
			}
			runtimeOptions, cleanup, err := commandRuntimeOptions(environment.workingDir, environment.stdin, stdout, stderr, program, endpoint)
			if err != nil {
				return err
			}
			instance, err := program.Instantiate(ctx, runtimeOptions)
			if err != nil {
				return errors.Join(err, cleanup(context.Background()))
			}
			result, err := instance.Call(ctx, compiler.TestSelectionEntry, selection)
			err = errors.Join(err, instance.Close(), cleanup(context.Background()))
			if cancelErr := ctx.Err(); cancelErr != nil {
				return errors.Join(cancelErr, err)
			}
			if err != nil {
				fmt.Fprintf(stderr, "FAIL\t%s\t%s\n", modulePath, err)
				failed = true
				continue
			}
			passed, failures, err := parseTestReport(result)
			if err != nil {
				return fmt.Errorf("read %s test report: %w", modulePath, err)
			}
			if passed {
				fmt.Fprintf(stdout, "ok\t%s\n", modulePath)
			} else {
				for _, failure := range failures {
					fmt.Fprintf(stderr, "--- FAIL: %s\n", failure)
				}
				fmt.Fprintf(stderr, "FAIL\t%s\n", modulePath)
				failed = true
			}
		}
	}
	if failed {
		return errors.New("tests failed")
	}
	return nil
}

func (build *buildContext) testPackagePaths(environment commandEnvironment) ([]string, error) {
	changed := build.options.tests.changedFiles
	if len(changed) == 0 {
		return build.roots, nil
	}
	refs := make([]workspace.ChangedFile, 0, len(changed))
	for _, name := range changed {
		rel, err := filepath.Rel(build.module.Root, environment.path(name))
		if err != nil {
			return nil, err
		}
		if rel == "." || !filepath.IsLocal(rel) {
			return nil, fmt.Errorf("changed file %q is outside the workspace", name)
		}
		modulePath := build.module.ModulePath
		if dir := filepath.Dir(rel); dir != "." {
			modulePath += "/" + filepath.ToSlash(dir)
		}
		refs = append(refs, workspace.ChangedFile{ModulePath: modulePath, Path: filepath.ToSlash(rel)})
	}
	affected, err := workspace.AffectedTestPackages(build.sources, refs, target.Target{Tags: build.options.tags})
	if err != nil {
		return nil, err
	}
	allowed := make(map[string]bool, len(affected))
	for _, modulePath := range affected {
		allowed[modulePath] = true
	}
	var selected []string
	for _, modulePath := range build.roots {
		if allowed[modulePath] {
			selected = append(selected, modulePath)
		}
	}
	return selected, nil
}
