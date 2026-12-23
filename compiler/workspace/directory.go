package workspace

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/d7z-team/mini-go/compiler/scanner"
	"github.com/d7z-team/mini-go/compiler/source"
	"github.com/d7z-team/mini-go/compiler/target"
)

// DirectorySource maps a logical import prefix to a host directory.
type DirectorySource struct {
	Module    string `json:"module"`
	Directory string `json:"directory"`
}

// Directory separates project documents from the full set of importable sources.
type Directory struct {
	Root       string // Absolute project path as opened by the caller.
	ModulePath string
	Sources    SourceSet
	Documents  SourceSet
	Locations  *SourceLocations
}

// LoadSources snapshots an application and explicit additional source roots.
// Only source files and resources selected by //go:embed enter the snapshot.
// Additional directories are relative to root. Physical roots cannot overlap.
func LoadSources(ctx context.Context, root, modulePath string, additional []DirectorySource) (Directory, error) {
	return loadDirectory(ctx, root, modulePath, additional, nil)
}

// IndexOptions restricts discovery to the specified entries and their imports.
// Editors and recursive selectors use the full directory index.
type IndexOptions struct {
	Target          target.Target
	Patterns        []string
	Tests           bool
	Exclude         []string // Skip these directories and their descendants.
	ExcludeChildren []string // Keep files directly in these directories.
}

func (o IndexOptions) descend(dir string) bool {
	return dir == "." || !slices.Contains(o.Exclude, dir) && !slices.Contains(o.ExcludeChildren, path.Dir(dir))
}

// IndexSources freezes selected files on first use. Reload the index after
// filesystem changes to start a new build or editor revision.
func IndexSources(ctx context.Context, root, modulePath string, additional []DirectorySource, opts IndexOptions) (Directory, error) {
	return loadDirectory(ctx, root, modulePath, additional, &opts)
}

func loadDirectory(ctx context.Context, root, modulePath string, additional []DirectorySource, options *IndexOptions) (Directory, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return Directory{}, err
	}
	mappings, err := sourceDirectories(root, modulePath, additional)
	if err != nil {
		return Directory{}, err
	}
	main := mappings[0]
	var entries []string
	var build target.Target
	if options != nil {
		build, err = target.Normalize(options.Target)
		if err != nil {
			return Directory{}, err
		}
		for _, pattern := range options.Patterns {
			name, recursive, err := packagePattern(main.Module, pattern)
			if err != nil {
				return Directory{}, err
			}
			if recursive {
				entries = nil
				break
			}
			entries = append(entries, name)
		}
	}
	budget := sourceTreeBudget{limits: Limits{}.Normalized(), embedOnly: true}
	sets := make([]SourceSet, len(mappings))
	var exact []*IndexedSourceSet
	for i, mapping := range mappings {
		if err := ctx.Err(); err != nil {
			return Directory{}, err
		}
		tree := os.DirFS(mapping.Directory)
		switch {
		case options == nil:
			sets[i], err = budget.discover(ctx, tree, ".", mapping.Module)
		case len(entries) > 0:
			index := sourceIndex{tree: tree, modulePath: mapping.Module, names: make(map[string][]string)}
			view := index.view(&build, LocalLimits())
			exact = append(exact, view)
			sets[i] = view
		default:
			var descend func(string) bool
			if i == 0 {
				descend = options.descend
			}
			sets[i], err = discoverIndexedTree(ctx, tree, ".", mapping.Module, LocalLimits(), &build, descend)
		}
		if err != nil {
			return Directory{}, err
		}
	}
	if err := ctx.Err(); err != nil {
		return Directory{}, err
	}
	if len(exact) > 0 {
		if err := indexReachablePackages(ctx, exact, entries, *options); err != nil {
			return Directory{}, err
		}
	}
	locations := &SourceLocations{}
	for i, set := range sets {
		dir := mappings[i].Directory
		if i == 0 {
			dir = root
		}
		if err := locations.indexRoot(dir, mappings[i].Directory, set); err != nil {
			return Directory{}, err
		}
	}
	merged, err := MergeSourceSets(sets...)
	if err != nil {
		return Directory{}, err
	}
	return Directory{Root: root, ModulePath: main.Module, Sources: merged, Documents: sets[0], Locations: locations}, nil
}

