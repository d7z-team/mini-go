// Package gogen generates typed Go bindings from language-independent MRPC schemas.
package gogen

import (
	"errors"
	"fmt"
	"go/format"
	"sort"
	"strconv"
	"strings"

	"github.com/d7z-team/mini-go/tooling/mrpc"
	"github.com/d7z-team/mini-go/tooling/mrpc/gen"
)

// Options controls Go package naming without affecting contract identity.
type Options struct {
	Package string
	Prefix  string
}

// Generate emits formatted Go client, provider, handler, and codec source.
func Generate(catalog mrpc.Catalog, options Options) ([]byte, error) {
	canonical, err := gen.CanonicalCatalog(catalog)
	if err != nil {
		return nil, fmt.Errorf("generate Go MRPC: %w", err)
	}
	catalog = canonical
	packageName := strings.TrimSpace(options.Package)
	if packageName == "" {
		packageName = goPackageName(catalog.Options["go_package"])
	}
	if packageName == "" {
		return nil, errors.New("generate Go MRPC: package is required")
	}
	prefix := options.Prefix
	if prefix == "" {
		prefix = catalog.Options["go_prefix"]
	}
	g := generator{GoSource: gen.GoSource{Catalog: catalog, Prefix: prefix}}
	g.valueTypes, g.Err = gen.ValueTypes(catalog)
	if err := g.Header(packageName); err != nil {
		return nil, err
	}
	g.Line("const MRPCContractID = %q", catalog.ContractID)
	for _, file := range catalog.Files {
		for _, item := range file.Enums {
			g.enum(item)
		}
		for _, item := range file.Messages {
			g.message(item)
			g.dynamicCodec(item)
			g.MessageCodec(item)
		}
		for _, item := range file.Resources {
			g.resourceInterface(item)
		}
	}
	for _, file := range catalog.Files {
		for _, item := range file.Resources {
			g.resourceAdapter(item)
		}
		for _, item := range file.Services {
			g.service(item)
		}
	}
	g.contract()
	if g.Err != nil {
		return nil, fmt.Errorf("generate Go MRPC: %w", g.Err)
	}
	source := g.Source.Bytes()
	formatted, err := format.Source(source)
	if err != nil {
		return nil, fmt.Errorf("format generated Go MRPC: %w\n%s", err, source)
	}
	return formatted, nil
}

func (g *generator) contract() {
	g.Line("func Contract() minigorpc.Contract { return minigorpc.Contract{Protocol: minigorpc.ContractProtocol, Methods: []minigorpc.Method{")
	imported := map[string]bool{}
	for _, file := range g.Catalog.Files {
		for _, service := range file.Services {
			for _, method := range service.Methods {
				g.Line("\t%s,", g.methodLiteral(service.Name, method.Name, ""))
			}
			for _, resource := range g.Catalog.ServiceResources(service) {
				key := resource.Owner.ContractID + "/" + resource.Name
				if resource.Owner.ContractID == g.Catalog.ContractID || imported[key] {
					continue
				}
				imported[key] = true
				for _, method := range resource.Methods {
					g.Line("\t%s,", resourceMethodLiteral(resource, method.Name))
				}
			}
		}
		for _, resource := range file.Resources {
			for _, method := range resource.Methods {
				g.Line("\t%s,", g.methodLiteral(resource.Name, method.Name, g.Catalog.ResourceTypeID(resource.Name)))
			}
		}
	}
	g.Line("}, ValueTypes: []string{")
	for _, typ := range g.valueTypes {
		g.Line("%q,", typ)
	}
	g.Line("}} }")
}

type generator struct {
	gen.GoSource
	valueTypes []string
}

func (g *generator) writeEncodedReference(w, value, text, indent string) {
	g.Line("%sif %s.Resource==nil {if !%s.Begin(%q,minigorpc.ValueNil) {err=%s.Err();return} } else {if !%s.Begin(%q,minigorpc.ValueResource) {err=%s.Err();return};%s.Resource(*%s.Resource)};%s.End()", indent, value, w, text, w, w, text, w, w, value, w)
}

func (g *generator) readEncodedReference(name, d, text, indent string) {
	g.Line("%s%s:=minigorpc.Value{Type:%q};kind%s:=%s.Header(%q);if kind%s==minigorpc.ValueResource {ref:=%s.Resource();%s.Resource=&ref} else if kind%s!=minigorpc.ValueNil {err=fmt.Errorf(\"invalid MRPC resource\");return}", indent, name, text, name, d, text, name, d, name, name)
}

