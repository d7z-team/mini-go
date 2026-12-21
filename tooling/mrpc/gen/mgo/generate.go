// Package mgo generates ordinary Mini-Go source from language-independent MRPC schemas.
package mgo

import (
	"errors"
	"fmt"
	"go/token"
	"strconv"
	"strings"

	"github.com/d7z-team/mini-go/rpc"
	"github.com/d7z-team/mini-go/tooling/mrpc"
	"github.com/d7z-team/mini-go/tooling/mrpc/gen"
)

// Options controls the generated Mini-Go package name.
type Options struct {
	Package string
}

// Generate emits ordinary Mini-Go client, server, handler, and codec source.
func Generate(catalog mrpc.Catalog, options Options) ([]byte, error) {
	canonical, err := gen.CanonicalCatalog(catalog)
	if err != nil {
		return nil, fmt.Errorf("generate Mini-Go MRPC: %w", err)
	}
	catalog = canonical
	packageName := strings.TrimSpace(options.Package)
	if packageName == "" {
		packageName = catalog.Options["mgo_package"]
		if index := strings.LastIndex(packageName, "/"); index >= 0 {
			packageName = packageName[index+1:]
		}
		packageName = strings.TrimSpace(packageName)
	}
	if packageName == "" {
		return nil, errors.New("generate Mini-Go MRPC: package is required")
	}
	g := generator{GoSource: gen.GoSource{Catalog: catalog, MiniGo: true}}
	g.valueTypes, g.Err = gen.ValueTypes(catalog)
	if err := g.Header(packageName); err != nil {
		return nil, err
	}
	g.Line("const mrpcContractID = %q", catalog.ContractID)
	g.Line("")
	for _, file := range catalog.Files {
		for _, enum := range file.Enums {
			g.enum(enum)
		}
		for _, message := range file.Messages {
			g.message(message)
		}
	}
	for _, file := range catalog.Files {
		for _, message := range file.Messages {
			g.dynamicCodec(message)
			g.MessageCodec(message)
		}
	}
	for _, file := range catalog.Files {
		for _, service := range file.Services {
			g.service(service)
		}
		for _, resource := range file.Resources {
			g.resource(resource)
		}
	}
	if g.Err != nil {
		return nil, fmt.Errorf("generate Mini-Go MRPC: %w", g.Err)
	}
	return g.Source.Bytes(), nil
}

type generator struct {
	gen.GoSource
	valueTypes []string
}

func (g *generator) writeEncodedReference(w, value, text, indent string) {
	g.Line("%sif %s.Resource==nil {if !%s.Begin(%q,__mrpc.ValueNil) {err=%s.Err();return} } else {if !%s.Begin(%q,__mrpc.ValueResource) {err=%s.Err();return};%s.Resource(%s.Resource)};%s.End()", indent, value, w, text, w, w, text, w, w, value, w)
}

func (g *generator) readEncodedReference(name, d, text, indent string) {
	g.Line("%s%s:=__mrpc.Value{Type:%q,Kind:\"nil\"};kind%s:=%s.Header(%q);if kind%s==__mrpc.ValueResource {%s.Resource=%s.Resource();%s.Kind=\"resource\"} else if kind%s!=__mrpc.ValueNil {err=__mrpc.NewError(\"protocol\",\"invalid MRPC resource\");return}", indent, name, text, name, d, text, name, name, d, name, name)
}

func (g *generator) enum(item mrpc.Enum) {
	g.Doc(item.Doc, "")
	g.Line("type %s int32", item.Name)
	g.Line("")
	g.Line("const (")
	for _, value := range item.Values {
		g.Doc(value.Doc, "\t")
		g.Line("\t%s %s = %d", value.Name, item.Name, value.Number)
	}
	g.Line(")")
	wire := g.Catalog.Namespace + "." + item.Name
	g.Line("func Encode%s(value %s) __mrpc.Value { return __mrpc.Value{Type: %q, Kind: \"int\", Signed: int64(value)} }", item.Name, item.Name, wire)
	g.Line("func Decode%s(value __mrpc.Value) (%s, error) { if value.Type != %q || value.Kind != \"int\" || value.Signed < -2147483648 || value.Signed > 2147483647 { return 0, __mrpc.NewError(\"protocol\", \"invalid enum value\") }; return %s(value.Signed), nil }", item.Name, item.Name, wire, item.Name)
	g.Line("")
}

