use super::wire::{Decoder, Encoder};
use super::{Limits, Result, Status, ValueKind};
use std::collections::BTreeSet;

#[derive(Clone, Debug, PartialEq, Eq, PartialOrd, Ord)]
pub struct ResourceRef {
    pub epoch: u64,
    pub object_id: u64,
    pub type_hash: String,
}
impl ResourceRef {
    pub fn validate(&self) -> Result<()> {
        if self.epoch == 0
            || self.object_id == 0
            || self.type_hash.len() != 64
            || !valid_type_name(&self.type_hash)
        {
            return Err(Status::protocol("invalid RPC resource reference"));
        }
        Ok(())
    }

    fn validate_value(&self, typ: &str, depth: usize) -> Result<()> {
        self.validate()?;
        if depth != 0 || typ != self.type_hash {
            return Err(Status::protocol("invalid RPC resource value"));
        }
        Ok(())
    }
}

#[derive(Clone, Debug, PartialEq)]
pub struct Value {
    pub typ: String,
    pub data: Data,
}
#[derive(Clone, Debug, PartialEq)]
pub enum Data {
    Nil,
    Bool(bool),
    Int(i64),
    Uint(u64),
    Float(f64),
    Complex(f64, f64),
    String(String),
    Bytes(Vec<u8>),
    Slice(Vec<Value>),
    Map(Vec<MapEntry>),
    Struct(Vec<Field>),
    Optional(Box<Value>),
    Resource(ResourceRef),
}
impl Data {
    fn kind(&self) -> ValueKind {
        match self {
            Self::Nil => ValueKind::Nil,
            Self::Bool(_) => ValueKind::Bool,
            Self::Int(_) => ValueKind::Int,
            Self::Uint(_) => ValueKind::Uint,
            Self::Float(_) => ValueKind::Float,
            Self::Complex(..) => ValueKind::Complex,
            Self::String(_) => ValueKind::String,
            Self::Bytes(_) => ValueKind::Bytes,
            Self::Slice(_) => ValueKind::Slice,
            Self::Map(_) => ValueKind::Map,
            Self::Struct(_) => ValueKind::Struct,
            Self::Optional(_) => ValueKind::Optional,
            Self::Resource(_) => ValueKind::Resource,
        }
    }
}
#[derive(Clone, Debug, PartialEq)]
pub struct MapEntry {
    pub key: Value,
    pub value: Value,
}
#[derive(Clone, Debug, PartialEq)]
pub struct Field {
    pub id: u32,
    pub value: Value,
}
#[derive(Clone, Copy, Debug, Default, PartialEq)]
pub struct Complex32 {
    pub re: f32,
    pub im: f32,
}
#[derive(Clone, Copy, Debug, Default, PartialEq)]
pub struct Complex64 {
    pub re: f64,
    pub im: f64,
}
impl Value {
    pub fn new(typ: impl Into<String>, data: Data) -> Self {
        Self {
            typ: typ.into(),
            data,
        }
    }
    pub fn resource(reference: ResourceRef) -> Self {
        Self::new(reference.type_hash.clone(), Data::Resource(reference))
    }
    pub fn expect_type(&self, typ: &str) -> Result<()> {
        if self.typ != typ {
            return Err(Status::protocol(format!(
                "expected {typ}, received {}",
                self.typ
            )));
        }
        Ok(())
    }
}

pub fn validate_values(values: &[Value], limits: &Limits) -> Result<()> {
    validate_schema_values(values, limits, false)
}
pub(super) fn valid_type_name(typ: &str) -> bool {
    !typ.is_empty() && !typ.contains(char::is_whitespace)
}

