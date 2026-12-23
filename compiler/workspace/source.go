package workspace

import (
	"fmt"
	"sort"
	"strings"

	"github.com/d7z-team/mini-go/compiler/source"
	"github.com/d7z-team/mini-go/compiler/target"
)

type SourceSet interface {
	PackagePaths() ([]string, error)
	Package(modulePath string) (SourcePackage, bool, error)
}

type SourcePackage struct {
	// Immutable file hashes retain provenance through standard library composition.
	builtinFiles     map[string]string
	ID               PackageID
	ModulePath       string
	Files            []source.File
	TestFiles        []source.File
	Resources        []ResourceFile
	SelectionTarget  target.Target
	SourceCandidates []SourceCandidate
}

func (pkg *SourcePackage) addFile(file source.File) {
	if isTestFile(file.Path) {
		pkg.TestFiles = append(pkg.TestFiles, file)
	} else {
		pkg.Files = append(pkg.Files, file)
	}
}

func (pkg SourcePackage) isBuiltinFile(file source.File) bool {
	return pkg.ID.Namespace == "std" && pkg.ID.Path == pkg.ModulePath &&
		file.Hash != "" && pkg.builtinFiles[file.Path] == file.Hash
}

// ResourceFile is immutable package-relative data available to //go:embed.
type ResourceFile struct {
	Path string
	Data []byte
	Hash string
}

// SourceCandidate records target selection material for one source file.
type SourceCandidate struct {
	Path     string
	Hash     string
	Size     int
	Selected bool
	Test     bool
}

type MemorySourceSet struct {
	packages map[string]SourceSnapshot
	paths    []string
}

func NewMemorySourceSet(packages []SourcePackage) (MemorySourceSet, error) {
	return newMemorySourceSet(packages, false)
}

func newMemorySourceSet(packages []SourcePackage, ownedResources bool) (MemorySourceSet, error) {
	out := MemorySourceSet{packages: make(map[string]SourceSnapshot, len(packages))}
	for _, source := range packages {
		pkg, err := normalizePackageResources(source, ownedResources)
		if err != nil {
			return MemorySourceSet{}, err
		}
		if _, exists := out.packages[pkg.ModulePath]; exists {
			return MemorySourceSet{}, fmt.Errorf("duplicate source package %q", pkg.ModulePath)
		}
		out.packages[pkg.ModulePath] = ownSourceSnapshot(pkg)
		out.paths = append(out.paths, pkg.ModulePath)
	}
	sort.Strings(out.paths)
	return out, nil
}

func (s MemorySourceSet) PackagePaths() ([]string, error) {
	return append([]string(nil), s.paths...), nil
}

func (s MemorySourceSet) Package(modulePath string) (SourcePackage, bool, error) {
	snapshot, found, err := s.PackageSnapshot(modulePath)
	return snapshot.Copy(), found, err
}

func (s MemorySourceSet) PackageSnapshot(modulePath string) (SourceSnapshot, bool, error) {
	pkg, ok := s.packages[strings.TrimSpace(modulePath)]
	if !ok {
		return SourceSnapshot{}, false, nil
	}
	return pkg, true, nil
}
