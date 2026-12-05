package gogen

import (
	"fmt"
	"sort"
	"strings"

	"github.com/d7z-team/mini-go/tooling/mrpc"
)

func (g *generator) writeEncodedReference(w, value, text, indent string) {
	g.line("%sif %s.Resource==nil {if !%s.Begin(%q,minigorpc.ValueNil) {err=%s.Err();return} } else {if !%s.Begin(%q,minigorpc.ValueResource) {err=%s.Err();return};%s.Resource(*%s.Resource)};%s.End()", indent, value, w, text, w, w, text, w, w, value, w)
}

func (g *generator) readEncodedReference(name, d, text, indent string) {
	g.line("%s%s:=minigorpc.Value{Type:%q};kind%s:=%s.Header(%q);if kind%s==minigorpc.ValueResource {ref:=%s.Resource();%s.Resource=&ref} else if kind%s!=minigorpc.ValueNil {err=fmt.Errorf(\"invalid MRPC resource\");return}", indent, name, text, name, d, text, name, d, name, name)
}

func (g *generator) encodedMessage(item mrpc.Message) {
	name := g.typeName(item.Name)
	fields := append([]mrpc.Field(nil), item.Fields...)
	sort.Slice(fields, func(i, j int) bool { return fields[i].ID < fields[j].ID })
	g.line("func Write%s(w *minigorpc.ValueEncoder, value %s) (err error) {", name, name)
	g.line("if !w.Begin(%q,minigorpc.ValueStruct) { return w.Err() }; if !w.Size(%d,1) { return w.Err() }", g.catalog.Namespace+"."+item.Name, len(fields))
	for _, field := range fields {
		g.line("w.Uint(%d)", field.ID)
		g.writeEncoded("w", "value."+exported(field.Name), field.Type, "")
	}
	g.line("w.End(); return w.Err() }")
	g.line("func Read%s(d *minigorpc.ValueDecoder) (out %s, err error) {", name, name)
	g.line("if d.Header(%q)!=minigorpc.ValueStruct { return out,fmt.Errorf(\"invalid MRPC message\") }; if d.Count()!=%d { return out,fmt.Errorf(\"invalid MRPC field count\") }", g.catalog.Namespace+"."+item.Name, len(fields))
	for i := range fields {
		g.line("var found%d bool", i)
	}
	g.line("for i:=0;i<%d;i++ { switch d.Uint() {", len(fields))
	for i, field := range fields {
		g.line("case %d: if found%d { return out,fmt.Errorf(\"duplicate MRPC field\") }; found%d=true", field.ID, i, i)
		g.readEncoded(fmt.Sprintf("field%d", i), "d", field.Type, "")
		g.line("out.%s=field%d", exported(field.Name), i)
	}
	g.line("default: return out,fmt.Errorf(\"unknown MRPC field\") } }; return out,d.Err() }")
}

func (g *generator) encodedNamed(typ mrpc.Type) (string, bool) {
	resolved, err := g.catalog.ResolveType(typ)
	if err != nil {
		g.err = err
		return "", false
	}
	name := g.typeName(typ.Name)
	if typ.Qualifier != "" {
		name = typ.Qualifier + "." + g.importedTypeName(typ.Qualifier, typ.Name)
	}
	return name, resolved.Kind == "message"
}