func goPackageName(value string) string {
	if index := strings.LastIndex(value, ";"); index >= 0 {
		return strings.TrimSpace(value[index+1:])
	}
	if index := strings.LastIndex(value, "/"); index >= 0 {
		value = value[index+1:]
	}
	return strings.TrimSpace(value)
}

func (g *generator) enum(item mrpc.Enum) {
	typeName := g.Prefix + gen.Exported(item.Name)
	g.Doc(item.Doc, "")
	g.Line("type %s int32", typeName)
	g.Line("const (")
	for _, value := range item.Values {
		g.Doc(value.Doc, "\t")
		g.Line("\t%s%s %s = %d", g.Prefix, value.Name, typeName, value.Number)
	}
	g.Line(")")
	wire := g.Catalog.Namespace + "." + item.Name
	g.Line("func Encode%s(value %s) (minigorpc.Value, error) { return minigorpc.Value{Type: %q, Data: int64(value)}, nil }", typeName, typeName, wire)
	g.Line("func Decode%s(value minigorpc.Value) (%s, error) { raw, ok := value.Data.(int64); if value.Type != %q || !ok || raw < -2147483648 || raw > 2147483647 { return 0, minigorpc.StatusError{Code: minigorpc.CodeProtocol, Message: \"invalid enum value\"} }; return %s(raw), nil }", typeName, typeName, wire, typeName)
}

func (g *generator) message(item mrpc.Message) {
	g.Doc(item.Doc, "")
	g.Line("type %s struct {", g.Prefix+gen.Exported(item.Name))
	fields := append([]mrpc.Field(nil), item.Fields...)
	sort.Slice(fields, func(i, j int) bool { return fields[i].ID < fields[j].ID })
	for _, field := range fields {
		g.Doc(field.Doc, "\t")
		g.Line("\t%s %s", gen.Exported(field.Name), g.Type(field.Type, false))
	}
	g.Line("}")
}

func (g *generator) dynamicCodec(item mrpc.Message) {
	name := g.Prefix + gen.Exported(item.Name)
	g.Line("func Encode%s(value %s) (out minigorpc.Value, err error) {", name, name)
	g.Line("schema,_:=minigorpc.NewSchema(nil,minigorpc.Limits{});w:=schema.Encoder(1);if err=Write%s(w,value);err!=nil{return};encoded,err:=w.Finish();if err!=nil{return};values,err:=encoded.Values();if err!=nil{return};return values[0],nil }", name)
	g.Line("func Decode%s(value minigorpc.Value) (out %s, err error) {", name, name)
	g.Line("schema,_:=minigorpc.NewSchema(nil,minigorpc.Limits{});encoded,err:=schema.EncodeValues([]minigorpc.Value{value});if err!=nil{return};d:=encoded.Decoder(1);out,err=Read%s(d);if err==nil{err=d.Done()};return }", name)
}

func (g *generator) resourceInterface(item mrpc.Resource) {
	name := g.Prefix + gen.Exported(item.Name)
	g.Doc(item.Doc, "")
	g.Line("type %sHandler interface {", name)
	for _, method := range item.Methods {
		g.Doc(method.Doc, "\t")
		g.handlerSignature(method)
	}
	g.Line("\tClose(context.Context) error")
	g.Line("}")
	g.Line("type %sClient struct { state *minigorpc.ResourceHandle }", name)
	hash := g.Catalog.ResourceTypeID(item.Name)
	g.Line("func New%sClient(ctx context.Context, routes *minigorpc.RouteSet, value minigorpc.Value) (*%sClient, error) { if err := ctx.Err(); err != nil { return nil, err }; if value.Type == %q && value.Resource == nil && value.Data == nil { return nil, nil }; if value.Type != %q || value.Resource == nil || value.Resource.TypeHash != %q { return nil, minigorpc.StatusError{Code: minigorpc.CodeProtocol, Message: \"invalid resource value\"} }; handle, err := routes.BindResource(*value.Resource); if err != nil { return nil, err }; return &%sClient{state: handle}, nil }", name, name, hash, hash, hash, name)
	g.Line("func Reference%s(ctx context.Context, routes *minigorpc.RouteSet, value *%sClient) (minigorpc.Value, error) { if value == nil { return minigorpc.Value{Type: %q}, nil }; return value.state.Reference(ctx, routes) }", name, name, hash)
	g.Line("func Export%s(ctx context.Context, handler %sHandler) (minigorpc.Value, error) { if handler == nil { return minigorpc.Value{Type: %q}, nil }; return minigorpc.Export(ctx, &mrpc%sResource{handler: handler}, %q) }", name, name, hash, name, hash)
	g.Line("func Resolve%s(ctx context.Context, value minigorpc.Value) (%sHandler, error) { if value.Type == %q && value.Resource == nil && value.Data == nil { return nil, nil }; if value.Type != %q || value.Resource == nil || value.Resource.TypeHash != %q { return nil, minigorpc.StatusError{Code: minigorpc.CodeInvalidArgument, Message: \"resource type mismatch\"} }; resource, err := minigorpc.Resolve(ctx, *value.Resource); if err != nil { return nil, err }; typed, ok := resource.(*mrpc%sResource); if !ok { return nil, minigorpc.StatusError{Code: minigorpc.CodeInvalidArgument, Message: \"resource handler mismatch\"} }; return typed.handler, nil }", name, name, hash, hash, hash, name)
}