func (g *generator) message(item mrpc.Message) {
	g.Doc(item.Doc, "")
	g.Line("type %s struct {", item.Name)
	for _, field := range item.Fields {
		g.Doc(field.Doc, "\t")
		g.Line("\t%s %s", gen.Exported(field.Name), g.Type(field.Type, false))
	}
	g.Line("}")
	g.Line("")
}

func (g *generator) dynamicCodec(item mrpc.Message) {
	encode, decode := g.Function(mrpc.Type{Name: item.Name}, "Encode"), g.Function(mrpc.Type{Name: item.Name}, "Decode")
	if token.IsExported(item.Name) {
		g.Line("// %s encodes a message as a dynamic wire value.", encode)
	}
	g.Line("func %s(value %s) (__mrpc.Value,error) {schema:=__mrpc.NewSchema(nil);w:=schema.Encoder(1);if err:=%s(w,value);err!=nil{return __mrpc.Value{},err};encoded,err:=w.Finish();if err!=nil{return __mrpc.Value{},err};values,err:=encoded.Values();if err!=nil{return __mrpc.Value{},err};return values[0],nil}", encode, item.Name, g.Function(mrpc.Type{Name: item.Name}, "Write"))
	if token.IsExported(item.Name) {
		g.Line("// %s decodes a dynamic wire value as a typed message.", decode)
	}
	g.Line("func %s(value __mrpc.Value) (out %s,err error) {schema:=__mrpc.NewSchema(nil);data,err:=schema.Encode([]__mrpc.Value{value});if err!=nil{return};encoded,err:=schema.Parse(data);if err!=nil{return};d:=encoded.Decoder(1);out,err=%s(d);if err==nil{err=d.Done()};return}", decode, item.Name, g.Function(mrpc.Type{Name: item.Name}, "Read"))
}

func (g *generator) service(item mrpc.Service) {
	clientType := item.Name + "Client"
	constructor := "new" + gen.Exported(clientType)
	binder := "bind" + gen.Exported(clientType)
	serve := "serve" + gen.Exported(item.Name)
	if token.IsExported(item.Name) {
		constructor = "New" + clientType
		binder = "Bind" + clientType
		serve = "Serve" + item.Name
	}
	g.Doc(item.Doc, "")
	g.handlerInterface(item.Name, item.Methods)
	g.Line("// %s calls the %s service through its bound RPC route.", clientType, item.Name)
	g.Line("type %s struct { client *__mrpc.Client }", clientType)
	g.Line("")
	g.Line("// %s constructs a client with the supplied binding options.", constructor)
	g.Line("func %s(options __mrpc.ClientOptions) *%s {", constructor, clientType)
	g.Line("\treturn &%s{client: __mrpc.NewClient(%sContract(), options)}", clientType, item.Name)
	g.Line("}")
	g.Line("")
	g.Line("// %s establishes the exact service binding without invoking a business method.", binder)
	g.Line("// An unimplemented binding allows the caller to select a local implementation.")
	g.Line("func %s(options __mrpc.ClientOptions) (*%s, error) {", binder, clientType)
	g.Line("\tclient := %s(options)", constructor)
	g.Line("\tif err := client.client.Bind(); err != nil { return nil, err }")
	g.Line("\treturn client, nil")
	g.Line("}")
	g.Line("")
	g.Line("// %sContract returns the service and resource method contract.", item.Name)
	g.Line("func %sContract() __mrpc.Contract {", item.Name)
	g.Line("\treturn __mrpc.Contract{Protocol: __mrpc.ContractProtocol, Methods: []__mrpc.Method{")
	for _, method := range item.Methods {
		g.Line("\t\t%s,", g.methodLiteral(item.Name, method.Name, ""))
	}
	for _, resource := range g.Catalog.ServiceResources(item) {
		for _, method := range resource.Methods {
			service := resource.Owner.Namespace + "::" + resource.Name
			g.Line("\t\t__mrpc.Method{ID: %q, Service: %q, Name: %q, ContractHash: %q, ResourceTypeHash: %q, Final: %t},", service+"."+method.Name, service, method.Name, resource.Owner.ContractID, resource.Owner.ResourceTypeID(resource.Name), gen.FinalMethod(resource.Owner, resource.Name, method.Name))
		}
	}
	g.Line("\t}, ValueTypes: []string{")
	for _, typ := range g.valueTypes {
		g.Line("%q,", typ)
	}
	g.Line("\t}}")
	g.Line("}")
	g.Line("")
	for _, method := range item.Methods {
		g.clientMethod(clientType, "c", item.Name, method, false)
	}
	g.Line("// Close releases the service binding; retained resources own their remaining lifetime.")
	g.Line("func (c *%s) Close() error { if c == nil { return nil }; return c.client.Close() }", clientType)
	g.Line("")
	for _, method := range item.Methods {
		g.providerMethod(item.Name, method)
	}
	if token.IsExported(item.Name) {
		g.Line("// %s runs a pull-based provider until its FFI publication closes.", serve)
	}
	g.Line("func %s(handler %sHandler, options __mrpc.ServerOptions) error {", serve, item.Name)
	g.Line("\tif handler == nil { return __mrpc.NewError(\"unavailable\", \"MRPC service handler is nil\") }")
	g.Line("\tserver, err := __mrpc.NewServer(options, %sContract())", item.Name)
	g.Line("\tif err != nil { return err }")
	g.Line("\tdefer server.Close()")
	g.Line("\tfor {")
	g.Line("\t\tevent, err := server.AcceptEncoded()")
	g.Line("\t\tif err != nil { return err }")
	g.Line("\t\tif event.Kind == \"cancel\" { server.Cancel(event.RequestID); continue }")
	g.Line("\t\tif event.Kind == \"release\" { server.DispatchResource(nil, event); continue }")
	g.Line("\t\tcontext, err := server.Begin(event)")
	g.Line("\t\tif err != nil { return err }")
	g.Line("\t\tif server.DispatchResource(context, event) { continue }")
	g.Line("\t\tgo func(event __mrpc.Event) {")
	g.Line("\t\t\tvar values *__mrpc.EncodedValues")
	g.Line("\t\t\tvar callErr error")
	g.Line("\t\t\tswitch event.Method.Name {")
	for _, method := range item.Methods {
		g.Line("\t\t\tcase %q:", method.Name)
		g.Line("\t\t\t\tvalues, callErr = __mrpcInvoke%s%s(context, server, handler, event.Encoded)", item.Name, method.Name)
	}
	g.Line("\t\t\tdefault:")
	g.Line("\t\t\t\tcallErr = __mrpc.NewError(\"not_found\", \"MRPC method is not implemented\")")
	g.Line("\t\t\t}")
	g.Line("\t\t\t_ = server.RespondEncoded(event.RequestID, values, callErr)")
	g.Line("\t\t}(event)")
	g.Line("\t}")
	g.Line("}")
	g.Line("")
}