// The two returned names constrain map keys and collection elements.
pub(super) fn check_value_kind(typ: &str, kind: ValueKind, number: i64) -> Result<(&str, &str)> {
    use ValueKind::*;
    let mismatch = || Status::protocol("RPC type and kind mismatch");
    if kind == Nil && !matches!(typ, "string" | "bytestring") || kind == Resource {
        return Ok(("", ""));
    }
    let valid = match typ {
        "bool" => kind == Bool,
        "string" => kind == String,
        "bytestring" | "[]uint8" => kind == Bytes,
        "int8" | "int16" | "int32" | "int64" => kind == Int,
        "uint8" | "uint16" | "uint32" | "uint64" => kind == Uint,
        "float32" | "float64" => kind == Float,
        "complex64" | "complex128" => kind == Complex,
        _ if typ.starts_with("[]") => {
            if kind != Slice || typ.len() == 2 {
                return Err(mismatch());
            }
            return Ok(("", &typ[2..]));
        }
        _ if typ.starts_with("optional[") => {
            if kind != Optional || !typ.ends_with(']') || typ.len() <= "optional[]".len() {
                return Err(mismatch());
            }
            return Ok(("", &typ[9..typ.len() - 1]));
        }
        _ if typ.starts_with("map[") => {
            if kind != Map {
                return Err(mismatch());
            }
            let mut level = 1;
            for (index, ch) in typ.char_indices().skip(4) {
                if ch == '[' {
                    level += 1;
                }
                if ch == ']' {
                    level -= 1;
                    if level == 0 {
                        if index == 4 || index + 1 == typ.len() {
                            return Err(mismatch());
                        }
                        return Ok((&typ[4..index], &typ[index + 1..]));
                    }
                }
            }
            false
        }
        _ => kind == Struct || kind == Int && typ.contains('.') && i32::try_from(number).is_ok(),
    };
    if !valid {
        return Err(mismatch());
    }
    Ok(("", ""))
}

fn validate_schema_values(values: &[Value], limits: &Limits, type_slots: bool) -> Result<()> {
    if values.len() > limits.max_value_elements {
        return Err(Status::exhausted("RPC value limit exceeded"));
    }
    let mut work: Vec<_> = values.iter().rev().map(|value| (value, 0, "")).collect();
    let mut elements = 0usize;
    let mut bytes = 0usize;
    while let Some((value, depth, expected)) = work.pop() {
        elements += 1;
        if !type_slots {
            bytes = bytes.saturating_add(value.typ.len());
        }
        if depth > limits.max_value_depth
            || elements > limits.max_value_elements
            || bytes > limits.max_message_bytes
        {
            return Err(Status::exhausted("RPC value limit exceeded"));
        }
        let typ = value.typ.as_str();
        if !valid_type_name(typ) || !expected.is_empty() && typ != expected {
            return Err(Status::protocol("invalid RPC value type"));
        }
        let remaining = limits.max_value_elements - elements - work.len();
        let number = if let Data::Int(n) = value.data { n } else { 0 };
        let (key, elem) = check_value_kind(typ, value.data.kind(), number)?;
        match &value.data {
            Data::String(value) => bytes = bytes.saturating_add(value.len()),
            Data::Bytes(value) => bytes = bytes.saturating_add(value.len()),
            Data::Resource(reference) => reference.validate_value(typ, depth)?,
            Data::Slice(values) if values.len() <= remaining => {
                work.extend(values.iter().rev().map(|v| (v, depth + 1, elem)))
            }
            Data::Map(entries) if entries.len() <= remaining / 2 => {
                for entry in entries.iter().rev() {
                    work.push((&entry.value, depth + 1, elem));
                    work.push((&entry.key, depth + 1, key));
                }
            }
            Data::Struct(fields) if fields.len() <= remaining => {
                let mut seen = BTreeSet::new();
                for field in fields.iter().rev() {
                    if field.id == 0 || !seen.insert(field.id) {
                        return Err(Status::protocol("invalid or duplicate RPC field ID"));
                    }
                    work.push((&field.value, depth + 1, ""));
                }
            }
            Data::Optional(value) if remaining > 0 => work.push((value, depth + 1, elem)),
            Data::Slice(_) | Data::Map(_) | Data::Struct(_) | Data::Optional(_) => {
                return Err(Status::exhausted("RPC value limit exceeded"));
            }
            _ => {}
        }
        if bytes > limits.max_message_bytes {
            return Err(Status::exhausted("RPC value size limit exceeded"));
        }
    }
    Ok(())
}