func (g *generator) handlerSignature(method mrpc.Method) {
	params := []string{"context.Context"}
	for _, field := range method.Params {
		params = append(params, g.Type(field.Type, true))
	}
	results := make([]string, 0, len(method.Results)+1)
	for _, field := range method.Results {
		results = append(results, g.Type(field.Type, true))
	}
	results = append(results, "error")
	g.Line("\t%s(%s) (%s)", method.Name, strings.Join(params, ", "), strings.Join(results, ", "))
}

func (g *generator) resourceAdapter(item mrpc.Resource) {
	name := g.Prefix + gen.Exported(item.Name)
	g.Line("type mrpc%sResource struct { handler %sHandler }", name, name)
	g.Line("func (r *mrpc%sResource) Invoke(ctx context.Context, method string, arguments []minigorpc.Value) (values []minigorpc.Value, err error) {", name)
	g.Line("schema,schemaErr:=minigorpc.CallSchema(ctx);if schemaErr!=nil{return nil,schemaErr};encoded,encodeErr:=schema.EncodeValues(arguments);if encodeErr!=nil{return nil,encodeErr};result,callErr:=r.InvokeEncoded(ctx,method,encoded);if callErr!=nil{return nil,callErr};return result.Values() }")
	g.Line("func (r *mrpc%sResource) InvokeEncoded(ctx context.Context, method string, arguments *minigorpc.EncodedValues) (values *minigorpc.EncodedValues, err error) {", name)
	g.Line("\tdefer func() { if recover() != nil { values = nil; err = minigorpc.StatusError{Code: minigorpc.CodeInternal, Message: \"MRPC handler panicked\"} } }()")
	g.Line("\tif r == nil || r.handler == nil { return nil, minigorpc.StatusError{Code: minigorpc.CodeUnavailable, Message: \"resource handler is unavailable\"} }")
	g.Line("\tswitch method {")
	for _, method := range item.Methods {
		g.Line("\tcase %q:", method.Name)
		g.invokeHandler("r.handler", method, "\t\t")
	}
	g.Line("%s", "\tdefault: return nil, fmt.Errorf(\"unknown resource method %q\", method)")
	g.Line("\t}")
	g.Line("}")
	g.Line("func (r *mrpc%sResource) Close(ctx context.Context) error { if r == nil || r.handler == nil { return nil }; return r.handler.Close(ctx) }", name)
	for _, method := range item.Methods {
		g.clientMethod(name, item.Name, method, true)
	}
	g.Line("func (c *%sClient) Close(ctx context.Context) error {", name)
	g.Line("\tif c == nil { return nil }; return c.state.Close(ctx)")
	g.Line("}")
}

