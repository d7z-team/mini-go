package semantic

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/d7z-team/mini-go/compiler/ast"
	"github.com/d7z-team/mini-go/compiler/constant"
	"github.com/d7z-team/mini-go/compiler/parser"
	"github.com/d7z-team/mini-go/compiler/source"
	"github.com/d7z-team/mini-go/compiler/types"
	bytecode "github.com/d7z-team/mini-go/runtime/bytecode"
)

type analyzer struct {
	info             *ProgramInfo
	nextScope        ScopeID
	nextObj          uint64
	parser           *types.Parser
	files            map[string]ScopeID
	dependencies     map[string]map[string]DependencyExport
	diagnostics      map[string]struct{}
	constantBindings map[ObjectID]constantBinding
	constantStates   map[ObjectID]uint8
	constIndex       int
	localNames       []ast.Identifier
	localIndex       map[ObjectID]int
	writeTarget      ast.NodeID
	variableBindings map[ObjectID]*variableBinding
	pendingShapes    map[ast.NodeID]shapeBinding
	pendingMethods   map[string][]ast.NodeID
	inLayout         bool
	resultTypes      []types.TypeRef
	resultFields     []ast.Field
	definitionModule string
}

// Check validates source structure and computes all source-level semantic
// facts consumed by specialization and emit.
func Check(program ast.Program) CheckedProgram {
	return WithOptions(program, AnalyzeOptions{})
}

func WithOptions(program ast.Program, options AnalyzeOptions) CheckedProgram {
	structural, _ := ast.FinalizeStructure(&program, options.Limits)
	if source.HasErrors(structural) {
		return CheckedProgram{Program: program, Info: &ProgramInfo{ModulePath: program.ModulePath, Package: program.Package, Diagnostics: structural}}
	}
	info := analyzeWithOptions(program, options)
	info.Diagnostics = append(info.Diagnostics, ast.ValidateProgramContentsWithLimits(program, options.Limits)...)
	return CheckedProgram{Program: program, Info: info}
}

// WithParsed consumes an owned source package. Its immutable construction phase
// has already finalized structure and node identities after all source edits.
// The returned AST and documents are owned by the caller; future analysis of a
// modified AST must enter through WithOptions.
func WithParsed(input parser.Package, options AnalyzeOptions) (CheckedProgram, []parser.Document) {
	program, documents, diagnostics := input.Take(options.Limits)
	if source.HasErrors(diagnostics) {
		return CheckedProgram{Program: program, Info: &ProgramInfo{ModulePath: program.ModulePath, Package: program.Package, Diagnostics: diagnostics}}, documents
	}
	info := analyzeWithOptions(program, options)
	info.Diagnostics = append(info.Diagnostics, ast.ValidateProgramContentsWithLimits(program, options.Limits)...)
	return CheckedProgram{Program: program, Info: info}, documents
}

func analyzeWithOptions(program ast.Program, options AnalyzeOptions) *ProgramInfo {
	a := newAnalyzer(program, &types.TypeTable{})
	a.loadDependencies(options.Dependencies)
	a.info.Universe = a.newScope(ScopeUniverse, 0, 0)
	a.declareUniverse()
	a.info.PackageScope = a.newScope(ScopePackage, program.NodeID, a.info.Universe)
	a.checkDeclarations(program, program)
	return a.info
}

func newAnalyzer(program ast.Program, table *types.TypeTable) *analyzer {
	info := &ProgramInfo{
		ModulePath:     program.ModulePath,
		Package:        program.Package,
		TypeTable:      table,
		Relations:      types.NewRelations(table),
		Constants:      make(map[ast.NodeID]constant.Value),
		ConstObjects:   make(map[ObjectID]constant.Value),
		ArrayLengths:   make(map[ast.NodeID]int64),
		Scopes:         make(map[ScopeID]*Scope),
		NodeScopes:     make(map[ast.NodeID]ScopeID),
		Objects:        make(map[ObjectID]Object),
		Defs:           make(map[ast.NodeID][]ObjectID),
		Uses:           make(map[ast.NodeID]ObjectID),
		NameDefs:       make(map[ast.NameID]ObjectID),
		NameUses:       make(map[ast.NameID]ObjectID),
		Exprs:          make(map[ast.NodeID]ExprInfo),
		Types:          make(map[ast.NodeID]TypeInfo),
		Calls:          make(map[ast.NodeID]CallInfo),
		Instances:      make(map[ast.NodeID]InstanceInfo),
		Selections:     make(map[ast.NodeID]Selection),
		Operators:      make(map[ast.NodeID]OperatorSelection),
		Composites:     make(map[ast.NodeID]CompositeInfo),
		Embeds:         make(map[ast.NodeID]EmbedInfo),
		Switches:       make(map[ast.NodeID]SwitchInfo),
		IntrinsicCalls: make(map[ast.NodeID]bytecode.IntrinsicDescriptor),
		GenericDecls:   make(map[ObjectID][]ObjectID),
		Functions:      make(map[ast.NodeID]ObjectID),
	}
	return &analyzer{
		info: info, parser: types.NewParser(program.ModulePath, table),
		files: make(map[string]ScopeID), dependencies: make(map[string]map[string]DependencyExport),
		diagnostics:      make(map[string]struct{}),
		constIndex:       -1,
		localIndex:       make(map[ObjectID]int),
		constantBindings: make(map[ObjectID]constantBinding),
		constantStates:   make(map[ObjectID]uint8),
		variableBindings: make(map[ObjectID]*variableBinding),
	}
}

