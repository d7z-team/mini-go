// Package specialize instantiates checked generic declarations for concrete uses.
package specialize

import (
	"context"
	"slices"
	"sort"
	"strings"

	"github.com/d7z-team/mini-go/compiler/ast"
	"github.com/d7z-team/mini-go/compiler/cache"
	check "github.com/d7z-team/mini-go/compiler/semantic"
	"github.com/d7z-team/mini-go/compiler/source"
	"github.com/d7z-team/mini-go/compiler/types"
)

type genericDecl struct {
	decl             ast.Decl
	file             string
	typeParams       []ast.TypeParam
	receiverBindings map[string]ast.TypeExpr
	imports          []ast.ImportDecl
	importAlias      string
	namedTypes       map[string]ast.TypeExpr
}

type genericTypeInstance struct {
	base string
	args []ast.TypeExpr
	ref  types.TypeRef
}

type specializedDecl struct {
	decl    ast.Decl
	file    string
	imports []ast.ImportDecl
}

type localTypeDeclaration struct {
	decl *ast.TypeDecl
	file string
	span source.Span
}

type genericSpecializer struct {
	context          context.Context
	info             *check.ProgramInfo
	functions        map[string]genericDecl
	types            map[string]genericDecl
	methods          map[string][]genericDecl
	generated        map[string]string
	activeDecl       map[string]string
	output           []specializedDecl
	diagnostics      *source.DiagnosticCollector
	maxInstances     int
	importPaths      map[string]string
	importedFiles    map[string]ast.File
	typeDefs         map[string]ast.TypeExpr
	typeAliases      map[string]ast.TypeExpr
	methodSets       map[string]map[string]ast.FuncDecl
	generatedFunc    map[string]ast.FuncDecl
	typeInstances    map[string]genericTypeInstance
	identityTypes    *types.TypeTable
	liftedTypes      map[string]string
	localTypes       map[string]localTypeDeclaration
	currentFile      string
	dependencyTypes  map[string]*types.TypeTable
	valueTypes       map[check.ObjectID]ast.TypeExpr
	templateScopes   []map[string]ast.TypeExpr
	activeAlias      string
	activeNamedTypes map[string]ast.TypeExpr
	resultFields     []ast.Field
}

// Apply removes generic declarations by validating and materializing every
// source-level instantiation before ordinary semantic checking and emit.
func Apply(checked check.CheckedProgram, dependencies map[string]cache.PackageData) (ast.Program, []source.Diagnostic, error) {
	result, diagnostics, err := ApplyWithLimits(checked, dependencies, Limits{})
	return result.Program, diagnostics, err
}

const (
	defaultMaxSpecializations = 100_000
	defaultMaxDiagnostics     = 100
)

type Limits struct {
	Context            context.Context
	MaxSpecializations int
	MaxDiagnostics     int
}

// Required reports whether source or dependency templates require the generic
// rewriting pass. A false result permits reusing the checked syntax unchanged.
func Required(checked check.CheckedProgram, dependencies map[string]cache.PackageData) bool {
	if checked.Info == nil || len(checked.Info.GenericDecls) != 0 || len(checked.Info.Instances) != 0 {
		return true
	}
	// A transitive dependency may export templates that this package never
	// references. Their presence alone must not clone and re-check the AST.
	var templates map[string]map[string]bool
	for module, dependency := range dependencies {
		if len(dependency.GenericTemplates) == 0 {
			continue
		}
		if templates == nil {
			templates = make(map[string]map[string]bool)
		}
		names := make(map[string]bool, len(dependency.GenericTemplates))
		for _, template := range dependency.GenericTemplates {
			names[template.Name] = true
		}
		templates[module] = names
	}
	if len(templates) == 0 {
		return false
	}
	// Inference and function-value contexts can precede Instance facts. The
	// selected package member and dot-import object still identify the template.
	for _, selection := range checked.Info.Selections {
		if templates[selection.ModulePath][selection.Name] || selection.Object != "" && len(checked.Info.GenericDecls[selection.Object]) != 0 {
			return true
		}
	}
	for _, id := range checked.Info.Uses {
		object := checked.Info.Objects[id]
		if templates[object.ModulePath][object.ExportName] {
			return true
		}
	}
	// Explicit source types can contain an instance below a slice, field or
	// signature without a value-expression Instance entry.
	for _, info := range checked.Info.Types {
		if info.Type.Valid() && !checked.Info.TypeExact(info.Type) {
			return true
		}
	}
	return false
}

