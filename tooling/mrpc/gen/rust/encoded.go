package rustgen

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/d7z-team/mini-go/tooling/mrpc"
)

func (g *generator) writeEncoded(typ mrpc.Type, expression string) string {
	binding := "let value=" + expression + ";"
	if expression == "value" {
		binding = ""
	}
	text := strconv.Quote(g.wire(typ))
	kind, body := "", ""
	switch typ.Kind {
	case mrpc.TypeOptional:
		kind = "Optional"
		body = g.writeEncoded(*typ.Elem, "item")
	case mrpc.TypeSlice:
		if typ.Elem.Qualifier == "" && typ.Elem.Name == "uint8" {
			kind = "Bytes"
			body = "w.bytes(item)?;"
		} else {
			kind = "Slice"
			body = "w.size(item.len(),1)?; for child in item {" + g.writeEncoded(*typ.Elem, "child") + "}"
		}
	case mrpc.TypeMap:
		kind = "Map"
		body = "w.size(item.len(),2)?; let mut entries=Vec::with_capacity(item.len()); for (key,value) in item { let mut key_writer=w.key_encoder()?; { let w=&mut key_writer; " + g.writeEncoded(*typ.Key, "key") + " } entries.push((key_writer.finish()?,value)); } entries.sort_by(|a,b|a.0.bytes().cmp(b.0.bytes())); for (key,value) in entries { w.key(&key)?; " + g.writeEncoded(*typ.Elem, "value") + " }"
	default:
		if typ.Qualifier == "" {
			switch typ.Name {
			case "bool":
				kind, body = "Bool", "w.bool(*value)?;"
			case "string":
				kind, body = "String", "w.string(value)?;"
			case "bytestring":
				kind, body = "Bytes", "w.bytes(value)?;"
			case "int64":
				kind, body = "Int", "w.int(*value)?;"
			case "int8", "int16", "int32":
				kind, body = "Int", "w.int(*value as i64)?;"
			case "uint64":
				kind, body = "Uint", "w.uint(*value)?;"
			case "uint8", "uint16", "uint32":
				kind, body = "Uint", "w.uint(*value as u64)?;"
			case "float64":
				kind, body = "Float", "w.float(*value)?;"
			case "float32":
				kind, body = "Float", "w.float(*value as f64)?;"
			case "complex128":
				kind, body = "Complex", "w.float(value.re)?;w.float(value.im)?;"
			case "complex64":
				kind, body = "Complex", "w.float(value.re as f64)?;w.float(value.im as f64)?;"
			}
		}
		if kind == "" {
			resolved, err := g.catalog.ResolveType(typ)
			if err != nil {
				g.err = err
				return ""
			}
			if resolved.Kind == "message" {
				return "{" + binding + "value.write(w)?;}"
			}
			kind, body = "Int", "w.int(value.0 as i64)?;"
		}
	}
	if typ.Kind == mrpc.TypeOptional || typ.Kind == mrpc.TypeSlice || typ.Kind == mrpc.TypeMap {
		return "{" + binding + "match value.as_ref(){None=>{w.begin(" + text + ",__rpc::ValueKind::Nil)?;w.end();},Some(item)=>{w.begin(" + text + ",__rpc::ValueKind::" + kind + ")?;" + body + "w.end();}}}"
	}
	return "{" + binding + "w.begin(" + text + ",__rpc::ValueKind::" + kind + ")?;" + body + "w.end();}"
}

