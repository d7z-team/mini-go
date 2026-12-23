package language

import (
	"path"
	"strconv"
	"strings"

	"github.com/d7z-team/mini-go/compiler/workspace"
)

func (e *Engine) importPaths(d Document, offset int) ([]CompletionItem, bool) {
	line := d.Text[strings.LastIndexByte(d.Text[:offset], '\n')+1 : offset]
	before, prefix, found := strings.Cut(line, "\"")
	if !found || strings.Contains(prefix, "\"") {
		return nil, false
	}
	if !strings.HasPrefix(strings.TrimSpace(before), "import ") && !strings.HasPrefix(strings.TrimSpace(line), "import ") {
		header := d.Text[:offset]
		if strings.LastIndex(header, "import (") <= strings.LastIndexByte(header, ')') {
			return nil, false
		}
	}
	var items []CompletionItem
	paths, _ := e.baseSource.PackagePaths()
	for _, module := range paths {
		if module != d.Identity.ModulePath && strings.HasPrefix(module, prefix) && !workspace.IsPrivateStandardPath(module) && !strings.Contains("/"+module+"/", "/internal/") {
			items = append(items, CompletionItem{Label: module, Kind: 9, InsertText: strings.TrimPrefix(module, prefix[:strings.LastIndexByte(prefix, '/')+1])})
		}
	}
	return items, true
}

func (e *Engine) importCandidates(d Document, prefix string, exact bool) []CompletionItem {
	pkg := e.snapshot.packages[e.snapshot.analysisModule(d)]
	skip := map[string]bool{d.Identity.ModulePath: true}
	var pos Position
	for _, file := range pkg.Checked.Program.Files {
		if file.Path != d.Identity.Path {
			continue
		}
		end := file.PackageID.Span.End.Offset
		if end <= 0 || end > len(d.Text) {
			return nil
		}
		if i := strings.IndexAny(d.Text[end:], ";\n"); i >= 0 {
			end += i + 1
		}
		pos, _ = d.Index.Position(end)
		for _, decl := range file.Decls {
			if decl.Import != nil {
				skip[decl.Import.Path] = true
			}
		}
	}
	if pos == (Position{}) {
		return nil
	}
	paths, _ := e.baseSource.PackagePaths()
	var items []CompletionItem
	for _, module := range paths {
		if skip[module] || workspace.IsPrivateStandardPath(module) || strings.Contains("/"+module+"/", "/internal/") {
			continue
		}
		name := path.Base(module)
		if strings.HasPrefix(name, "v") {
			if _, err := strconv.Atoi(name[1:]); err == nil {
				name = path.Base(path.Dir(module))
			}
		}
		if dep := e.snapshot.packages[module].Checked.Info; dep != nil {
			name = dep.Package
		} else {
			if !strings.HasPrefix(name, prefix) || exact && name != prefix {
				continue
			}
			pkg, ok, err := e.baseSource.Package(module)
			if !ok || err != nil {
				continue
			}
			selected, _, err := workspace.SelectPackage(pkg, e.target)
			if err != nil {
				continue
			}
			header, _, err := workspace.ScanPackageHeader(selected)
			if err != nil {
				continue
			}
			name = header.Package
		}
		if name == "main" || !strings.HasPrefix(name, prefix) || exact && name != prefix {
			continue
		}
		text := "import " + strconv.Quote(module) + "\n"
		items = append(items, CompletionItem{Label: name, Kind: 9, Detail: module, SortText: "~" + name, AdditionalTextEdits: []TextEdit{{Range: Range{Start: pos, End: pos}, NewText: text}}})
	}
	return items
}
