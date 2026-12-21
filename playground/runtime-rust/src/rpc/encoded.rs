use super::wire::{Decoder, Encoder};
use super::{Limits, ResourceRef, Result, Schema, Status, Value};
use std::collections::BTreeSet;
use std::sync::Arc;

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
#[repr(u64)]
pub enum ValueKind {
    Nil,
    Bool,
    Int,
    Uint,
    Float,
    Complex,
    String,
    Bytes,
    Slice,
    Map,
    Struct,
    Optional,
    Resource,
}
impl TryFrom<u64> for ValueKind {
    type Error = Status;
    fn try_from(value: u64) -> Result<Self> {
        Ok(match value {
            0 => Self::Nil,
            1 => Self::Bool,
            2 => Self::Int,
            3 => Self::Uint,
            4 => Self::Float,
            5 => Self::Complex,
            6 => Self::String,
            7 => Self::Bytes,
            8 => Self::Slice,
            9 => Self::Map,
            10 => Self::Struct,
            11 => Self::Optional,
            12 => Self::Resource,
            _ => return Err(Status::protocol("invalid RPC value kind")),
        })
    }
}

#[derive(Clone, Debug)]
struct ResourceSpan {
    start: usize,
    end: usize,
    reference: ResourceRef,
}

/// Immutable schema bytes, validated once without constructing a dynamic tree.
#[derive(Clone, Debug)]
pub struct EncodedValues {
    schema: Schema,
    data: Arc<[u8]>,
    count: usize,
    elements: usize,
    depth: usize,
    resources: Arc<[ResourceSpan]>,
    limits: Limits,
}
impl EncodedValues {
    pub fn bytes(&self) -> &[u8] {
        &self.data
    }
    pub fn schema(&self) -> &Schema {
        &self.schema
    }
    pub fn limits(&self) -> &Limits {
        &self.limits
    }
    pub fn count(&self) -> usize {
        self.count
    }
    pub fn resources(&self) -> impl Iterator<Item = &ResourceRef> {
        self.resources.iter().map(|span| &span.reference)
    }
    pub fn values(&self) -> Result<Vec<Value>> {
        self.schema.decode(&self.data, &self.limits)
    }
    pub fn validate(&self, limits: &Limits) -> Result<()> {
        if self.data.len() > limits.max_message_bytes
            || self.elements > limits.max_value_elements
            || self.depth > limits.max_value_depth
        {
            return Err(Status::exhausted("RPC encoded value limit exceeded"));
        }
        Ok(())
    }
    pub fn map_resources(
        &self,
        mut map: impl FnMut(&ResourceRef) -> Result<ResourceRef>,
    ) -> Result<Self> {
        if self.resources.is_empty() {
            return Ok(self.clone());
        }
        let mut out = Encoder::default();
        let mut last = 0;
        let mut spans = Vec::new();
        for span in self.resources.iter() {
            let reference = map(&span.reference)?;
            reference.validate()?;
            if reference.type_hash != span.reference.type_hash {
                return Err(Status::protocol("RPC resource mapping changed its type"));
            }
            out.0.extend_from_slice(&self.data[last..span.start]);
            let start = out.0.len();
            out.uint(reference.epoch);
            out.uint(reference.object_id);
            out.string(&reference.type_hash);
            spans.push(ResourceSpan {
                start,
                end: out.0.len(),
                reference,
            });
            last = span.end;
        }
        out.0.extend_from_slice(&self.data[last..]);
        let mut result = self.clone();
        result.data = out.0.into();
        result.resources = spans.into();
        result.validate(&self.limits)?;
        Ok(result)
    }
    pub fn decoder(&self, count: usize) -> Result<ValueDecoder<'_>> {
        let mut wire = Decoder::new(&self.data, self.data.len())?;
        if wire.uint()? != count as u64 {
            return Err(Status::protocol("RPC tuple count mismatch"));
        }
        Ok(ValueDecoder {
            wire,
            schema: &self.schema,
            limit: self.limits.max_value_elements,
        })
    }
}

