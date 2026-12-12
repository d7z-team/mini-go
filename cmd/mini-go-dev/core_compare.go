package main

import (
	"cmp"
	"encoding/json"
	"slices"
)

func compareSnapshots(want, got snapshot) []difference {
	gotPackages := make(map[string]apiPackage, len(got.Packages))
	for _, pkg := range got.Packages {
		gotPackages[pkg.Path] = pkg
	}
	out := []difference{}
	for _, expected := range want.Packages {
		actual, present := gotPackages[expected.Path]
		if !present {
			out = append(out, difference{Package: expected.Path, Code: "missing_package"})
			continue
		}
		delete(gotPackages, expected.Path)
		// All declarations in a Go package share the package namespace.
		remaining := make(map[string]*apiDeclaration, len(expected.Declarations))
		for i := range expected.Declarations {
			d := &expected.Declarations[i]
			remaining[d.Name] = d
		}
		for _, declaration := range actual.Declarations {
			baseline := remaining[declaration.Name]
			if baseline == nil || baseline.Kind != declaration.Kind {
				// Mini-Go exposes reference equality without exposing host addresses.
				if expected.Path == "reflect" && declarationMatches(apiDeclaration{Kind: "func", Name: "SameReference", Type: "function(reflect.Value, reflect.Value) Bool"}, declaration, true) {
					continue
				}
				out = append(out, difference{Package: expected.Path, Kind: declaration.Kind, Name: declaration.Name, Code: "extra"})
				continue
			}
			delete(remaining, declaration.Name)
			if !declarationMatches(*baseline, declaration, expected.Complete) {
				wantJSON, _ := json.Marshal(baseline)
				gotJSON, _ := json.Marshal(declaration)
				out = append(out, difference{Package: expected.Path, Kind: declaration.Kind, Name: declaration.Name, Code: "mismatch", Want: string(wantJSON), Got: string(gotJSON)})
			}
		}
		for _, declaration := range remaining {
			// The three layout builtins form the required subset of unsafe.
			if expected.Complete || expected.Path == "unsafe" && declaration.Kind == "func" {
				out = append(out, difference{Package: expected.Path, Kind: declaration.Kind, Name: declaration.Name, Code: "missing"})
			}
		}
	}
	for path := range gotPackages {
		out = append(out, difference{Package: path, Code: "extra_package"})
	}
	slices.SortFunc(out, func(a, b difference) int {
		return cmp.Or(cmp.Compare(a.Package, b.Package), cmp.Compare(a.Name, b.Name), cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Code, b.Code))
	})
	return out
}

func declarationMatches(expected, actual apiDeclaration, complete bool) bool {
	if expected.Kind != actual.Kind || expected.Name != actual.Name || expected.Type != actual.Type ||
		expected.Alias != actual.Alias || expected.Untyped != actual.Untyped || expected.Exact != actual.Exact ||
		!slices.EqualFunc(expected.TypeParams, actual.TypeParams, equalField) {
		return false
	}
	if complete {
		return slices.EqualFunc(expected.Fields, actual.Fields, equalField) &&
			slices.EqualFunc(expected.Methods, actual.Methods, equalField)
	}
	return fieldsAreSubset(expected.Fields, actual.Fields) &&
		fieldsAreSubset(expected.Methods, actual.Methods)
}

func equalField(a, b apiField) bool {
	return a.Name == b.Name && a.Type == b.Type && a.Tag == b.Tag &&
		a.Embedded == b.Embedded && a.Variadic == b.Variadic &&
		slices.EqualFunc(a.TypeParams, b.TypeParams, equalField)
}

func fieldsAreSubset(expected, actual []apiField) bool {
	if len(actual) == 0 {
		return true
	}
	available := make(map[string]apiField, len(expected))
	for _, field := range expected {
		available[field.Name] = field
	}
	for _, field := range actual {
		if want, ok := available[field.Name]; !ok || !equalField(want, field) {
			return false
		}
	}
	return true
}