func (a *analyzer) loadDependencies(dependencies []DependencyPackage) {
	var members []DependencyExport
	for _, dependency := range dependencies {
		a.dependencies[dependency.ModulePath] = make(map[string]DependencyExport)
		for _, member := range dependency.Members {
			member.ModulePath = dependency.ModulePath
			members = append(members, member)
		}
	}
	a.registerDependencies(members)
}

func (a *analyzer) checkDeclarations(program, pending ast.Program) {
	a.declarePackage(pending)
	a.analyzeFiles(pending)
	a.resolveAssembly(&program)
	a.validateMethodDeclarations(program)
	a.validateTypeContracts(&pending)
	a.validateResolvedIdentifiers(&pending)
	a.validateImportUsage(program)
	for _, name := range a.localNames {
		if name.Text != "" && name.Text != "_" {
			a.addDiagnostic("semantic.variable.unused", "declared and not used: "+name.Text, name.Span)
		}
	}
}

func (a *analyzer) newScope(kind ScopeKind, node ast.NodeID, parent ScopeID) ScopeID {
	a.nextScope++
	id := a.nextScope
	a.info.Scopes[id] = &Scope{ID: id, Kind: kind, Node: node, Parent: parent, Objects: make(map[string]ObjectID)}
	if node != 0 {
		a.info.NodeScopes[node] = id
	}
	return id
}

func (a *analyzer) addDiagnostic(code, message string, span source.Span) {
	key := fmt.Sprintf("%s:%s:%d:%d", code, span.Start.File, span.Start.Offset, span.End.Offset)
	if _, exists := a.diagnostics[key]; exists {
		return
	}
	a.diagnostics[key] = struct{}{}
	a.info.Diagnostics = append(a.info.Diagnostics, source.Diagnostic{
		ModulePath: a.info.ModulePath,
		Code:       source.DiagnosticCode(code), Severity: source.SeverityError, Message: message, Primary: span,
	})
}

func (a *analyzer) declare(scopeID ScopeID, kind ObjectKind, name string, node ast.NodeID, typ types.TypeRef, mutable, alias bool) {
	name = strings.TrimSpace(name)
	if name == "" || name == "_" {
		return
	}
	scope := a.info.Scopes[scopeID]
	if _, ok := scope.Objects[name]; ok {
		return
	}
	a.nextObj++
	id := ObjectID("object." + strconv.FormatUint(a.nextObj, 10) + "." + name)
	object := Object{
		ID: id, Kind: kind, Name: name, Node: node, Scope: scopeID, Type: typ,
		Exported: isExported(name), Mutable: mutable, Alias: alias,
	}
	a.info.Objects[id] = object
	scope.Objects[name] = id
	if node != 0 {
		a.info.Defs[node] = append(a.info.Defs[node], id)
	}
}

func (a *analyzer) declareUniverse() {
	for _, primitive := range predeclaredTypes {
		a.declare(a.info.Universe, ObjectType, primitive.name, 0, primitive.typ, false, primitive.name == "byte" || primitive.name == "rune")
	}
	comparableType := types.TypeRef{Kind: types.Interface, Node: "universe.comparable"}
	_ = a.info.TypeTable.Add(types.TypeNode{ID: comparableType.Node, Kind: types.Interface, Name: "comparable", TypeSet: true})
	a.declare(a.info.Universe, ObjectType, "comparable", 0, comparableType, false, false)
	for _, name := range []string{"true", "false", "iota", "nil"} {
		typ := types.Builtin(types.PrimitiveBool)
		switch name {
		case "nil":
			typ = types.AnyType()
		case "iota":
			typ = types.Builtin(types.PrimitiveInt)
		}
		a.declare(a.info.Universe, ObjectConst, name, 0, typ, false, false)
		object, _ := a.info.Lookup(a.info.Universe, name)
		object.Untyped = true
		a.info.Objects[object.ID] = object
	}
	for _, name := range predeclaredBuiltinNames {
		a.declare(a.info.Universe, ObjectBuiltin, name, 0, types.TypeRef{}, false, false)
	}
}