impl Schema {
    pub fn parse(&self, data: &[u8], limits: &Limits) -> Result<EncodedValues> {
        let (count, elements, depth, resources, _) = scan(self, data, None, limits)?;
        Ok(EncodedValues {
            schema: self.clone(),
            data: data.into(),
            count,
            elements,
            depth,
            resources: resources.into(),
            limits: limits.clone(),
        })
    }
    // Drop the transport buffer before the caller awaits the handler or reply.
    pub(crate) fn parse_owned(&self, data: Vec<u8>, limits: &Limits) -> Result<EncodedValues> {
        self.parse(&data, limits)
    }
    pub fn encode_values(&self, values: &[Value], limits: &Limits) -> Result<EncodedValues> {
        self.parse_owned(self.encode(values, limits)?, limits)
    }
    pub fn convert(&self, values: &EncodedValues, limits: &Limits) -> Result<EncodedValues> {
        if values.elements > limits.max_value_elements || values.depth > limits.max_value_depth {
            return Err(Status::exhausted("RPC encoded structure limit exceeded"));
        }
        if self.types == values.schema.types {
            values.validate(limits)?;
            let mut out = values.clone();
            out.schema = self.clone();
            out.limits = limits.clone();
            return Ok(out);
        }
        let (count, elements, depth, resources, data) =
            scan(&values.schema, &values.data, Some(self), limits)?;
        Ok(EncodedValues {
            schema: self.clone(),
            data: data.unwrap().into(),
            count,
            elements,
            depth,
            resources: resources.into(),
            limits: limits.clone(),
        })
    }
    pub fn encoder(&self, count: usize, limits: &Limits) -> Result<ValueEncoder> {
        if count > limits.max_value_elements {
            return Err(Status::exhausted("RPC tuple limit exceeded"));
        }
        let mut wire = Encoder::default();
        wire.uint(count as u64);
        Ok(ValueEncoder {
            wire,
            schema: self.clone(),
            limits: limits.clone(),
            depth: 0,
            elements: 0,
        })
    }
    fn read_type<'a>(&'a self, wire: &mut Decoder<'_>) -> Result<std::borrow::Cow<'a, str>> {
        if self.types.is_empty() {
            return Ok(wire.string()?.into());
        }
        let slot = usize::try_from(wire.uint()?)
            .map_err(|_| Status::protocol("RPC type slot overflow"))?;
        self.types
            .get(slot)
            .map(|typ| typ.as_str().into())
            .ok_or_else(|| Status::protocol("RPC type slot is not bound"))
    }
    fn write_type(&self, wire: &mut Encoder, typ: &str) -> Result<()> {
        if self.types.is_empty() {
            wire.string(typ);
        } else {
            wire.uint(
                *self
                    .slots
                    .get(typ)
                    .ok_or_else(|| Status::protocol("RPC type is not bound"))?,
            );
        }
        Ok(())
    }
}

