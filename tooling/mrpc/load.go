package mrpc

import (
	"errors"
	"fmt"
)

// SourceResolver loads the exact path used by one MRPC import.
type SourceResolver func(path string) (Source, error)

// LoadCatalog parses and validates one namespace and its transitive imports.
// Root sources may contain multiple files; each imported path resolves to one
// source file that may in turn import other contracts.
func LoadCatalog(roots []Source, resolve SourceResolver) (Catalog, []Diagnostic, error) {
	if len(roots) == 0 {
		return Catalog{}, nil, errors.New("MRPC catalog has no root sources")
	}
	loaded := make(map[string]Catalog)
	visiting := make(map[string]bool)
	var loadImport func(string) (Catalog, []Diagnostic, error)
	loadImport = func(path string) (Catalog, []Diagnostic, error) {
		if catalog, ok := loaded[path]; ok {
			return catalog, nil, nil
		}
		if visiting[path] {
			return Catalog{}, nil, fmt.Errorf("MRPC import cycle includes %q", path)
		}
		visiting[path] = true
		defer delete(visiting, path)
		if resolve == nil {
			return Catalog{}, nil, errors.New("MRPC imports require a source resolver")
		}
		source, err := resolve(path)
		if err != nil {
			return Catalog{}, nil, fmt.Errorf("resolve MRPC import %q: %w", path, err)
		}
		catalog, diagnostics, err := loadNamespace([]Source{source}, loadImport)
		if err != nil || HasErrors(diagnostics) {
			return Catalog{}, diagnostics, err
		}
		loaded[path] = catalog
		return catalog, nil, nil
	}
	return loadNamespace(roots, loadImport)
}

func loadNamespace(sources []Source, loadImport func(string) (Catalog, []Diagnostic, error)) (Catalog, []Diagnostic, error) {
	files := make([]File, len(sources))
	for i, source := range sources {
		file, diagnostics := Parse(source)
		if HasErrors(diagnostics) {
			return Catalog{}, diagnostics, nil
		}
		files[i] = file
	}
	if diagnostics := Validate(files); HasErrors(diagnostics) {
		return Catalog{}, diagnostics, nil
	}
	dependencies := make(map[string]Catalog)
	for _, file := range files {
		for _, imported := range file.Imports {
			dependency, checked, err := loadImport(imported.Path)
			if err != nil || HasErrors(checked) {
				return Catalog{}, checked, err
			}
			dependencies[imported.Path] = dependency
		}
	}
	catalog := buildCatalog(files, dependencies)
	if diagnostics := ValidateDependencies(catalog, dependencies); HasErrors(diagnostics) {
		return Catalog{}, diagnostics, nil
	}
	return catalog, nil, nil
}