/// Immutable binding codec with a prepared canonical type vocabulary.
#[derive(Clone, Debug)]
pub struct Schema {
    pub(crate) types: std::sync::Arc<[String]>,
    pub(crate) slots: std::sync::Arc<std::collections::BTreeMap<String, u64>>,
}
impl Schema {
    pub fn new(types: &[String], limits: &Limits) -> Result<Self> {
        limits.validate()?;
        if types.len() > limits.max_methods {
            return Err(Status::exhausted("RPC schema type limit exceeded"));
        }
        let mut slots = std::collections::BTreeMap::new();
        for (i, typ) in types.iter().enumerate() {
            if !valid_type_name(typ) || slots.insert(typ.clone(), i as u64).is_some() {
                return Err(Status::protocol("invalid RPC schema vocabulary"));
            }
        }
        Ok(Self {
            types: types.into(),
            slots: std::sync::Arc::new(slots),
        })
    }
    pub fn encode(&self, values: &[Value], limits: &Limits) -> Result<Vec<u8>> {
        encode_schema_values(
            values,
            limits,
            (!self.types.is_empty()).then_some(&self.slots),
        )
    }
    pub fn decode(&self, payload: &[u8], limits: &Limits) -> Result<Vec<Value>> {
        decode_schema_values(payload, limits, &self.types)
    }
}

pub fn encode_values(values: &[Value], limits: &Limits) -> Result<Vec<u8>> {
    encode_schema_values(values, limits, None)
}

fn encode_schema_values(
    values: &[Value],
    limits: &Limits,
    slots: Option<&std::collections::BTreeMap<String, u64>>,
) -> Result<Vec<u8>> {
    validate_schema_values(values, limits, slots.is_some())?;
    let mut encoder = Encoder::default();
    encoder.uint(values.len() as u64);
    for value in values {
        encode_value(&mut encoder, value, slots)?;
    }
    if encoder.0.len() > limits.max_message_bytes {
        return Err(Status::exhausted("RPC encoded bytes limit exceeded"));
    }
    Ok(encoder.0)
}

fn encode_value(
    encoder: &mut Encoder,
    value: &Value,
    slots: Option<&std::collections::BTreeMap<String, u64>>,
) -> Result<()> {
    if let Some(slots) = slots {
        encoder.uint(
            *slots
                .get(&value.typ)
                .ok_or_else(|| Status::protocol("RPC type is not in the binding schema"))?,
        );
    } else {
        encoder.string(&value.typ);
    }
    encoder.uint(value.data.kind() as u64);
    match &value.data {
        Data::Nil => {}
        Data::Bool(v) => encoder.bool(*v),
        Data::Int(v) => encoder.int(*v),
        Data::Uint(v) => encoder.uint(*v),
        Data::Float(v) => encoder.float(*v),
        Data::Complex(r, i) => {
            encoder.float(*r);
            encoder.float(*i);
        }
        Data::String(v) => encoder.string(v),
        Data::Bytes(v) => encoder.raw(v),
        Data::Slice(v) => {
            encoder.uint(v.len() as u64);
            for v in v {
                encode_value(encoder, v, slots)?;
            }
        }
        Data::Map(v) => {
            encoder.uint(v.len() as u64);
            let mut entries: Vec<_> = v
                .iter()
                .map(|entry| {
                    let mut key = Encoder::default();
                    encode_value(&mut key, &entry.key, slots)?;
                    Ok((key.0, &entry.value))
                })
                .collect::<Result<Vec<_>>>()?;
            entries.sort_by(|a, b| a.0.cmp(&b.0));
            for (key, value) in entries {
                encoder.0.extend(key);
                encode_value(encoder, value, slots)?;
            }
        }
        Data::Struct(v) => {
            encoder.uint(v.len() as u64);
            let mut fields: Vec<_> = v.iter().collect();
            fields.sort_by_key(|field| field.id);
            for field in fields {
                encoder.uint(field.id as u64);
                encode_value(encoder, &field.value, slots)?;
            }
        }
        Data::Optional(v) => encode_value(encoder, v, slots)?,
        Data::Resource(v) => encoder.resource_ref(v),
    }
    Ok(())
}