type ScanResult = (usize, usize, usize, Vec<ResourceSpan>, Option<Vec<u8>>);
fn scan(
    source: &Schema,
    data: &[u8],
    target: Option<&Schema>,
    limits: &Limits,
) -> Result<ScanResult> {
    let mut scanner = Scanner {
        source,
        target,
        data,
        wire: Decoder::new(
            data,
            if target.is_some() {
                data.len()
            } else {
                limits.max_message_bytes
            },
        )?,
        out: target.map(|_| Encoder::default()),
        limits,
        elements: 0,
        depth: 0,
        resources: Vec::new(),
    };
    let count = scanner.wire.count(limits.max_value_elements)?;
    if let Some(out) = &mut scanner.out {
        out.uint(count as u64);
    }
    for _ in 0..count {
        scanner.value(0, "")?;
    }
    scanner.wire.done()?;
    if scanner
        .out
        .as_ref()
        .is_some_and(|out| out.0.len() > limits.max_message_bytes)
    {
        return Err(Status::exhausted("RPC encoded byte limit exceeded"));
    }
    Ok((
        count,
        scanner.elements,
        scanner.depth,
        scanner.resources,
        scanner.out.map(|out| out.0),
    ))
}
struct Scanner<'a> {
    source: &'a Schema,
    target: Option<&'a Schema>,
    data: &'a [u8],
    wire: Decoder<'a>,
    out: Option<Encoder>,
    limits: &'a Limits,
    elements: usize,
    depth: usize,
    resources: Vec<ResourceSpan>,
}
impl Scanner<'_> {
    fn copy_body(&mut self, start: usize) -> Result<()> {
        if let Some(out) = &mut self.out {
            if self.wire.position() - start
                > self.limits.max_message_bytes.saturating_sub(out.0.len())
            {
                return Err(Status::exhausted("RPC encoded byte limit exceeded"));
            }
            out.0
                .extend_from_slice(&self.data[start..self.wire.position()]);
        }
        Ok(())
    }
    fn value(&mut self, depth: usize, expected: &str) -> Result<()> {
        self.elements += 1;
        self.depth = self.depth.max(depth);
        if depth > self.limits.max_value_depth || self.elements > self.limits.max_value_elements {
            return Err(Status::exhausted("RPC value structure limit exceeded"));
        }
        let typ = self.source.read_type(&mut self.wire)?;
        if typ.is_empty() || !expected.is_empty() && typ != expected {
            return Err(Status::protocol("RPC encoded type mismatch"));
        }
        if let Some(target) = self.target {
            if target.types.is_empty()
                && typ.len()
                    > self
                        .limits
                        .max_message_bytes
                        .saturating_sub(self.out.as_ref().unwrap().0.len())
            {
                return Err(Status::exhausted("RPC encoded type byte limit exceeded"));
            }
            target.write_type(self.out.as_mut().unwrap(), &typ)?;
            if self.out.as_ref().unwrap().0.len() > self.limits.max_message_bytes {
                return Err(Status::exhausted("RPC encoded type byte limit exceeded"));
            }
        }
        let start = self.wire.position();
        let kind = ValueKind::try_from(self.wire.uint()?)?;
        if typ == "bytestring" && !matches!(kind, ValueKind::Bytes)
            || typ == "string" && !matches!(kind, ValueKind::String)
        {
            return Err(Status::protocol("invalid RPC string kind"));
        }
        let mut valid = true;
        match kind {
            ValueKind::Nil => {}
            ValueKind::Resource => {
                let ref_start = self.wire.position();
                let reference = ResourceRef {
                    epoch: self.wire.uint()?,
                    object_id: self.wire.uint()?,
                    type_hash: self.wire.string()?,
                };
                reference.validate()?;
                if depth != 0 || reference.type_hash != typ {
                    return Err(Status::protocol("invalid RPC encoded resource"));
                }
                let end = self.wire.position();
                let mapped_start = self
                    .out
                    .as_ref()
                    .map_or(ref_start, |out| out.0.len() + ref_start - start);
                self.resources.push(ResourceSpan {
                    start: mapped_start,
                    end: mapped_start + end - ref_start,
                    reference,
                });
            }
            ValueKind::Bool => {
                valid = typ == "bool";
                self.wire.bool()?;
            }
            ValueKind::Int => {
                let v = self.wire.int()?;
                valid = matches!(typ.as_ref(), "int8" | "int16" | "int32" | "int64")
                    || typ.contains('.') && i32::try_from(v).is_ok();
            }
            ValueKind::Uint => {
                valid = matches!(typ.as_ref(), "uint8" | "uint16" | "uint32" | "uint64");
                self.wire.uint()?;
            }
            ValueKind::Float => {
                valid = matches!(typ.as_ref(), "float32" | "float64");
                self.wire.fixed(8)?;
            }
            ValueKind::Complex => {
                valid = matches!(typ.as_ref(), "complex64" | "complex128");
                self.wire.fixed(16)?;
            }
            ValueKind::String => {
                valid = typ == "string";
                std::str::from_utf8(self.wire.raw()?)
                    .map_err(|_| Status::protocol("invalid RPC UTF-8"))?;
            }
            ValueKind::Bytes => {
                valid = typ == "[]uint8" || typ == "bytestring";
                self.wire.raw()?;
            }
            ValueKind::Slice | ValueKind::Map | ValueKind::Struct | ValueKind::Optional => {
                let mut key = "";
                let elem;
                match kind {
                    ValueKind::Slice => {
                        elem = typ
                            .strip_prefix("[]")
                            .filter(|_| typ != "[]uint8")
                            .ok_or_else(|| Status::protocol("invalid RPC slice type"))?;
                    }
                    ValueKind::Optional => {
                        elem = typ
                            .strip_prefix("optional[")
                            .and_then(|typ| typ.strip_suffix(']'))
                            .ok_or_else(|| Status::protocol("invalid RPC optional type"))?;
                    }
                    ValueKind::Map => {
                        let rest = typ
                            .strip_prefix("map[")
                            .ok_or_else(|| Status::protocol("invalid RPC map type"))?;
                        let mut level = 1;
                        let split = rest
                            .char_indices()
                            .find_map(|(i, ch)| {
                                if ch == '[' {
                                    level += 1;
                                } else if ch == ']' {
                                    level -= 1;
                                }
                                (level == 0).then_some(i)
                            })
                            .ok_or_else(|| Status::protocol("invalid RPC map type"))?;
                        key = &rest[..split];
                        elem = &rest[split + 1..];
                        if key.is_empty() || elem.is_empty() {
                            return Err(Status::protocol("invalid RPC map type"));
                        }
                    }
                    _ => {
                        elem = "";
                        if matches!(
                            typ.as_ref(),
                            "bool"
                                | "string"
                                | "int8"
                                | "int16"
                                | "int32"
                                | "int64"
                                | "uint8"
                                | "uint16"
                                | "uint32"
                                | "uint64"
                                | "float32"
                                | "float64"
                                | "complex64"
                                | "complex128"
                        ) || typ.starts_with("[]")
                            || typ.starts_with("map[")
                            || typ.starts_with("optional[")
                        {
                            return Err(Status::protocol("invalid RPC message type"));
                        }
                    }
                }
                let count = if kind == ValueKind::Optional {
                    1
                } else {
                    self.wire
                        .count(self.limits.max_value_elements - self.elements)?
                };
                self.copy_body(start)?;
                let mut seen = BTreeSet::new();
                for _ in 0..count {
                    if kind == ValueKind::Struct {
                        let start = self.wire.position();
                        let id = self.wire.uint()?;
                        if id == 0 || id > u32::MAX as u64 || !seen.insert(id) {
                            return Err(Status::protocol("invalid RPC field ID"));
                        }
                        self.copy_body(start)?;
                    }
                    if kind == ValueKind::Map {
                        self.value(depth + 1, key)?;
                    }
                    self.value(depth + 1, elem)?;
                }
                return Ok(());
            }
        }
        if !valid {
            return Err(Status::protocol("RPC type and kind mismatch"));
        }
        self.copy_body(start)
    }
}

