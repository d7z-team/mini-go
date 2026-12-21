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
		sameOptions := maps.Equal(a.Options, b.Options)
		if sameContract && len(dependencies) == 0 && sameOptions {
			return false
		}
		seen[importPath] = true
		fmt.Fprintf(&report, "namespace %s -> %s\n", a.Namespace, b.Namespace)
		for _, key := range combinedKeys(a.Options, b.Options) {
			if a.Options[key] != b.Options[key] {
				fmt.Fprintf(&report, "option %s changed\n", key)
			}
		}
		for _, path := range dependencies {
			fmt.Fprintf(&report, "dependency %s changed\n", path)
		}
		if sameContract {
			fmt.Fprintf(&report, "contract unchanged, old binding accepted, regenerate %s\n", b.Namespace)
			return true
		}

		fmt.Fprintf(&report, "contract %s -> %s\n", a.ContractID, b.ContractID)
		review := a.Namespace != b.Namespace || len(dependencies) > 0 || !sameOptions
		old, current := a.declarations(), b.declarations()
		for _, name := range combinedKeys(old, current) {
			prev, had := old[name]
			next, has := current[name]
			switch {
			case !had:
				fmt.Fprintf(&report, "+ %s\n", name)
			case !has:
				fmt.Fprintf(&report, "- %s\n", name)
				review = true
			case !reflect.DeepEqual(prev, next):
				fmt.Fprintf(&report, "~ %s\n", name)
				review = true
			}
			if resource, ok := strings.CutPrefix(name, "resource "); ok && !strings.Contains(resource, ".") {
				from, to := "-", "-"
				if had {
					from = a.ResourceTypeID(resource)
				}
				if has {
					to = b.ResourceTypeID(resource)
				}
				fmt.Fprintf(&report, "resource identity %s %s -> %s\n", resource, from, to)
			}
		}
		if review {
			report.WriteString("source: review callers and providers\n")
		} else {
			report.WriteString("source: existing caller signatures unchanged, update providers\n")
		}
		fmt.Fprintf(&report, "old binding: incompatible, regenerate %s\n", b.Namespace)
		return true
	}
	if !visit("", before, after) {
		return "contract unchanged, old binding accepted\n"
	}
	return report.String()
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
