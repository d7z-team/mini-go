package workspace

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/d7z-team/mini-go/compiler/source"
	"github.com/d7z-team/mini-go/compiler/target"
	"github.com/d7z-team/mini-go/stdlib"
)

// IndexedSourceSet indexes package ownership without reading file contents.
// Its filesystem must remain immutable for the lifetime of the source set.
// Package source and resources are loaded once when the import graph reaches
// that package and are released with the source set.
type IndexedSourceSet struct {
	sourceIndex
	build    *target.Target
	limits   Limits
	packages map[string]*packageSnapshots

	readMu                     sync.Mutex
	files                      map[string]ResourceFile
	sourceBytes, resourceBytes int
}

// Directory metadata is shared by builds. The file contents and budgets are not.
type sourceIndex struct {
	tree           fs.FS
	builtin        bool
	modulePath     string
	paths, entries []string
	names          map[string][]string
}

func (idx sourceIndex) view(build *target.Target, limits Limits) *IndexedSourceSet {
	packages := make(map[string]*packageSnapshots, len(idx.names))
	for module := range idx.names {
		packages[module] = &packageSnapshots{}
	}
	return &IndexedSourceSet{
		sourceIndex: idx, build: build, limits: limits.Normalized(),
		packages: packages, files: make(map[string]ResourceFile),
	}
}

// DiscoverIndexedPackageTree maps directories to bare import paths while
// deferring all file reads until Package is called.
func DiscoverIndexedPackageTree(fsys fs.FS, root string) (SourceSet, error) {
	return discoverIndexedTree(context.Background(), fsys, root, "", Limits{}, nil, nil)
}

// DiscoverIndexedSourceTree maps a tree below one module path while deferring
// file reads until Package is called.
func DiscoverIndexedSourceTree(fsys fs.FS, root, modulePath string) (SourceSet, error) {
	return DiscoverIndexedSourceTreeWithLimits(fsys, root, modulePath, Limits{})
}

// DiscoverIndexedSourceTreeWithLimits bounds the indexed files and retained input.
func DiscoverIndexedSourceTreeWithLimits(fsys fs.FS, root, modulePath string, limits Limits) (SourceSet, error) {
	modulePath, err := normalizeModulePath(modulePath)
	if err != nil {
		return nil, err
	}
	return discoverIndexedTree(context.Background(), fsys, root, modulePath, limits, nil, nil)
}

// IndexLibrary records package ownership without applying a build's input
// policy until the library is mounted by its engine.
func IndexLibrary(fsys fs.FS, module string) (*IndexedSourceSet, error) {
	if module != "" {
		var err error
		module, err = normalizeModulePath(module)
		if err != nil {
			return nil, err
		}
	}
	return discoverIndexedTree(context.Background(), fsys, ".", module, LocalLimits(), nil, nil)
}