impl Decoder<'_> {
    pub(super) fn value_type<'a>(
        &mut self,
        types: &'a [String],
    ) -> Result<std::borrow::Cow<'a, str>> {
        if types.is_empty() {
            let typ = self.string()?;
            if !valid_type_name(&typ) {
                return Err(Status::protocol("invalid RPC type name"));
            }
            return Ok(typ.into());
        }
        let slot = usize::try_from(self.uint()?)
            .map_err(|_| Status::protocol("RPC type slot overflow"))?;
        types
            .get(slot)
            .map(|typ| typ.as_str().into())
            .ok_or_else(|| Status::protocol("RPC type slot is not bound"))
    }

    pub(super) fn field_id(&mut self, seen: &mut BTreeSet<u32>) -> Result<u32> {
        let id =
            u32::try_from(self.uint()?).map_err(|_| Status::protocol("invalid RPC field ID"))?;
        if id == 0 || !seen.insert(id) {
            return Err(Status::protocol("invalid or duplicate RPC field ID"));
        }
        Ok(id)
    }

    pub(super) fn value_resource(&mut self, typ: &str, depth: usize) -> Result<ResourceRef> {
        let reference = self.resource_ref()?;
        reference.validate_value(typ, depth)?;
        Ok(reference)
    }
}

pub fn decode_values(payload: &[u8], limits: &Limits) -> Result<Vec<Value>> {
    decode_schema_values(payload, limits, &[])
}

fn decode_schema_values(payload: &[u8], limits: &Limits, types: &[String]) -> Result<Vec<Value>> {
    let mut decoder = TreeDecoder {
        wire: Decoder::new(payload, limits.max_message_bytes)?,
        remaining: limits.max_value_elements,
        max_depth: limits.max_value_depth,
        types,
    };
    let count = decoder.wire.count(decoder.remaining)?;
    let mut values = Vec::new();
    for _ in 0..count {
        values.push(decoder.value(0, "")?);
    }
    decoder.wire.done()?;
    Ok(values)
}

struct TreeDecoder<'a> {
    wire: Decoder<'a>,
    remaining: usize,
    max_depth: usize,
    types: &'a [String],
}

impl TreeDecoder<'_> {
    fn value(&mut self, depth: usize, expected: &str) -> Result<Value> {
        if depth > self.max_depth || self.remaining == 0 {
            return Err(Status::protocol("RPC value limit exceeded"));
        }
        self.remaining -= 1;
        let typ = self.wire.value_type(self.types)?;
        if !expected.is_empty() && typ != expected {
            return Err(Status::protocol("RPC element type mismatch"));
        }
        let kind = ValueKind::try_from(self.wire.uint()?)?;
        let number = if kind == ValueKind::Int {
            self.wire.int()?
        } else {
            0
        };
        let (key, elem) = check_value_kind(&typ, kind, number)?;
        let data = match kind {
            ValueKind::Nil => Data::Nil,
            ValueKind::Bool => Data::Bool(self.wire.bool()?),
            ValueKind::Int => Data::Int(number),
            ValueKind::Uint => Data::Uint(self.wire.uint()?),
            ValueKind::Float => Data::Float(self.wire.float()?),
            ValueKind::Complex => Data::Complex(self.wire.float()?, self.wire.float()?),
            ValueKind::String => Data::String(self.wire.string()?),
            ValueKind::Bytes => Data::Bytes(self.wire.raw()?.to_vec()),
            ValueKind::Slice => {
                let count = self.wire.count(self.remaining)?;
                let mut values = Vec::new();
                for _ in 0..count {
                    values.push(self.value(depth + 1, elem)?);
                }
                Data::Slice(values)
            }
            ValueKind::Map => {
                let count = self.wire.count(self.remaining / 2)?;
                let mut entries = Vec::new();
                for _ in 0..count {
                    entries.push(MapEntry {
                        key: self.value(depth + 1, key)?,
                        value: self.value(depth + 1, elem)?,
                    });
                }
                Data::Map(entries)
            }
            ValueKind::Struct => {
                let count = self.wire.count(self.remaining)?;
                let mut fields = Vec::new();
                let mut seen = BTreeSet::new();
                for _ in 0..count {
                    fields.push(Field {
                        id: self.wire.field_id(&mut seen)?,
                        value: self.value(depth + 1, "")?,
                    });
                }
                Data::Struct(fields)
            }
            ValueKind::Optional => Data::Optional(Box::new(self.value(depth + 1, elem)?)),
            ValueKind::Resource => Data::Resource(self.wire.value_resource(&typ, depth)?),
        };
        Ok(Value {
            typ: typ.into_owned(),
            data,
        })
    }
}