func (g *generator) service(item mrpc.Service) {
	name := g.Prefix + gen.Exported(item.Name)
	resources := g.Catalog.ServiceResources(item)
	g.Doc(item.Doc, "")
	g.Line("type %sHandler interface {", name)
	for _, method := range item.Methods {
		g.Doc(method.Doc, "\t")
		g.handlerSignature(method)
	}
	g.Line("}")
	for _, method := range item.Methods {
		g.Line("func invoke%s%s(handler %sHandler) minigorpc.EncodedMethodHandler {", name, method.Name, name)
		g.Line("\treturn func(ctx context.Context, arguments *minigorpc.EncodedValues) (values *minigorpc.EncodedValues, err error) {")
		g.Line("\t\tdefer func() { if recover() != nil { values = nil; err = minigorpc.StatusError{Code: minigorpc.CodeInternal, Message: \"MRPC handler panicked\"} } }()")
		g.Line("\t\tif handler == nil { return nil, minigorpc.StatusError{Code: minigorpc.CodeUnavailable, Message: \"service handler is unavailable\"} }")
		g.invokeHandler("handler", method, "\t\t")
		g.Line("\t}")
		g.Line("}")
	}
	g.Line("func New%sProvider(handler %sHandler) (minigorpc.Provider, error) {", name, name)
	g.Line("\tprovider, err := minigorpc.NewProvider(")
	for _, method := range item.Methods {
		g.Line("\t\tminigorpc.MethodBinding{ReplyBytes:%d, Method: %s, InvokeEncoded: invoke%s%s(handler)},", gen.ReplyBytes(g.Catalog, item.Name, method.Name), g.methodLiteral(item.Name, method.Name, ""), name, method.Name)
	}
	for _, resource := range resources {
		for _, method := range resource.Methods {
			g.Line("\t\tminigorpc.MethodBinding{ReplyBytes:%d, Method: %s},", gen.ReplyBytes(resource.Owner, resource.Name, method.Name), resourceMethodLiteral(resource, method.Name))
		}
	}
	g.Line("\t); return provider, err")
	g.Line("}")
	g.Line("type %sClient struct { routes *minigorpc.RouteSet }", name)
	g.Line("func Bind%sClient(ctx context.Context, binder minigorpc.Binder, options minigorpc.BindOptions) (*%sClient, error) {", name, name)
	g.Line("\tif binder == nil { return nil, fmt.Errorf(\"MRPC binder is required\") }")
	g.Line("\troutes, err := binder.Bind(ctx, minigorpc.BindRequest{Contract: %sContract(), Options: options}); if err != nil { return nil, err }; return &%sClient{routes: routes}, nil", name, name)
	g.Line("}")
	g.Line("func %sContract() minigorpc.Contract { return minigorpc.Contract{Protocol: minigorpc.ContractProtocol, Methods: []minigorpc.Method{", name)
	for _, method := range item.Methods {
		g.Line("\t%s,", g.methodLiteral(item.Name, method.Name, ""))
	}
	for _, resource := range resources {
		for _, method := range resource.Methods {
			g.Line("\t%s,", resourceMethodLiteral(resource, method.Name))
		}
	}
	g.Line("}, ValueTypes: []string{")
	for _, typ := range g.valueTypes {
		g.Line("%q,", typ)
	}
	g.Line("}} }")
	for _, method := range item.Methods {
		g.clientMethod(name, item.Name, method, false)
	}
	g.Line("func (c *%sClient) Close() error { if c == nil || c.routes == nil { return nil }; return c.routes.Close() }", name)
}

func (g *generator) invokeHandler(handler string, method mrpc.Method, indent string) {
	g.Line("%sd:=arguments.Decoder(%d)", indent, len(method.Params))
	args := make([]string, len(method.Params))
	for i, field := range method.Params {
		args[i] = fmt.Sprintf("argument%d", i)
		if g.IsResource(field.Type) {
			g.readEncodedReference(fmt.Sprintf("reference%d", i), "d", g.WireType(field.Type), indent)
			g.Line("%sargument%d, resolveErr := %s(ctx, reference%d); if resolveErr != nil { return nil, resolveErr }", indent, i, g.Function(field.Type, "Resolve"), i)
		} else {
			g.ReadValue(args[i], "d", field.Type, indent)
		}
	}
	g.Line("%sif err=d.Done();err!=nil{return}", indent)
	resultNames := make([]string, len(method.Results))
	for i, field := range method.Results {
		resultNames[i] = fmt.Sprintf("result%d", i)
		g.Line("%svar result%d %s", indent, i, g.Type(field.Type, true))
	}
	callResults := append(append([]string(nil), resultNames...), "err")
	callArguments := ""
	if len(args) != 0 {
		callArguments = ", " + strings.Join(args, ", ")
	}
	g.Line("%s%s = %s.%s(ctx%s); if err != nil { return nil, err }", indent, strings.Join(callResults, ", "), handler, method.Name, callArguments)
	// A successful handler transfers all results. Until Export succeeds, a
	// resource is still ours to close on a partial encoding or export failure.
	for i, field := range method.Results {
		if g.IsResource(field.Type) {
			g.Line("%sdefer func() { if result%d != nil { _ = result%d.Close(context.WithoutCancel(ctx)) } }()", indent, i, i)
		}
	}
	g.Line("%sw:=arguments.Schema().Encoder(%d)", indent, len(method.Results))
	for i, field := range method.Results {
		if g.IsResource(field.Type) {
			g.Line("%svar encoded%d minigorpc.Value; encoded%d, err = %s(ctx, result%d); if err != nil { return nil, err }", indent, i, i, g.Function(field.Type, "Export"), i)
			g.Line("%sresult%d = nil", indent, i)
			g.writeEncodedReference("w", fmt.Sprintf("encoded%d", i), g.WireType(field.Type), indent)
		} else {
			g.WriteValue("w", fmt.Sprintf("result%d", i), field.Type, indent)
		}
	}
	g.Line("%sreturn w.Finish()", indent)
}

