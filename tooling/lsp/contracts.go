package lsp

import (
	"context"
	"errors"
	"io/fs"
	"path"
	"path/filepath"
	"sort"
	"strings"

	protocol "go.lsp.dev/protocol"
	"go.lsp.dev/uri"

	"github.com/d7z-team/mini-go/compiler/language"
	"github.com/d7z-team/mini-go/compiler/workspace"
	"github.com/d7z-team/mini-go/tooling/mrpc"
)

// Contract buffers are independent of the Mini-Go import graph. Imports are
// resolved relative to the project, just like rpc generate.
type contractWorkspace struct {
	root    string
	fs      fs.FS
	store   *DocumentStore
	reports map[DocumentURI]contractReport
}

type contractReport struct {
	items        []Diagnostic
	files        map[string]mrpc.File
	dependencies map[string]bool
}

func (c *contractWorkspace) read(path string) (mrpc.Source, error) {
	if !fs.ValidPath(path) || !strings.HasSuffix(path, ".mrpc") {
		return mrpc.Source{}, fs.ErrInvalid
	}
	name := DocumentURI(uri.File(filepath.Join(c.root, filepath.FromSlash(path))).String())
	if d, ok := c.store.Document(name); ok {
		return mrpc.Source{Path: path, Text: d.Text}, nil
	}
	if c.fs == nil {
		return mrpc.Source{}, fs.ErrNotExist
	}
	b, err := workspace.ReadSourceFile(c.fs, path, c.store.Limits().MaxFileBytes)
	return mrpc.Source{Path: path, Text: string(b)}, err
}

func (s *ProtocolServer) changeContract(ctx context.Context, update language.DocumentUpdate) error {
	s.mu.Lock()
	if _, err := s.engineLocked(); err != nil {
		s.mu.Unlock()
		return err
	}
	c := &s.contracts
	id := update.Identity.URI
	var changed string
	if id != "" {
		u := uri.URI(id)
		name, err := filepath.Rel(c.root, u.FsPath())
		if !u.IsFile() || err != nil || !filepath.IsLocal(name) {
			s.mu.Unlock()
			return errors.New("contract outside workspace")
		}
		changed = filepath.ToSlash(name)
	}
	var err error
	switch update.Operation {
	case "open":
		err = c.store.Open(DocumentIdentity{URI: id, ModulePath: s.workspace.ModulePath, Path: changed}, update.Version, update.Text)
	case "change":
		err = c.store.Change(id, update.Version, update.Changes)
	case "suspend":
		c.store.Suspend(id, update.Version)
		delete(c.reports, id)
	case "close":
		err = c.store.Delete(id)
		delete(c.reports, id)
	}
	if err != nil {
		s.mu.Unlock()
		return err
	}
	var reports []protocol.PublishDiagnosticsParams
	if update.Operation == "close" || update.Operation == "suspend" {
		reports = append(reports, protocol.PublishDiagnosticsParams{URI: uri.URI(id), Diagnostics: []protocol.Diagnostic{}})
	}
	reports = append(reports, c.check(changed)...)
	s.mu.Unlock()
	if client, ok := protocol.ClientFromContext(ctx); ok {
		for i := range reports {
			if err := client.PublishDiagnostics(ctx, &reports[i]); err != nil {
				return err
			}
		}
	}
	return nil
}

// Check each affected namespace once. Previous dependencies catch removals
// and renames. The new namespace also covers buffers created before first save.
func (c *contractWorkspace) check(changed string) []protocol.PublishDiagnosticsParams {
	docs := c.store.Documents()
	open := make([]mrpc.Source, 0, len(docs))
	pending := make(map[string]Document, len(docs))
	for _, d := range docs {
		if d.Suspended {
			continue
		}
		pending[d.Identity.Path] = d
		open = append(open, mrpc.Source{Path: d.Identity.Path, Text: d.Text})
	}
	var namespace string
	if changed != "" {
		if src, err := c.read(changed); err == nil {
			namespace = src.Namespace()
		}
	}
	var reports []protocol.PublishDiagnosticsParams
	for _, src := range open {
		doc, ok := pending[src.Path]
		if !ok {
			continue
		}
		old := c.reports[doc.Identity.URI]
		if changed != "" && changed != src.Path && !old.dependencies[changed] &&
			(namespace == "" || path.Dir(changed) != path.Dir(src.Path) || old.files[src.Path].Namespace != namespace) {
			continue
		}
		group, diags, err := c.loadNamespace(src, open)
		for name := range group.files {
			d, ok := pending[name]
			if !ok {
				continue
			}
			delete(pending, name)
			group.items = c.diagnostics(d, group.files, diags, err)
			c.reports[d.Identity.URI] = group
			reports = append(reports, protocol.PublishDiagnosticsParams{
				URI: uri.URI(d.Identity.URI), Version: protocol.NewOptional(int32(d.Version)), Diagnostics: wireDiagnostics(group.items),
			})
		}
	}
	return reports
}

