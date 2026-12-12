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
	hash := identity.New("minigo.source-snapshot.v3")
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

func loadSourceSnapshot(set SourceSet, module string) (SourceSnapshot, bool, error) {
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