func (g *generator) readEncoded(typ mrpc.Type, owner string) string {
	text := strconv.Quote(g.wire(typ))
	invalid := "return Err(__rpc::Status::new(\"protocol\",\"invalid MRPC typed value\"))"
	kind, body := "", ""
	switch typ.Kind {
	case mrpc.TypeOptional:
		kind = "Optional"
		body = g.readEncoded(*typ.Elem, owner)
	case mrpc.TypeSlice:
		if typ.Elem.Qualifier == "" && typ.Elem.Name == "uint8" {
			kind = "Bytes"
			body = "d.bytes()?"
		} else {
			kind = "Slice"
			body = "{let count=d.count()?;let mut values=Vec::with_capacity(count);for _ in 0..count{values.push(" + g.readEncoded(*typ.Elem, "") + ");}values}"
		}
	case mrpc.TypeMap:
		kind = "Map"
		body = "{let count=d.count()?;let mut values=std::collections::BTreeMap::new();for _ in 0..count {let key=" + g.readEncoded(*typ.Key, "") + ";let value=" + g.readEncoded(*typ.Elem, "") + ";if values.insert(key,value).is_some(){return Err(__rpc::Status::new(\"protocol\",\"duplicate MRPC map key\"));}}values}"
	default:
		if typ.Qualifier == "" {
			switch typ.Name {
			case "bool":
				kind, body = "Bool", "d.bool()?"
			case "string":
				kind, body = "String", "d.string()?"
			case "bytestring":
				kind, body = "Bytes", "d.bytes()?"
			case "int64":
				kind, body = "Int", "d.int()?"
			case "uint64":
				kind, body = "Uint", "d.uint()?"
			case "int8", "int16", "int32":
				kind, body = "Int", g.rustType(typ, false, "")+"::try_from(d.int()?).map_err(|_|__rpc::Status::new(\"protocol\",\"integer overflow\"))?"
			case "uint8", "uint16", "uint32":
				kind, body = "Uint", g.rustType(typ, false, "")+"::try_from(d.uint()?).map_err(|_|__rpc::Status::new(\"protocol\",\"integer overflow\"))?"
			case "float64":
				kind, body = "Float", "d.float()?"
			case "float32":
				kind, body = "Float", "{let raw=d.float()?;let value=raw as f32;if !raw.is_nan() && value as f64!=raw {return Err(__rpc::Status::new(\"protocol\",\"float overflow\"));}value}"
			case "complex64", "complex128":
				kind = "Complex"
				body = "{let re=d.float()?;let im=d.float()?;"
				if typ.Name == "complex64" {
					body += "if (!re.is_nan() && (re as f32) as f64!=re)||(!im.is_nan() && (im as f32) as f64!=im){return Err(__rpc::Status::new(\"protocol\",\"complex overflow\"));}"
				}
				if typ.Name == "complex64" {
					body += g.rustType(typ, false, "") + "{re:re as f32,im:im as f32}}"
				} else {
					body += g.rustType(typ, false, "") + "{re,im}}"
				}
			}
		}
		if kind == "" {
			resolved, err := g.catalog.ResolveType(typ)
			if err != nil {
				g.err = err
				return ""
			}
			if resolved.Kind == "message" {
				body = g.named(typ) + "::read(d)?"
			} else {
				kind, body = "Int", g.named(typ)+"(i32::try_from(d.int()?).map_err(|_|__rpc::Status::new(\"protocol\",\"enum overflow\"))?)"
			}
		}
	}
	if typ.Kind == mrpc.TypeOptional || typ.Kind == mrpc.TypeSlice || typ.Kind == mrpc.TypeMap {
		return "match d.kind(" + text + ")? {__rpc::ValueKind::Nil=>None,__rpc::ValueKind::" + kind + "=>Some(" + body + "),_=>{" + invalid + "}}"
	}
	if kind != "" {
		body = "{d.header(" + text + ",__rpc::ValueKind::" + kind + ")?;" + body + "}"
	}
	if g.boxed(owner, typ) {
		body = "Box::new(" + body + ")"
	}
	return body
}

func (g *generator) writeReference(expression, typ string) string {
	return fmt.Sprintf("{let value=%s;value.expect_type(%q)?;match &value.data {__rpc::Data::Nil=>{w.begin(%q,__rpc::ValueKind::Nil)?;},__rpc::Data::Resource(reference)=>{w.begin(%q,__rpc::ValueKind::Resource)?;w.resource(reference)?;},_=>return Err(__rpc::Status::new(\"protocol\",\"invalid resource\"))};w.end();}", expression, typ, typ, typ)
}