// ApplyWithLimits retains checked facts when materialization only removes
// template declarations. Generated or rewritten statements need fresh facts.
func ApplyWithLimits(checked check.CheckedProgram, dependencies map[string]cache.PackageData, limits Limits) (check.CheckedProgram, []source.Diagnostic, error) {
	if limits.MaxSpecializations <= 0 {
		limits.MaxSpecializations = defaultMaxSpecializations
	}
	if limits.MaxDiagnostics <= 0 {
		limits.MaxDiagnostics = defaultMaxDiagnostics
	}
	program := checked.Program
	info := checked.Info
	out := ast.CloneProgram(program)
	s := &genericSpecializer{
		context:       limits.Context,
		info:          info,
		functions:     make(map[string]genericDecl),
		types:         make(map[string]genericDecl),
		methods:       make(map[string][]genericDecl),
		generated:     make(map[string]string),
		activeDecl:    make(map[string]string),
		importPaths:   make(map[string]string),
		importedFiles: make(map[string]ast.File),
		typeDefs:      make(map[string]ast.TypeExpr),
		typeAliases:   make(map[string]ast.TypeExpr),
		methodSets:    make(map[string]map[string]ast.FuncDecl),
		generatedFunc: make(map[string]ast.FuncDecl),
		typeInstances: make(map[string]genericTypeInstance),
		// New identities must never append into a shared analysis snapshot.
		identityTypes:   &types.TypeTable{Nodes: slices.Clip(info.TypeTable.Nodes)},
		liftedTypes:     make(map[string]string),
		localTypes:      make(map[string]localTypeDeclaration),
		dependencyTypes: make(map[string]*types.TypeTable, len(dependencies)),
		valueTypes:      make(map[check.ObjectID]ast.TypeExpr),
		diagnostics:     source.NewDiagnosticCollector(limits.MaxDiagnostics),
		maxInstances:    limits.MaxSpecializations,
	}
	for path, data := range dependencies {
		table := data.TypeTable
		s.dependencyTypes[path] = &table
	}
	s.bindSourceImports(&out)
	s.collectImportedGenerics(out, dependencies)
	s.collectLocalTemplates(&out)
	for i := range out.Files {
		file := &out.Files[i]
		s.currentFile = file.Path
		for j := range file.Decls {
			s.rewriteDecl(&file.Decls[j], nil)
		}
	}
	if s.context != nil && s.context.Err() != nil {
		return check.CheckedProgram{}, nil, s.context.Err()
	}
	accessors := s.appendTemplateGlobalAccessors(&out, program)
	if len(s.output) == 0 && accessors == 0 && len(s.diagnostics.Diagnostics()) == 0 {
		program.Files = append([]ast.File(nil), program.Files...)
		for i := range program.Files {
			original := program.Files[i].Decls
			kept := make([]ast.Decl, 0, len(out.Files[i].Decls))
			next := 0
			for _, decl := range original {
				if next < len(out.Files[i].Decls) && decl.NodeID == out.Files[i].Decls[next].NodeID {
					kept = append(kept, decl)
					next++
				}
			}
			program.Files[i].Decls = kept
		}
		return check.CheckedProgram{Program: program, Info: info}, nil, nil
	}
	if len(out.Files) != 0 {
		for _, generated := range s.output {
			decl := generated.decl
			decl.NodeID = 0
			owner := 0
			for i := range out.Files {
				if out.Files[i].Path == generated.file || generated.file == "" && out.Files[i].Span.Start.File == decl.Span.Start.File {
					owner = i
					break
				}
			}
			out.Files[owner].Decls = append(out.Files[owner].Decls, decl)
			for _, imported := range generated.imports {
				found := false
				for _, existing := range out.Files[owner].Decls {
					found = found || existing.Kind == ast.DeclImport && existing.Import.Alias == imported.Alias && existing.Import.Path == imported.Path
				}
				if !found {
					copied := imported
					out.Files[owner].Decls = append(out.Files[owner].Decls, ast.Decl{Kind: ast.DeclImport, Import: &copied})
				}
			}
		}
	}
	fileKeys := make([]string, 0, len(s.importedFiles))
	for key := range s.importedFiles {
		fileKeys = append(fileKeys, key)
	}
	sort.Strings(fileKeys)
	for _, key := range fileKeys {
		file := s.importedFiles[key]
		found := false
		for i := range out.Files {
			if out.Files[i].Path == file.Path {
				found = true
				break
			}
		}
		if !found {
			out.Files = append(out.Files, file)
		}
	}
	s.retainImportInitializers(&out, checked.Program)
	return check.CheckedProgram{Program: out}, s.diagnostics.Diagnostics(), nil
}