func discoverIndexedTree(ctx context.Context, fsys fs.FS, root, modulePath string, limits Limits, build *target.Target, descend func(string) bool) (*IndexedSourceSet, error) {
	if fsys == nil {
		return nil, errors.New("nil indexed source filesystem")
	}
	root, err := normalizeFSRoot(root)
	if err != nil {
		return nil, err
	}
	tree, err := fs.Sub(fsys, root)
	if err != nil {
		return nil, fmt.Errorf("open source root %q: %w", root, err)
	}
	limits = limits.Normalized()
	index := sourceIndex{
		tree: tree, modulePath: modulePath, names: make(map[string][]string),
		builtin: stdlib.IsSource(fsys) && modulePath == "" && root == ".",
	}
	err = walkTree(ctx, tree, descend, func(name string) error {
		class := classifyPackageFile(name)
		if build == nil && class.resource {
			if len(index.entries) == limits.MaxFiles {
				return fmt.Errorf("source tree file limit exceeded: max %d", limits.MaxFiles)
			}
			index.entries = append(index.entries, name)
		}
		if !class.discoverPackage {
			return nil
		}
		module := treePackagePath(modulePath, path.Dir(name))
		if module == "" {
			return nil
		}
		if _, exists := index.names[module]; !exists {
			if len(index.paths) == limits.MaxPackages {
				return fmt.Errorf("source tree package limit exceeded: max %d", limits.MaxPackages)
			}
			index.paths = append(index.paths, module)
		}
		index.names[module] = append(index.names[module], name)
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.Sort(index.paths)
	slices.Sort(index.entries)
	return index.view(build, limits), nil
}

// ForBuild shares the directory index while giving one build its own
// immutable reads, target selection and input budgets.
func (s *IndexedSourceSet) ForBuild(buildTarget target.Target, limits Limits) (*IndexedSourceSet, error) {
	normalized, err := target.Normalize(buildTarget)
	if err != nil {
		return nil, err
	}
	return s.sourceIndex.view(&normalized, limits), nil
}

func buildIndex(set SourceSet, module string) *IndexedSourceSet {
	switch s := set.(type) {
	case *mergedSourceSet:
		if owner, ok := s.owner[module]; ok {
			return buildIndex(s.sets[owner], module)
		}
		var closest *IndexedSourceSet
		for _, set := range s.sets {
			if index := buildIndex(set, module); index != nil && (closest == nil || len(index.modulePath) > len(closest.modulePath)) {
				closest = index
			}
		}
		return closest
	case *IndexedSourceSet:
		if s.build != nil && (module == s.modulePath || strings.HasPrefix(module, s.modulePath+"/") || s.modulePath == "") {
			return s
		}
	}
	return nil
}

// SourceFiles reads declaration inputs without opening embedded assets. Text
// is immutable and shared with subsequent compilation of this revision.
func SourceFiles(set SourceSet, module string, include func(string) bool) ([]source.File, error) {
	if index := buildIndex(set, module); index != nil {
		var files []source.File
		for _, name := range index.names[module] {
			if include != nil && !include(name) {
				continue
			}
			data, err := index.read(name)
			if err != nil {
				return nil, err
			}
			files = append(files, source.File{Path: name, Text: string(data.Data), Hash: data.Hash})
		}
		return files, nil
	}
	snapshot, found, err := loadSourceSnapshot(set, module, true)
	if err != nil || !found {
		return nil, err
	}
	pkg := snapshot.data.source
	var files []source.File
	for _, group := range [][]source.File{pkg.Files, pkg.TestFiles} {
		for _, file := range group {
			if include == nil || include(file.Path) {
				file.LineStarts = slices.Clone(file.LineStarts)
				files = append(files, file)
			}
		}
	}
	return files, nil
}

func (s *IndexedSourceSet) PackagePaths() ([]string, error) {
	if s == nil {
		return nil, errors.New("nil indexed source set")
	}
	return append([]string(nil), s.paths...), nil
}

func (s *IndexedSourceSet) Package(modulePath string) (SourcePackage, bool, error) {
	snapshot, found, err := s.PackageSnapshot(modulePath)
	return snapshot.Copy(), found, err
}

func (s *IndexedSourceSet) PackageSnapshot(modulePath string) (SourceSnapshot, bool, error) {
	return s.snapshot(modulePath, false)
}

func (s *IndexedSourceSet) snapshot(modulePath string, tests bool) (SourceSnapshot, bool, error) {
	if s == nil {
		return SourceSnapshot{}, false, errors.New("nil indexed source set")
	}
	modulePath = strings.TrimSpace(modulePath)
	entry, exists := s.packages[modulePath]
	if !exists {
		return SourceSnapshot{}, false, nil
	}
	tests = tests && s.build != nil
	return entry.load(tests, func() (SourceSnapshot, error) {
		return s.loadPackage(modulePath, tests, nil)
	})
}

// Buffers override both source and explicitly embedded files before any reads.
func (s *IndexedSourceSet) loadPackage(modulePath string, tests bool, buffers map[string]SourceChange) (SourceSnapshot, error) {
	pkg := SourcePackage{ModulePath: modulePath, ID: treePackageID(s.modulePath, modulePath)}
	for _, name := range s.names[modulePath] {
		if _, edited := buffers[name]; edited || s.build != nil && !tests && isTestFile(name) {
			continue
		}
		file, err := s.read(name)
		if err != nil {
			return SourceSnapshot{}, err
		}
		pkg.addFile(source.File{Path: name, Text: string(file.Data)})
	}
	for _, change := range buffers {
		if change.ModulePath == modulePath && !change.Deleted && (tests || !isTestFile(change.Path)) {
			pkg.addFile(source.File{Path: change.Path, Text: change.Text})
		}
	}
	if len(pkg.Files) == 0 && buffers != nil {
		return SourceSnapshot{}, nil
	}
	if err := s.resources(&pkg, buffers); err != nil {
		return SourceSnapshot{}, err
	}
	out, err := normalizePackageResources(pkg, true)
	if err != nil {
		return SourceSnapshot{}, err
	}
	if s.builtin {
		out.builtinFiles = make(map[string]string, len(out.Files))
		for _, file := range out.Files {
			if _, edited := buffers[file.Path]; !edited {
				out.builtinFiles[file.Path] = file.Hash
			}
		}
	}
	return ownSourceSnapshot(out), nil
}

func (s *IndexedSourceSet) read(name string) (ResourceFile, error) {
	s.readMu.Lock()
	defer s.readMu.Unlock()
	if file, ok := s.files[name]; ok {
		return file, nil
	}
	if len(s.files) >= s.limits.MaxFiles {
		return ResourceFile{}, fmt.Errorf("file limit exceeded: max %d", s.limits.MaxFiles)
	}
	sourceFile := classifyPackageFile(name).discoverPackage
	budget := s.limits.MaxResourceBytes - s.resourceBytes
	if sourceFile {
		budget = min(s.limits.MaxSourceBytes, s.limits.MaxTotalSourceBytes-s.sourceBytes)
	}
	data, err := ReadSourceFile(s.tree, name, budget)
	if err != nil {
		return ResourceFile{}, fmt.Errorf("read package file %q: %w", name, err)
	}
	file := ResourceFile{Data: data, Hash: source.HashText(string(data))}
	s.files[name] = file
	if sourceFile {
		s.sourceBytes += len(data)
	} else {
		s.resourceBytes += len(data)
	}
	return file, nil
}

func (pkg *SourcePackage) addResourceChanges(buffers map[string]SourceChange, prefix string, patterns EmbedPatterns) {
	for name, change := range buffers {
		rel, ok := strings.CutPrefix(name, prefix)
		if ok && !change.Deleted && (patterns == nil || patterns.Matches(rel)) {
			pkg.Resources = append(pkg.Resources, ResourceFile{Path: rel, Data: []byte(change.Text), Hash: source.HashText(change.Text)})
		}
	}
}

// The index is shared by file selection, overlays and both test variants.
// A build only opens resources named by a selected declaration.
func (s *IndexedSourceSet) resources(pkg *SourcePackage, buffers map[string]SourceChange) error {
	directory := pkg.ID.Path
	prefix := ""
	if directory == "" {
		directory = "."
	} else {
		prefix = directory + "/"
	}
	add := func(rel string) error {
		name := prefix + rel
		if _, ok := buffers[name]; ok {
			return nil
		}
		file, err := s.read(name)
		if err != nil {
			return err
		}
		file.Path = rel
		pkg.Resources = append(pkg.Resources, file)
		return nil
	}
	var patterns EmbedPatterns
	if s.build != nil {
		for _, files := range [][]source.File{pkg.Files, pkg.TestFiles} {
			for _, file := range files {
				if ok, _ := target.MatchSource(file.Text, *s.build); ok {
					patterns = append(patterns, FileEmbedPatterns(file)...)
				}
			}
		}
		if len(patterns) == 0 {
			return nil
		}
		// Editor overlays are also the source of truth for explicitly embedded
		// .mgo files, including files that have not yet been saved.
		pkg.addResourceChanges(buffers, prefix, patterns)
		if s.entries == nil {
			tree, err := fs.Sub(s.tree, directory)
			if err != nil {
				return err
			}
			return walkEmbeddedFiles(tree, map[string][]string{".": patterns}, add)
		}
	}
	for _, name := range s.entries[sort.SearchStrings(s.entries, prefix):] {
		rel, ok := strings.CutPrefix(name, prefix)
		if !ok {
			break
		}
		if s.build != nil && !patterns.Matches(rel) {
			continue
		}
		if err := add(rel); err != nil {
			return err
		}
	}
	return nil
}