func (g *generator) resource(item mrpc.Resource) {
	g.Doc(item.Doc, "")
	g.handlerInterface(item.Name, item.Methods)
	g.Line("// %s references an owned RPC resource.", item.Name)
	g.Line("type %s struct { resource *__mrpc.Resource; client *__mrpc.Client }", item.Name)
	hash := g.Catalog.ResourceTypeID(item.Name)
	g.Line("func %s(client *__mrpc.Client, value __mrpc.Value) (%s, error) { if value.Type == %q && value.Kind == \"nil\" { return %s{}, nil }; resource, err := client.DecodeResource(value, %q); if err != nil { return %s{}, err }; return %s{resource: resource, client: client}, nil }", g.Function(mrpc.Type{Name: item.Name}, "New"), item.Name, hash, item.Name, hash, item.Name, item.Name)
	g.Line("func %s(client *__mrpc.Client, value %s) (__mrpc.Value, error) { if value.resource == nil { return __mrpc.Value{Type: %q, Kind: \"nil\"}, nil }; return client.Reference(value.resource, %q) }", g.Function(mrpc.Type{Name: item.Name}, "Reference"), item.Name, hash, hash)
	g.Line("func %s(context *__mrpc.Context, server *__mrpc.Server, handler %sHandler) (__mrpc.Value, error) { if handler == nil { return __mrpc.Value{Type: %q, Kind: \"nil\"}, nil }; resource, err := server.ExportEncoded(context, handler, %q, __mrpcWrap%s(server, handler)); if err != nil { return __mrpc.Value{}, err }; return __mrpc.Value{Type: %q, Kind: \"resource\", Resource: resource}, nil }", g.Function(mrpc.Type{Name: item.Name}, "Export"), item.Name, hash, hash, item.Name, hash)
	g.Line("func %s(context *__mrpc.Context, server *__mrpc.Server, value __mrpc.Value) (%sHandler, error) { if err := context.Err(); err != nil { return nil, err }; if value.Type == %q && value.Kind == \"nil\" { return nil, nil }; if value.Type != %q || value.Kind != \"resource\" || value.Resource == nil || value.Resource.TypeHash != %q { return nil, __mrpc.NewError(\"invalid_argument\", \"invalid resource type\") }; raw, ok := server.ResourceValue(value.Resource); if !ok { return nil, __mrpc.NewError(\"not_found\", \"resource is closed\") }; handler, ok := raw.(%sHandler); if !ok { return nil, __mrpc.NewError(\"protocol\", \"invalid resource handler\") }; return handler, nil }", g.Function(mrpc.Type{Name: item.Name}, "Resolve"), item.Name, hash, hash, hash, item.Name)
	g.Line("")
	for _, method := range item.Methods {
		g.clientMethod(item.Name, "r", item.Name, method, true)
	}
	g.Line("// Close releases the remote resource and invalidates this handle.")
	g.Line("func (r *%s) Close() error {", item.Name)
	g.Line("\tif r == nil || r.client == nil { return nil }")
	g.Line("\terr := r.client.Release(r.resource)")
	g.Line("\tif err == nil { r.client = nil; r.resource = nil }")
	g.Line("\treturn err")
	g.Line("}")
	g.Line("")
	for _, method := range item.Methods {
		g.providerMethod(item.Name, method)
	}
	g.Line("func __mrpcWrap%s(server *__mrpc.Server, handler %sHandler) __mrpc.EncodedResourceHandler {", item.Name, item.Name)
	g.Line("\treturn func(context *__mrpc.Context, method __mrpc.Method, arguments *__mrpc.EncodedValues) (*__mrpc.EncodedValues, error) {")
	g.Line("\t\tswitch method.Name {")
	for _, method := range item.Methods {
		g.Line("\t\tcase %q:", method.Name)
		g.Line("\t\t\treturn __mrpcInvoke%s%s(context, server, handler, arguments)", item.Name, method.Name)
	}
	g.Line("\t\t}")
	g.Line("\t\treturn nil, __mrpc.NewError(\"not_found\", \"MRPC resource method is not implemented\")")
	g.Line("\t}")
	g.Line("}")
	g.Line("")
}

