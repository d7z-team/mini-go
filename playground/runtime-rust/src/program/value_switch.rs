use super::{PreparedConstant, constant};
use crate::{
    contract_generated as wire,
    error::RuntimeError,
    types::{TypeIdentity, TypeRegistry},
    value::{Data, Value},
};
use std::collections::{HashMap, HashSet};

#[derive(Clone, PartialEq, Eq, Hash)]
enum Key {
    Integer(u64),
    Bytes(Vec<u8>),
}

#[derive(Clone)]
pub(crate) struct PreparedValueSwitch {
    fallback: usize,
    cases: Vec<(Key, usize)>,
    lookup: HashMap<Vec<u8>, usize>,
    dense: Vec<usize>,
    base: u64,
    signed: bool,
}

impl PreparedValueSwitch {
    pub(super) fn new(
        payload: &wire::SwitchValuePayload,
        artifact: &wire::Artifact,
        types: &TypeRegistry,
        path: &str,
    ) -> Result<Self, RuntimeError> {
        let typ = types.resolve(&artifact.module.path, &payload.r#type)?;
        let primitive = types.underlying(&typ)?;
        if !matches!(primitive, TypeIdentity::Primitive(p) if (wire::PrimitiveInt..=wire::PrimitiveUintptr).contains(&p) || p == wire::PrimitiveString)
        {
            return Err(RuntimeError::new(
                "invalid_operand",
                path,
                "switch requires an integer or string",
            ));
        }
        let signed = matches!(primitive, TypeIdentity::Primitive(p) if (wire::PrimitiveInt..=wire::PrimitiveInt64).contains(&p));
        let mut prepared = Self {
            fallback: payload.default as usize,
            cases: Vec::new(),
            lookup: HashMap::new(),
            dense: Vec::new(),
            base: 0,
            signed,
        };
        let constants: HashMap<_, _> = artifact
            .constants
            .iter()
            .map(|constant| (constant.id.as_str(), constant))
            .collect();
        let mut seen = HashSet::new();
        for case in payload.cases.iter() {
            let constant = constants.get(case.constant.as_str()).ok_or_else(|| {
                RuntimeError::new("invalid_constant", path, "unknown switch constant")
            })?;
            if constant.untyped
                || !types.identical(
                    &typ,
                    &types.resolve(&artifact.module.path, &constant.r#type)?,
                )?
            {
                return Err(RuntimeError::new(
                    "invalid_operand",
                    path,
                    "switch constant type differs from subject",
                ));
            }
            let decoded =
                constant::PreparedConstant::decode(types, &artifact.module.path, constant)?;
            let key = match decoded {
                PreparedConstant::Scalar(value) => prepared.key(&value)?,
                PreparedConstant::Bytes { bytes, .. } => Key::Bytes(bytes),
                _ => {
                    return Err(RuntimeError::new(
                        "invalid_constant",
                        path,
                        "invalid switch constant",
                    ));
                }
            };
            if !seen.insert(key.clone()) {
                return Err(RuntimeError::new(
                    "invalid_operand",
                    path,
                    "duplicate switch case",
                ));
            }
            prepared.cases.push((key, case.target as usize));
        }
        if prepared.cases.len() > 4 && primitive == TypeIdentity::Primitive(wire::PrimitiveString) {
            for (key, target) in std::mem::take(&mut prepared.cases) {
                if let Key::Bytes(bytes) = key {
                    prepared.lookup.insert(bytes, target);
                }
            }
        } else if prepared.cases.len() > 4 {
            prepared.cases.sort_unstable_by_key(|(key, _)| match key {
                Key::Integer(key) => *key,
                _ => 0,
            });
            let Key::Integer(base) = prepared.cases[0].0 else {
                unreachable!()
            };
            let Key::Integer(last) = prepared.cases.last().unwrap().0 else {
                unreachable!()
            };
            let width = last - base;
            prepared.base = base;
            if width < 4096 && width < prepared.cases.len() as u64 * 2 {
                prepared.dense = vec![prepared.fallback; width as usize + 1];
                for (key, target) in std::mem::take(&mut prepared.cases) {
                    let Key::Integer(key) = key else {
                        unreachable!()
                    };
                    prepared.dense[(key - base) as usize] = target;
                }
            }
        }
        Ok(prepared)
    }

    fn key(&self, value: &Value) -> Result<Key, RuntimeError> {
        Ok(match &value.data {
            Data::Integer(key) => Key::Integer(*key as u64 ^ if self.signed { 1 << 63 } else { 0 }),
            Data::Unsigned(key) => Key::Integer(*key),
            Data::String(bytes) => Key::Bytes(bytes.to_vec()),
            _ => {
                return Err(RuntimeError::new(
                    "type_error",
                    "switch_value",
                    "invalid switch subject",
                ));
            }
        })
    }

    pub(crate) fn target(&self, value: &Value) -> Result<usize, RuntimeError> {
        if let Data::String(bytes) = &value.data {
            if !self.lookup.is_empty() {
                return Ok(self
                    .lookup
                    .get(bytes.as_ref())
                    .copied()
                    .unwrap_or(self.fallback));
            }
            return Ok(self
                .cases
                .iter()
                .find_map(|(candidate, target)| match candidate {
                    Key::Bytes(key) if key.as_slice() == bytes.as_ref() => Some(*target),
                    _ => None,
                })
                .unwrap_or(self.fallback));
        }
        let key = self.key(value)?;
        if let Key::Integer(key) = key {
            if !self.dense.is_empty() {
                return Ok(key
                    .checked_sub(self.base)
                    .and_then(|offset| usize::try_from(offset).ok())
                    .and_then(|offset| self.dense.get(offset))
                    .copied()
                    .unwrap_or(self.fallback));
            }
            if self.cases.len() > 4 {
                return Ok(self
                    .cases
                    .binary_search_by_key(&key, |(key, _)| match key {
                        Key::Integer(key) => *key,
                        _ => 0,
                    })
                    .map_or(self.fallback, |index| self.cases[index].1));
            }
        }
        Ok(self
            .cases
            .iter()
            .find(|(candidate, _)| *candidate == key)
            .map_or(self.fallback, |(_, target)| *target))
    }

    pub(super) fn targets(&self) -> impl Iterator<Item = usize> + '_ {
        std::iter::once(self.fallback)
            .chain(self.cases.iter().map(|(_, target)| *target))
            .chain(self.lookup.values().copied())
            .chain(self.dense.iter().copied())
    }
}
