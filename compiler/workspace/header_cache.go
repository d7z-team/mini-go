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
	source      SourcePackage
	header      PackageHeader
	diagnostics []source.Diagnostic
}

type packageHeaderCache struct {
	mu     sync.RWMutex
	values map[string]cachedPackageHeader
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
	selected, diagnostics, err := selectPackage(raw, buildTarget)
	if err != nil || source.HasErrors(diagnostics) {
		return cachedPackageHeader{source: raw, diagnostics: diagnostics}, err
	}
	header, scannedDiagnostics := scanPackageHeader(ownSourceSnapshot(selected), limits)
	diagnostics = append(diagnostics, scannedDiagnostics...)
	value := cachedPackageHeader{source: raw, header: header, diagnostics: diagnostics}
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

func (l *Loader) loadPackageHeader(modulePath string) (SourcePackage, PackageHeader, []source.Diagnostic, bool, error) {
	l.headers.mu.RLock()
	cached, found := l.headers.values[modulePath]
	l.headers.mu.RUnlock()
	if found {
		return cached.source, cached.header, cloneDiagnostics(cached.diagnostics), true, nil
	}
	snapshot, found, err := loadSourceSnapshot(l.sources, modulePath)
	if err != nil || !found {
		return SourcePackage{}, PackageHeader{}, nil, found, err
	}
	cached, err = loadSnapshotHeader(snapshot, l.target, l.limits)
	if err != nil {
		return SourcePackage{}, PackageHeader{}, nil, true, err
	}
	l.headers.mu.Lock()
	l.headers.values[modulePath] = cached
	l.headers.mu.Unlock()
	return cached.source, cached.header, cloneDiagnostics(cached.diagnostics), true, nil
}

func clonePackageHeader(header PackageHeader) PackageHeader {
	header.Source = clonePackage(header.Source)
	header.Candidates = append([]SourceCandidate(nil), header.Candidates...)
	header.Imports = append([]string(nil), header.Imports...)
	header.importSpans = cloneImportSpans(header.importSpans)
	return header
}

func cloneImportSpans(spans map[string]source.Span) map[string]source.Span {
	if len(spans) == 0 {
		return nil
	}
	cloned := make(map[string]source.Span, len(spans))
	for modulePath, span := range spans {
		cloned[modulePath] = span
	}
	return cloned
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
	headers   *packageHeaderCache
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
		sources: sources, target: normalized, limits: normalizeLimits(limits),
		headers: &packageHeaderCache{values: make(map[string]cachedPackageHeader)},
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