func (g *generator) handlerInterface(name string, methods []mrpc.Method) {
	g.Line("type %sHandler interface {", name)
	for _, method := range methods {
		g.Doc(method.Doc, "\t")
		params := make([]string, len(method.Params)+1)
		params[0] = "context *__mrpc.Context"
		for i, field := range method.Params {
			params[i+1] = field.Name + " " + g.Type(field.Type, true)
		}
		results := make([]string, 0, len(method.Results)+1)
		for _, field := range method.Results {
			results = append(results, field.Name+" "+g.Type(field.Type, true))
		}
		results = append(results, "err error")
		g.Line("\t%s(%s) (%s)", method.Name, strings.Join(params, ", "), strings.Join(results, ", "))
	}
	g.Line("}")
	g.Line("")
}

func (g *generator) providerMethod(owner string, method mrpc.Method) {
	handlerType := owner + "Handler"
	g.Line("func __mrpcInvoke%s%s(context *__mrpc.Context, server *__mrpc.Server, handler %s, arguments *__mrpc.EncodedValues) (values *__mrpc.EncodedValues, err error) {", owner, method.Name, handlerType)
	g.Line("\tdefer func() { if recover() != nil { values = nil; err = __mrpc.NewError(\"internal\", \"MRPC handler panicked\") } }()")
	g.Line("\td := arguments.Decoder(%d)", len(method.Params))
	args := make([]string, len(method.Params))
	for i, field := range method.Params {
		args[i] = fmt.Sprintf("argument%d", i)
		if g.IsResource(field.Type) {
			g.readEncodedReference(fmt.Sprintf("reference%d", i), "d", g.WireType(field.Type), "\t")
			g.Line("\targument%d, resolveErr := %s(context, server, reference%d); if resolveErr != nil { return nil, resolveErr }", i, g.Function(field.Type, "Resolve"), i)
		} else {
			g.ReadValue(args[i], "d", field.Type, "\t")
		}
	}
	g.Line("\tif err = d.Done(); err != nil { return }")
	resultNames := make([]string, len(method.Results))
	for i := range method.Results {
		resultNames[i] = fmt.Sprintf("result%d", i)
	}
	callResults := append(append([]string(nil), resultNames...), "callErr")
	handlerArgs := append([]string{"context"}, args...)
	g.Line("\t%s := handler.%s(%s)", strings.Join(callResults, ", "), method.Name, strings.Join(handlerArgs, ", "))
	g.Line("\tif callErr != nil { return nil, callErr }")
	g.Line("\tw := server.Schema().Encoder(%d)", len(method.Results))
	for i, field := range method.Results {
		if g.IsResource(field.Type) {
			g.Line("\tencoded%d, exportErr := %s(context, server, result%d)", i, g.Function(field.Type, "Export"), i)
			g.Line("\tif exportErr != nil { return nil, exportErr }")
			g.writeEncodedReference("w", fmt.Sprintf("encoded%d", i), g.WireType(field.Type), "\t")
		} else {
			g.WriteValue("w", fmt.Sprintf("result%d", i), field.Type, "\t")
		}
	}
	g.Line("\treturn w.Finish()")
	g.Line("}")
	g.Line("")
}

