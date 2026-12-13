package gen

import (
	"sort"

	"github.com/d7z-team/mini-go/tooling/mrpc"
)

// FinalMethod fixes data-only delivery from the declaring method's result schema.
func FinalMethod(catalog mrpc.Catalog, owner, name string) bool {
	var methods []mrpc.Method
	for _, file := range catalog.Files {
		for _, service := range file.Services {
			if service.Name == owner {
				methods = service.Methods
			}
		}
		for _, resource := range file.Resources {
			if resource.Name == owner {
				methods = resource.Methods
			}
		}
	}
	for _, method := range methods {
		if method.Name != name {
			continue
		}
		for _, result := range method.Results {
			if result.Type.Kind == mrpc.TypeName {
				resolved, err := catalog.ResolveType(result.Type)
				if err != nil || resolved.Kind == "resource" {
					return false
				}
			}
		}
		return true
	}
	return false
}

func wireType(owner mrpc.Catalog, typ mrpc.Type) (string, error) {
	if typ.Kind == mrpc.TypeName {
		resolved, err := owner.ResolveType(typ)
		if err != nil {
			return "", err
		}
		if resolved.Kind == "resource" {
			return resolved.Owner.ResourceTypeID(resolved.Name), nil
		}
	}
	return owner.CanonicalType(typ)
}

// ValueTypes prepares the transitive vocabulary used by a generated binding.
func ValueTypes(catalog mrpc.Catalog) ([]string, error) {
	types := make(map[string]bool)
	visited := make(map[string]bool)
	var visit func(mrpc.Catalog) error
	visit = func(owner mrpc.Catalog) error {
		if visited[owner.ContractID] {
			return nil
		}
		visited[owner.ContractID] = true
		var typeErr error
		visitTypes(owner, func(typ mrpc.Type) {
			if typeErr != nil {
				return
			}
			text, err := wireType(owner, typ)
			if err != nil {
				typeErr = err
				return
			}
			types[text] = true
		})
		if typeErr != nil {
			return typeErr
		}
		for _, file := range owner.Files {
			for _, item := range file.Enums {
				types[owner.Namespace+"."+item.Name] = true
			}
			for _, item := range file.Messages {
				types[owner.Namespace+"."+item.Name] = true
			}
			for _, item := range file.Resources {
				types[owner.ResourceTypeID(item.Name)] = true
			}
		}
		for _, dependency := range owner.Dependencies {
			if err := visit(dependency); err != nil {
				return err
			}
		}
		return nil
	}
	if err := visit(catalog); err != nil {
		return nil, err
	}
	values := make([]string, 0, len(types))
	for typ := range types {
		values = append(values, typ)
	}
	sort.Strings(values)
	return values, nil
}
