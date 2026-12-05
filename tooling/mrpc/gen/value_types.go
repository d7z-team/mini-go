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
		var add func(mrpc.Type) error
		add = func(typ mrpc.Type) error {
			text, err := owner.CanonicalType(typ)
			if err != nil {
				return err
			}
			if typ.Kind == mrpc.TypeName {
				if resolved, resolveErr := owner.ResolveType(typ); resolveErr == nil && resolved.Kind == "resource" {
					text = resolved.Owner.ResourceTypeID(resolved.Name)
				}
			}
			types[text] = true
			if typ.Key != nil {
				if err := add(*typ.Key); err != nil {
					return err
				}
			}
			if typ.Elem != nil {
				if err := add(*typ.Elem); err != nil {
					return err
				}
			}
			return nil
		}
		methods := func(methods []mrpc.Method) error {
			for _, method := range methods {
				for _, field := range append(append([]mrpc.Field(nil), method.Params...), method.Results...) {
					if err := add(field.Type); err != nil {
						return err
					}
				}
			}
			return nil
		}
		for _, file := range owner.Files {
			for _, item := range file.Enums {
				types[owner.Namespace+"."+item.Name] = true
			}
			for _, item := range file.Messages {
				types[owner.Namespace+"."+item.Name] = true
				for _, field := range item.Fields {
					if err := add(field.Type); err != nil {
						return err
					}
				}
			}
			for _, item := range file.Resources {
				types[owner.ResourceTypeID(item.Name)] = true
				if err := methods(item.Methods); err != nil {
					return err
				}
			}
			for _, item := range file.Services {
				if err := methods(item.Methods); err != nil {
					return err
				}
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
