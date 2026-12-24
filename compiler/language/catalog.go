package language

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/d7z-team/mini-go/compiler/ast"
	"github.com/d7z-team/mini-go/compiler/parser"
	"github.com/d7z-team/mini-go/compiler/source"
	"github.com/d7z-team/mini-go/compiler/target"
	"github.com/d7z-team/mini-go/compiler/token"
	"github.com/d7z-team/mini-go/compiler/workspace"
)

// Keep only names, import edges and positions for closed files. No syntax or
// semantic trees are retained by the declaration index.
type fileOutline struct {
	module       string
	tests, types bool
	imports      []string
	symbols      []SymbolInformation
}

func (e *Engine) outlinesFor(ctx context.Context, include func(string) bool, visit func(fileOutline)) error {
	for module := range e.editable {
		if err := ctx.Err(); err != nil {
			return err
		}
		files, err := workspace.SourceFiles(e.documents, module, func(name string) bool {
			if !include(name) {
				return false
			}
			uri := e.uriFor(module, name)
			if _, open := e.store.documents[uri]; open {
				return false
			}
			if cached, ok := e.outlines.Load(uri); ok {
				visit(cached.(fileOutline))
				return false
			}
			return true
		})
		if err != nil {
			return err
		}
		for _, file := range files {
			if err := ctx.Err(); err != nil {
				return err
			}
			uri := e.uriFor(module, file.Path)
			if selected, _ := target.MatchSource(file.Text, e.target); !selected && (e.script == nil || !e.script(file.Path)) {
				e.outlines.Store(uri, fileOutline{})
				continue
			}
			entry := outline(module, uri, file)
			e.outlines.Store(uri, entry)
			visit(entry)
		}
	}
	for id, d := range e.store.documents {
		if !d.Open || d.Suspended || !include(d.Identity.Path) {
			continue
		}
		if selected, _ := target.MatchSource(d.Text, e.target); !selected && !d.Identity.Script {
			continue
		}
		visit(outline(d.Identity.ModulePath, id, source.File{Path: d.Identity.Path, Text: d.Text}))
	}
	return nil
}

func outline(module string, uri DocumentURI, file source.File) fileOutline {
	out := fileOutline{module: module, tests: strings.HasSuffix(file.Path, "_test.mgo")}
	doc := parser.ParseDocument(module, file.Path, file.Text)
	index := NewLineIndex(file.Text)
	add := func(id ast.Identifier, kind int) {
		if id.Text == "" || id.Text == "_" {
			return
		}
		selected, err := index.Range(id.Span.Start.Offset, id.Span.End.Offset)
		if err == nil {
			out.symbols = append(out.symbols, SymbolInformation{Name: strings.Clone(id.Text), Kind: kind, ContainerName: module, Location: Location{URI: uri, Range: selected}})
		}
	}
	for _, f := range doc.Program.Files {
		for _, decl := range f.Decls {
			switch decl.Kind {
			case ast.DeclImport:
				out.imports = append(out.imports, strings.Clone(decl.Import.Path))
			case ast.DeclInstruction:
				add(decl.Instruction.NameID, 12)
			case ast.DeclFunc:
				if decl.Func.Receiver != nil {
					add(decl.Func.NameID, 6)
				} else {
					add(decl.Func.NameID, 12)
				}
			case ast.DeclType:
				out.types = true
				kind := 5
				switch decl.Type.Type.Kind {
				case ast.TypeStruct:
					kind = 23
				case ast.TypeInterface:
					kind = 11
				}
				add(decl.Type.NameID, kind)
			case ast.DeclVar:
				for _, id := range decl.Var.NameIDs {
					add(id, 13)
				}
			case ast.DeclConst:
				for _, id := range decl.Const.NameIDs {
					add(id, 14)
				}
			}
		}
	}
	return out
}

