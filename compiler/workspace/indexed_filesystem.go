package workspace

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strings"
	"sync"

	"github.com/d7z-team/mini-go/compiler/source"
	"github.com/d7z-team/mini-go/stdlib"
)

// IndexedSourceSet indexes package ownership without reading file contents.
// Its filesystem must remain immutable for the lifetime of the source set.
// Package source and resources are loaded once when the import graph reaches
// that package and are released with the source set.
type IndexedSourceSet struct {
	tree        fs.FS
	builtin     bool
	modulePath  string
	paths       []string
	directories map[string]string
	entries     []string

	packages                   map[string]*indexedPackage
	limits                     Limits
	readMu                     sync.Mutex
	files                      map[string]ResourceFile
	sourceBytes, resourceBytes int
}

type indexedPackage struct {
	once     sync.Once
	snapshot SourceSnapshot
	err      error
}

// DiscoverIndexedPackageTree maps directories to bare import paths while
// deferring all file reads until Package is called.
func DiscoverIndexedPackageTree(fsys fs.FS, root string) (SourceSet, error) {
	return discoverIndexedTree(fsys, root, "", Limits{})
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
	return discoverIndexedTree(fsys, root, modulePath, limits)
}

func discoverIndexedTree(fsys fs.FS, root, modulePath string, limits Limits) (SourceSet, error) {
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
	set := &IndexedSourceSet{
		builtin: stdlib.IsSource(fsys) && modulePath == "" && root == ".",
		tree:    tree, modulePath: modulePath, directories: make(map[string]string), limits: limits.Normalized(),
		packages: make(map[string]*indexedPackage), files: make(map[string]ResourceFile),
	}
	err = walkSourceFiles(tree, func(name string) error {
		classification := classifyPackageFile(name)
		if !classification.resource {
			return nil
		}
		if len(set.entries) == set.limits.MaxFiles {
			return fmt.Errorf("source tree file limit exceeded: max %d", set.limits.MaxFiles)
		}
		set.entries = append(set.entries, name)
		if !classification.discoverPackage {
			return nil
		}
		directory := path.Dir(name)
		packagePath := modulePath
		if packagePath == "" {
			if directory == "." {
				return nil
			}
			packagePath = directory
		} else if directory != "." {
			packagePath += "/" + directory
		}
		if _, exists := set.directories[packagePath]; !exists && len(set.directories) == set.limits.MaxPackages {
			return fmt.Errorf("source tree package limit exceeded: max %d", set.limits.MaxPackages)
		}
		set.directories[packagePath] = directory
		return nil
	})
	if err != nil {
		return nil, err
	}
	for packagePath := range set.directories {
		set.paths = append(set.paths, packagePath)
		set.packages[packagePath] = &indexedPackage{}
	}
	sort.Strings(set.paths)
	sort.Strings(set.entries)
	return set, nil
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
	if s == nil {
		return SourceSnapshot{}, false, errors.New("nil indexed source set")
	}
	modulePath = strings.TrimSpace(modulePath)
	directory, exists := s.directories[modulePath]
	if !exists {
		return SourceSnapshot{}, false, nil
	}
	cached := s.packages[modulePath]
	cached.once.Do(func() {
		pkg, err := s.loadPackage(modulePath, directory)
		cached.err = err
		if err == nil {
			cached.snapshot = ownSourceSnapshot(pkg)
		}
	})
	return cached.snapshot, true, cached.err
}

func (s *IndexedSourceSet) loadPackage(modulePath, directory string) (SourcePackage, error) {
	s.readMu.Lock()
	defer s.readMu.Unlock()
	pkg := SourcePackage{ModulePath: modulePath, ID: PackageID{Namespace: "std", Path: modulePath}}
	if s.modulePath != "" {
		relative := strings.TrimPrefix(strings.TrimPrefix(modulePath, s.modulePath), "/")
		pkg.ID = PackageID{Namespace: "module:" + s.modulePath, Path: relative}
	}
	for _, name := range s.entries {
		classification := classifyPackageFile(name)
		directSource := classification.source && path.Dir(name) == directory
		resourcePath := name
		resource := directory == "."
		if directory != "." && strings.HasPrefix(name, directory+"/") {
			resource = true
			resourcePath = strings.TrimPrefix(name, directory+"/")
		}
		if !directSource && !resource {
			continue
		}
		file, found := s.files[name]
		if !found {
			budget := s.limits.MaxResourceBytes - s.resourceBytes
			if classification.source {
				budget = min(s.limits.MaxSourceBytes, s.limits.MaxTotalSourceBytes-s.sourceBytes)
			}
			data, err := ReadSourceFile(s.tree, name, budget)
			if err != nil {
				return SourcePackage{}, fmt.Errorf("read package file %q: %w", name, err)
			}
			file = ResourceFile{Data: data, Hash: source.HashText(string(data))}
			s.files[name] = file
			if classification.source {
				s.sourceBytes += len(data)
			} else {
				s.resourceBytes += len(data)
			}
		}
		if directSource {
			file := source.File{Path: name, Text: string(file.Data)}
			if classification.test {
				pkg.TestFiles = append(pkg.TestFiles, file)
			} else {
				pkg.Files = append(pkg.Files, file)
			}
		}
		if resource && classification.resource {
			file.Path = resourcePath
			pkg.Resources = append(pkg.Resources, file)
		}
	}
	out, err := normalizePackageResources(pkg, true)
	if err == nil && s.builtin {
		out.builtinFiles = make(map[string]string, len(out.Files))
		for _, file := range out.Files {
			out.builtinFiles[file.Path] = file.Hash
		}
	}
	return out, err
}