// Resolve receiver templates after indexing types from all source files.
// Only concrete declarations remain in the cloned program for rewriting.
func (s *genericSpecializer) collectLocalTemplates(program *ast.Program) {
	localTypes := make(map[string]ast.TypeExpr)
	for _, file := range program.Files {
		for _, decl := range file.Decls {
			if decl.Kind == ast.DeclFunc && decl.Func.Receiver != nil {
				receiver := &decl.Func.Receiver.Type
				s.registerMethod(receiver.BaseName(), *decl.Func, receiver.Kind == ast.TypePointer)
			}
			if decl.Kind != ast.DeclType {
				continue
			}
			typ := decl.Type
			if len(typ.TypeParams) != 0 {
				s.types[typ.Name] = genericDecl{decl: decl, typeParams: typ.TypeParams, namedTypes: localTypes}
				continue
			}
			localTypes[typ.Name] = typ.Type
			s.typeDefs[typ.Name] = typ.Type
			if typ.Alias {
				s.typeAliases[typ.Name] = typ.Type
			}
		}
	}
	for i := range program.Files {
		file := &program.Files[i]
		kept := file.Decls[:0]
		for _, decl := range file.Decls {
			if !s.isTemplate(decl) {
				kept = append(kept, decl)
				continue
			}
			if decl.Kind == ast.DeclType {
				continue
			}
			fn := decl.Func
			template := genericDecl{decl: decl, typeParams: fn.TypeParams, namedTypes: localTypes}
			if fn.Receiver == nil {
				s.functions[fn.Name] = template
			} else {
				receiver := fn.Receiver.Type.BaseName()
				s.methods[receiver] = append(s.methods[receiver], template)
			}
		}
		clear(file.Decls[len(kept):])
		file.Decls = kept
	}
}

func (s *genericSpecializer) isTemplate(decl ast.Decl) bool {
	switch decl.Kind {
	case ast.DeclType:
		return len(decl.Type.TypeParams) != 0
	case ast.DeclFunc:
		fn := decl.Func
		return len(fn.TypeParams) != 0 || fn.Receiver != nil && s.types[fn.Receiver.Type.BaseName()].decl.Kind == ast.DeclType
	}
	return false
}

