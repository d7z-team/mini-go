package workspace

import (
	"encoding/hex"
	"errors"
	"sync"

	"github.com/d7z-team/mini-go/compiler/identity"
	"github.com/d7z-team/mini-go/compiler/source"
)

// SourceSnapshot owns normalized immutable source and bounded header facts.
// SourceSet implementations can supply PackageSnapshot to share this ownership.
type SourceSnapshot struct{ data *sourceSnapshotData }

type sourceSnapshotData struct {
	source      SourcePackage
	identity    string
	contentHash string
	mu          sync.RWMutex
	headers     map[snapshotHeaderKey]cachedPackageHeader
	order       []snapshotHeaderKey
}

type snapshotHeaderKey struct {
	target                                    string
	maxSourceBytes, maxTokens, maxDiagnostics int
}

func FreezeSourcePackage(pkg SourcePackage) (SourceSnapshot, error) {
	owned, err := normalizePackage(pkg)
	if err != nil {
		return SourceSnapshot{}, err
	}
	return ownSourceSnapshot(owned), nil
}

func ownSourceSnapshot(pkg SourcePackage) SourceSnapshot {
	contentHash := packageContentHash(pkg)
	hash := identity.New("minigo.source-snapshot.v1")
	for _, text := range []string{pkg.ID.String(), pkg.ModulePath, contentHash, source.HashFiles(pkg.TestFiles)} {
		hash.String(text)
	}
	for _, file := range pkg.Files {
		hash.Bool(pkg.isBuiltinFile(file))
	}
	hash.Uint(uint64(len(pkg.SelectionTarget.Tags)))
	for _, tag := range pkg.SelectionTarget.Tags {
		hash.String(tag)
	}
	hash.Uint(uint64(len(pkg.SourceCandidates)))
	for _, candidate := range pkg.SourceCandidates {
		hash.String(candidate.Path)
		hash.String(candidate.Hash)
		hash.Uint(uint64(candidate.Size))
		hash.Bool(candidate.Selected)
		hash.Bool(candidate.Test)
	}
	sum, _ := hash.Sum()
	return SourceSnapshot{data: &sourceSnapshotData{source: pkg, contentHash: contentHash, identity: hex.EncodeToString(sum[:])}}
}

func (snapshot SourceSnapshot) Identity() string {
	if snapshot.data == nil {
		return ""
	}
	return snapshot.data.identity
}

func (snapshot SourceSnapshot) Copy() SourcePackage {
	if snapshot.data == nil {
		return SourcePackage{}
	}
	return clonePackage(snapshot.data.source)
}

// A test root and an ordinary import share file reads, but their sources and
// embedded resources may differ. Cache each immutable projection separately.
type packageSnapshots struct {
	production, tests cachedSource
}

type cachedSource struct {
	once     sync.Once
	snapshot SourceSnapshot
	err      error
}

func (p *packageSnapshots) load(tests bool, build func() (SourceSnapshot, error)) (SourceSnapshot, bool, error) {
	entry := &p.production
	if tests {
		entry = &p.tests
	}
	entry.once.Do(func() { entry.snapshot, entry.err = build() })
	return entry.snapshot, entry.snapshot.data != nil || entry.err != nil, entry.err
}

// PackageWithTests includes test files and resources for a test root.
func PackageWithTests(set SourceSet, module string) (SourcePackage, bool, error) {
	snapshot, found, err := loadSourceSnapshot(set, module, true)
	return snapshot.Copy(), found, err
}

func loadSourceSnapshot(set SourceSet, module string, tests bool) (SourceSnapshot, bool, error) {
	if set == nil {
		return SourceSnapshot{}, false, errors.New("nil source set")
	}
	if provider, ok := set.(interface {
		snapshot(string, bool) (SourceSnapshot, bool, error)
	}); ok {
		return provider.snapshot(module, tests)
	}
	if provider, ok := set.(interface {
		PackageSnapshot(string) (SourceSnapshot, bool, error)
	}); ok {
		snapshot, found, err := provider.PackageSnapshot(module)
		if err == nil && found && snapshot.data == nil {
			err = errors.New("source set returned an empty snapshot")
		}
		return snapshot, found, err
	}
	pkg, found, err := set.Package(module)
	if err != nil || !found {
		return SourceSnapshot{}, found, err
	}
	snapshot, err := FreezeSourcePackage(pkg)
	return snapshot, true, err
}
