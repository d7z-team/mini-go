package minigo

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"

	"github.com/d7z-team/mini-go/compiler/workspace"
	"github.com/d7z-team/mini-go/stdlib"
)

// Library indexes a source tree and reads packages on demand. Keep its
// filesystem unchanged while the library or any derived set is in use.
type Library struct {
	id           string
	modulePath   string // Empty for additive standard-library sources.
	sources      workspace.SourceSet
	requirements map[string][]string
}

// HostCapability identifies one host service required by registered source.
type HostCapability = stdlib.HostCapability

// NewStandardLibrary registers packages below sources as bare standard-library
// import paths. Multiple registered libraries may add files to the same package.
// The optional capabilities apply to every package in the tree after merging.
func NewStandardLibrary(id string, sources fs.FS, capabilities ...HostCapability) (Library, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return Library{}, errors.New("standard library ID is empty")
	}
	if sources == nil {
		return Library{}, errors.New("standard library sources are nil")
	}
	sourceSet, err := workspace.StandardLibrary(sources)
	if err != nil {
		return Library{}, err
	}
	library := Library{id: id, sources: sourceSet}
	if len(capabilities) == 0 {
		return library, nil
	}
	names, err := normalizeCapabilities(capabilities)
	if err != nil {
		return Library{}, fmt.Errorf("standard library %q: %w", id, err)
	}
	paths, err := sourceSet.PackagePaths()
	if err != nil {
		return Library{}, err
	}
	library.requirements = make(map[string][]string, len(paths))
	for _, path := range paths {
		library.requirements[path] = names
	}
	return library, nil
}

// NewModuleLibrary registers a source tree below a logical import prefix.
func NewModuleLibrary(id, modulePath string, sources fs.FS) (Library, error) {
	id = strings.TrimSpace(id)
	modulePath = strings.TrimSpace(modulePath)
	if id == "" {
		return Library{}, errors.New("module library ID is empty")
	}
	if sources == nil {
		return Library{}, errors.New("module library sources are nil")
	}
	sourceSet, err := workspace.DiscoverIndexedSourceTree(sources, ".", modulePath)
	if err != nil {
		return Library{}, err
	}
	return Library{id: id, modulePath: modulePath, sources: sourceSet}, nil
}

// WithRequirements returns a copy with additional required host services for
// the specified packages. Keys are full import paths supplied by this library.
func (l Library) WithRequirements(requirements map[string][]HostCapability) (Library, error) {
	if l.sources == nil {
		return Library{}, errors.New("library has no sources")
	}
	paths, err := l.sources.PackagePaths()
	if err != nil {
		return Library{}, err
	}
	updated := l
	updated.requirements = make(map[string][]string, len(l.requirements)+len(requirements))
	maps.Copy(updated.requirements, l.requirements)
	for path, capabilities := range requirements {
		if _, ok := slices.BinarySearch(paths, path); !ok {
			return Library{}, fmt.Errorf("library %q does not provide package %q", l.id, path)
		}
		names, err := normalizeCapabilities(capabilities)
		if err != nil {
			return Library{}, fmt.Errorf("package %q: %w", path, err)
		}
		updated.requirements[path] = mergeCapabilities(l.requirements[path], names)
	}
	return updated, nil
}

func normalizeCapabilities(capabilities []HostCapability) ([]string, error) {
	names := make([]string, len(capabilities))
	for i, capability := range capabilities {
		name := strings.TrimSpace(string(capability))
		if name == "" {
			return nil, errors.New("host capability is empty")
		}
		names[i] = name
	}
	slices.Sort(names)
	for i := 1; i < len(names); i++ {
		if names[i] == names[i-1] {
			return nil, fmt.Errorf("duplicate host capability %q", names[i])
		}
	}
	return names, nil
}

// Library slices are immutable and may be shared by multiple packages.
func mergeCapabilities(existing, added []string) []string {
	if len(existing) == 0 {
		return added
	}
	if len(added) == 0 {
		return existing
	}
	names := slices.Concat(existing, added)
	slices.Sort(names)
	return slices.Compact(names)
}

// LibrarySet is an immutable collection of embedder-provided source libraries.
type LibrarySet struct {
	standards    []workspace.SourceSet
	modules      []workspace.SourceSet
	requirements map[string][]string
}

// NewLibrarySet requires distinct library IDs and module prefixes.
func NewLibrarySet(libraries ...Library) (*LibrarySet, error) {
	libraries = slices.Clone(libraries)
	slices.SortFunc(libraries, func(a, b Library) int {
		if a.modulePath != b.modulePath {
			return strings.Compare(a.modulePath, b.modulePath)
		}
		return strings.Compare(a.id, b.id)
	})
	set := &LibrarySet{}
	ids := make(map[string]struct{}, len(libraries))
	for i, library := range libraries {
		if library.sources == nil {
			return nil, errors.New("registered library has no sources")
		}
		if _, exists := ids[library.id]; exists {
			return nil, fmt.Errorf("duplicate registered library ID %q", library.id)
		}
		ids[library.id] = struct{}{}
		if library.modulePath == "" {
			set.standards = append(set.standards, library.sources)
		} else {
			if i > 0 && libraries[i-1].modulePath == library.modulePath {
				return nil, fmt.Errorf("module %q is registered more than once", library.modulePath)
			}
			set.modules = append(set.modules, library.sources)
		}
		if set.requirements == nil {
			set.requirements = maps.Clone(library.requirements)
			continue
		}
		for path, names := range library.requirements {
			set.requirements[path] = mergeCapabilities(set.requirements[path], names)
		}
	}
	return set, nil
}
