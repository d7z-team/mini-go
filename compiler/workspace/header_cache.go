package workspace

import (
	"errors"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/d7z-team/mini-go/compiler/source"
	"github.com/d7z-team/mini-go/compiler/target"
)

type cachedPackageHeader struct {
	header      PackageHeader
	diagnostics []source.Diagnostic
}

func loadSnapshotHeader(snapshot SourceSnapshot, buildTarget target.Target, limits Limits) (cachedPackageHeader, error) {
	key := snapshotHeaderKey{target: strings.Join(buildTarget.Tags, "\x00"), maxSourceBytes: limits.MaxSourceBytes, maxTokens: limits.MaxTokens, maxDiagnostics: limits.MaxDiagnostics}
	snapshot.data.mu.RLock()
	cached, found := snapshot.data.headers[key]
	snapshot.data.mu.RUnlock()
	if found {
		return cached, nil
	}
	raw := snapshot.data.source
	// Test variants carry their test files as production inputs.
	raw.TestFiles = nil
	if len(raw.SourceCandidates) > 0 {
		raw.SourceCandidates = slices.DeleteFunc(slices.Clone(raw.SourceCandidates), func(c SourceCandidate) bool { return c.Test })
	}
	selected, diagnostics, err := selectPackage(raw, buildTarget)
	if err != nil || source.HasErrors(diagnostics) {
		return cachedPackageHeader{diagnostics: diagnostics}, err
	}
	for _, file := range snapshot.data.source.TestFiles {
		if ok, _ := target.MatchSource(file.Text, buildTarget); ok {
			selected.TestFiles = append(selected.TestFiles, file)
		}
	}
	if len(selected.Resources) > 0 {
		var patterns EmbedPatterns
		for _, file := range selected.Files {
			patterns = append(patterns, FileEmbedPatterns(file)...)
		}
		selected.Resources = slices.DeleteFunc(slices.Clone(selected.Resources), func(r ResourceFile) bool { return !patterns.Matches(r.Path) })
	}
	header, scannedDiagnostics := scanPackageHeader(ownSourceSnapshot(selected), limits)
	diagnostics = append(diagnostics, scannedDiagnostics...)
	value := cachedPackageHeader{header: header, diagnostics: diagnostics}
	snapshot.data.mu.Lock()
	if snapshot.data.headers == nil {
		snapshot.data.headers = make(map[snapshotHeaderKey]cachedPackageHeader)
	}
	if _, exists := snapshot.data.headers[key]; !exists {
		if len(snapshot.data.order) == 4 {
			delete(snapshot.data.headers, snapshot.data.order[0])
			snapshot.data.order = snapshot.data.order[1:]
		}
		snapshot.data.order = append(snapshot.data.order, key)
	}
	snapshot.data.headers[key] = value
	snapshot.data.mu.Unlock()
	return value, nil
}

func cloneDiagnostics(diagnostics []source.Diagnostic) []source.Diagnostic {
	out := append([]source.Diagnostic(nil), diagnostics...)
	for index := range out {
		out[index].Related = append([]source.RelatedDiagnostic(nil), out[index].Related...)
	}
	return out
}

// Loader reuses immutable package headers and dependency graphs for one source snapshot.
type Loader struct {
	sources   SourceSet
	target    target.Target
	limits    Limits
	mu        sync.RWMutex
	lastRoots string
	lastGraph *HeaderGraph
}

func NewLoader(sources SourceSet, buildTarget target.Target, limits Limits) (*Loader, error) {
	normalized, err := target.Normalize(buildTarget)
	if err != nil {
		return nil, err
	}
	return &Loader{
		sources: sources, target: normalized, limits: limits.Normalized(),
	}, nil
}

func (l *Loader) LoadHeadersForRoots(roots []string) (HeaderGraph, error) {
	if l == nil || l.sources == nil {
		return HeaderGraph{}, errors.New("nil workspace loader")
	}
	normalizedRoots := append([]string(nil), roots...)
	var err error
	for index, root := range normalizedRoots {
		normalizedRoots[index], err = normalizeModulePath(root)
		if err != nil {
			return HeaderGraph{}, err
		}
	}
	sort.Strings(normalizedRoots)
	normalizedRoots = slices.Compact(normalizedRoots)
	key := strings.Join(normalizedRoots, "\x00")
	l.mu.RLock()
	cached := l.lastGraph
	if l.lastRoots != key {
		cached = nil
	}
	l.mu.RUnlock()
	if cached != nil {
		return cached.Copy(), nil
	}
	graph, err := l.loadHeadersForRoots(normalizedRoots)
	if err != nil {
		return graph, err
	}
	l.mu.Lock()
	l.lastRoots, l.lastGraph = key, &graph
	l.mu.Unlock()
	return graph.Copy(), nil
}