/// Bounded primitive writer used by generated codecs.
pub struct ValueEncoder {
    wire: Encoder,
    schema: Schema,
    limits: Limits,
    depth: usize,
    elements: usize,
}
impl ValueEncoder {
    pub fn encoded_size(&self) -> usize {
        self.wire.0.len()
    }
    fn check(&self, size: usize) -> Result<()> {
        if size
            > self
                .limits
                .max_message_bytes
                .saturating_sub(self.wire.0.len())
            || self.wire.0.len() > self.limits.max_message_bytes
        {
            return Err(Status::exhausted("RPC encoded byte limit exceeded"));
        }
        Ok(())
    }
    pub fn begin(&mut self, typ: &str, kind: ValueKind) -> Result<()> {
        self.elements += 1;
        self.depth += 1;
        if self.elements > self.limits.max_value_elements
            || self.depth.saturating_sub(1) > self.limits.max_value_depth
        {
            return Err(Status::exhausted("RPC value structure limit exceeded"));
        }
        self.schema.write_type(&mut self.wire, typ)?;
        self.uint(kind as u64)
    }
    pub fn end(&mut self) {
        self.depth = self.depth.saturating_sub(1);
    }
    pub fn uint(&mut self, v: u64) -> Result<()> {
        self.wire.uint(v);
        self.check(0)
    }
    pub fn int(&mut self, v: i64) -> Result<()> {
        self.wire.int(v);
        self.check(0)
    }
    pub fn bool(&mut self, v: bool) -> Result<()> {
        self.check(1)?;
        self.wire.bool(v);
        Ok(())
    }
    pub fn float(&mut self, v: f64) -> Result<()> {
        self.check(8)?;
        self.wire.float(v);
        Ok(())
    }
    pub fn string(&mut self, v: &str) -> Result<()> {
        self.bytes(v.as_bytes())
    }
    pub fn bytes(&mut self, v: &[u8]) -> Result<()> {
        self.check(v.len())?;
        self.uint(v.len() as u64)?;
        self.check(v.len())?;
        self.wire.0.extend_from_slice(v);
        Ok(())
    }
    pub fn resource(&mut self, v: &ResourceRef) -> Result<()> {
        self.uint(v.epoch)?;
        self.uint(v.object_id)?;
        self.string(&v.type_hash)
    }
    pub fn size(&mut self, count: usize, width: usize) -> Result<()> {
        if width == 0
            || count > self.limits.max_value_elements.saturating_sub(self.elements) / width
        {
            return Err(Status::exhausted("RPC element limit exceeded"));
        }
        self.uint(count as u64)
    }
    pub fn key_encoder(&self) -> Result<Self> {
        self.schema.encoder(1, &self.limits)
    }
    pub fn key(&mut self, key: &EncodedValues) -> Result<()> {
        if key.count != 1 || key.schema.types != self.schema.types {
            return Err(Status::protocol("invalid RPC map key"));
        }
        self.check(key.data.len() - 1)?;
        self.wire.0.extend_from_slice(&key.data[1..]);
        Ok(())
    }
    pub fn finish(self) -> Result<EncodedValues> {
        if self.depth != 0 {
            return Err(Status::protocol("unfinished RPC typed value"));
        }
        self.schema.parse_owned(self.wire.0, &self.limits)
    }
}