func (g *generator) writeEncoded(w, expression string, typ mrpc.Type, indent string) {
	text := g.wireType(typ)
	if typ.Kind == mrpc.TypeName {
		name, message := g.encodedNamed(typ)
		if message {
			prefix, base := "", name
			if dot := strings.LastIndexByte(name, '.'); dot >= 0 {
				prefix, base = name[:dot+1], name[dot+1:]
			}
			g.line("%serr=%sWrite%s(%s,%s);if err!=nil {return}", indent, prefix, base, w, expression)
			return
		}
		kind, call, value := "Int", "Int", "int64("+expression+")"
		switch typ.Name {
		case "bool":
			kind, call, value = "Bool", "Bool", expression
		case "string":
			kind, call, value = "String", "String", expression
		case "uint8", "uint16", "uint32", "uint64":
			kind, call, value = "Uint", "Uint", "uint64("+expression+")"
		case "float32", "float64":
			kind, call, value = "Float", "Float", "float64("+expression+")"
		case "complex64", "complex128":
			kind, call, value = "Complex", "Float", "float64(real("+expression+"))"
		}
		g.line("%sif !%s.Begin(%q,minigorpc.Value%s) {err=%s.Err();return};%s.%s(%s)", indent, w, text, kind, w, w, call, value)
		if kind == "Complex" {
			g.line("%s%s.Float(float64(imag(%s)))", indent, w, expression)
		}
		g.line("%s%s.End()", indent, w)
		return
	}
	kind := "Slice"
	if typ.Kind == mrpc.TypeMap {
		kind = "Map"
	}
	if typ.Kind == mrpc.TypeOptional {
		kind = "Optional"
	}
	bytes := typ.Kind == mrpc.TypeSlice && typ.Elem.Kind == mrpc.TypeName && typ.Elem.Qualifier == "" && typ.Elem.Name == "uint8"
	if bytes {
		kind = "Bytes"
	}
	g.line("%sif %s==nil { if !%s.Begin(%q,minigorpc.ValueNil) {err=%s.Err();return};%s.End() } else {", indent, expression, w, text, w, w)
	g.line("%sif !%s.Begin(%q,minigorpc.Value%s) {err=%s.Err();return}", indent+"\t", w, text, kind, w)
	switch typ.Kind {
	case mrpc.TypeOptional:
		g.writeEncoded(w, "*("+expression+")", *typ.Elem, indent+"\t")
	case mrpc.TypeSlice:
		if bytes {
			g.line("%s%s.Bytes(%s)", indent+"\t", w, expression)
		} else {
			g.line("%sif !%s.Size(len(%s),1) {err=%s.Err();return};for _,item:=range %s {", indent+"\t", w, expression, w, expression)
			g.writeEncoded(w, "item", *typ.Elem, indent+"\t\t")
			g.line("%s}", indent+"\t")
		}
	case mrpc.TypeMap:
		g.line("%sif !%s.Size(len(%s),2) {err=%s.Err();return}; entries:=make([]struct{ key %s; wire *minigorpc.EncodedValues },0,len(%s))", indent+"\t", w, expression, w, g.goType(*typ.Key, false), expression)
		g.line("%sfor key:=range %s { keyWriter:=%s.KeyEncoder()", indent+"\t", expression, w)
		g.writeEncoded("keyWriter", "key", *typ.Key, indent+"\t\t")
		g.line("%swire,encodeErr:=keyWriter.Finish();if encodeErr!=nil {err=encodeErr;return};entries=append(entries,struct{key %s;wire *minigorpc.EncodedValues}{key,wire}) }", indent+"\t\t", g.goType(*typ.Key, false))
		g.line("%ssort.Slice(entries,func(i,j int)bool{return entries[i].wire.Compare(entries[j].wire)<0});for _,entry:=range entries { %s.Key(entry.wire);item:=%s[entry.key]", indent+"\t", w, expression)
		g.writeEncoded(w, "item", *typ.Elem, indent+"\t\t")
		g.line("%s}", indent+"\t")
	}
	g.line("%s%s.End()", indent+"\t", w)
	g.line("%s}", indent)
}