func (g *generator) clientMethod(receiverType, receiver, owner string, method mrpc.Method, resource bool) {
	method = g.BeginClientMethod(receiver, receiverType, method)
	owned := false
	for _, field := range method.Results {
		owned = owned || g.IsResource(field.Type)
	}
	client := receiver + ".client"
	if resource {
		g.Line("\tif %s == nil || %s.resource == nil || %s.resource.ObjectID == 0 || %s.client == nil { err = __mrpc.NewError(\"not_found\", \"resource is closed\"); return }", receiver, receiver, receiver, receiver)
	}
	g.Line("\tw := %s.Schema().Encoder(%d)", client, len(method.Params))
	for i, field := range method.Params {
		if g.IsResource(field.Type) {
			g.Line("\targument%d, referenceErr := %s(%s, %s); if referenceErr != nil { err = referenceErr; return }", i, g.Function(field.Type, "Reference"), client, field.Name)
			g.writeEncodedReference("w", fmt.Sprintf("argument%d", i), g.WireType(field.Type), "\t")
		} else {
			g.WriteValue("w", field.Name, field.Type, "\t")
		}
	}
	g.Line("\targuments, encodeErr := w.Finish(); if encodeErr != nil { err=encodeErr; return }")
	receiverExpr := "nil"
	resourceHash := ""
	if resource {
		receiverExpr = receiver + ".resource"
		resourceHash = g.Catalog.ResourceTypeID(owner)
	}
	target, ownership := gen.LocalName(method, "__mrpcResult"), "data"
	if owned {
		ownership = "owned"
	}
	g.Line("\t%s, callErr := %s.CallEncoded(%s, %s, arguments, %t, func(lease uint64, epoch uint64, object uint64, timeout int64, payload []byte) ([]byte, string, int) {", target, client, g.methodLiteral(owner, method.Name, resourceHash), receiverExpr, owned)
	g.Line("\t\treturn %s.Invoke(%q,%q,mrpcContractID,%q,%q,lease,epoch,object,timeout,payload)", g.FFIAlias, rpc.FFIRoute, g.Catalog.Namespace+"::"+owner+"."+method.Name, resourceHash, ownership)
	g.Line("\t})")
	g.Line("\tif callErr != nil { err = callErr; return }")
	if owned {
		g.Line("\tdefer %s.Discard()", target)
	}
	g.Line("\td := %s.Encoded.Decoder(%d)", target, len(method.Results))
	for i, field := range method.Results {
		if g.IsResource(field.Type) {
			g.readEncodedReference(fmt.Sprintf("reference%d", i), "d", g.WireType(field.Type), "\t")
			g.Line("\t%s, err = %s(%s, reference%d); if err != nil { return }", field.Name, g.Function(field.Type, "New"), client, i)
		} else {
			g.ReadValue("decoded"+strconv.Itoa(i), "d", field.Type, "\t")
			g.Line("\t%s = decoded%d", field.Name, i)
		}
	}
	g.Line("\tif err = d.Done(); err != nil { return }")
	if owned {
		g.Line("\terr = %s.Accept()", target)
	}
	g.Line("\treturn")
	g.Line("}")
	g.Line("")
}

func (g *generator) methodLiteral(owner, method, resourceHash string) string {
	service := g.Catalog.Namespace + "::" + owner
	return fmt.Sprintf("__mrpc.Method{ID: %q, Service: %q, Name: %q, ContractHash: mrpcContractID, ResourceTypeHash: %q, Final: %t}", service+"."+method, service, method, resourceHash, gen.FinalMethod(g.Catalog, owner, method))
}
