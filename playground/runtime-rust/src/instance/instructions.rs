use super::*;
use crate::instructions::{Plan, invalid};
use std::panic::{AssertUnwindSafe, catch_unwind};

use crate::managed_storage::{BorrowedPayloads, PayloadRange, StorageRef};
use crate::types::StorageLaneLayout;

/// Original backend value and physical element layout for this invocation.
pub struct Operand {
    pub raw: Value,
    pub len: usize,
    pub capacity: usize,
    pub stride: usize,
    pub elem: Arc<StorageLaneLayout>,
    /// Backing object and byte offset for managed storage.
    pub location: Option<(StorageRef, u32)>,
    region: Option<usize>,
}

struct ResultSlot {
    value: Option<Value>,
    bytes: Vec<u8>,
    written: bool,
}

/// Synchronous native instruction. Managed ranges may overlap.
pub struct OpFrame<'a> {
    plan: &'a Plan,
    types: &'a TypeRegistry,
    inputs: Vec<Operand>,
    pages: BorrowedPayloads<'a>,
    results: Vec<ResultSlot>,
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
    pub fn input(&self, index: usize) -> &Operand {
        &self.inputs[index]
    }
    pub fn data(&self, index: usize) -> &[u8] {
        let op = self.input(index);
        if op.len == 0 || op.stride == 0 {
            return &[];
        }
        if let Some(region) = op.region {
            return &self.pages.bytes(region)[..op.len * op.stride];
        }
        match &op.raw.data {
            Data::String(b) => b,
            Data::Bytes(b) => b,
            Data::Aggregate(a) => a.bytes(),
            _ => panic!("input is stored as a value"),
        }
    }
    pub fn data_mut(&mut self, index: usize) -> &mut [u8] {
        let op = &self.inputs[index];
        if op.len == 0 || op.stride == 0 {
            return &mut [];
        }
        &mut self
            .pages
            .bytes_mut(op.region.expect("expected managed storage"))[..op.len * op.stride]
    }
    /// Copy within or between managed pages with memmove semantics.
    pub fn copy_bytes(&mut self, dst: usize, src: usize, len: usize) {
        if len != 0 {
            self.pages.copy(
                self.inputs[dst].region.unwrap(),
                self.inputs[src].region.unwrap(),
                len,
            )
        }
    }
    pub fn result(&mut self, index: usize) -> &mut [u8] {
        let slot = &mut self.results[index];
        slot.value = None;
        slot.written = true;
        &mut slot.bytes
    }
    pub fn set_value(&mut self, index: usize, value: Value) {
        assert!(
            self.types
                .identical(&self.plan.outputs[index], &value.typ)
                .unwrap()
        );
        self.results[index].value = Some(value);
    }
    pub fn bits(&self, input: usize) -> u64 {
        let x = &self.inputs[input].raw;
        match x.data {
            Data::Bool(v) => u64::from(v),
            Data::Integer(v) => v as u64,
            Data::Unsigned(v) => v,
            Data::Float(v) if self.inputs[input].elem.primitive == wire::PrimitiveFloat32 => {
                (v as f32).to_bits() as u64
            }
            Data::Float(v) => v.to_bits(),
            _ => panic!("expected scalar"),
        }
    }

    pub fn set_bits(&mut self, out: usize, bits: u64) {
        self.results[out].value = Some(Value {
            typ: self.plan.outputs[out].clone(),
            data: value_bits(self.plan.primitives[out], bits),
        })
    }
    pub fn set_complex(&mut self, out: usize, real: f64, imag: f64) {
        self.results[out].value = Some(Value {
            typ: self.plan.outputs[out].clone(),
            data: match self.plan.primitives[out] {
                wire::PrimitiveComplex64 => Data::Complex {
                    real: real as f32 as f64,
                    imag: imag as f32 as f64,
                },
                wire::PrimitiveComplex128 => Data::Complex { real, imag },
                _ => panic!("expected complex"),
            },
        })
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
        let handler = revision.handlers[id].ok_or_else(|| {
            RuntimeError::new(
                "unavailable_operation",
                key,
                format!("instruction unavailable at PC {pc}"),
            )
        })?;
        let args = self.running.pop_values(&self.frame_pool, c.inputs.len())?;
        let mut resident = args.len() * (size_of::<Operand>() + size_of::<PayloadRange>())
            + c.outputs.len() * size_of::<ResultSlot>();
        let mut outputs = Vec::with_capacity(c.outputs.len());
        for typ in &plan.outputs {
            let layout = self.types.storage_lane_layout(typ)?;
            resident = resident
                .checked_add(layout.stride as usize)
                .ok_or_else(|| invalid(key))?;
            outputs.push(layout);
        }
        let _lease = self.heap.reserve_resident(resident as u64)?;
        let results = outputs
            .iter()
            .map(|layout| ResultSlot {
                value: None,
                bytes: vec![0; layout.stride as usize],
                written: false,
            })
            .collect();
        let mut inputs = Vec::with_capacity(args.len());
        let mut ranges = Vec::new();
        for raw in args {
            let layout = self.types.storage_lane_layout(&raw.typ)?;
            let elem = match layout.kind {
                wire::Slice | wire::Pointer => self
                    .types
                    .storage_lane_layout(&self.element_type(&raw.typ)?)?,
                wire::Array => layout.element.as_ref().unwrap().1.clone(),
                _ if layout.primitive == wire::PrimitiveString => self
                    .types
                    .storage_lane_layout(&TypeIdentity::Primitive(wire::PrimitiveUint8))?,
                _ => layout.clone(),
            };
            let (len, capacity, address) = match &raw.data {
                Data::Slice(s) => (s.length, s.capacity, Some((&s.storage, s.start))),
                Data::Pointer(p) => (1, 1, Some((p.as_ref(), 0))),
                Data::Nil if matches!(layout.kind, wire::Slice | wire::Pointer) => (0, 0, None),
                Data::String(b) => (b.len(), b.len(), None),
                Data::Bytes(b) => (b.len(), b.len(), None),
                _ => {
                    let n = layout.element.as_ref().map_or(1, |(_, _, n)| *n);
                    (n, n, None)
                }
            };
            let mut stride = if matches!(raw.data, Data::String(_) | Data::Bytes(_)) {
                1
            } else {
                elem.stride as usize
            };
            let mut region = None;
            let mut location = None;
            if let Some((a, start)) = address
                && a.root.valid()
            {
                let (base, _, _) = self.numeric_location(a)?.unwrap_or_default();
                let backing = self.heap.byte_backing(a.root, &self.heap.meta(a.root)?)?;
                if backing.is_some() {
                    stride = Heap::compact_byte_width(&self.element_type(&raw.typ)?, &self.types)?;
                }
                let handle = backing.unwrap_or(a.root);
                let offset = (start as u64)
                    .checked_mul(stride as u64)
                    .and_then(|n| n.checked_add(base))
                    .and_then(|n| u32::try_from(n).ok())
                    .ok_or_else(|| invalid(key))?;
                let size = capacity
                    .checked_mul(stride)
                    .and_then(|n| u32::try_from(n).ok())
                    .ok_or_else(|| invalid(key))?;
                location = Some((handle, offset));
                if size != 0 {
                    region = Some(ranges.len());
                    ranges.push(PayloadRange {
                        handle,
                        offset,
                        size,
                        references: !elem.fixed,
                    });
                }
            }
            inputs.push(Operand {
                raw,
                len,
                capacity,
                stride,
                elem,
                location,
                region,
            });
        }
        if !ranges.is_empty() {
            self.heap.flush_worker_lease()?;
        }
        let results = self.heap.storage.with_payloads(&ranges, |pages| {
            let mut frame = OpFrame {
                plan,
                types: &self.types,
                inputs,
                pages,
                results,
            };
            let ok = catch_unwind(AssertUnwindSafe(|| handler(&mut frame))).is_ok();
            ok.then_some(frame.results)
        })?;
        let failure = || {
            RuntimeError::new(
                "instruction_failure",
                key,
                format!("native instruction failed at PC {pc}"),
            )
        };
        let publish = || {
            let results = results.ok_or_else(failure)?;
            let mut values = Vec::with_capacity(results.len());
            for (i, slot) in results.into_iter().enumerate() {
                let value = match slot.value {
                    Some(v) => v,
                    None if slot.written => self.heap.decode_prepared_lane(
                        &plan.outputs[i],
                        &outputs[i],
                        &slot.bytes,
                    )?,
                    None => return Err(failure()),
                };
                values.push(value);
            }
            self.running
                .frames
                .last_mut()
                .unwrap()
                .publish_results_atomic(values)
        };
        if let Err(e) = publish() {
            self.faulted = true;
            return Err(e);
        }
        Ok(())
    }
}