// Resolve and validate all mappings before discovering files in any of them.
func sourceDirectories(root, module string, additional []DirectorySource) ([]DirectorySource, error) {
	if module == "" {
		module = "app"
	}
	mappings := append([]DirectorySource{{Module: module, Directory: root}}, additional...)
	contains := func(dir, file string) bool {
		rel, err := filepath.Rel(dir, file)
		return err == nil && filepath.IsLocal(rel)
	}
	for i := range mappings {
		m := &mappings[i]
		var err error
		m.Module, err = normalizeModulePath(m.Module)
		if err != nil {
			return nil, err
		}
		if m.Directory == "" {
			return nil, fmt.Errorf("source %q has no directory", m.Module)
		}
		if !filepath.IsAbs(m.Directory) {
			m.Directory = filepath.Join(root, m.Directory)
		}
		m.Directory, err = filepath.EvalSymlinks(m.Directory)
		if err != nil {
			return nil, err
		}
		for _, previous := range mappings[:i] {
			if previous.Module == m.Module {
				return nil, fmt.Errorf("duplicate source module %q", m.Module)
			}
			if contains(previous.Directory, m.Directory) || contains(m.Directory, previous.Directory) {
				return nil, fmt.Errorf("source directories overlap: %q and %q", previous.Directory, m.Directory)
			}
		}
	}
	return mappings, nil
}

// Exact commands do not need an inventory of sibling projects. Read headers
// into the same cache used by the compiler, including tests only at the roots.
func indexReachablePackages(ctx context.Context, indexes []*IndexedSourceSet, entries []string, opts IndexOptions) error {
	queue := slices.Clone(entries)
	seen := map[string]bool{}
	for len(queue) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		module := queue[0]
		queue = queue[1:]
		if seen[module] {
			continue
		}
		seen[module] = true
		if _, err := normalizeModulePath(module); err != nil {
			continue
		}
		for i, index := range indexes {
			dir, child := strings.CutPrefix(module, index.modulePath+"/")
			if module == index.modulePath {
				dir = "."
			} else if !child || hasHiddenPathElement(dir) {
				continue
			}
			// Match WalkDir's treatment of symlinks, including intermediate directories.
			valid := true
			part := "."
			for component := range strings.SplitSeq(dir, "/") {
				part = path.Join(part, component)
				if i == 0 && !opts.descend(part) {
					valid = false
					break
				}
				info, err := fs.Lstat(index.tree, part)
				if err != nil && !errors.Is(err, fs.ErrNotExist) {
					return err
				}
				if err != nil || !info.IsDir() {
					valid = false
					break
				}
			}
			if !valid {
				continue
			}
			files, err := fs.ReadDir(index.tree, dir)
			if err != nil {
				return err
			}
			for _, file := range files {
				name := path.Join(dir, file.Name())
				if !file.Type().IsRegular() || !classifyPackageFile(name).discoverPackage {
					continue
				}
				index.names[module] = append(index.names[module], name)
				if isTestFile(name) && (!opts.Tests || !slices.Contains(entries, module)) {
					continue
				}
				data, err := index.read(name)
				if err != nil {
					return err
				}
				text := string(data.Data)
				if match, _ := target.MatchSource(text, *index.build); !match {
					continue
				}
				_, imports, _ := scanFileHeader(scanner.ScanHeaderFileWithLimits(source.File{Path: name, Text: text}, index.limits.parserLimits().Scanner))
				for dep := range imports {
					queue = append(queue, dep)
				}
			}
			if len(index.names[module]) != 0 {
				index.paths = append(index.paths, module)
				index.packages[module] = &packageSnapshots{}
			}
		}
	}
	for _, index := range indexes {
		slices.Sort(index.paths)
	}
	return nil
}