func (g *generator) readReference(typ string) string {
	return fmt.Sprintf("match d.kind(%q)? {__rpc::ValueKind::Nil=>__rpc::Value::new(%q,__rpc::Data::Nil),__rpc::ValueKind::Resource=>__rpc::Value::resource(d.resource()?),_=>return Err(__rpc::Status::new(\"protocol\",\"invalid resource\"))}", typ, typ)
}

func (g *generator) encodedMessage(item mrpc.Message) {
	item.Fields = append([]mrpc.Field(nil), item.Fields...)
	sort.Slice(item.Fields, func(i, j int) bool { return item.Fields[i].ID < item.Fields[j].ID })
	g.line("impl %s { pub fn write(&self,w:&mut __rpc::ValueEncoder)->__rpc::Result<()> {w.begin(%q,__rpc::ValueKind::Struct)?;w.size(%d,1)?;", g.name(item.Name), g.catalog.Namespace+"."+item.Name, len(item.Fields))
	for _, field := range item.Fields {
		g.line("w.uint(%d)?;%s", field.ID, g.writeEncoded(field.Type, "&self."+identifier(field.Name)))
	}
	g.line("w.end();Ok(())} pub fn read(d:&mut __rpc::ValueDecoder<'_>)->__rpc::Result<Self>{d.header(%q,__rpc::ValueKind::Struct)?;if d.count()?!=%d {return Err(__rpc::Status::new(\"protocol\",\"invalid message field count\"));}", g.catalog.Namespace+"."+item.Name, len(item.Fields))
	for _, field := range item.Fields {
		g.line("let mut field_%d=None;", field.ID)
	}
	g.line("for _ in 0..%d {match d.uint()?{", len(item.Fields))
	for _, field := range item.Fields {
		g.line("%d=>{if field_%d.is_some(){return Err(__rpc::Status::new(\"protocol\",\"duplicate message field\"));}field_%d=Some(%s);},", field.ID, field.ID, field.ID, g.readEncoded(field.Type, item.Name))
	}
	g.line("_=>return Err(__rpc::Status::new(\"protocol\",\"unknown message field\")),}}Ok(Self{")
	for _, field := range item.Fields {
		g.line("%s:field_%d.ok_or_else(||__rpc::Status::new(\"protocol\",\"missing message field\"))?,", identifier(field.Name), field.ID)
	}
	g.line("})}}")
}

func (g *generator) invokeEncoded(method mrpc.Method, handler string) {
	g.line("let mut decoder=arguments.decoder(%d)?;let d=&mut decoder;", len(method.Params))
	args := []string{"context.clone()"}
	for i, field := range method.Params {
		expression := g.readEncoded(field.Type, "")
		if g.resource(field.Type) {
			expression = g.named(field.Type) + "Resource::resolve(&context,&(" + g.readReference(g.resourceWire(field.Type)) + "))?"
		}
		g.line("let arg%d=%s;", i, expression)
		args = append(args, fmt.Sprintf("arg%d", i))
	}
	g.line("d.done()?;")
	assignment := "let result="
	if len(method.Results) == 0 {
		assignment = ""
	}
	g.line("%s%s.%s(%s).await?;", assignment, handler, identifier(method.Name), strings.Join(args, ","))
	if len(method.Results) == 0 {
		g.line("let encoder=arguments.schema().encoder(0,arguments.limits())?;")
	} else {
		g.line("let mut encoder=arguments.schema().encoder(%d,arguments.limits())?;let w=&mut encoder;", len(method.Results))
	}
	for i, field := range method.Results {
		if g.resource(field.Type) {
			g.line("let reference=%sResource::export(&context,result.%d)?;%s", g.named(field.Type), i, g.writeReference("&reference", g.resourceWire(field.Type)))
		} else {
			g.line("%s", g.writeEncoded(field.Type, fmt.Sprintf("&result.%d", i)))
		}
	}
	g.line("encoder.finish()")
}

func (g *generator) resourceWire(typ mrpc.Type) string {
	resolved, err := g.catalog.ResolveType(typ)
	if err != nil {
		g.err = err
		return ""
	}
	return resolved.Owner.ResourceTypeID(resolved.Name)
}