func (c *contractWorkspace) loadNamespace(src mrpc.Source, open []mrpc.Source) (contractReport, []mrpc.Diagnostic, error) {
	var entries []fs.DirEntry
	if c.fs != nil {
		entries, _ = fs.ReadDir(c.fs, path.Dir(src.Path))
	}
	roots, err := mrpc.NamespaceSources(src, entries, open, c.read)
	deps := make(map[string]bool)
	var catalog mrpc.Catalog
	var diags []mrpc.Diagnostic
	if err != nil {
		roots = []mrpc.Source{src}
	} else {
		catalog, diags, err = mrpc.LoadCatalog(roots, func(name string) (mrpc.Source, error) {
			deps[name] = true // A missing import can be created by a later edit.
			return c.read(name)
		})
	}
	files := make(map[string]mrpc.File, len(roots))
	for _, file := range catalog.Files {
		files[file.Path] = file
	}
	for _, root := range roots {
		deps[root.Path] = true
		if _, ok := files[root.Path]; !ok {
			// Keep navigation available while the catalog is invalid.
			files[root.Path], _ = mrpc.Parse(root)
		}
	}
	return contractReport{files: files, dependencies: deps}, diags, err
}

func (c *contractWorkspace) diagnostics(d Document, files map[string]mrpc.File, diags []mrpc.Diagnostic, loadErr error) []Diagnostic {
	if loadErr != nil {
		return []Diagnostic{{Severity: 1, Source: "mrpc", Code: "mrpc.import", Message: loadErr.Error()}}
	}
	var items []Diagnostic
	for _, diag := range diags {
		span := diag.Primary
		item := Diagnostic{Severity: 1, Source: "mrpc", Code: string(diag.Code), Message: diag.Message}
		if span.Start.File == d.Identity.Path {
			item.Range, _ = d.Index.Range(span.Start.Offset, span.End.Offset)
		} else {
			target := DocumentURI(uri.File(filepath.Join(c.root, span.Start.File)).String())
			if _, sibling := files[span.Start.File]; sibling {
				if _, open := c.store.Document(target); open {
					continue
				}
			}
			item.Message = span.Start.File + ": " + item.Message
			if dep, err := c.read(span.Start.File); err == nil {
				r, _ := NewLineIndex(dep.Text).Range(span.Start.Offset, span.End.Offset)
				item.RelatedInformation = []DiagnosticRelatedInformation{{Location: Location{URI: target, Range: r}, Message: diag.Message}}
			}
		}
		items = append(items, item)
	}
	return items
}

func contractSymbols(file mrpc.File) []DocumentSymbol {
	idx := NewLineIndex(file.Text)
	symbol := func(name string, kind int, span, ident mrpc.Span) DocumentSymbol {
		r, _ := idx.Range(span.Start.Offset, span.End.Offset)
		selected, _ := idx.Range(ident.Start.Offset, ident.End.Offset)
		return DocumentSymbol{Name: name, Kind: kind, Range: r, SelectionRange: selected}
	}
	var out []DocumentSymbol
	for _, v := range file.Enums {
		item := symbol(v.Name, 10, v.Span, v.NameSpan)
		for _, n := range v.Values {
			item.Children = append(item.Children, symbol(n.Name, 22, n.Span, n.NameSpan))
		}
		out = append(out, item)
	}
	for _, v := range file.Messages {
		item := symbol(v.Name, 23, v.Span, v.NameSpan)
		for _, f := range v.Fields {
			item.Children = append(item.Children, symbol(f.Name, 8, f.Span, f.NameSpan))
		}
		out = append(out, item)
	}
	methods := func(item DocumentSymbol, entries []mrpc.Method) {
		for _, m := range entries {
			item.Children = append(item.Children, symbol(m.Name, 6, m.Span, m.NameSpan))
		}
		out = append(out, item)
	}
	for _, v := range file.Services {
		methods(symbol(v.Name, 11, v.Span, v.NameSpan), v.Methods)
	}
	for _, v := range file.Resources {
		methods(symbol(v.Name, 5, v.Span, v.NameSpan), v.Methods)
	}
	return out
}