func (g *generator) readEncoded(name, d string, typ mrpc.Type, indent string) {
	text, source := g.wireType(typ), g.goType(typ, false)
	if typ.Kind == mrpc.TypeName {
		decl, message := g.encodedNamed(typ)
		if message {
			prefix, base := "", decl
			if dot := strings.LastIndexByte(decl, '.'); dot >= 0 {
				prefix, base = decl[:dot+1], decl[dot+1:]
			}
			g.line("%svar %s %s;%s,err=%sRead%s(%s);if err!=nil{return}", indent, name, source, name, prefix, base, d)
			return
		}
		kind, call, raw := "Int", "Int", "int64"
		switch typ.Name {
		case "bool":
			kind, call, raw = "Bool", "Bool", "bool"
		case "string":
			kind, call, raw = "String", "String", "string"
		case "uint8", "uint16", "uint32", "uint64":
			kind, call, raw = "Uint", "Uint", "uint64"
		case "float32", "float64":
			kind, call, raw = "Float", "Float", "float64"
		case "complex64", "complex128":
			kind, call, raw = "Complex", "Float", "complex128"
		}
		g.line("%sif %s.Header(%q)!=minigorpc.Value%s {err=fmt.Errorf(\"invalid MRPC typed value\");return}", indent, d, text, kind)
		if kind == "Complex" {
			g.line("%sraw%s:=complex(%s.Float(),%s.Float())", indent, name, d, d)
		} else {
			g.line("%sraw%s:=%s.%s()", indent, name, d, call)
		}
		g.line("%s%s:=%s(raw%s)", indent, name, source, name)
		if raw == "int64" || raw == "uint64" {
			g.line("%sif %s(%s)!=raw%s {err=fmt.Errorf(\"MRPC numeric overflow\");return}", indent, raw, name, name)
		}
		switch typ.Name {
		case "float32":
			g.line("%sif !math.IsNaN(raw%s) && float64(%s)!=raw%s {err=fmt.Errorf(\"MRPC numeric overflow\");return}", indent, name, name, name)
		case "complex64":
			g.line("%sif (!math.IsNaN(real(raw%s)) && float64(real(%s))!=real(raw%s)) || (!math.IsNaN(imag(raw%s)) && float64(imag(%s))!=imag(raw%s)) {err=fmt.Errorf(\"MRPC numeric overflow\");return}", indent, name, name, name, name, name, name)
		}
		return
	}
	g.line("%svar %s %s", indent, name, source)
	kind := "Slice"
	if typ.Kind == mrpc.TypeMap {
		kind = "Map"
	}
	if typ.Kind == mrpc.TypeOptional {
		kind = "Optional"
	}
	bytes := typ.Kind == mrpc.TypeSlice && typ.Elem.Kind == mrpc.TypeName && typ.Elem.Qualifier == "" && typ.Elem.Name == "uint8"
	if bytes {
		kind = "Bytes"
	}
	g.line("%skind%s:=%s.Header(%q);if kind%s==minigorpc.Value%s {", indent, name, d, text, name, kind)
	switch typ.Kind {
	case mrpc.TypeOptional:
		g.readEncoded("item", d, *typ.Elem, indent+"\t")
		g.line("%s%s=&item", indent+"\t", name)
	case mrpc.TypeSlice:
		if bytes {
			g.line("%s%s=%s.Bytes()", indent+"\t", name, d)
		} else {
			g.line("%scount:=%s.Count();%s=make(%s,0,count);for i:=0;i<count;i++ {", indent+"\t", d, name, source)
			g.readEncoded("item", d, *typ.Elem, indent+"\t\t")
			g.line("%s%s=append(%s,item) }", indent+"\t\t", name, name)
		}
	case mrpc.TypeMap:
		g.line("%scount:=%s.Count();%s=make(%s,count);for i:=0;i<count;i++ {", indent+"\t", d, name, source)
		g.readEncoded("key", d, *typ.Key, indent+"\t\t")
		g.readEncoded("item", d, *typ.Elem, indent+"\t\t")
		g.line("%sif _,exists:=%s[key];exists {err=fmt.Errorf(\"duplicate MRPC map key\");return};%s[key]=item }", indent+"\t\t", name, name)
	}
	g.line("%s} else if kind%s!=minigorpc.ValueNil {err=fmt.Errorf(\"invalid MRPC collection\");return}", indent, name)
}