func (a *analyzer) declarePackage(program ast.Program) {
	checkName := func(name string, decl *ast.Decl) {
		if name != "init" && (name != "main" || program.Package != "main") {
			return
		}
		fn := decl.Func
		if fn == nil {
			a.addDiagnostic("hirgen."+name+".declaration", name+" must be declared as a function", decl.Span)
		} else if len(fn.TypeParams) != 0 || len(fn.Params) != 0 || len(fn.Results) != 0 {
			a.addDiagnostic("hirgen."+name+".signature", name+" function must have no type parameters, parameters or results", decl.Span)
		}
	}
	for i := range program.Files {
		file := &program.Files[i]
		for j := range file.Decls {
			decl := &file.Decls[j]
			switch decl.Kind {
			case ast.DeclConst, ast.DeclVar:
				value, kind := decl.Const, ObjectConst
				if decl.Kind == ast.DeclVar {
					value, kind = decl.Var, ObjectVar
				}
				for _, name := range value.Names {
					checkName(name, decl)
					a.declare(a.info.PackageScope, kind, name, decl.NodeID, a.typeOf(value.Type), kind == ObjectVar, false)
				}
			case ast.DeclType:
				name := decl.Type.Name
				checkName(name, decl)
				parser := a.parser
				if definition := decl.Type.DefinitionModule; definition != "" {
					parser = types.NewParser(definition, a.info.TypeTable)
				}
				ref, err := parser.Define(name, types.AnyType(), decl.Type.Alias)
				if err != nil {
					existing, found := a.info.TypeTable.Named(types.TypeKey{ModulePath: parser.ModulePath, DeclID: types.DeclID(name)})
					if decl.Type.DefinitionModule == "" || !found {
						continue
					}
					ref = types.Ref(existing)
				}
				if decl.Type.DefinitionModule != "" || decl.Type.DisplayName != "" {
					node, _ := a.info.TypeTable.Node(ref)
					node.Name = decl.Type.DisplayName
					if decl.Type.DefinitionModule != "" {
						node.InstanceModule = a.info.ModulePath
						node.Fields, node.Methods = nil, nil
					}
					_ = a.info.TypeTable.Replace(node)
				}
				a.declare(a.info.PackageScope, ObjectType, name, decl.NodeID, ref, false, decl.Type.Alias)
			case ast.DeclFunc:
				fn := decl.Func
				if fn.Receiver != nil {
					continue
				}
				checkName(fn.Name, decl)
				if fn.Name != "init" {
					a.declare(a.info.PackageScope, ObjectFunc, fn.Name, decl.NodeID, types.TypeRef{}, false, false)
				}
			}
		}
	}
}

func (a *analyzer) analyzeFiles(program ast.Program) {
	// A layout query in an array bound may need a later type or signature.
	if _, ok := a.dependencies["unsafe"]; ok {
		a.pendingShapes = make(map[ast.NodeID]shapeBinding)
		a.pendingMethods = make(map[string][]ast.NodeID)
	}
	// Build all file scopes and imported bindings before resolving package types.
	for i := range program.Files {
		file := &program.Files[i]
		fileScope := a.info.NodeScopes[file.NodeID]
		if fileScope == 0 {
			fileScope = a.newScope(ScopeFile, file.NodeID, a.info.PackageScope)
		}
		a.files[file.Path] = fileScope
		for j := range file.Decls {
			decl := &file.Decls[j]
			if a.pendingShapes != nil {
				switch decl.Kind {
				case ast.DeclType, ast.DeclFunc:
					a.pendingShapes[decl.NodeID] = shapeBinding{decl, fileScope}
					if decl.Func != nil && decl.Func.Receiver != nil {
						name := decl.Func.Name
						a.pendingMethods[name] = append(a.pendingMethods[name], decl.NodeID)
					}
				case ast.DeclVar:
					if decl.Var.Type.Kind != ast.TypeInvalid {
						a.pendingShapes[decl.NodeID] = shapeBinding{decl, fileScope}
					}
				}
			}
			if decl.Kind != ast.DeclImport || decl.Import.Alias == "_" {
				continue
			}
			if decl.Import.Alias == "." {
				a.declareDotImport(fileScope, decl.Import.Path, decl.NodeID)
				continue
			}
			name := decl.Import.Alias
			if name == "" {
				path := strings.TrimSuffix(decl.Import.Path, "/")
				if index := strings.LastIndex(path, "/"); index >= 0 {
					path = path[index+1:]
				}
				name = path
			}
			a.declare(fileScope, ObjectImport, name, decl.NodeID, types.TypeRef{}, false, false)
			if id, ok := a.info.Scopes[fileScope].Objects[name]; ok {
				object := a.info.Objects[id]
				object.ImportPath = strings.TrimSpace(decl.Import.Path)
				a.info.Objects[id] = object
			}
		}
	}
	a.indexPackageConstants(program)
	a.indexPackageVariables(program)
	// Resolve all package types before method sets and function bodies. Package
	// declaration order must not affect receiver or promoted selector facts.
	for i := range program.Files {
		file := &program.Files[i]
		fileScope := a.files[file.Path]
		for j := range file.Decls {
			decl := &file.Decls[j]
			if decl.Kind == ast.DeclType {
				a.prepareShape(decl, fileScope)
			}
		}
	}
	if !a.validateTypeCycles(program) {
		return
	}
	a.resolvePackageTypeDependencies(program)
	a.validateEmbeddedFieldTypes(&program)
	for i := range program.Files {
		file := &program.Files[i]
		fileScope := a.files[file.Path]
		for j := range file.Decls {
			decl := &file.Decls[j]
			if decl.Kind != ast.DeclFunc {
				continue
			}
			a.prepareShape(decl, fileScope)
		}
	}
	for _, kind := range []ast.DeclKind{ast.DeclConst, ast.DeclVar, ast.DeclFunc} {
		for i := range program.Files {
			file := &program.Files[i]
			fileScope := a.files[file.Path]
			for j := range file.Decls {
				if file.Decls[j].Kind == kind {
					delete(a.pendingShapes, file.Decls[j].NodeID)
					a.analyzeDecl(&file.Decls[j], fileScope, false)
				}
			}
		}
	}
}