// SearchSymbols answers workspace and test discovery queries without changing
// the currently published set of diagnostics.
func (e *Engine) SearchSymbols(ctx context.Context, query string, testsOnly bool) ([]SymbolInformation, error) {
	if e.editable == nil {
		return e.WorkspaceSymbols(query), nil
	}
	query = strings.ToLower(strings.TrimSpace(query))
	var result []SymbolInformation
	err := e.outlinesFor(ctx, func(name string) bool { return !testsOnly || strings.HasSuffix(name, "_test.mgo") }, func(file fileOutline) {
		for _, symbol := range file.symbols {
			if strings.Contains(strings.ToLower(symbol.Name), query) {
				result = append(result, symbol)
			}
		}
	})
	slices.SortFunc(result, func(a, b SymbolInformation) int {
		if a.Name != b.Name {
			return strings.Compare(a.Name, b.Name)
		}
		return strings.Compare(string(a.Location.URI), string(b.Location.URI))
	})
	return result, err
}

// SymbolOperation determines which packages can contribute to a query.
type SymbolOperation uint8

const (
	QueryReferences SymbolOperation = iota
	QueryImplementation
	QueryRename
)

// SymbolQuery extends an editor snapshot only for a global operation. Local
// references stay in their lexical scope. Interfaces may have implementations
// in packages which never import the interface's declaring package.
func (e *Engine) SymbolQuery(ctx context.Context, uri DocumentURI, pos Position, operation SymbolOperation) (*Engine, error) {
	if e.editable == nil {
		return e, nil
	}
	implementation := operation == QueryImplementation
	occ, ok := e.occurrence(uri, pos)
	if !ok || !implementation && (occ.Key == "" || strings.HasPrefix(occ.Key, "object|") || strings.HasPrefix(occ.Key, "label|")) {
		return e, nil
	}
	owner := occ.ModulePath
	if def, found := e.snapshot.definition(occ.Key); found {
		doc := e.snapshot.documents[def.URI]
		if doc.Identity.Script && !implementation {
			return e, nil
		}
		owner = doc.Identity.ModulePath
	}
	exported := token.IsExportedName(occ.Name.Text)
	if !implementation && !exported && !e.editable[owner] {
		return e, nil
	}
	reverse := map[string][]string{}
	tests := map[string]bool{}
	roots := map[string]bool{}
	err := e.outlinesFor(ctx, func(name string) bool {
		return (implementation || exported || strings.HasSuffix(name, "_test.mgo")) && (e.script == nil || !e.script(name))
	}, func(f fileOutline) {
		if f.tests {
			tests[f.module] = true
		}
		if implementation && f.types {
			roots[f.module] = true
		}
		if implementation {
			return
		}
		for _, dep := range f.imports {
			reverse[dep] = append(reverse[dep], f.module)
		}
	})
	if err != nil {
		return nil, err
	}
	if !implementation {
		roots[owner] = true
		queue := []string{owner}
		for len(queue) > 0 {
			m := queue[0]
			queue = queue[1:]
			for _, importer := range reverse[m] {
				if !roots[importer] {
					roots[importer] = true
					queue = append(queue, importer)
				}
			}
		}
	}
	// Unrelated broken buffers cannot affect a rename. Searches additionally
	// include active documents, such as standalone scripts and dependencies.
	for module := range roots {
		roots[module] = tests[module]
	}
	if operation != QueryRename {
		missing := false
		for module, test := range roots {
			if _, checked := e.snapshot.packages[module]; !checked || test {
				missing = true
				break
			}
		}
		if !missing {
			return e, nil
		}
		for module, test := range e.activeRoots() {
			roots[module] = roots[module] || test
		}
		id := e.snapshot.documents[uri].Identity
		roots[id.ModulePath] = roots[id.ModulePath] || strings.HasSuffix(id.Path, "_test.mgo")
	}
	view, err := e.Query(ctx, roots)
	if err != nil {
		return nil, err
	}
	if operation == QueryRename && (view.snapshot.partial || source.HasErrors(view.snapshot.checked.Diagnostics) || source.HasErrors(view.snapshot.workspaceDiagnostics)) {
		return nil, errors.New("cannot rename while affected packages have incomplete analysis")
	}
	return view, nil
}
