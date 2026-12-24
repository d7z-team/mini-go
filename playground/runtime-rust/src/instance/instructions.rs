use super::*;
use crate::instructions::{Plan, invalid};
use std::panic::{AssertUnwindSafe, catch_unwind};

struct View {
    original: Value,
    items: Vec<Value>,
    changed: Vec<bool>,
}

/// A bounded, typed borrow. The owner snapshots inputs before publishing
/// any writes so no aliased mutable Rust references are required.
pub struct OpFrame<'a> {
    plan: &'a Plan,
    types: &'a TypeRegistry,
    views: Vec<View>,
    results: Vec<Option<Value>>,
}

fn value_bits(p: u8, b: u64) -> Data {
    match p {
        wire::PrimitiveBool if b <= 1 => Data::Bool(b != 0),
        wire::PrimitiveInt8 => Data::Integer(b as i8 as i64),
        wire::PrimitiveInt16 => Data::Integer(b as i16 as i64),
        wire::PrimitiveInt32 => Data::Integer(b as i32 as i64),
        wire::PrimitiveInt | wire::PrimitiveInt64 => Data::Integer(b as i64),
        wire::PrimitiveUint8 => Data::Unsigned(b as u8 as u64),
        wire::PrimitiveUint16 => Data::Unsigned(b as u16 as u64),
        wire::PrimitiveUint32 => Data::Unsigned(b as u32 as u64),
        wire::PrimitiveUint | wire::PrimitiveUint64 | wire::PrimitiveUintptr => Data::Unsigned(b),
        wire::PrimitiveFloat32 => Data::Float(f32::from_bits(b as u32) as f64),
        wire::PrimitiveFloat64 => Data::Float(f64::from_bits(b)),
        _ => panic!("invalid scalar bits"),
    }
}
impl OpFrame<'_> {
    pub fn len(&self, input: usize) -> usize {
        self.views[input].items.len()
    }
    pub fn is_nil(&self, input: usize) -> bool {
        matches!(self.views[input].original.data, Data::Nil)
    }
    fn project(
        &self,
        input: usize,
        i: usize,
        path: &[u32],
        mut parents: Option<&mut Vec<(Value, usize)>>,
    ) -> Value {
        let write = parents.is_some();
        let spec = &self.plan.contract.inputs[input];
        assert!(
            if spec.fields.is_empty() {
                !write || spec.write
            } else {
                spec.fields
                    .iter()
                    .any(|f| path.starts_with(&f.path) && (!write || f.write))
            },
            "unauthorized projection"
        );
        let mut value = self.views[input].items[i].clone();
        for &n in path {
            assert!(
                matches!(value.data.aggregate_shape(), Some((false, _))),
                "expected struct"
            );
            let index = n as usize;
            let child = value.element(index).expect("invalid field");
            if let Some(stack) = &mut parents {
                stack.push((value, index));
            }
            value = child;
        }
        value
    }

    fn update(
        &mut self,
        input: usize,
        i: usize,
        path: &[u32],
        change: impl FnOnce(&TypeRegistry, &mut Value),
    ) {
        let mut parents = Vec::with_capacity(path.len());
        let mut value = self.project(input, i, path, Some(&mut parents));
        change(self.types, &mut value);
        for (parent, index) in parents.into_iter().rev() {
            value = parent.with_element(index, value).expect("typed write");
        }
        let view = &mut self.views[input];
        view.items[i] = value;
        view.changed[i] = true;
    }

    fn scalar_bits(&self, x: &Value) -> u64 {
        match x.data {
            Data::Bool(v) => u64::from(v),
            Data::Integer(v) => v as u64,
            Data::Unsigned(v) => v,
            Data::Float(v)
                if self.types.underlying(&x.typ).unwrap()
                    == TypeIdentity::Primitive(wire::PrimitiveFloat32) =>
            {
                (v as f32).to_bits() as u64
            }
            Data::Float(v) => v.to_bits(),
            _ => panic!("expected scalar"),
        }
    }

    pub fn bits(&self, input: usize) -> u64 {
        self.scalar_bits(&self.views[input].original)
    }
    pub fn read(&self, input: usize, i: usize, path: &[u32]) -> u64 {
        self.scalar_bits(&self.project(input, i, path, None))
    }
    pub fn write(&mut self, input: usize, i: usize, path: &[u32], bits: u64) {
        self.update(input, i, path, |types, x| {
            let TypeIdentity::Primitive(kind) = types.underlying(&x.typ).unwrap() else {
                panic!("expected scalar")
            };
            x.data = value_bits(kind, bits);
        })
    }
    pub fn complex(&self, input: usize, i: usize, path: &[u32]) -> (f64, f64) {
        let Data::Complex { real, imag } = self.project(input, i, path, None).data else {
            panic!("expected complex")
        };
        (real, imag)
    }
    pub fn write_complex(&mut self, input: usize, i: usize, path: &[u32], real: f64, imag: f64) {
        self.update(input, i, path, |types, x| {
            let TypeIdentity::Primitive(kind) = types.underlying(&x.typ).unwrap() else {
                panic!("expected complex")
            };
            x.data = complex_value(kind, real, imag);
        })
    }
    pub fn same(&self, a: (usize, usize, &[u32]), b: (usize, usize, &[u32])) -> bool {
        let x = self.project(a.0, a.1, a.2, None);
        let y = self.project(b.0, b.1, b.2, None);
        assert!(
            self.types.identical(&x.typ, &y.typ).unwrap()
                && matches!(x.data, Data::Nil | Data::Pointer(_) | Data::ResourceRef(_))
        );
        crate::operators::equal(&x, &y, self.types).unwrap()
    }
    pub fn same_dynamic_type(&self, a: (usize, usize, &[u32]), b: (usize, usize, &[u32])) -> bool {
        let dynamic = |value: Value| {
            assert!(
                self.types.is_interface(&value.typ).unwrap(),
                "expected interface"
            );
            match value.data {
                Data::Nil => None,
                Data::Interface(x) => Some(x.typ.clone()),
                _ => panic!("expected interface"),
            }
        };
        match (
            dynamic(self.project(a.0, a.1, a.2, None)),
            dynamic(self.project(b.0, b.1, b.2, None)),
        ) {
            (Some(x), Some(y)) => self.types.identical(&x, &y).unwrap(),
            (None, None) => true,
            _ => false,
        }
    }
    pub fn copy_from(&mut self, dst: (usize, usize, &[u32]), src: (usize, usize, &[u32])) {
        let value = self.project(src.0, src.1, src.2, None);
        self.update(dst.0, dst.1, dst.2, |types, current| {
            assert!(types.identical(&current.typ, &value.typ).unwrap());
            *current = value;
        })
    }
    pub fn nil_at(&self, input: usize, i: usize, path: &[u32]) -> bool {
        let value = self.project(input, i, path, None);
        assert!(
            self.types.nil_assignable(&value.typ).unwrap(),
            "expected nullable operand"
        );
        matches!(value.data, Data::Nil)
    }
    pub fn set_bits(&mut self, out: usize, bits: u64) {
        self.results[out] = Some(Value {
            typ: self.plan.outputs[out].clone(),
            data: value_bits(self.plan.primitives[out], bits),
        })
    }
    pub fn set_complex(&mut self, out: usize, real: f64, imag: f64) {
        self.results[out] = Some(Value {
            typ: self.plan.outputs[out].clone(),
            data: complex_value(self.plan.primitives[out], real, imag),
        })
    }
    pub fn copy_result(&mut self, out: usize, input: usize) {
        assert!(self.plan.contract.inputs[input].fields.is_empty());
        let v = &self.views[input].original;
        assert!(
            self.types
                .identical(&self.plan.outputs[out], &v.typ)
                .unwrap_or(false)
        );
        self.results[out] = Some(v.clone())
    }
    pub fn set_from(&mut self, out: usize, input: usize, i: usize, path: &[u32]) {
        let v = self.project(input, i, path, None);
        assert!(
            self.types
                .identical(&self.plan.outputs[out], &v.typ)
                .unwrap_or(false)
        );
        self.results[out] = Some(v)
    }
}
fn complex_value(p: u8, real: f64, imag: f64) -> Data {
    match p {
        wire::PrimitiveComplex64 => Data::Complex {
            real: real as f32 as f64,
            imag: imag as f32 as f64,
        },
        wire::PrimitiveComplex128 => Data::Complex { real, imag },
        _ => panic!("expected complex"),
    }
}