func (a *analyzer) validateEmbeddedFieldTypes(program *ast.Program) {
	ast.WalkTypes(program, func(typ *ast.TypeExpr) {
		if typ.Kind != ast.TypeStruct {
			return
		}
		for i := range typ.Fields {
			field := &typ.Fields[i]
			if strings.TrimSpace(field.Name) == "" && !a.validEmbeddedFieldType(field.Type, false) {
				a.addDiagnostic("semantic.struct.embed.invalid", "embedded field must be a named type or pointer to a named non-pointer type", field.Span)
			}
		}
	})
}

// Named type references are bound ahead of their shapes. Interface embedding
// also copies method sets, so seal embedded sets before their dependents.
func (a *analyzer) resolvePackageTypeDependencies(program ast.Program) {
	pending := make(map[types.TypeID]*ast.TypeExpr)
	var interfaces []types.TypeRef
	var declarations []ast.Decl
	for _, file := range program.Files {
		for _, decl := range file.Decls {
			if decl.Kind == ast.DeclType {
				declarations = append(declarations, decl)
			}
		}
	}
	typeSyntax := ast.Program{Files: []ast.File{{Decls: declarations}}}
	ast.WalkTypes(&typeSyntax, func(typ *ast.TypeExpr) {
		if typ.Kind == ast.TypeInterface && len(typ.Embeds) != 0 {
			if ref := a.resolvedType(*typ); ref.Node != "" {
				pending[ref.Node] = typ
				interfaces = append(interfaces, ref)
			}
		}
	})
	visited := make(map[types.TypeID]bool)
	var seal func(types.TypeRef)
	seal = func(ref types.TypeRef) {
		node, ok := a.typeNode(ref)
		if !ok || visited[node.ID] {
			return
		}
		visited[node.ID] = true
		if node.Kind == types.Named {
			if node.Alias {
				seal(node.AliasTarget)
			} else {
				seal(node.Underlying)
			}
		}
		if typ := pending[node.ID]; typ != nil {
			for _, embed := range typ.Embeds {
				seal(a.resolvedType(embed))
			}
			// A referenced interface already has a stable node because its
			// embedded references are retained in its term list.
			a.compositeType(*typ)
		}
	}
	for _, ref := range interfaces {
		seal(ref)
	}
}

func (a *analyzer) declareDotImport(scope ScopeID, modulePath string, node ast.NodeID) {
	modulePath = strings.TrimSpace(modulePath)
	module := a.dependencies[modulePath]
	names := make([]string, 0, len(module))
	for name := range module {
		if isExported(name) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		export := module[name]
		a.declare(scope, export.Kind, name, node, a.dependencyType(export), export.Kind == ObjectVar, export.Kind == ObjectType && strings.TrimSpace(export.Underlying) == "")
		id := a.info.Scopes[scope].Objects[name]
		object := a.info.Objects[id]
		object.ModulePath = modulePath
		object.ExportName = name
		object.FunctionID = strings.TrimSpace(export.ID)
		object.Untyped = export.Kind == ObjectConst && export.Untyped
		a.info.Objects[id] = object
	}
}
