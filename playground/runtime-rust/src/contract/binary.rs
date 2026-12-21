//! Owned package strings and typed, section-bounded binary decoding.

use super::GoSlice;
use crate::contract_generated::{Artifact, PACKAGE_BINARY_MAGIC};
use base64::{Engine, engine::general_purpose::STANDARD};
use std::collections::HashMap;

#[derive(Default)]
pub(super) struct Writer {
    pub(super) data: Vec<u8>,
    strings: Vec<String>,
    indexes: HashMap<String, u32>,
}
impl Writer {
    pub(super) fn word(&mut self, mut value: u64) {
        while value >= 128 {
            self.data.push(value as u8 | 128);
            value >>= 7;
        }
        self.data.push(value as u8);
    }
    pub(super) fn signed(&mut self, value: i64) {
        self.word(((value << 1) as u64) ^ ((value >> 63) as u64));
    }
    pub(super) fn boolean(&mut self, value: bool) {
        self.data.push(u8::from(value));
    }
    pub(super) fn text(&mut self, text: &str) {
        let index = if let Some(index) = self.indexes.get(text) {
            *index
        } else {
            let index = self.strings.len() as u32;
            self.strings.push(text.to_owned());
            self.indexes.insert(text.to_owned(), index);
            index
        };
        self.word(u64::from(index));
    }
    pub(super) fn raw(&mut self, data: Option<&[u8]>) {
        if let Some(data) = data {
            self.word(data.len() as u64 + 1);
            self.data.extend_from_slice(data);
        } else {
            self.word(0)
        }
    }
    pub(super) fn finish(&mut self, sections: Vec<Vec<u8>>) -> Result<Vec<u8>, String> {
        let strings = std::mem::take(&mut self.strings);
        self.data.clear();
        self.word(strings.len() as u64);
        for text in strings {
            self.word(text.len() as u64);
            self.data.extend_from_slice(text.as_bytes());
        }
        let mut all = vec![std::mem::take(&mut self.data)];
        all.extend(sections);
        let mut out = PACKAGE_BINARY_MAGIC.to_vec();
        out.extend_from_slice(&(all.len() as u32).to_le_bytes());
        for (i, data) in all.iter().enumerate() {
            let size =
                u32::try_from(data.len()).map_err(|_| "binary package section exceeds uint32")?;
            out.extend_from_slice(&(i as u32).to_le_bytes());
            out.extend_from_slice(&size.to_le_bytes());
        }
        for data in all {
            out.extend(data)
        }
        Ok(out)
    }
}

/// Encodes a typed artifact into its canonical binary package JSON value.
pub fn encode_package(artifact: &Artifact) -> Result<Vec<u8>, String> {
    let data = super::binary_generated::encode_artifact(artifact)?;
    serde_json::to_vec(&STANDARD.encode(data)).map_err(|e| e.to_string())
}

pub(super) struct Reader<'a> {
    bytes: &'a [u8],
    strings: &'a [String],
    depth: usize,
}

