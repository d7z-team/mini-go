package gen

import (
	"cmp"
	"fmt"
	"go/token"
	"slices"

	"github.com/d7z-team/mini-go/tooling/mrpc"
)

func (g *GoSource) rpcPackage() string {
	if g.MiniGo {
		return "__mrpc"
	}
	return "minigorpc"
}

func (g *GoSource) protocolError(message string) string {
	if g.MiniGo {
		return fmt.Sprintf("__mrpc.NewError(\"protocol\",%q)", message)
	}
	return fmt.Sprintf("fmt.Errorf(%q)", message)
}

// MessageCodec emits the typed encoder and decoder in field ID order.
func (g *GoSource) MessageCodec(item mrpc.Message) {
	typ := mrpc.Type{Kind: mrpc.TypeName, Name: item.Name}
	name := g.Type(typ, false)
	writeName, readName := g.Function(typ, "Write"), g.Function(typ, "Read")
	fields := slices.Clone(item.Fields)
	slices.SortFunc(fields, func(a, b mrpc.Field) int { return cmp.Compare(a.ID, b.ID) })
	if g.MiniGo && token.IsExported(name) {
		g.Line("// %s encodes one typed message into the binding writer.", writeName)
	}
	g.Line("func %s(w *%s.ValueEncoder, value %s) (err error) {", writeName, g.rpcPackage(), name)
	g.Line("if !w.Begin(%q,%s.ValueStruct) { return w.Err() }; if !w.Size(%d,1) { return w.Err() }", g.Catalog.Namespace+"."+item.Name, g.rpcPackage(), len(fields))
	for _, field := range fields {
		g.Line("w.Uint(%d)", field.ID)
		g.WriteValue("w", "value."+Exported(field.Name), field.Type, "")
	}
	g.Line("w.End(); return w.Err() }")
	if g.MiniGo && token.IsExported(name) {
		g.Line("// %s decodes one typed message from the binding reader.", readName)
	}
	g.Line("func %s(d *%s.ValueDecoder) (out %s, err error) {", readName, g.rpcPackage(), name)
	g.Line("if d.Header(%q)!=%s.ValueStruct { return out,%s }; if d.Count()!=%d { return out,%s }", g.Catalog.Namespace+"."+item.Name, g.rpcPackage(), g.protocolError("invalid MRPC message"), len(fields), g.protocolError("invalid MRPC field count"))
	for i := range fields {
		g.Line("var found%d bool", i)
	}
	g.Line("for i:=0;i<%d;i++ { switch d.Uint() {", len(fields))
	for i, field := range fields {
		g.Line("case %d: if found%d { return out,%s }; found%d=true", field.ID, i, g.protocolError("duplicate MRPC field"), i)
		g.ReadValue(fmt.Sprintf("field%d", i), "d", field.Type, "")
		g.Line("out.%s=field%d", Exported(field.Name), i)
	}
	g.Line("default: return out,%s } }; return out,d.Err() }", g.protocolError("unknown MRPC field"))
}

func scalarCodec(name string) (kind, method, raw string) {
	switch name {
	case "bool":
		return "Bool", "Bool", "bool"
	case "string":
		return "String", "String", "string"
	case "bytestring":
		return "Bytes", "ByteString", "string"
	case "uint8", "uint16", "uint32", "uint64":
		return "Uint", "Uint", "uint64"
	case "float32", "float64":
		return "Float", "Float", "float64"
	case "complex64", "complex128":
		return "Complex", "Float", "complex128"
	default: // Signed integers and enums.
		return "Int", "Int", "int64"
	}
}

func collectionKind(typ mrpc.Type) string {
	switch typ.Kind {
	case mrpc.TypeMap:
		return "Map"
	case mrpc.TypeOptional:
		return "Optional"
	default:
		if typ.Elem.Kind == mrpc.TypeName && typ.Elem.Qualifier == "" && typ.Elem.Name == "uint8" {
			return "Bytes"
		}
		return "Slice"
	}
}

