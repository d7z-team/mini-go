package workspace

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"sort"

	"github.com/d7z-team/mini-go/compiler/source"
	"github.com/d7z-team/mini-go/compiler/target"
)

// CommandLinePackage is the import path assigned to named source files.
const CommandLinePackage = "command-line-arguments"

const explicitNamespace = "command"

// NewExplicitSourceSet builds a command-line package from named production
// source files. The filesystem is rooted at their common directory and is read
// only for resources selected by //go:embed.
func NewExplicitSourceSet(filesystem fs.FS, sourceFiles []source.File, buildTarget target.Target) (SourceSet, error) {
	return NewExplicitSourceSetWithLimits(filesystem, sourceFiles, buildTarget, Limits{})
}

func NewExplicitSourceSetWithLimits(filesystem fs.FS, sourceFiles []source.File, buildTarget target.Target, limits Limits) (SourceSet, error) {
	for _, file := range sourceFiles {
		if path.Base(file.Path) != file.Path {
			return nil, fmt.Errorf("explicit source file path %q must be a base name", file.Path)
		}
	}
	pkg, err := ExplicitPackage(filesystem, CommandLinePackage, sourceFiles, buildTarget, limits)
	if err != nil {
		return nil, err
	}
	return newMemorySourceSet([]SourcePackage{pkg}, true)
}

// ExplicitPackage selects the supplied files independently of build tags.
// Paths may include a workspace prefix. Resources are relative to their directory.
func ExplicitPackage(tree fs.FS, module string, files []source.File, buildTarget target.Target, limits Limits) (SourcePackage, error) {
	limits = limits.Normalized()
	if len(files) == 0 {
		return SourcePackage{}, errors.New("explicit source file list is empty")
	}
	if len(files) > limits.MaxFiles {
		return SourcePackage{}, fmt.Errorf("explicit source file limit exceeded: max %d", limits.MaxFiles)
	}
	files = append([]source.File(nil), files...)
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	remaining := limits.MaxTotalSourceBytes
	normalized, err := target.Normalize(buildTarget)
	if err != nil {
		return SourcePackage{}, err
	}
	pkg := SourcePackage{ID: PackageID{Namespace: explicitNamespace, Path: "files"}, ModulePath: module, Files: files, SelectionTarget: normalized}
	dir := ""
	for i, file := range files {
		if len(file.Text) > min(remaining, limits.MaxSourceBytes) {
			return SourcePackage{}, fmt.Errorf("explicit source byte limit exceeded: %q", file.Path)
		}
		remaining -= len(file.Text)
		if i > 0 && files[i-1].Path == file.Path {
			return SourcePackage{}, fmt.Errorf("duplicate explicit source file %q", file.Path)
		}
		if isTestFile(file.Path) {
			return SourcePackage{}, fmt.Errorf("explicit source file %q is a test file", file.Path)
		}
		if !fs.ValidPath(file.Path) || !isSourceFile(file.Path) || dir != "" && dir != path.Dir(file.Path) {
			return SourcePackage{}, fmt.Errorf("invalid explicit source file %q (expected .mgo in one directory)", file.Path)
		}
		dir = path.Dir(file.Path)
		pkg.SourceCandidates = append(pkg.SourceCandidates, SourceCandidate{Path: file.Path, Selected: true})
	}
	patterns, inputs := pkg.embedExplicitInputs()
	if len(patterns) > 0 {
		if tree == nil {
			return SourcePackage{}, errors.New("explicit source filesystem is required for //go:embed")
		}
		subtree, err := fs.Sub(tree, dir)
		if err != nil {
			return SourcePackage{}, err
		}
		remaining := limits.MaxResourceBytes
		err = walkEmbeddedFiles(subtree, map[string][]string{".": patterns}, func(name string) error {
			if inputs[name] {
				return nil
			}
			if len(pkg.Resources) >= limits.MaxFiles {
				return fmt.Errorf("embedded file limit exceeded: max %d", limits.MaxFiles)
			}
			data, err := ReadSourceFile(subtree, name, remaining)
			if err != nil {
				return fmt.Errorf("read embedded resource %q: %w", name, err)
			}
			remaining -= len(data)
			pkg.Resources = append(pkg.Resources, ResourceFile{Path: name, Data: data, Hash: source.HashText(string(data))})
			return nil
		})
		if err != nil {
			return SourcePackage{}, err
		}
	}
	return pkg, nil
}

// Named files are selected regardless of tags. They take precedence over
// resources of the same name on disk or in a frozen snapshot.
func (pkg *SourcePackage) embedExplicitInputs() (EmbedPatterns, map[string]bool) {
	var patterns EmbedPatterns
	for _, file := range pkg.Files {
		patterns = append(patterns, FileEmbedPatterns(file)...)
	}
	if len(patterns) == 0 {
		return nil, nil
	}
	inputs := make(map[string]bool, len(pkg.Files))
	for _, file := range pkg.Files {
		name := path.Base(file.Path)
		inputs[name] = true
		if patterns.Matches(name) {
			pkg.Resources = append(pkg.Resources, ResourceFile{Path: name, Data: []byte(file.Text), Hash: source.HashText(file.Text)})
		}
	}
	return patterns, inputs
}
