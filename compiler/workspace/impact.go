package workspace

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/d7z-team/mini-go/compiler/scanner"
	"github.com/d7z-team/mini-go/compiler/source"
	"github.com/d7z-team/mini-go/compiler/target"
)

type ChangedFile struct {
	ModulePath string
	// Path is relative to ModulePath and may name a deleted resource.
	Path string
}

// AffectedTestPackages returns packages whose tests may observe the supplied
// source edits. Production edits propagate through reverse imports; test-only
// edits remain local to their owning package.
func AffectedTestPackages(sources SourceSet, changed []ChangedFile, buildTarget target.Target) ([]string, error) {
	if sources == nil {
		return nil, errors.New("nil source set")
	}
	paths, err := sources.PackagePaths()
	if err != nil {
		return nil, err
	}
	return AffectedTestRoots(sources, paths, changed, buildTarget, Limits{})
}

// AffectedTestRoots follows only dependencies reachable from the requested
// tests. Match declarations even for deleted resources.
func AffectedTestRoots(sources SourceSet, roots []string, changed []ChangedFile, buildTarget target.Target, limits Limits) ([]string, error) {
	buildTarget, err := target.Normalize(buildTarget)
	if err != nil {
		return nil, err
	}
	scanLimits := limits.parserLimits().Scanner
	// A changed path can be embedded by any ancestor, including after deletion.
	edits := make(map[string][]string)
	for _, file := range changed {
		if strings.TrimSpace(file.ModulePath) == "" {
			return nil, fmt.Errorf("changed file %q has no module path", file.Path)
		}
		name := path.Join(file.ModulePath, file.Path)
		for dir := path.Dir(name); dir != "." && dir != "/"; dir = path.Dir(dir) {
			edits[dir] = append(edits[dir], strings.TrimPrefix(name, dir+"/"))
		}
	}
	tests := map[string]bool{}
	for _, module := range roots {
		tests[module] = true
	}
	queue := slices.Clone(roots)
	seen := map[string]bool{}
	affected := map[string]bool{}
	testOnly := map[string]bool{}
	reverse := map[string][]string{}
	testImports := map[string][]string{}
	for len(queue) > 0 {
		module := queue[0]
		queue = queue[1:]
		if seen[module] {
			continue
		}
		seen[module] = true
		snapshot, ok, err := loadSourceSnapshot(sources, module, tests[module])
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		pkg := snapshot.data.source
		if !tests[module] {
			pkg.TestFiles = nil
		}
		pkg, diags, err := selectPackage(pkg, buildTarget)
		if err != nil {
			return nil, err
		}
		if source.HasErrors(diags) {
			return nil, fmt.Errorf("select package %q: %s", module, diags[0].Message)
		}
		tests[module] = tests[module] && len(pkg.TestFiles) > 0
		scan := func(files []source.File, owners map[string]bool, importers map[string][]string) error {
			for _, file := range files {
				if !owners[module] && len(edits[module]) > 0 {
					patterns := FileEmbedPatterns(file)
					for _, name := range edits[module] {
						if (path.Dir(name) == "." && isSourceFile(name) && isTestFile(name) == isTestFile(file.Path)) || patterns.Matches(name) {
							owners[module] = true
							break
						}
					}
				}
				_, imports, problems := scanFileHeader(scanner.ScanHeaderFileWithLimits(file, scanLimits))
				if source.HasErrors(problems) {
					return fmt.Errorf("scan package %q: %s", module, problems[0].Message)
				}
				for dep := range imports {
					queue = append(queue, dep)
					importers[dep] = append(importers[dep], module)
				}
			}
			return nil
		}
		if err := scan(pkg.Files, affected, reverse); err != nil {
			return nil, err
		}
		if err := scan(pkg.TestFiles, testOnly, testImports); err != nil {
			return nil, err
		}
	}
	for module := range affected {
		queue = append(queue, module)
	}
	for len(queue) > 0 {
		module := queue[0]
		queue = queue[1:]
		for _, importer := range testImports[module] {
			testOnly[importer] = true
		}
		for _, importer := range reverse[module] {
			if !affected[importer] {
				affected[importer] = true
				queue = append(queue, importer)
			}
		}
	}
	out := make([]string, 0, len(roots))
	for modulePath, hasTests := range tests {
		if hasTests && (affected[modulePath] || testOnly[modulePath]) {
			out = append(out, modulePath)
		}
	}
	slices.Sort(out)
	return out, nil
}