// WriteValue emits the statements for encoding one non-resource value.
func (g *GoSource) WriteValue(w, expression string, typ mrpc.Type, indent string) {
	text := g.WireType(typ)
	if typ.Kind == mrpc.TypeName {
		if g.resolve(typ).Kind == "message" {
			g.Line("%serr=%s(%s,%s);if err!=nil {return}", indent, g.Function(typ, "Write"), w, expression)
			return
		}
		kind, call, raw := scalarCodec(typ.Name)
		value := expression
		switch kind {
		case "Int", "Uint", "Float":
			value = raw + "(" + expression + ")"
		case "Complex":
			value = "float64(real(" + expression + "))"
		}
		g.Line("%sif !%s.Begin(%q,%s.Value%s) {err=%s.Err();return};%s.%s(%s)", indent, w, text, g.rpcPackage(), kind, w, w, call, value)
		if kind == "Complex" {
			g.Line("%s%s.Float(float64(imag(%s)))", indent, w, expression)
		}
		g.Line("%s%s.End()", indent, w)
		return
	}
	kind := collectionKind(typ)
	g.Line("%sif %s==nil { if !%s.Begin(%q,%s.ValueNil) {err=%s.Err();return};%s.End() } else {", indent, expression, w, text, g.rpcPackage(), w, w)
	g.Line("%sif !%s.Begin(%q,%s.Value%s) {err=%s.Err();return}", indent+"\t", w, text, g.rpcPackage(), kind, w)
	switch typ.Kind {
	case mrpc.TypeOptional:
		child := "*(" + expression + ")"
		if typ.Elem.Kind == mrpc.TypeMap {
			// The map index must apply to the dereferenced optional.
			child = "(" + child + ")"
		}
		g.WriteValue(w, child, *typ.Elem, indent+"\t")
	case mrpc.TypeSlice:
		if kind == "Bytes" {
			g.Line("%s%s.Bytes(%s)", indent+"\t", w, expression)
		} else {
			g.Line("%sif !%s.Size(len(%s),1) {err=%s.Err();return};for _,item:=range %s {", indent+"\t", w, expression, w, expression)
			g.WriteValue(w, "item", *typ.Elem, indent+"\t\t")
			g.Line("%s}", indent+"\t")
		}
	case mrpc.TypeMap:
		g.Line("%sif !%s.Size(len(%s),2) {err=%s.Err();return}; entries:=make([]struct{ key %s; wire *%s.EncodedValues },0,len(%s))", indent+"\t", w, expression, w, g.Type(*typ.Key, false), g.rpcPackage(), expression)
		g.Line("%sfor key:=range %s { keyWriter:=%s.KeyEncoder()", indent+"\t", expression, w)
		g.WriteValue("keyWriter", "key", *typ.Key, indent+"\t\t")
		g.Line("%swire,encodeErr:=keyWriter.Finish();if encodeErr!=nil {err=encodeErr;return};entries=append(entries,struct{key %s;wire *%s.EncodedValues}{key,wire}) }", indent+"\t\t", g.Type(*typ.Key, false), g.rpcPackage())
		less := "entries[i].wire.Compare(entries[j].wire)<0"
		if g.MiniGo {
			less = "entries[i].wire.Less(entries[j].wire)"
		}
		g.Line("%ssort.Slice(entries,func(i,j int)bool{return %s});for _,entry:=range entries { %s.Key(entry.wire);item:=%s[entry.key]", indent+"\t", less, w, expression)
		g.WriteValue(w, "item", *typ.Elem, indent+"\t\t")
		g.Line("%s}", indent+"\t")
	}
	g.Line("%s%s.End()", indent+"\t", w)
	g.Line("%s}", indent)
}

// ReadValue emits the statements for decoding one non-resource value.
func (g *GoSource) ReadValue(name, d string, typ mrpc.Type, indent string) {
	text, source := g.WireType(typ), g.Type(typ, false)
	if typ.Kind == mrpc.TypeName {
		if g.resolve(typ).Kind == "message" {
			g.Line("%svar %s %s;%s,err=%s(%s);if err!=nil{return}", indent, name, source, name, g.Function(typ, "Read"), d)
			return
		}
		kind, call, raw := scalarCodec(typ.Name)
		g.Line("%sif %s.Header(%q)!=%s.Value%s {err=%s;return}", indent, d, text, g.rpcPackage(), kind, g.protocolError("invalid MRPC typed value"))
		if kind == "Complex" {
			g.Line("%sraw%s:=complex(%s.Float(),%s.Float())", indent, name, d, d)
		} else {
			g.Line("%sraw%s:=%s.%s()", indent, name, d, call)
		}
		g.Line("%s%s:=%s(raw%s)", indent, name, source, name)
		if raw == "int64" || raw == "uint64" {
			g.Line("%sif %s(%s)!=raw%s {err=%s;return}", indent, raw, name, name, g.protocolError("MRPC numeric overflow"))
		}
		switch typ.Name {
		case "float32":
			g.Line("%sif !math.IsNaN(raw%s) && float64(%s)!=raw%s {err=%s;return}", indent, name, name, name, g.protocolError("MRPC numeric overflow"))
		case "complex64":
			g.Line("%sif (!math.IsNaN(real(raw%s)) && float64(real(%s))!=real(raw%s)) || (!math.IsNaN(imag(raw%s)) && float64(imag(%s))!=imag(raw%s)) {err=%s;return}", indent, name, name, name, name, name, name, g.protocolError("MRPC numeric overflow"))
		}
		return
	}
	// A nested decoder needs both its destination and the child in scope.
	item := "item"
	if name == item {
		item = "child"
	}
	g.Line("%svar %s %s", indent, name, source)
	kind := collectionKind(typ)
	g.Line("%skind%s:=%s.Header(%q);if kind%s==%s.Value%s {", indent, name, d, text, name, g.rpcPackage(), kind)
	switch typ.Kind {
	case mrpc.TypeOptional:
		g.ReadValue(item, d, *typ.Elem, indent+"\t")
		g.Line("%s%s=&%s", indent+"\t", name, item)
	case mrpc.TypeSlice:
		if kind == "Bytes" {
			g.Line("%s%s=%s.Bytes()", indent+"\t", name, d)
		} else {
			g.Line("%scount:=%s.Count();%s=make(%s,0,count);for i:=0;i<count;i++ {", indent+"\t", d, name, source)
			g.ReadValue(item, d, *typ.Elem, indent+"\t\t")
			g.Line("%s%s=append(%s,%s) }", indent+"\t\t", name, name, item)
		}
	case mrpc.TypeMap:
		g.Line("%scount:=%s.Count();%s=make(%s,count);for i:=0;i<count;i++ {", indent+"\t", d, name, source)
		g.ReadValue("key", d, *typ.Key, indent+"\t\t")
		g.ReadValue(item, d, *typ.Elem, indent+"\t\t")
		g.Line("%sif _,exists:=%s[key];exists {err=%s;return};%s[key]=%s }", indent+"\t\t", name, g.protocolError("duplicate MRPC map key"), name, item)
	}
	g.Line("%s} else if kind%s!=%s.ValueNil {err=%s;return}", indent, name, g.rpcPackage(), g.protocolError("invalid MRPC collection"))
}