impl Instance {
    pub(super) fn execute_extension(
        &mut self,
        revision: &Revision,
        id: usize,
        pc: usize,
    ) -> Result<(), RuntimeError> {
        let plan = &revision.program.instructions[id];
        let c = &plan.contract;
        let key = &c.key;
        let handler = revision.handlers[id].ok_or_else(|| invalid(key))?;
        let args = self.running.pop_values(&self.frame_pool, c.inputs.len())?;
        let mut regions = Vec::new();
        let mut lengths = Vec::with_capacity(args.len());
        for (x, spec) in args.iter().zip(c.inputs.iter()) {
            let write = spec.write || spec.fields.iter().any(|f| f.write);
            let region = match &x.data {
                Data::Slice(s) => Some((&s.storage, s.start, s.length)),
                Data::Pointer(p) => Some((p.as_ref(), 0, 1)),
                _ => None,
            };
            let length = match &x.data {
                Data::String(b) => b.len(),
                Data::Slice(s) => s.length,
                Data::Nil
                    if matches!(
                        self.types.underlying(&x.typ)?,
                        TypeIdentity::Slice(_) | TypeIdentity::Pointer(_)
                    ) || self.types.node(&x.typ)?.is_some_and(|(_, node)| {
                        matches!(node.kind, wire::Slice | wire::Pointer)
                    }) =>
                {
                    0
                }
                data => data
                    .aggregate_shape()
                    .filter(|(array, _)| *array)
                    .map_or(1, |(_, n)| n),
            };
            if spec.limit != 0 && length > spec.limit as usize {
                return Err(RuntimeError::new(
                    "instruction_constraint",
                    key,
                    format!("input exceeds limit at PC {pc}"),
                ));
            }
            lengths.push(length);
            if let Some((address, start, len)) = region
                && len != 0
            {
                let (base, _, flags) = self.numeric_location(address)?.unwrap_or_default();
                let elem = self.element_type(&x.typ)?;
                let stride = if flags == crate::heap::POINTER_COMPACT_BYTES {
                    1
                } else {
                    u64::from(self.types.storage_lane_layout(&elem)?.stride)
                };
                if stride == 0 {
                    continue;
                }
                let start = (start as u64)
                    .checked_mul(stride)
                    .and_then(|n| n.checked_add(base))
                    .ok_or_else(|| invalid(key))?;
                let end = (len as u64)
                    .checked_mul(stride)
                    .and_then(|n| n.checked_add(start))
                    .ok_or_else(|| invalid(key))?;
                for &(root, lo, hi, w) in &regions {
                    if root == address.root
                        && start < hi
                        && lo < end
                        && (write || w)
                        && (!c.snapshot || write && w)
                    {
                        return Err(RuntimeError::new(
                            "instruction_constraint",
                            key,
                            format!("overlapping inputs at PC {pc}"),
                        ));
                    }
                }
                regions.push((address.root, start, end, write));
            }
        }
        let count = lengths.iter().sum::<usize>();
        let _lease = self.heap.reserve_resident(
            ((count + c.outputs.len()) * (size_of::<Value>() + 1) + args.len() * size_of::<View>())
                as u64,
        )?;
        let mut views = Vec::with_capacity(args.len());
        for (x, length) in args.into_iter().zip(lengths) {
            let items = match &x.data {
                Data::Slice(_) | Data::String(_) => self.slice_values(&x)?,
                Data::Nil if length == 0 => Vec::new(),
                Data::Pointer(p) => vec![self.snapshot_address(p)?],
                data if matches!(data.aggregate_shape(), Some((true, _))) => (0..length)
                    .map(|i| x.element(i))
                    .collect::<Result<Vec<_>, _>>()?,
                _ => vec![x.clone()],
            };
            views.push(View {
                original: x,
                changed: vec![false; items.len()],
                items,
            });
        }
        let mut frame = OpFrame {
            plan,
            types: &self.types,
            views,
            results: vec![None; c.outputs.len()],
        };
        let failed = catch_unwind(AssertUnwindSafe(|| handler(&mut frame))).is_err();
        let OpFrame { views, results, .. } = frame;
        let publish = || -> Result<(), RuntimeError> {
            if failed || results.iter().any(Option::is_none) {
                return Err(RuntimeError::new(
                    "instruction_failure",
                    key,
                    format!("native instruction failed at PC {pc}"),
                ));
            }
            for v in views {
                for (i, (changed, item)) in v.changed.into_iter().zip(v.items).enumerate() {
                    if !changed {
                        continue;
                    }
                    let address = match &v.original.data {
                        Data::Slice(s) => {
                            let mut a = s.storage.clone();
                            a.path.push(PathElement::Index(s.start + i));
                            a
                        }
                        Data::Pointer(p) => p.as_ref().clone(),
                        _ => return Err(invalid(key)),
                    };
                    self.write_address(&address, item)?;
                }
            }
            self.extend_results(results.into_iter().flatten())
        };
        if let Err(e) = publish() {
            self.faulted = true;
            return Err(e);
        }
        Ok(())
    }
}