func (g *generator) clientMethod(receiverType, owner string, method mrpc.Method, resource bool) {
	method = g.BeginClientMethod("c", receiverType+"Client", method)
	routes, receiverRef, resourceHash := "c.routes", "nil", ""
	if resource {
		g.Line("\tif c == nil { err = minigorpc.StatusError{Code: minigorpc.CodeNotFound, Message: \"nil resource\"}; return }; receiverValue, referenceErr := c.state.Reference(ctx, c.state.RouteSet()); if referenceErr != nil { err = referenceErr; return }")
		routes = "c.state.RouteSet()"
		receiverRef = "receiverValue.Resource"
		resourceHash = g.Catalog.ResourceTypeID(owner)
	}
	g.Line("\tw:=%s.Schema().Encoder(%d)", routes, len(method.Params))
	for i, field := range method.Params {
		if g.IsResource(field.Type) {
			g.Line("\tencoded%d, referenceErr := %s(ctx, %s, %s); if referenceErr != nil { err = referenceErr; return }", i, g.Function(field.Type, "Reference"), routes, field.Name)
			g.writeEncodedReference("w", fmt.Sprintf("encoded%d", i), g.WireType(field.Type), "\t")
		} else {
			g.WriteValue("w", field.Name, field.Type, "\t")
		}
	}
	g.Line("\targuments,encodeErr:=w.Finish();if encodeErr!=nil {err=encodeErr;return}")
	g.Line("\tresult, callErr := %s.Call(ctx, minigorpc.Call{Method: %s, Receiver: %s, Encoded: arguments}); if callErr != nil { err = callErr; return }; defer result.Discard(context.Background())", routes, g.methodLiteral(owner, method.Name, resourceHash), receiverRef)
	g.Line("\td:=result.Encoded.Decoder(%d)", len(method.Results))
	for i, field := range method.Results {
		if g.IsResource(field.Type) {
			g.readEncodedReference(fmt.Sprintf("reference%d", i), "d", g.WireType(field.Type), "\t")
			g.Line("\t%s, err = %s(ctx, %s, reference%d); if err != nil { return }", field.Name, g.Function(field.Type, "New")+"Client", routes, i)
		} else {
			g.ReadValue("decoded"+strconv.Itoa(i), "d", field.Type, "\t")
			g.Line("\t%s = decoded%d", field.Name, i)
		}
	}
	g.Line("\tif err=d.Done();err!=nil{return}")
	g.Line("\tif acceptErr := result.Accept(ctx); acceptErr != nil { err = acceptErr }; return")
	g.Line("}")
}

func (g *generator) methodLiteral(owner, method, resourceHash string) string {
	service := g.Catalog.Namespace + "::" + owner
	return fmt.Sprintf("minigorpc.Method{ID: %q, Service: %q, Name: %q, ContractHash: MRPCContractID, ResourceTypeHash: %q, Final: %t}", service+"."+method, service, method, resourceHash, gen.FinalMethod(g.Catalog, owner, method))
}

func resourceMethodLiteral(resource mrpc.ResolvedResource, method string) string {
	service := resource.Owner.Namespace + "::" + resource.Name
	return fmt.Sprintf("minigorpc.Method{ID: %q, Service: %q, Name: %q, ContractHash: %q, ResourceTypeHash: %q, Final: %t}", service+"."+method, service, method, resource.Owner.ContractID, resource.Owner.ResourceTypeID(resource.Name), gen.FinalMethod(resource.Owner, resource.Name, method))
}
