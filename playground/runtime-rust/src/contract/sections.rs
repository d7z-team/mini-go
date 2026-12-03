//! Typed binary sections shared with the Go image writer.

use super::GoSlice;
use crate::contract_generated::{BasicBlock, MicroInstruction, Operand, RegisterFlow};
use base64::{Engine, engine::general_purpose::STANDARD};
use serde::{Deserialize, Deserializer, Serializer, de::Error as _};

pub(crate) struct Reader<'a> {
    bytes: &'a [u8],
}

impl Reader<'_> {
    fn word(&mut self) -> Result<u32, String> {
        let mut value = 0u32;
        for index in 0..5 {
            let (&byte, rest) = self
                .bytes
                .split_first()
                .ok_or("truncated binary section u32")?;
            self.bytes = rest;
            if index == 4 && byte > 15 {
                return Err("binary section u32 overflow".into());
            }
            value |= u32::from(byte & 127) << (index * 7);
            if byte < 128 {
                if index != 0 && byte == 0 {
                    return Err("noncanonical binary section u32".into());
                }
                return Ok(value);
            }
        }
        Err("invalid binary section u32".into())
    }

    fn count(&mut self, words: usize) -> Result<usize, String> {
        let count = self.word()? as usize;
        if count > self.bytes.len() / words {
            return Err("binary section count exceeds remaining payload".into());
        }
        Ok(count)
    }
}

fn word(bytes: &mut Vec<u8>, mut value: u32) {
    while value >= 128 {
        bytes.push((value as u8) | 128);
        value >>= 7;
    }
    bytes.push(value as u8);
}

pub(crate) trait Record: Sized {
    fn read(reader: &mut Reader<'_>) -> Result<Self, String>;
    fn write(&self, bytes: &mut Vec<u8>);
}

impl Record for MicroInstruction {
    fn read(reader: &mut Reader<'_>) -> Result<Self, String> {
        let packed = reader.word()?;
        let record = Self {
            op: packed as u16,
            mode: (packed >> 16) as u16,
            descriptor: reader.word()?,
            operands: reader.word()?,
            cost: reader.word()?,
        };
        if record.cost == 0 {
            return Err("instruction cost must be positive".into());
        }
        Ok(record)
    }

    fn write(&self, bytes: &mut Vec<u8>) {
        for value in [
            u32::from(self.op) | u32::from(self.mode) << 16,
            self.descriptor,
            self.operands,
            self.cost.max(1),
        ] {
            word(bytes, value);
        }
    }
}

impl Record for BasicBlock {
    fn read(reader: &mut Reader<'_>) -> Result<Self, String> {
        Ok(Self {
            first: reader.word()?,
            count: reader.word()?,
            fallthrough: reader.word()?,
            cost: reader.word()?,
        })
    }

    fn write(&self, bytes: &mut Vec<u8>) {
        for value in [self.first, self.count, self.fallthrough, self.cost] {
            word(bytes, value);
        }
    }
}

impl Record for RegisterFlow {
    fn read(reader: &mut Reader<'_>) -> Result<Self, String> {
        let count = reader.count(2)?;
        let mut inputs = Vec::with_capacity(count);
        for _ in 0..count {
            let kind = u8::try_from(reader.word()?).map_err(|_| "invalid binary operand kind")?;
            inputs.push(Operand {
                kind,
                index: reader.word()?,
            });
        }
        let mut result = Self {
            inputs: GoSlice(Some(inputs)),
            ..Self::default()
        };
        for list in [
            &mut result.outputs,
            &mut result.release,
            &mut result.release_before,
        ] {
            let count = reader.count(1)?;
            let mut values = Vec::with_capacity(count);
            for _ in 0..count {
                values.push(reader.word()?);
            }
            *list = GoSlice(Some(values));
        }
        Ok(result)
    }

    fn write(&self, bytes: &mut Vec<u8>) {
        word(bytes, self.inputs.len() as u32);
        for input in self.inputs.iter() {
            word(bytes, u32::from(input.kind));
            word(bytes, input.index);
        }
        for list in [&self.outputs, &self.release, &self.release_before] {
            word(bytes, list.len() as u32);
            for &value in list.iter() {
                word(bytes, value);
            }
        }
    }
}

fn serialize<T: Record, S: Serializer>(
    records: &GoSlice<T>,
    serializer: S,
) -> Result<S::Ok, S::Error> {
    if records.0.is_none() {
        return serializer.serialize_none();
    }
    serializer.serialize_str(&STANDARD.encode(encode_binary(records)))
}

pub(crate) fn encode_binary<T: Record>(records: &GoSlice<T>) -> Vec<u8> {
    let mut bytes = vec![1];
    word(&mut bytes, records.len() as u32);
    for record in records.iter() {
        record.write(&mut bytes);
    }
    bytes
}

fn deserialize<'de, T: Record, D: Deserializer<'de>>(
    deserializer: D,
) -> Result<GoSlice<T>, D::Error> {
    let Some(text) = Option::<String>::deserialize(deserializer)? else {
        return Ok(GoSlice(None));
    };
    let bytes = STANDARD.decode(text).map_err(D::Error::custom)?;
    decode_binary(&bytes).map_err(D::Error::custom)
}

pub(crate) fn decode_binary<T: Record>(bytes: &[u8]) -> Result<GoSlice<T>, String> {
    let (&version, rest) = bytes.split_first().ok_or("empty binary section")?;
    if version != 1 {
        return Err("invalid binary section version".into());
    }
    let mut reader = Reader { bytes: rest };
    let count = reader.count(4)?;
    let mut records = Vec::with_capacity(count);
    for _ in 0..count {
        records.push(T::read(&mut reader)?);
    }
    if !reader.bytes.is_empty() {
        return Err("unexpected trailing binary section data".into());
    }
    Ok(GoSlice(Some(records)))
}

macro_rules! codec {
    ($name:ident, $record:ty) => {
        pub mod $name {
            use super::*;
            pub fn serialize<S: Serializer>(
                records: &GoSlice<$record>,
                serializer: S,
            ) -> Result<S::Ok, S::Error> {
                super::serialize(records, serializer)
            }
            pub fn deserialize<'de, D: Deserializer<'de>>(
                deserializer: D,
            ) -> Result<GoSlice<$record>, D::Error> {
                super::deserialize(deserializer)
            }
        }
    };
}

codec!(instructions, MicroInstruction);
codec!(blocks, BasicBlock);
codec!(operands, RegisterFlow);
