package workspace

import (
	"bytes"
	"fmt"
	"path"
	"strings"

	"github.com/d7z-team/mini-go/compiler/source"
)

type TreeFile struct {
	Path string
	Text string
	Data []byte
}

func NewTreeSourceSet(modulePath string, files []TreeFile) (MemorySourceSet, error) {
	modulePath, err := normalizeModulePath(modulePath)
	if err != nil {
		return MemorySourceSet{}, err
	}
	return newTreeSourceSet(modulePath, files, false)
}

// NewPackageTreeSourceSet maps each source directory directly to its import path.
// It is intended for embedded source collections such as the standard library.
func NewPackageTreeSourceSet(files []TreeFile) (MemorySourceSet, error) {
	return newTreeSourceSet("", files, false)
}

func treePackagePath(module, dir string) string {
	if dir == "." {
		return module
	}
	if module == "" {
		return dir
	}
	return module + "/" + dir
}

func treePackageID(module, pkg string) PackageID {
	if module == "" {
		return PackageID{Namespace: "std", Path: pkg}
	}
	return PackageID{Namespace: "module:" + module, Path: strings.TrimPrefix(strings.TrimPrefix(pkg, module), "/")}
}

func newTreeSourceSet(modulePath string, files []TreeFile, owned bool) (MemorySourceSet, error) {
	byDir := make(map[string]*SourcePackage)
	entries := make([]ResourceFile, 0, len(files))
	seen := make(map[string]bool, len(files))
nextFile:
	for _, file := range files {
		name, err := normalizeFilePath(file.Path)
		if err != nil {
			return MemorySourceSet{}, err
		}
		if seen[name] {
			return MemorySourceSet{}, fmt.Errorf("duplicate source file %q", name)
		}
		seen[name] = true
		for part := range strings.SplitSeq(name, "/") {
			switch part {
			case ".git", ".hg", ".svn", ".bzr":
				continue nextFile
			}
		}
		class := classifyPackageFile(name)
		if !class.resource {
			continue
		}
		data := file.Data
		if data == nil {
			data = []byte(file.Text)
		} else if !owned {
			data = bytes.Clone(data)
		}
		entries = append(entries, ResourceFile{Path: name, Data: data, Hash: source.HashText(string(data))})
		if !class.discoverPackage {
			continue
		}
		dir := path.Dir(name)
		pkg := byDir[dir]
		if pkg == nil {
			module := treePackagePath(modulePath, dir)
			if module == "" {
				continue
			}
			pkg = &SourcePackage{ID: treePackageID(modulePath, module), ModulePath: module}
			byDir[dir] = pkg
		}
		pkg.addFile(source.File{Path: name, Text: string(data)})
	}
	// Only the package directory and its ancestors can own this resource.
	for _, entry := range entries {
		name := entry.Path
		for dir := path.Dir(name); ; dir = path.Dir(dir) {
			if pkg := byDir[dir]; pkg != nil {
				entry.Path = strings.TrimPrefix(name, dir+"/")
				pkg.Resources = append(pkg.Resources, entry)
			}
			if dir == "." {
				break
			}
		}
	}
	out := make([]SourcePackage, 0, len(byDir))
	for _, pkg := range byDir {
		out = append(out, *pkg)
	}
	return newMemorySourceSet(out, true)
}
