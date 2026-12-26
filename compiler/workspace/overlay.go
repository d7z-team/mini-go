package workspace

import (
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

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

	// Resolve every revision against the original owner. Replaying only
	// the latest delta would lose previous edits when reloading a parent.
	if previous, ok := base.(*overlaySourceSet); ok {
		base = previous.base
		for module, files := range previous.edits {
			if edits[module] == nil {
				edits[module] = files
				continue
			}
			for name, change := range files {
				if _, replaced := edits[module][name]; !replaced {
					edits[module][name] = change
				}
			}
		}
	}
	paths, err := base.PackagePaths()
	if err != nil {
		return nil, err
	}
	out := &overlaySourceSet{
		base: base, edits: edits,
		buffers:  make(map[overlayRoot]map[string]SourceChange),
		packages: make(map[string]*overlayPackage),
	}
	visible := make(map[string]bool, len(paths))
	for _, module := range paths {
		visible[module] = true
	}

	// Share one set of buffers per source root. An import prefix alone
	// cannot identify a root when a dependency is mapped below the app.
	modules := slices.Sorted(maps.Keys(edits))
	for _, module := range modules {
		files := edits[module]
		index := buildIndex(base, module)
		var id PackageID
		if !visible[module] {
			// A new file has a source-root-relative path, even when its
			// directory is not present in the original index.
			name := slices.Min(slices.Collect(maps.Keys(files)))
			root := module
			if dir := path.Dir(name); dir == module {
				root = ""
			} else if dir != "." {
				root = strings.TrimSuffix(module, "/"+dir)
			}
			id = treePackageID(root, module)
			if index != nil && index.modulePath != root {
				index = nil
			}
		} else if index != nil {
			id = treePackageID(index.modulePath, module)
		} else {
			snapshot, found, err := loadSourceSnapshot(base, module, tests[module])
			if err != nil {
				return nil, err
			}
			if !found {
				return nil, fmt.Errorf("source package %q is unavailable", module)
			}
			id = snapshot.data.source.ID
		}
		out.packages[module] = &overlayPackage{index: index, id: id, tests: tests[module]}
		if id.Namespace == explicitNamespace {
			continue
		}
		root := overlayRoot{index, id.Namespace}
		if out.buffers[root] == nil {
			out.buffers[root] = make(map[string]SourceChange)
		}
		maps.Copy(out.buffers[root], files)
		// Parents are opened only if requested. Resolve each parent
		// against its own source root at that point.
		parent := module
		for dir := id.Path; dir != "" && dir != "."; dir = path.Dir(dir) {
			parent = path.Dir(parent)
			if visible[parent] && out.packages[parent] == nil {
				out.packages[parent] = &overlayPackage{index: buildIndex(base, parent), tests: tests[parent]}
			}
		}
	}
	for _, module := range modules {
		_, found, err := out.snapshot(module, false)
		if err != nil {
			return nil, err
		}
		if found {
			visible[module] = true
		} else {
			delete(visible, module)
		}
	}
	out.paths = slices.Sorted(maps.Keys(visible))
	return out, nil
}

// Preserve the selection and source provenance of already frozen packages.
func (s *overlaySourceSet) loadPackage(view *overlayPackage, module string, tests bool) (SourceSnapshot, error) {
	if index := view.index; index != nil {
		id := treePackageID(index.modulePath, module)
		buffers := s.buffers[overlayRoot{index, id.Namespace}]
		return index.loadPackage(module, tests, buffers)
	}
	snapshot, found, err := loadSourceSnapshot(s.base, module, tests)
	if err != nil {
		return SourceSnapshot{}, err
	}
	pkg := SourcePackage{ModulePath: module, ID: view.id}
	if found {
		pkg = snapshot.data.source
	}
	buffers := s.buffers[overlayRoot{namespace: pkg.ID.Namespace}]
	explicit := pkg.ID.Namespace == explicitNamespace
	if len(buffers) == 0 && !explicit {
		return snapshot, nil
	}
	edits := s.edits[module]
	origins := make(map[string]string)
	keep := func(files []source.File) []source.File {
		return slices.DeleteFunc(slices.Clone(files), func(f source.File) bool {
			_, changed := edits[f.Path]
			if changed && f.OriginPath != "" {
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
		if selected {
			if !explicit {
				match, err := target.MatchSource(change.Text, pkg.SelectionTarget)
				if err != nil {
					return SourceSnapshot{}, err
				}
				if !match {
					pkg.SourceCandidates = append(pkg.SourceCandidates, sourceCandidate(file, false))
					continue
				}
			}
			// Normalization derives the selected candidates from the final files.
			pkg.SourceCandidates = append(pkg.SourceCandidates, SourceCandidate{Path: name, Selected: true})
		}
		pkg.addFile(file)
	}
	if len(pkg.Files) == 0 {
		return SourceSnapshot{}, nil
	}
	if explicit {
		frozen := pkg.Resources
		pkg.Resources = nil
		patterns, inputs := pkg.embedExplicitInputs()
		dir := path.Dir(pkg.Files[0].Path)
		for _, file := range frozen {
			if _, changed := edits[path.Join(dir, file.Path)]; !changed && !inputs[file.Path] && patterns.Matches(file.Path) {
				pkg.Resources = append(pkg.Resources, file)
			}
		}
	} else {
		// Tree snapshots contain every source as a resource.
		prefix := pkg.ID.Path
		if prefix != "" {
			prefix += "/"
		}
		pkg.Resources = slices.DeleteFunc(slices.Clone(pkg.Resources), func(file ResourceFile) bool {
			_, changed := buffers[prefix+file.Path]
			return changed
		})
		pkg.addResourceChanges(buffers, prefix, nil)
	}
	pkg, err = normalizePackageResources(pkg, true)
	if err != nil {
		return SourceSnapshot{}, err
	}
	return ownSourceSnapshot(pkg), nil
}

type overlayRoot struct {
	index     *IndexedSourceSet
	namespace string
}

type overlayPackage struct {
	index *IndexedSourceSet
	id    PackageID
	tests bool
	packageSnapshots
}

type overlaySourceSet struct {
	base     SourceSet
	edits    map[string]map[string]SourceChange
	buffers  map[overlayRoot]map[string]SourceChange
	packages map[string]*overlayPackage
	paths    []string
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
	view := s.packages[module]
	if view == nil {
		return loadSourceSnapshot(s.base, module, tests)
	}
	tests = tests || view.tests
	return view.load(tests, func() (SourceSnapshot, error) {
		return s.loadPackage(view, module, tests)
	})
}
