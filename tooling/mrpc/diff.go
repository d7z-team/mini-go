package mrpc

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
)

// Diff distinguishes contract changes from options that only affect generated code.
func Diff(before, after Catalog) string {
	var report strings.Builder
	// The loader resolves each import path once. Contract IDs omit generator options.
	seen := map[string]bool{}
	var visit func(string, Catalog, Catalog) bool
	visit = func(importPath string, a, b Catalog) bool {
		if changed, ok := seen[importPath]; ok {
			return changed
		}
		seen[importPath] = false
		var dependencies []string
		for _, path := range combinedKeys(a.Dependencies, b.Dependencies) {
			x, had := a.Dependencies[path]
			y, has := b.Dependencies[path]
			if !had || !has || visit(path, x, y) {
				dependencies = append(dependencies, path)
			}
		}
		sameContract := a.ContractID == b.ContractID
		if sameContract && len(dependencies) == 0 && maps.Equal(a.Options, b.Options) {
			return false
		}
		seen[importPath] = true
		fmt.Fprintf(&report, "namespace %s", a.Namespace)
		if a.Namespace != b.Namespace {
			fmt.Fprintf(&report, " -> %s", b.Namespace)
		}
		report.WriteByte('\n')
		for _, key := range combinedKeys(a.Options, b.Options) {
			if a.Options[key] != b.Options[key] {
				fmt.Fprintf(&report, "option %s changed\n", key)
			}
		}
		for _, path := range dependencies {
			fmt.Fprintf(&report, "dependency %s changed\n", path)
		}
		if sameContract {
			report.WriteString("contract ID unchanged\n")
		} else {
			fmt.Fprintf(&report, "contract %s -> %s\n", a.ContractID, b.ContractID)
			writeDeclarationDiff(&report, a, b)
		}
		fmt.Fprintf(&report, "regenerate %s\n", b.Namespace)
		return true
	}
	if !visit("", before, after) {
		return "no changes\n"
	}
	return report.String()
}

func writeDeclarationDiff(report *strings.Builder, before, after Catalog) {
	old, current := before.declarations(), after.declarations()
	for _, name := range combinedKeys(old, current) {
		prev, had := old[name]
		next, has := current[name]
		switch {
		case !had:
			fmt.Fprintf(report, "+ %s\n", name)
		case !has:
			fmt.Fprintf(report, "- %s\n", name)
		case !reflect.DeepEqual(prev, next):
			fmt.Fprintf(report, "~ %s\n", name)
		}
		resource, ok := strings.CutPrefix(name, "resource ")
		if !ok || strings.Contains(resource, ".") {
			continue
		}
		from, to := "-", "-"
		if had {
			from = before.ResourceTypeID(resource)
		}
		if has {
			to = after.ResourceTypeID(resource)
		}
		fmt.Fprintf(report, "resource identity %s %s -> %s\n", resource, from, to)
	}
}

func combinedKeys[V any](a, b map[string]V) []string {
	keys := slices.Collect(maps.Keys(a))
	for key := range b {
		if _, ok := a[key]; !ok {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys
}

func (c Catalog) declarations() map[string]any {
	material := c.material()
	out := make(map[string]any)
	for _, x := range material.Messages {
		out["message "+x.Name] = x
	}
	for _, x := range material.Enums {
		out["enum "+x.Name] = x
	}
	for _, group := range []struct {
		kind  string
		items []canonicalResourceType
	}{{"service ", material.Services}, {"resource ", material.Resources}} {
		for _, item := range group.items {
			out[group.kind+item.Name] = item.Name
			for _, m := range item.Methods {
				out[group.kind+item.Name+"."+m.Name] = m
			}
		}
	}
	return out
}
