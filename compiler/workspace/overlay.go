package workspace

import (
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"

	"github.com/d7z-team/mini-go/compiler/source"
	"github.com/d7z-team/mini-go/compiler/target"
)

// SourceChange replaces, adds, or deletes one source file in a SourceSet.
type SourceChange struct {
	ModulePath string
	Path       string
	Text       string
	Deleted    bool
}

// Overlay returns an immutable source snapshot with changes applied to base.
func Overlay(base SourceSet, changes []SourceChange) (SourceSet, error) {
	return OverlayWithTests(base, changes, nil)
}

// OverlayWithTests adds test inputs only for modules being inspected as test roots.
func OverlayWithTests(base SourceSet, changes []SourceChange, tests map[string]bool) (SourceSet, error) {
	if base == nil {
		return nil, errors.New("nil base source set")
	}
	paths, err := base.PackagePaths()
	if err != nil {
		return nil, err
	}
	edits := make(map[string]map[string]SourceChange)
	for _, change := range changes {
		module, err := normalizeModulePath(change.ModulePath)
		if err != nil {
			return nil, err
		}
		name, err := normalizeFilePath(change.Path)
		if err != nil {
			return nil, err
		}
		if !isSourceFile(name) {
			return nil, fmt.Errorf("source file %q must use .mgo", name)
		}
		if edits[module] == nil {
			edits[module] = map[string]SourceChange{}
		}
		if _, exists := edits[module][name]; exists {
			return nil, fmt.Errorf("duplicate source change for %q in package %q", name, module)
		}
		change.ModulePath, change.Path = module, name
		edits[module][name] = change
	}

	out := &overlaySourceSet{base: base, changed: make(map[string]SourceSnapshot), parents: make(map[string]*embeddedOverlay)}
	buffers := make(map[*IndexedSourceSet]map[string]SourceChange)
	indexes := make(map[string]*IndexedSourceSet)
	for module, files := range edits {
		index := buildIndex(base, module)
		if index == nil {
			continue
		}
		indexes[module] = index
		if buffers[index] == nil {
			buffers[index] = make(map[string]SourceChange)
		}
		maps.Copy(buffers[index], files)
		// A parent may embed a child source. Leave it unopened until imported.
		for parent := path.Dir(module); parent != "."; parent = path.Dir(parent) {
			if index.names[parent] != nil && edits[parent] == nil && out.parents[parent] == nil {
				out.parents[parent] = &embeddedOverlay{index: index, buffers: buffers[index]}
			}
		}
	}

	visible := make(map[string]bool, len(paths))
	for _, module := range paths {
		visible[module] = true
	}
	for _, module := range slices.Sorted(maps.Keys(edits)) {
		var snapshot SourceSnapshot
		if index := indexes[module]; index != nil {
			snapshot, err = index.loadPackage(module, tests[module], buffers[index])
		} else {
			snapshot, err = overlayPackage(base, module, tests[module], edits[module])
		}
		if err != nil {
			return nil, err
		}
		out.changed[module] = snapshot
		if snapshot.data == nil {
			delete(visible, module)
		} else {
			visible[module] = true
		}
	}
	out.paths = slices.Sorted(maps.Keys(visible))
	return out, nil
}

// Preserve the selection and source provenance of already frozen packages.
func overlayPackage(base SourceSet, module string, tests bool, edits map[string]SourceChange) (SourceSnapshot, error) {
	snapshot, found, err := loadSourceSnapshot(base, module, tests)
	if err != nil {
		return SourceSnapshot{}, err
	}
	pkg := SourcePackage{ModulePath: module}
	if found {
		pkg = snapshot.data.source
	}
	origins := make(map[string]string)
	keep := func(files []source.File) []source.File {
		return slices.DeleteFunc(slices.Clone(files), func(f source.File) bool {
			_, changed := edits[f.Path]
			if changed {
				origins[f.Path] = f.OriginPath
			}
			return changed
		})
	}
	pkg.Files, pkg.TestFiles = keep(pkg.Files), keep(pkg.TestFiles)
	selected := len(pkg.SourceCandidates) > 0
	if selected {
		pkg.SourceCandidates = slices.DeleteFunc(slices.Clone(pkg.SourceCandidates), func(c SourceCandidate) bool { _, replaced := edits[c.Path]; return replaced })
	}
	for _, name := range slices.Sorted(maps.Keys(edits)) {
		change := edits[name]
		if change.Deleted {
			continue
		}
		file := source.File{Path: name, Text: change.Text, OriginPath: origins[name]}
		test := isTestFile(name)
		if selected {
			match, err := target.MatchSource(change.Text, pkg.SelectionTarget)
			if err != nil {
				return SourceSnapshot{}, err
			}
			hash := source.HashText(change.Text)
			if file.OriginPath != "" {
				hash = source.HashText(file.OriginPath + "\x00" + hash)
			}
			pkg.SourceCandidates = append(pkg.SourceCandidates, SourceCandidate{Path: name, Hash: hash, Size: len(change.Text), Selected: match, Test: test})
			if !match {
				continue
			}
		}
		pkg.addFile(file)
	}
	if len(pkg.Files) == 0 {
		return SourceSnapshot{}, nil
	}
	pkg, err = normalizePackageResources(pkg, true)
	if err != nil {
		return SourceSnapshot{}, err
	}
	return ownSourceSnapshot(pkg), nil
}

type embeddedOverlay struct {
	index   *IndexedSourceSet
	buffers map[string]SourceChange
	packageSnapshots
}

type overlaySourceSet struct {
	base    SourceSet
	changed map[string]SourceSnapshot // An empty snapshot hides a deleted package.
	parents map[string]*embeddedOverlay
	paths   []string
}

func (s *overlaySourceSet) PackagePaths() ([]string, error) {
	return slices.Clone(s.paths), nil
}

func (s *overlaySourceSet) Package(module string) (SourcePackage, bool, error) {
	snapshot, found, err := s.PackageSnapshot(module)
	return snapshot.Copy(), found, err
}

func (s *overlaySourceSet) PackageSnapshot(module string) (SourceSnapshot, bool, error) {
	return s.snapshot(module, false)
}

func (s *overlaySourceSet) snapshot(module string, tests bool) (SourceSnapshot, bool, error) {
	if changed, ok := s.changed[module]; ok {
		return changed, changed.data != nil, nil
	}
	if parent := s.parents[module]; parent != nil {
		return parent.load(tests, func() (SourceSnapshot, error) {
			return parent.index.loadPackage(module, tests, parent.buffers)
		})
	}
	return loadSourceSnapshot(s.base, module, tests)
}