func (c *contractWorkspace) lookup(d Document, pos Position, complete bool) ([]Location, CompletionList) {
	off, err := d.Index.Offset(pos)
	if err != nil {
		return nil, CompletionList{}
	}
	start, end := off, off
	for start > 0 && isContractName(d.Text[start-1]) {
		start--
	}
	for end < len(d.Text) && isContractName(d.Text[end]) {
		end++
	}
	line := d.Text[strings.LastIndexByte(d.Text[:off], '\n')+1 : off]
	var result CompletionList
	before, prefix, quoted := strings.Cut(line, "\"")
	if fields := strings.Fields(before); complete && quoted && !strings.Contains(prefix, "\"") && len(fields) > 0 && fields[0] == "import" {
		dir, _ := path.Split(prefix)
		base := strings.TrimSuffix(dir, "/")
		if dir == "" {
			base = "."
		} else if !fs.ValidPath(base) {
			return nil, result
		}
		candidates := make(map[string]int)
		if c.fs != nil {
			entries, _ := fs.ReadDir(c.fs, base)
			for _, entry := range entries {
				name := entry.Name()
				if entry.IsDir() {
					if !strings.HasPrefix(name, ".") && name != "node_modules" {
						candidates[dir+name+"/"] = 19
					}
				} else if strings.HasSuffix(name, ".mrpc") {
					candidates[dir+name] = 17
				}
			}
		}
		for _, doc := range c.store.Documents() {
			if rel, ok := strings.CutPrefix(doc.Identity.Path, dir); ok {
				if next, _, nested := strings.Cut(rel, "/"); nested {
					candidates[dir+next+"/"] = 19
				} else {
					candidates[doc.Identity.Path] = 17
				}
			}
		}
		for name, kind := range candidates {
			if name != d.Identity.Path && strings.HasPrefix(name, prefix) {
				result.Items = append(result.Items, CompletionItem{Label: name, Kind: kind, InsertText: strings.TrimPrefix(name, dir)})
			}
		}
		return nil, sortedCompletions(result)
	}
	files := c.reports[d.Identity.URI].files
	name := d.Text[start:end]
	qualifier, member, qualified := strings.Cut(name, ".")
	for _, imp := range files[d.Identity.Path].Imports {
		if off >= imp.PathSpan.Start.Offset && off < imp.PathSpan.End.Offset {
			return []Location{{URI: DocumentURI(uri.File(filepath.Join(c.root, imp.Path)).String())}}, result
		}
		if qualified && imp.Alias == qualifier {
			src, err := c.read(imp.Path)
			if err != nil {
				return nil, result
			}
			file, _ := mrpc.Parse(src)
			files, name = map[string]mrpc.File{imp.Path: file}, member
			break
		}
	}
	for path, file := range files {
		for _, sym := range contractSymbols(file) {
			if sym.Name == name && !complete {
				dest := DocumentURI(uri.File(filepath.Join(c.root, path)).String())
				return []Location{{URI: dest, Range: sym.SelectionRange}}, result
			}
			if complete {
				result.Items = append(result.Items, CompletionItem{Label: sym.Name, Kind: 7})
			}
		}
	}
	return nil, sortedCompletions(result)
}

func sortedCompletions(result CompletionList) CompletionList {
	sort.Slice(result.Items, func(i, j int) bool { return result.Items[i].Label < result.Items[j].Label })
	return result
}

func isContractName(ch byte) bool {
	return ch == '.' || ch == '_' || ch >= '0' && ch <= '9' || ch >= 'A' && ch <= 'Z' || ch >= 'a' && ch <= 'z'
}