impl<'a> Reader<'a> {
    pub(super) fn new(bytes: &'a [u8], strings: &'a [String]) -> Self {
        Self {
            bytes,
            strings,
            depth: 0,
        }
    }
    pub(super) fn unsigned(&mut self, bits: u32) -> Result<u64, String> {
        let mut value = 0u64;
        for index in 0..10 {
            let (&byte, rest) = self.bytes.split_first().ok_or("truncated binary integer")?;
            self.bytes = rest;
            if index == 9 && byte > 1 {
                return Err("binary integer overflow".into());
            }
            value |= u64::from(byte & 127) << (index * 7);
            if byte < 128 {
                if index > 0 && byte == 0 || bits < 64 && value >> bits != 0 {
                    return Err("invalid binary integer width".into());
                }
                return Ok(value);
            }
        }
        Err("invalid binary integer".into())
    }
    pub(super) fn signed(&mut self, bits: u32) -> Result<i64, String> {
        let value = self.unsigned(64)?;
        let result = ((value >> 1) as i64) ^ -((value & 1) as i64);
        if bits < 64 && (result < -(1i64 << (bits - 1)) || result >= 1i64 << (bits - 1)) {
            return Err("binary signed integer overflow".into());
        }
        Ok(result)
    }
    pub(super) fn boolean(&mut self) -> Result<bool, String> {
        Ok(self.unsigned(1)? != 0)
    }
    pub(super) fn text(&mut self) -> Result<&str, String> {
        let index = self.unsigned(32)? as usize;
        self.strings
            .get(index)
            .map(String::as_str)
            .ok_or_else(|| "invalid binary string index".into())
    }
    fn take(&mut self, size: usize) -> Result<&'a [u8], String> {
        if size > self.bytes.len() {
            return Err("binary length exceeds section".into());
        }
        let (data, rest) = self.bytes.split_at(size);
        self.bytes = rest;
        Ok(data)
    }
    pub(super) fn raw(&mut self) -> Result<Option<&'a [u8]>, String> {
        let count = self.unsigned(32)? as usize;
        if count == 0 {
            Ok(None)
        } else {
            self.take(count - 1).map(Some)
        }
    }
    pub(super) fn raw_json(&mut self) -> Result<Option<Box<serde_json::value::RawValue>>, String> {
        self.raw()?
            .map(|data| super::strict_json_from_slice(data).map_err(|e| e.to_string()))
            .transpose()
    }
    pub(super) fn sequence<T>(
        &mut self,
        mut read: impl FnMut(&mut Self) -> Result<T, String>,
    ) -> Result<GoSlice<T>, String> {
        let count = self.unsigned(32)? as usize;
        if count == 0 {
            return Ok(GoSlice(None));
        }
        if count - 1 > self.bytes.len() {
            return Err("binary count exceeds section".into());
        }
        let mut values = Vec::with_capacity(count - 1);
        for _ in 0..count - 1 {
            values.push(read(self)?);
        }
        Ok(GoSlice(Some(values)))
    }
    pub(super) fn enter(&mut self) -> Result<(), String> {
        self.depth += 1;
        if self.depth > 128 {
            Err("binary package nesting exceeds limit".into())
        } else {
            Ok(())
        }
    }
    pub(super) fn leave(&mut self) {
        self.depth -= 1;
    }
    pub(super) fn finish(&self) -> Result<(), String> {
        if self.bytes.is_empty() {
            Ok(())
        } else {
            Err("trailing binary package data".into())
        }
    }
}

pub fn decode_package(text: &str) -> Result<Artifact, String> {
    let bytes = STANDARD.decode(text).map_err(|e| e.to_string())?;
    if STANDARD.encode(&bytes) != text {
        return Err("noncanonical package base64".into());
    }
    if bytes.len() < 8 || &bytes[..4] != PACKAGE_BINARY_MAGIC {
        return Err("invalid binary package version".into());
    }
    let count = u32::from_le_bytes(bytes[4..8].try_into().unwrap()) as usize;
    if count == 0 || count > (bytes.len() - 8) / 8 {
        return Err("invalid package section directory".into());
    }
    let mut at = 8 + count * 8;
    let mut sections = Vec::with_capacity(count);
    for i in 0..count {
        let header = &bytes[8 + i * 8..16 + i * 8];
        let id = u32::from_le_bytes(header[..4].try_into().unwrap()) as usize;
        let size = u32::from_le_bytes(header[4..].try_into().unwrap()) as usize;
        if id != i || size > bytes.len() - at {
            return Err("invalid package section boundary".into());
        }
        sections.push(&bytes[at..at + size]);
        at += size;
    }
    if at != bytes.len() {
        return Err("trailing package sections".into());
    }
    let mut pool = Reader::new(sections[0], &[]);
    let count = pool.unsigned(32)? as usize;
    if count > pool.bytes.len() {
        return Err("invalid package string count".into());
    }
    let mut strings = Vec::with_capacity(count);
    for _ in 0..count {
        let size = pool.unsigned(32)? as usize;
        strings.push(
            std::str::from_utf8(pool.take(size)?)
                .map_err(|e| e.to_string())?
                .to_owned(),
        );
    }
    pool.finish()?;
    super::binary_generated::artifact(&sections[1..], &strings)
}