pub struct ValueDecoder<'a> {
    wire: Decoder<'a>,
    schema: &'a Schema,
    limit: usize,
}
impl ValueDecoder<'_> {
    pub fn kind(&mut self, typ: &str) -> Result<ValueKind> {
        if self.schema.read_type(&mut self.wire)? != typ {
            return Err(Status::protocol("RPC typed value mismatch"));
        }
        ValueKind::try_from(self.wire.uint()?)
    }
    pub fn header(&mut self, typ: &str, kind: ValueKind) -> Result<()> {
        if self.kind(typ)? != kind {
            return Err(Status::protocol("RPC typed kind mismatch"));
        }
        Ok(())
    }
    pub fn uint(&mut self) -> Result<u64> {
        self.wire.uint()
    }
    pub fn int(&mut self) -> Result<i64> {
        self.wire.int()
    }
    pub fn bool(&mut self) -> Result<bool> {
        self.wire.bool()
    }
    pub fn float(&mut self) -> Result<f64> {
        self.wire.float()
    }
    pub fn string(&mut self) -> Result<String> {
        self.wire.string()
    }
    pub fn bytes(&mut self) -> Result<Vec<u8>> {
        Ok(self.wire.raw()?.to_vec())
    }
    pub fn resource(&mut self) -> Result<ResourceRef> {
        Ok(ResourceRef {
            epoch: self.uint()?,
            object_id: self.uint()?,
            type_hash: self.string()?,
        })
    }
    pub fn count(&mut self) -> Result<usize> {
        self.wire.count(self.limit)
    }
    pub fn done(&self) -> Result<()> {
        self.wire.done()
    }
}