func (s *genericSpecializer) instantiate(templates map[string]genericDecl, name string, args []ast.TypeExpr, span source.Span) string {
	generic, ok := templates[name]
	if !ok && s.activeAlias != "" {
		name = s.activeAlias + "." + name
		generic, ok = templates[name]
	}
	if !ok {
		return ""
	}
	args = cloneGenericTypes(args)
	for i := range args {
		s.rewriteType(&args[i], nil)
		s.canonicalizeTypeImports(&args[i])
	}
	owner := s.info.ModulePath
	if generic.importAlias != "" {
		owner = s.importPaths[generic.importAlias]
	}
	kind, identityName := "function", name
	if generic.decl.Kind == ast.DeclType {
		kind, identityName = "type", owner+"."+generic.decl.Type.Name
	} else if alias, member, qualified := strings.Cut(name, "."); qualified && s.importPaths[alias] != "" {
		identityName = s.importPaths[alias] + "." + member
	}
	refs, keys := s.resolveTypeArguments(args)
	key := kind + ":" + identityName + "[" + strings.Join(keys, ",") + "]"
	if existing := s.generated[key]; existing != "" {
		return existing
	}
	substitutions, ok := s.bindCheckedTypeArgs(name, generic, args, refs, span)
	if !ok {
		return ""
	}
	active := kind + ":" + name
	if activeKey := s.activeDecl[active]; activeKey != "" && activeKey != key {
		s.addDiagnostic("compiler.generic.cycle", "generic instantiation cycle expands type arguments for "+name, span)
		return ""
	}
	if s.context != nil && s.context.Err() != nil {
		return ""
	}
	if len(s.generated) >= s.maxInstances {
		s.addDiagnostic("compiler.generic.limit", "generic specialization count exceeds compiler limit", span)
		return ""
	}
	// Publish before rewriting so recursive uses of this exact instance resolve.
	generatedName := specializationName(identityName, key)
	s.generated[key] = generatedName
	s.activeDecl[active] = key
	previousAlias, previousTypes, previousLocals := s.activeAlias, s.activeNamedTypes, s.templateScopes
	s.templateScopes = nil
	s.activeAlias, s.activeNamedTypes = generic.importAlias, generic.namedTypes
	defer func() {
		s.activeAlias, s.activeNamedTypes, s.templateScopes = previousAlias, previousTypes, previousLocals
		delete(s.activeDecl, active)
	}()

	decl := ast.CloneDecl(generic.decl)
	if decl.Kind == ast.DeclFunc {
		for param, typ := range generic.receiverBindings {
			substitutions[param] = typ
		}
		decl.Func.Name, decl.Func.TypeParams = generatedName, nil
		if generic.importAlias != "" {
			decl.Func.DefinitionModule = owner
		}
		s.rewriteDecl(&decl, substitutions)
		s.generatedFunc[generatedName] = *decl.Func
		s.output = append(s.output, specializedDecl{decl: decl, file: generic.file, imports: generic.imports})
		return generatedName
	}

	instance := genericTypeInstance{base: identityName, args: args}
	localName := decl.Type.Name
	decl.Type.Name = generatedName
	decl.Type.TypeParams = nil
	if !decl.Type.Alias {
		decl.Type.DefinitionModule = owner
		qualify := func(path string) string {
			if path == s.info.ModulePath && s.info.Package == "main" {
				return "main"
			}
			return path
		}
		displayArgs := make([]string, len(args))
		for i, ref := range refs {
			displayArgs[i] = types.GoTypeString(s.identityTypes, ref, qualify, true)
		}
		decl.Type.DisplayName = localName + "[" + strings.Join(displayArgs, ",") + "]"
		instanceKey := types.TypeKey{ModulePath: owner, DeclID: types.DeclID(generatedName)}
		instance.ref = types.TypeRef{Kind: types.Named, Named: instanceKey}
		if _, exists := s.identityTypes.Named(instanceKey); !exists {
			_ = s.identityTypes.Add(types.TypeNode{ID: types.TypeID(generatedName), Kind: types.Named, Identity: instanceKey, Name: decl.Type.DisplayName})
		}
	}
	s.typeInstances[generatedName] = instance
	s.rewriteDecl(&decl, substitutions)
	s.typeDefs[generatedName] = decl.Type.Type
	if decl.Type.Alias {
		s.typeAliases[generatedName] = decl.Type.Type
	}
	s.output = append(s.output, specializedDecl{decl: decl, file: generic.file, imports: generic.imports})
	for _, methodTemplate := range s.methods[name] {
		if len(methodTemplate.decl.Func.TypeParams) != 0 {
			continue
		}
		method := ast.CloneDecl(methodTemplate.decl)
		pointer := method.Func.Receiver != nil && method.Func.Receiver.Type.Kind == ast.TypePointer
		substituteReceiverTypeParams(method.Func.Receiver, generic.typeParams, args, substitutions)
		setSpecializedReceiver(method.Func.Receiver, generatedName)
		s.activeAlias = methodTemplate.importAlias
		s.activeNamedTypes = methodTemplate.namedTypes
		s.rewriteDecl(&method, substitutions)
		method.Func.DefinitionModule = owner
		s.registerMethod(generatedName, *method.Func, pointer)
		s.output = append(s.output, specializedDecl{decl: method, file: methodTemplate.file, imports: methodTemplate.imports})
	}
	return generatedName
}
