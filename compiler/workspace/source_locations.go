package workspace

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path/filepath"
	"strings"

	"github.com/d7z-team/mini-go/compiler/source"
)

// SourceLocation identifies one source file independently of its host location.
type SourceLocation struct {
	ModulePath string
	Path       string
}

// SourceLocations maps only registered files, never arbitrary paths.
type SourceLocations struct {
	files      map[SourceLocation]string
	identities map[string]SourceLocation
}

func (l *SourceLocations) File(modulePath, path string) (string, bool) {
	if l == nil {
		return "", false
	}
	file, ok := l.files[SourceLocation{ModulePath: modulePath, Path: path}]
	return file, ok
}

func (l *SourceLocations) Identity(file string) (SourceLocation, bool) {
	if l == nil {
		return SourceLocation{}, false
	}
	identity, ok := l.identities[filepath.Clean(file)]
	if !ok {
		if physical, err := filepath.EvalSymlinks(file); err == nil {
			identity, ok = l.identities[physical]
		}
	}
	return identity, ok
}

// Add registers source locations under root. Build the index before sharing it.
func (l *SourceLocations) Add(root string, sources SourceSet) error {
	root, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	return l.indexRoot(root, "", sources)
}

// Directory discovery skips nested symlinks, so it can resolve the root once.
// Explicit files can have their own symlinks or exist only in memory.
func (l *SourceLocations) indexRoot(root, physicalRoot string, sources SourceSet) error {
	if sources == nil {
		return errors.New("nil sources for location index")
	}
	paths, err := sources.PackagePaths()
	if err != nil {
		return err
	}
	files := make(map[SourceLocation]string)
	identities := make(map[string]SourceLocation)
	register := func(filename string, location SourceLocation) error {
		previous, found := identities[filename]
		if !found {
			previous, found = l.identities[filename]
		}
		if found && previous != location {
			return fmt.Errorf("source file %q has multiple identities", filename)
		}
		identities[filename] = location
		return nil
	}
	for _, packagePath := range paths {
		var names []string
		if index, ok := sources.(*IndexedSourceSet); ok {
			names = index.names[packagePath]
		} else {
			snapshot, found, err := loadSourceSnapshot(sources, packagePath, false)
			if err != nil {
				return err
			}
			if !found {
				continue
			}
			pkg := snapshot.data.source
			for _, files := range [][]source.File{pkg.Files, pkg.TestFiles} {
				for _, file := range files {
					names = append(names, file.Path)
				}
			}
		}
		for _, name := range names {
			if !fs.ValidPath(name) || strings.Contains(name, "\\") {
				return fmt.Errorf("invalid source location %q", name)
			}
			location := SourceLocation{ModulePath: packagePath, Path: name}
			filename := filepath.Join(root, filepath.FromSlash(name))
			if previous, ok := l.files[location]; ok && previous != filename {
				return fmt.Errorf("source identity %+v has multiple locations", location)
			}
			files[location] = filename
			if err := register(filename, location); err != nil {
				return err
			}
			var physical string
			switch {
			case physicalRoot == "":
				physical, _ = filepath.EvalSymlinks(filename)
			case physicalRoot != root:
				physical = filepath.Join(physicalRoot, filepath.FromSlash(name))
			}
			if physical != "" && physical != filename {
				if err := register(physical, location); err != nil {
					return err
				}
			}
		}
	}
	if l.files == nil {
		l.files = map[SourceLocation]string{}
		l.identities = map[string]SourceLocation{}
	}
	maps.Copy(l.files, files)
	maps.Copy(l.identities, identities)
	return nil
}
