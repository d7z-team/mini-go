use super::{Instruction, LOCAL_OUTPUT, PreparedFunction, RuntimeError, instruction_arity};
use crate::{contract_generated as wire, loader::DecodedImage, types::TypeIdentity};

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(crate) enum ScalarClass {
    Bool,
    Integer,
    Unsigned,
    Float,
    Complex,
}

impl ScalarClass {
    pub(crate) fn of(typ: &TypeIdentity) -> Option<Self> {
        let TypeIdentity::Primitive(kind) = typ else {
            return None;
        };
        match *kind {
            wire::PrimitiveBool => Some(Self::Bool),
            wire::PrimitiveInt..=wire::PrimitiveInt64 => Some(Self::Integer),
            wire::PrimitiveUint..=wire::PrimitiveUintptr => Some(Self::Unsigned),
            wire::PrimitiveFloat32 | wire::PrimitiveFloat64 => Some(Self::Float),
            wire::PrimitiveComplex64 | wire::PrimitiveComplex128 => Some(Self::Complex),
            _ => None,
        }
    }

    pub(crate) fn words(self) -> usize {
        if self == Self::Complex { 2 } else { 1 }
    }
}

fn scalar_word_offsets(types: &[TypeIdentity]) -> Vec<Option<usize>> {
    let mut offset = 0;
    types
        .iter()
        .map(|typ| {
            let width = ScalarClass::of(typ)?.words();
            let at = offset;
            offset += width;
            (width == 1).then_some(at)
        })
        .collect()
}

pub(super) fn prepare_memory_operations(
    function: &PreparedFunction,
    constants: &[TypeIdentity],
    types: &crate::types::TypeRegistry,
) -> Result<Vec<Option<super::PreparedMemoryOperation>>, RuntimeError> {
    use super::{Instruction, MemoryAccess, PreparedInstruction, PreparedMemoryOperation};
    use crate::types::StorageTypeLayout;
    (0..function.execution.len())
        .map(|pc| {
            let inputs = function.operands.inputs_at(pc);
            let Some(input) = inputs.first() else {
                return Ok(None);
            };
            let index = input.index as usize;
            let typ = match input.kind {
                0 => &function.slot_types[index],
                2 => &function.local_types[index],
                _ => &constants[index],
            };
            let store = matches!(
                function.code[pc],
                Instruction::StoreIndirect | Instruction::StoreIndex
            );
            let output_type = if store {
                let Some(input) = inputs.last() else {
                    return Ok(None);
                };
                match input.kind {
                    0 => &function.slot_types[input.index as usize],
                    2 => &function.local_types[input.index as usize],
                    _ => &constants[input.index as usize],
                }
            } else {
                let Some(&output) = function.operands.outputs_at(pc).first() else {
                    return Ok(None);
                };
                let index = (output & !LOCAL_OUTPUT) as usize;
                if output & LOCAL_OUTPUT != 0 {
                    &function.local_types[index]
                } else {
                    &function.slot_types[index]
                }
            };
            let TypeIdentity::Primitive(primitive) = output_type else {
                return Ok(None);
            };
            if ScalarClass::of(output_type).map(ScalarClass::words) != Some(1) {
                return Ok(None);
            }
            let scalar = |element: &TypeIdentity| -> Result<bool, RuntimeError> {
                Ok(types.storage_lane_layout(element)?.stride == 8
                    && matches!(
                        types.underlying(element)?,
                        TypeIdentity::Primitive(wire::PrimitiveBool..=wire::PrimitiveFloat64)
                    ))
            };
            let access = match function.execution[pc] {
                PreparedInstruction::GetPath(path) => {
                    let Some(path) = &function.field_paths[path].direct else {
                        return Ok(None);
                    };
                    let mut typ = typ.clone();
                    let mut offset = 0u32;
                    for &index in path {
                        match types.storage_layout(&typ)? {
                            Some(StorageTypeLayout::Struct { fields }) => {
                                for (_, field) in &fields[..index] {
                                    offset += types.storage_lane_layout(field)?.stride;
                                }
                                typ = fields[index].1.clone();
                            }
                            Some(StorageTypeLayout::Array { element, length })
                                if index < length =>
                            {
                                offset +=
                                    index as u32 * types.storage_lane_layout(&element)?.stride;
                                typ = element;
                            }
                            _ => return Ok(None),
                        }
                    }
                    if !scalar(&typ)? {
                        return Ok(None);
                    }
                    MemoryAccess::Field(offset)
                }
                _ => match function.code[pc] {
                    Instruction::LoadIndex | Instruction::StoreIndex => {
                        match types.storage_layout(typ)? {
                            Some(StorageTypeLayout::Array { element, length })
                                if !store && scalar(&element)? =>
                            {
                                MemoryAccess::Array { length, stride: 8 }
                            }
                            Some(StorageTypeLayout::Slice { _element: element })
                                if scalar(&element)? && (!store || element == *output_type) =>
                            {
                                if store {
                                    MemoryAccess::SliceStore
                                } else {
                                    MemoryAccess::SliceLoad
                                }
                            }
                            _ => return Ok(None),
                        }
                    }
                    Instruction::Len | Instruction::Cap => match types.storage_layout(typ)? {
                        Some(StorageTypeLayout::Array { length, .. }) => {
                            MemoryAccess::Constant(length)
                        }
                        Some(StorageTypeLayout::Slice { .. }) => MemoryAccess::Length {
                            offset: if matches!(function.code[pc], Instruction::Cap) {
                                40
                            } else {
                                32
                            },
                        },
                        _ if types.underlying(typ)?
                            == TypeIdentity::Primitive(wire::PrimitiveString)
                            && matches!(function.code[pc], Instruction::Len) =>
                        {
                            MemoryAccess::Length { offset: 16 }
                        }
                        _ => return Ok(None),
                    },
                    Instruction::LoadIndirect | Instruction::StoreIndirect
                        if scalar(output_type)? =>
                    {
                        MemoryAccess::Indirect { store }
                    }
                    _ => return Ok(None),
                },
            };
            Ok(Some(PreparedMemoryOperation {
                access,
                primitive: *primitive,
            }))
        })
        .collect()
}

pub(super) fn prepare_scalar_operations(
    function: &PreparedFunction,
    constants: &[super::PreparedConstant],
) -> Vec<Option<super::PreparedScalarOperation>> {
    use super::{
        PreparedInstruction as Instruction, PreparedScalarOperation, PreparedWord,
        PreparedWordInput, ScalarOperation,
    };
    use crate::value::Data;
    let locals = scalar_word_offsets(&function.local_types);
    let slots = scalar_word_offsets(&function.slot_types);
    let local = |index: usize| {
        if function.addressable_locals[index] {
            return None;
        }
        Some(PreparedWord {
            local: true,
            index,
            offset: locals[index]?,
        })
    };
    let input = |input: &wire::Operand| -> Option<PreparedWordInput> {
        let index = input.index as usize;
        Some(match input.kind {
            0 => PreparedWordInput::Bank(PreparedWord {
                local: false,
                index,
                offset: slots[index]?,
            }),
            2 => PreparedWordInput::Bank(local(index)?),
            1 => {
                let super::PreparedConstant::Scalar(value) = &constants[index] else {
                    return None;
                };
                PreparedWordInput::Constant(match value.data {
                    Data::Bool(v) => u64::from(v),
                    Data::Integer(v) => v as u64,
                    Data::Unsigned(v) => v,
                    Data::Float(v) => v.to_bits(),
                    _ => return None,
                })
            }
            _ => return None,
        })
    };
    let mut operations: Vec<Option<PreparedScalarOperation>> = (0..function.execution.len())
        .map(|pc| {
            let operands = function.operands.at(pc);
            if function.effects[pc] & wire::EFFECT_OWNER != 0
                || !operands
                    .release
                    .iter()
                    .chain(operands.release_before)
                    .all(|index| slots[*index as usize].is_some())
            {
                return None;
            }
            let mut operation = PreparedScalarOperation {
                operation: ScalarOperation::Copy,
                left: PreparedWordInput::Constant(0),
                right: PreparedWordInput::Constant(0),
                output: None,
                cost: function.costs[pc].max(1),
                branch: None,
            };
            match function.execution[pc] {
                Instruction::HasOps(index) => operation.operation = ScalarOperation::Query(index),
                Instruction::Jump {
                    target,
                    conditional: false,
                    ..
                } => operation.operation = ScalarOperation::Jump(target),
                Instruction::Jump {
                    target,
                    conditional: true,
                    negate,
                } => {
                    operation.operation = ScalarOperation::Branch { target, negate };
                    operation.left = input(operands.inputs.first()?)?;
                }
                Instruction::Local {
                    index, store: true, ..
                } => {
                    operation.left = input(operands.inputs.first()?)?;
                    operation.output = Some(local(index)?);
                }
                Instruction::Local {
                    index,
                    store: false,
                    ..
                } => operation.left = PreparedWordInput::Bank(local(index)?),
                Instruction::Unary(operator) | Instruction::Binary(operator) => {
                    let binary = matches!(function.execution[pc], Instruction::Binary(_));
                    operator.words(0, binary.then_some(1))?;
                    operation.operation = if binary {
                        ScalarOperation::Binary(operator)
                    } else {
                        ScalarOperation::Unary(operator)
                    };
                    operation.left = input(operands.inputs.first()?)?;
                    if binary {
                        operation.right = input(operands.inputs.get(1)?)?;
                    }
                }
                _ if function.conversions[pc].is_some() => {
                    let (source, target) = function.conversions[pc]?;
                    operation.operation = ScalarOperation::Convert(source, target);
                    operation.left = input(operands.inputs.first()?)?;
                }
                _ if matches!(function.code[pc], super::Instruction::Zero(_)) => {}
                _ => return None,
            }
            if let Some(output) = operands.outputs.first() {
                let index = (output & !LOCAL_OUTPUT) as usize;
                operation.output = Some(if output & LOCAL_OUTPUT != 0 {
                    local(index)?
                } else {
                    PreparedWord {
                        local: false,
                        index,
                        offset: slots[index]?,
                    }
                });
            }
            Some(operation)
        })
        .collect();
    for pc in 0..operations.len().saturating_sub(1) {
        let (Some(operation), Some(branch)) = (operations[pc], operations[pc + 1]) else {
            continue;
        };
        let ScalarOperation::Branch { target, negate } = branch.operation else {
            continue;
        };
        let PreparedWordInput::Bank(input) = branch.left else {
            continue;
        };
        if operation.output.is_some_and(|output| {
            output.local == input.local
                && output.index == input.index
                && output.offset == input.offset
        }) {
            operations[pc].as_mut().unwrap().branch = Some((target, negate, branch.cost));
        }
    }
    operations
}

#[derive(Clone, Default)]
pub(crate) struct PreparedOperands {
    offsets: Vec<[usize; 4]>,
    inputs: Vec<wire::Operand>,
    transfers: Vec<u32>,
    outputs: Vec<u32>,
    releases: Vec<u32>,
    entry_releases: Vec<u32>,
}

pub(crate) struct OperandView<'a> {
    pub inputs: &'a [wire::Operand],
    pub outputs: &'a [u32],
    pub release: &'a [u32],
    pub release_before: &'a [u32],
}

impl PreparedOperands {
    pub(super) fn push(&mut self, operands: wire::RegisterFlow) {
        // Most instructions have at most two inputs. Avoid allocating maps
        // for those, while bounding work for hostile large argument lists.
        let indexed = (operands.inputs.len() > 8).then(|| {
            let mut occurrences = std::collections::HashMap::<u32, usize>::new();
            for input in operands.inputs.iter().filter(|input| input.kind == 0) {
                *occurrences.entry(input.index).or_default() += 1;
            }
            let released: std::collections::HashSet<_> = operands.release.iter().copied().collect();
            (occurrences, released)
        });
        self.transfers.extend(operands.inputs.iter().map(|input| {
            let transferable = input.kind == 0
                && match &indexed {
                    Some((occurrences, released)) => {
                        occurrences[&input.index] == 1 && released.contains(&input.index)
                    }
                    None => {
                        operands
                            .inputs
                            .iter()
                            .filter(|other| other.kind == 0 && other.index == input.index)
                            .count()
                            == 1
                            && operands.release.contains(&input.index)
                    }
                };
            if transferable { input.index } else { u32::MAX }
        }));
        self.inputs.extend(operands.inputs.0.unwrap_or_default());
        self.outputs.extend(operands.outputs.0.unwrap_or_default());
        self.releases.extend(operands.release.0.unwrap_or_default());
        self.entry_releases
            .extend(operands.release_before.0.unwrap_or_default());
        self.offsets.push([
            self.inputs.len(),
            self.outputs.len(),
            self.releases.len(),
            self.entry_releases.len(),
        ]);
    }

    pub(crate) fn at(&self, pc: usize) -> OperandView<'_> {
        let start = if pc == 0 {
            [0; 4]
        } else {
            self.offsets[pc - 1]
        };
        let end = self.offsets[pc];
        OperandView {
            inputs: &self.inputs[start[0]..end[0]],
            outputs: &self.outputs[start[1]..end[1]],
            release: &self.releases[start[2]..end[2]],
            release_before: &self.entry_releases[start[3]..end[3]],
        }
    }

    // Execution usually needs one storage domain. Constructing the complete
    // view here would check all four unrelated slice bounds on every read.
    pub(crate) fn inputs_at(&self, pc: usize) -> &[wire::Operand] {
        let start = if pc == 0 { 0 } else { self.offsets[pc - 1][0] };
        &self.inputs[start..self.offsets[pc][0]]
    }

    pub(crate) fn outputs_at(&self, pc: usize) -> &[u32] {
        let start = if pc == 0 { 0 } else { self.offsets[pc - 1][1] };
        &self.outputs[start..self.offsets[pc][1]]
    }

    pub(crate) fn transfers_at(&self, pc: usize) -> &[u32] {
        let start = if pc == 0 { 0 } else { self.offsets[pc - 1][0] };
        &self.transfers[start..self.offsets[pc][0]]
    }

    pub(crate) fn release_at(&self, pc: usize) -> &[u32] {
        let start = if pc == 0 { 0 } else { self.offsets[pc - 1][2] };
        &self.releases[start..self.offsets[pc][2]]
    }

    pub(crate) fn release_before_at(&self, pc: usize) -> &[u32] {
        let start = if pc == 0 { 0 } else { self.offsets[pc - 1][3] };
        &self.entry_releases[start..self.offsets[pc][3]]
    }

    pub(super) fn iter(&self) -> impl Iterator<Item = OperandView<'_>> {
        (0..self.offsets.len()).map(|pc| self.at(pc))
    }
}

pub(super) fn verify_types(
    function: &PreparedFunction,
    decoded: &DecodedImage,
    constants: &[TypeIdentity],
    signatures: &std::collections::BTreeMap<(&str, &str), &wire::FunctionSignature>,
    path: &str,
) -> Result<(), RuntimeError> {
    let registry = decoded.types();
    let artifact = &decoded.artifacts()[function.module.as_ref()];
    let operands = &function.operands;
    let boolean = TypeIdentity::Primitive(wire::PrimitiveBool);
    let globals: std::collections::HashMap<_, _> = artifact
        .globals
        .iter()
        .map(|global| (global.id.as_str(), &global.r#type))
        .collect();
    for (pc, instruction) in function.code.iter().enumerate() {
        let operands = operands.at(pc);
        for &output in operands
            .outputs
            .iter()
            .filter(|output| **output & LOCAL_OUTPUT != 0)
        {
            let index = (output & !LOCAL_OUTPUT) as usize;
            if index >= function.local_types.len() {
                return Err(RuntimeError::new(
                    "invalid_operand",
                    path,
                    "direct local output index is out of range",
                ));
            }
            if function.addressable_locals[index] || function.result_locals.contains(&index) {
                return Err(RuntimeError::new(
                    "invalid_operand",
                    path,
                    "direct local output requires private local storage",
                ));
            }
        }
        for operand in operands.inputs.iter().filter(|operand| operand.kind == 2) {
            let index = operand.index as usize;
            if index >= function.local_types.len() {
                return Err(RuntimeError::new(
                    "invalid_operand",
                    path,
                    "direct local input index is out of range",
                ));
            }
            if function.addressable_locals[index] || function.result_locals.contains(&index) {
                return Err(RuntimeError::new(
                    "invalid_operand",
                    path,
                    "direct local input requires private local storage",
                ));
            }
        }
        let input = |index: usize| {
            let operand = &operands.inputs[index];
            match operand.kind {
                0 => &function.slot_types[operand.index as usize],
                2 => &function.local_types[operand.index as usize],
                _ => &constants[operand.index as usize],
            }
        };
        let abi = match instruction {
            Instruction::CallImport(p) if !p.route.is_empty() => Some((
                &["Uint64", "Uint64", "Uint64", "Int64", "Slice<Uint8>"][..],
                &["Slice<Uint8>", "String", "Int"][..],
            )),
            Instruction::CallImport(p) => {
                wire::Intrinsic::host_import(&p.name, &p.signature).map(|d| d.operand_types())
            }
            op => op.primitive().map(|d| d.operand_types()),
        };
        if let Some((params, results)) = abi {
            for (expected, typ, is_input) in params
                .iter()
                .enumerate()
                .map(|(i, p)| (*p, input(i), true))
                .chain(results.iter().zip(operands.outputs).map(|(p, t)| {
                    (
                        *p,
                        if t & LOCAL_OUTPUT != 0 {
                            &function.local_types[(t & !LOCAL_OUTPUT) as usize]
                        } else {
                            &function.slot_types[*t as usize]
                        },
                        false,
                    )
                }))
            {
                if is_input
                    && expected == "Any"
                    && !instruction.primitive().is_some_and(|op| op.boxed_inputs())
                {
                    continue;
                }
                let actual = registry.canonical_text(typ, 8, 512)?;
                if actual.replace(' ', "") != expected.replace(' ', "")
                    && !(is_input && expected == "reflect.Type" && actual == "reflect.runtimeType")
                {
                    return Err(RuntimeError::new(
                        "invalid_operand",
                        path,
                        format!("{} expects {expected}, got {actual}", instruction.opcode()),
                    ));
                }
            }
        }
        let resolve = |typ: &wire::TypeRef| registry.resolve(&function.module, typ);
        let mut inputs: Option<Vec<TypeIdentity>> = None;
        let mut outputs: Option<Vec<TypeIdentity>> = None;
        let mut integer_inputs = Vec::new();
        use Instruction::*;
        match instruction {
            Len | Cap => outputs = Some(vec![TypeIdentity::Primitive(wire::PrimitiveInt)]),
            LoadLocal(local) => {
                outputs = Some(vec![
                    function.local_types[function.locals[&local.local]].clone(),
                ])
            }
            StoreLocal(local) => {
                inputs = Some(vec![
                    function.local_types[function.locals[&local.local]].clone(),
                ])
            }
            LoadUpvalue(upvalue) | StoreUpvalue(upvalue) => {
                let typ = resolve(
                    &function.declaration.upvalues[function.upvalues[&upvalue.upvalue]].r#type,
                )?;
                if matches!(instruction, LoadUpvalue(_)) {
                    outputs = Some(vec![typ]);
                } else {
                    inputs = Some(vec![typ]);
                }
            }
            LoadGlobal(global) | StoreGlobal(global) => {
                let typ = resolve(globals[global.global.as_str()])?;
                if matches!(instruction, LoadGlobal(_)) {
                    outputs = Some(vec![typ]);
                } else {
                    inputs = Some(vec![typ]);
                }
            }
            Extension(p) => {
                let c = &artifact.instructions[p.index as usize];
                for (i, x) in c.inputs.iter().enumerate() {
                    if !registry.identical(input(i), &resolve(x)?)? {
                        return Err(crate::instructions::invalid(path));
                    }
                }
                outputs = Some(c.outputs.iter().map(resolve).collect::<Result<_, _>>()?);
            }
            HasOps(_) => outputs = Some(vec![boolean.clone()]),
            Zero(payload) | Convert(payload) | TypeAssert(payload) => {
                outputs = Some(vec![resolve(&payload.r#type)?])
            }
            TypeAssertOk(payload) => {
                outputs = Some(vec![resolve(&payload.r#type)?, boolean.clone()])
            }
            MakeStruct(payload) => {
                let typ = resolve(&payload.r#type)?;
                let (module, node) = registry
                    .node(&typ)?
                    .filter(|(_, node)| node.kind == wire::Struct)
                    .ok_or_else(|| {
                        RuntimeError::new("invalid_operand", path, "construction requires a struct")
                    })?;
                let fields: std::collections::HashMap<_, _> = node
                    .fields
                    .iter()
                    .map(|field| (field.name.as_str(), &field.r#type))
                    .collect();
                inputs = Some(
                    payload
                        .fields
                        .iter()
                        .map(|name| {
                            let field = fields.get(name.as_str()).ok_or_else(|| {
                                RuntimeError::new(
                                    "invalid_operand",
                                    path,
                                    "unknown constructor field",
                                )
                            })?;
                            registry.resolve(module, field)
                        })
                        .collect::<Result<_, _>>()?,
                );
                outputs = Some(vec![typ]);
            }
            MakeSequence(payload) => {
                let typ = resolve(&payload.r#type)?;
                let element = match registry.underlying(&typ)? {
                    TypeIdentity::Slice(element) => (*element).clone(),
                    _ => {
                        let (module, node) = registry
                            .node(&typ)?
                            .filter(|(_, node)| matches!(node.kind, wire::Array | wire::Slice))
                            .ok_or_else(|| {
                                RuntimeError::new(
                                    "invalid_operand",
                                    path,
                                    "construction requires a sequence",
                                )
                            })?;
                        registry.resolve(module, &node.elem)?
                    }
                };
                inputs = Some(vec![element; operands.inputs.len()]);
                outputs = Some(vec![typ]);
            }
            MakeMap(payload) => {
                let typ = resolve(&payload.r#type)?;
                let (module, node) = registry
                    .node(&typ)?
                    .filter(|(_, node)| node.kind == wire::Map)
                    .ok_or_else(|| {
                        RuntimeError::new("invalid_operand", path, "construction requires a map")
                    })?;
                let key = registry.resolve(module, &node.key)?;
                let value = registry.resolve(module, &node.elem)?;
                let mut arguments = Vec::with_capacity(operands.inputs.len());
                for _ in 0..payload.entry_count {
                    arguments.extend([key.clone(), value.clone()]);
                }
                if payload.has_capacity {
                    integer_inputs.push(arguments.len());
                    arguments.push(input(arguments.len()).clone());
                }
                inputs = Some(arguments);
                outputs = Some(vec![typ]);
            }
            MakeSlice(payload) => {
                outputs = Some(vec![resolve(&payload.r#type)?]);
                integer_inputs.push(0);
                if payload.has_capacity {
                    integer_inputs.push(1);
                }
            }
            MakeWaitable(payload) => {
                outputs = Some(vec![resolve(&payload.r#type)?]);
                integer_inputs.push(0);
            }
            Return(_) => inputs = Some(function.result_types.clone()),
            LoadIndirect | StoreIndirect => {
                let element = registry.pointer_element(input(0))?.ok_or_else(|| {
                    RuntimeError::new("invalid_operand", path, "indirect operand is not a pointer")
                })?;
                if matches!(instruction, LoadIndirect) {
                    outputs = Some(vec![element]);
                } else {
                    inputs = Some(vec![input(0).clone(), element]);
                }
            }
            LoadIndex | LoadIndexOk | StoreIndex => {
                let mut typ = input(0).clone();
                if let Some(element) = registry.pointer_element(&typ)? {
                    typ = element;
                }
                let mut map = false;
                let element = match registry.underlying(&typ)? {
                    TypeIdentity::Slice(element) => (*element).clone(),
                    TypeIdentity::Primitive(wire::PrimitiveString) => {
                        TypeIdentity::Primitive(wire::PrimitiveUint8)
                    }
                    _ => {
                        let (module, node) = registry
                            .node(&typ)?
                            .filter(|(_, node)| {
                                matches!(node.kind, wire::Array | wire::Slice | wire::Map)
                            })
                            .ok_or_else(|| {
                                RuntimeError::new(
                                    "invalid_operand",
                                    path,
                                    "operand is not indexable",
                                )
                            })?;
                        if node.kind == wire::Map {
                            map = true;
                            inputs =
                                Some(vec![input(0).clone(), registry.resolve(module, &node.key)?]);
                        }
                        registry.resolve(module, &node.elem)?
                    }
                };
                if !map {
                    integer_inputs.push(1);
                    inputs = Some(vec![input(0).clone(), input(1).clone()]);
                }
                if matches!(instruction, StoreIndex) {
                    if registry.underlying(&typ)? == TypeIdentity::Primitive(wire::PrimitiveString)
                    {
                        return Err(RuntimeError::new(
                            "invalid_operand",
                            path,
                            "string index is not writable",
                        ));
                    }
                    inputs.as_mut().unwrap().push(element);
                } else {
                    outputs = Some(vec![element]);
                }
                if matches!(instruction, LoadIndexOk) {
                    if !map {
                        return Err(RuntimeError::new(
                            "invalid_operand",
                            path,
                            "comma-ok index requires map",
                        ));
                    }
                    outputs.as_mut().unwrap().push(boolean.clone());
                }
            }
            LoadField(payload) | StoreField(payload) => {
                let typ = registry
                    .pointer_element(input(0))?
                    .unwrap_or_else(|| input(0).clone());
                let (module, node) = registry
                    .node(&typ)?
                    .filter(|(_, node)| node.kind == wire::Struct)
                    .ok_or_else(|| {
                        RuntimeError::new("invalid_operand", path, "field access requires a struct")
                    })?;
                let field = node
                    .fields
                    .iter()
                    .find(|field| field.name == payload.field)
                    .ok_or_else(|| {
                        RuntimeError::new(
                            "invalid_operand",
                            path,
                            "field is not declared by operand type",
                        )
                    })?;
                let field_type = registry.resolve(module, &field.r#type)?;
                if matches!(instruction, LoadField(_)) {
                    outputs = Some(vec![field_type]);
                } else {
                    inputs = Some(vec![input(0).clone(), field_type]);
                }
            }
            CallValue(_) => {
                let (module, node) = registry
                    .node(input(0))?
                    .filter(|(_, node)| node.kind == wire::Function)
                    .ok_or_else(|| {
                        RuntimeError::new("invalid_operand", path, "callee is not a function")
                    })?;
                let signature = node.signature.as_ref().ok_or_else(|| {
                    RuntimeError::new("invalid_operand", path, "callee has no signature")
                })?;
                let mut arguments = vec![input(0).clone()];
                for parameter in signature.params.iter() {
                    arguments.push(registry.resolve(module, &parameter.r#type)?);
                }
                inputs = Some(arguments);
                outputs = Some(
                    signature
                        .results
                        .iter()
                        .map(|typ| registry.resolve(module, typ))
                        .collect::<Result<_, _>>()?,
                );
            }
            WaitableSend | WaitableRecv | WaitableRecvOk | WaitableClose => {
                let (module, node) = registry
                    .node(input(0))?
                    .filter(|(_, node)| node.kind == wire::Waitable)
                    .ok_or_else(|| {
                        RuntimeError::new(
                            "invalid_operand",
                            path,
                            "channel operation requires a channel",
                        )
                    })?;
                let sending = matches!(instruction, WaitableSend | WaitableClose);
                if sending && node.direction == wire::ChannelReceive
                    || !sending && node.direction == wire::ChannelSend
                {
                    return Err(RuntimeError::new(
                        "invalid_operand",
                        path,
                        "channel direction does not permit operation",
                    ));
                }
                let element = registry.resolve(module, &node.elem)?;
                match instruction {
                    WaitableSend => inputs = Some(vec![input(0).clone(), element]),
                    WaitableRecv | WaitableRecvOk => outputs = Some(vec![element]),
                    _ => {}
                }
                if matches!(instruction, WaitableRecvOk) {
                    outputs.get_or_insert_with(Vec::new).push(boolean.clone());
                }
            }
            Reinterpret => {
                let result = match input(0) {
                    TypeIdentity::Primitive(wire::PrimitiveFloat32) => wire::PrimitiveUint32,
                    TypeIdentity::Primitive(wire::PrimitiveFloat64) => wire::PrimitiveUint64,
                    TypeIdentity::Primitive(wire::PrimitiveUint32) => wire::PrimitiveFloat32,
                    TypeIdentity::Primitive(wire::PrimitiveUint64) => wire::PrimitiveFloat64,
                    _ => {
                        return Err(RuntimeError::new(
                            "invalid_operand",
                            path,
                            "invalid reinterpret source",
                        ));
                    }
                };
                outputs = Some(vec![TypeIdentity::Primitive(result)]);
            }
            TimerArm | TimerDisarm | MutexLock | MutexTryLock | MutexUnlock => {
                let mut signal = registry.underlying(input(0))?;
                if matches!(instruction, MutexLock | MutexTryLock | MutexUnlock) {
                    let Some(elem) = registry.pointer_element(&signal)? else {
                        return Err(RuntimeError::new(
                            "invalid_operand",
                            path,
                            "expected mutex address",
                        ));
                    };
                    signal = registry.underlying(&elem)?;
                }
                let valid = if let Some((module, node)) = registry.node(&signal)? {
                    node.kind == wire::Waitable
                        && node.direction == wire::ChannelBoth
                        && registry.resolve(module, &node.elem)? == boolean
                } else {
                    false
                };
                if !valid {
                    return Err(RuntimeError::new(
                        "invalid_operand",
                        path,
                        "expected bidirectional bool signal",
                    ));
                }
                if matches!(instruction, TimerArm)
                    && [1, 2]
                        .iter()
                        .any(|i| input(*i) != &TypeIdentity::Primitive(wire::PrimitiveInt64))
                {
                    return Err(RuntimeError::new(
                        "invalid_operand",
                        path,
                        "timer durations must be Int64",
                    ));
                }
                if matches!(instruction, TimerDisarm | MutexTryLock) {
                    outputs = Some(vec![boolean.clone()]);
                }
            }
            SwitchValue(payload) => {
                inputs = Some(vec![resolve(&payload.r#type)?]);
            }
            StringDecodeRune => {
                if registry.underlying(input(0))? != TypeIdentity::Primitive(wire::PrimitiveString)
                {
                    return Err(RuntimeError::new(
                        "invalid_operand",
                        path,
                        "rune operation requires a string",
                    ));
                }
                integer_inputs.push(1);
                outputs = Some(vec![
                    TypeIdentity::Primitive(wire::PrimitiveInt32),
                    TypeIdentity::Primitive(wire::PrimitiveInt),
                ]);
            }
            Delete => {
                let (module, node) = registry
                    .node(input(0))?
                    .filter(|(_, node)| node.kind == wire::Map)
                    .ok_or_else(|| {
                        RuntimeError::new("invalid_operand", path, "delete requires a map")
                    })?;
                inputs = Some(vec![input(0).clone(), registry.resolve(module, &node.key)?]);
            }
            Clear => {
                if !matches!(registry.underlying(input(0))?, TypeIdentity::Slice(_))
                    && !registry
                        .node(input(0))?
                        .is_some_and(|(_, node)| matches!(node.kind, wire::Map | wire::Slice))
                {
                    return Err(RuntimeError::new(
                        "invalid_operand",
                        path,
                        "clear requires a map or slice",
                    ));
                }
            }
            JumpIf(_) => {
                if registry.underlying(input(0))? != boolean {
                    return Err(RuntimeError::new(
                        "invalid_operand",
                        path,
                        format!("branch condition is not boolean at {pc}"),
                    ));
                }
            }
            Unary(payload) => {
                outputs = Some(vec![scalar_result_type(
                    registry,
                    &payload.operator,
                    &[input(0)],
                    path,
                )?])
            }
            Binary(payload) => {
                outputs = Some(vec![scalar_result_type(
                    registry,
                    &payload.operator,
                    &[input(0), input(1)],
                    path,
                )?])
            }
            MinMax(payload) => {
                let typ = resolve(&payload.r#type)?;
                let count = usize::try_from(payload.arg_count).map_err(|_| {
                    RuntimeError::new(
                        "invalid_operand",
                        path,
                        "min/max argument count is out of range",
                    )
                })?;
                if count == 0
                    || count != operands.inputs.len()
                    || operands.outputs.len() != 1
                    || !matches!(payload.operator.as_str(), "min" | "max")
                {
                    return Err(RuntimeError::new(
                        "invalid_operand",
                        path,
                        "invalid min/max operands",
                    ));
                }
                for index in 0..count {
                    if !registry.identical(input(index), &typ)? {
                        return Err(RuntimeError::new(
                            "invalid_operand",
                            path,
                            "min/max input type mismatch",
                        ));
                    }
                }
                let output = operands.outputs[0];
                let output_type = if output & LOCAL_OUTPUT != 0 {
                    &function.local_types[(output & !LOCAL_OUTPUT) as usize]
                } else {
                    &function.slot_types[output as usize]
                };
                if !registry.identical(output_type, &typ)? {
                    return Err(RuntimeError::new(
                        "invalid_operand",
                        path,
                        "min/max output type mismatch",
                    ));
                }
                inputs = Some(vec![typ.clone(); count]);
                outputs = Some(vec![typ]);
            }
            GetPath(payload) => {
                let mut typ = resolve(&payload.r#type)?;
                inputs = Some(vec![typ.clone()]);
                for &index in payload.fields.iter() {
                    if let Some(element) = registry.pointer_element(&typ)? {
                        typ = element;
                    }
                    let (module, node) = registry.node(&typ)?.unwrap();
                    typ = registry.resolve(module, &node.fields[index as usize].r#type)?;
                }
                outputs = Some(vec![typ]);
            }
            CallDirect(call) | TailCallDirect(call) => {
                let module = if call.module_path.is_empty() {
                    &*function.module
                } else {
                    &call.module_path
                };
                let signature = signatures
                    .get(&(module, call.function.as_str()))
                    .ok_or_else(|| {
                        RuntimeError::new("invalid_call", path, "call target does not exist")
                    })?;
                inputs = Some(
                    signature
                        .params
                        .iter()
                        .map(|param| registry.resolve(module, &param.r#type))
                        .collect::<Result<_, _>>()?,
                );
                if matches!(instruction, CallDirect(_)) {
                    outputs = Some(
                        signature
                            .results
                            .iter()
                            .map(|typ| registry.resolve(module, typ))
                            .collect::<Result<_, _>>()?,
                    );
                }
            }
            _ => {}
        }
        for index in integer_inputs {
            if !matches!(registry.underlying(input(index))?, TypeIdentity::Primitive(kind) if (wire::PrimitiveInt..=wire::PrimitiveUintptr).contains(&kind))
            {
                return Err(RuntimeError::new(
                    "invalid_operand",
                    path,
                    format!("input {index}: index or size is not an integer at {pc}"),
                ));
            }
        }
        if let Some(expected) = inputs {
            if expected.len() != operands.inputs.len() {
                return Err(RuntimeError::new(
                    "invalid_operand",
                    path,
                    format!("input signature mismatch at {pc}"),
                ));
            }
            for (index, target) in expected.iter().enumerate() {
                let source = input(index);
                if !assignable(registry, source, target)? {
                    return Err(RuntimeError::new(
                        "invalid_operand",
                        path,
                        format!("input {index} type mismatch at {pc}: {source:?} -> {target:?}"),
                    ));
                }
            }
        }
        if let Some(expected) = outputs {
            if expected.len() != operands.outputs.len() {
                return Err(RuntimeError::new(
                    "invalid_operand",
                    path,
                    format!("output signature mismatch at {pc}"),
                ));
            }
            for (index, typ) in expected.iter().enumerate() {
                let output = operands.outputs[index];
                let actual = if output & LOCAL_OUTPUT != 0 {
                    &function.local_types[(output & !LOCAL_OUTPUT) as usize]
                } else {
                    &function.slot_types[output as usize]
                };
                if !registry.identical(typ, actual)? {
                    return Err(RuntimeError::new(
                        "invalid_operand",
                        path,
                        format!("output {index} type mismatch at {pc}"),
                    ));
                }
            }
        }
    }
    Ok(())
}

fn assignable(
    registry: &crate::types::TypeRegistry,
    source: &TypeIdentity,
    target: &TypeIdentity,
) -> Result<bool, RuntimeError> {
    Ok(registry.identical(source, target)?
        || *source == TypeIdentity::Void && registry.nil_assignable(target)?
        || registry.is_interface(target)? && registry.implements(source, target)?
        || registry.channel_assignable(source, target)?
        || (!matches!(source, TypeIdentity::Named(_)) || !matches!(target, TypeIdentity::Named(_)))
            && registry.identical(&registry.underlying(source)?, &registry.underlying(target)?)?)
}

fn scalar_result_type(
    registry: &crate::types::TypeRegistry,
    operator: &str,
    operands: &[&TypeIdentity],
    path: &str,
) -> Result<TypeIdentity, RuntimeError> {
    let left = operands[0];
    let primitive = match registry.underlying(left)? {
        TypeIdentity::Primitive(value) => value,
        _ => wire::PrimitiveInvalid,
    };
    let number = (wire::PrimitiveInt..=wire::PrimitiveComplex128).contains(&primitive);
    let integer = (wire::PrimitiveInt..=wire::PrimitiveUintptr).contains(&primitive);
    let boolean = TypeIdentity::Primitive(wire::PrimitiveBool);
    let mut result = left.clone();
    let valid = if operands.len() == 1 {
        match operator {
            "+" | "-" => number,
            "^" => integer,
            "!" => {
                result = boolean;
                primitive == wire::PrimitiveBool
            }
            "real" | "imag" => {
                result = TypeIdentity::Primitive(if primitive == wire::PrimitiveComplex64 {
                    wire::PrimitiveFloat32
                } else {
                    wire::PrimitiveFloat64
                });
                matches!(
                    primitive,
                    wire::PrimitiveComplex64 | wire::PrimitiveComplex128
                )
            }
            _ => false,
        }
    } else {
        let right = operands[1];
        let right_primitive = match registry.underlying(right)? {
            TypeIdentity::Primitive(value) => value,
            _ => wire::PrimitiveInvalid,
        };
        let matching = registry.identical(left, right)?;
        match operator {
            "==" | "!=" => {
                result = boolean;
                *left == TypeIdentity::Void && registry.nil_assignable(right)?
                    || *right == TypeIdentity::Void && registry.nil_assignable(left)?
                    || matching && registry.nil_assignable(left)?
                    || registry.comparable(left)?
                        && registry.comparable(right)?
                        && (assignable(registry, left, right)?
                            || assignable(registry, right, left)?)
            }
            "<" | "<=" | ">" | ">=" => {
                result = boolean;
                matching
                    && ((wire::PrimitiveInt..=wire::PrimitiveFloat64).contains(&primitive)
                        || primitive == wire::PrimitiveString)
            }
            "<<" | ">>" => {
                integer && (wire::PrimitiveInt..=wire::PrimitiveUintptr).contains(&right_primitive)
            }
            "&&" | "||" => matching && primitive == wire::PrimitiveBool,
            "complex" => {
                result = TypeIdentity::Primitive(if primitive == wire::PrimitiveFloat32 {
                    wire::PrimitiveComplex64
                } else {
                    wire::PrimitiveComplex128
                });
                matching && matches!(primitive, wire::PrimitiveFloat32 | wire::PrimitiveFloat64)
            }
            "+" => matching && (number || primitive == wire::PrimitiveString),
            "-" | "*" | "/" => matching && number,
            "%" | "&" | "|" | "^" | "&^" => matching && integer,
            _ => false,
        }
    };
    if !valid {
        return Err(RuntimeError::new(
            "invalid_operand",
            path,
            format!("operator {operator} has incompatible operand types"),
        ));
    }
    Ok(result)
}

pub(super) fn verify(function: &PreparedFunction, path: &str) -> Result<(), RuntimeError> {
    let operands = &function.operands;
    for (pc, instruction) in function.code.iter().enumerate() {
        // Extension arity is checked against the package table during decode.
        if matches!(instruction, Instruction::Extension(_)) {
            continue;
        }
        let (inputs, outputs) = instruction_arity(instruction, path)?;
        if operands.at(pc).inputs.len() != inputs || operands.at(pc).outputs.len() != outputs {
            return Err(RuntimeError::new(
                "invalid_operand",
                path,
                format!("operand arity mismatch at {pc}"),
            ));
        }
    }
    if function.code.is_empty() {
        return Ok(());
    }
    let words = function.slot_types.len().div_ceil(64);
    if words.saturating_mul(function.code.len()) > 4 << 20 {
        return Err(RuntimeError::new(
            "load_limit",
            path,
            "slot initialization analysis exceeds limit",
        ));
    }
    let mut states = vec![None; function.code.len()];
    let mut leaders = vec![false; function.code.len()];
    for instruction in function.code.iter() {
        let mut mark = |target: u32| {
            if let Some(leader) = leaders.get_mut(target as usize) {
                *leader = true;
            }
        };
        match instruction {
            Instruction::Jump(jump) | Instruction::JumpIf(jump) => mark(jump.target),
            Instruction::TypeDispatch(dispatch) => {
                mark(dispatch.default);
                for case in dispatch.cases.iter() {
                    mark(case.target);
                }
            }
            Instruction::SwitchValue(dispatch) => {
                mark(dispatch.default);
                for case in dispatch.cases.iter() {
                    mark(case.target);
                }
            }
            _ => {}
        }
    }
    states[0] = Some(vec![0u64; words]);
    let mut queued = vec![false; function.code.len()];
    queued[0] = true;
    let mut queue = vec![0];
    let mut state = vec![0; words];
    let mut successors = Vec::new();
    while let Some(mut pc) = queue.pop() {
        queued[pc] = false;
        state.copy_from_slice(states[pc].as_ref().unwrap());
        // Retain states at control-flow entries, and reuse one scratch bitset
        // while validating each uninterrupted linear path.
        loop {
            let data = operands.at(pc);
            for &slot in data.release_before.iter() {
                state[slot as usize / 64] &= !(1 << (slot % 64));
            }
            for input in data.inputs.iter().filter(|input| input.kind == 0) {
                let slot = input.index as usize;
                if state[slot / 64] & (1 << (slot % 64)) == 0 {
                    return Err(RuntimeError::new(
                        "invalid_operand",
                        path,
                        format!("slot {slot} may be uninitialized at {pc}"),
                    ));
                }
            }
            for &output in data.outputs.iter() {
                if output & LOCAL_OUTPUT != 0 {
                    continue;
                }
                state[output as usize / 64] |= 1 << (output % 64);
            }
            for &slot in data.release.iter() {
                state[slot as usize / 64] &= !(1 << (slot % 64));
            }
            if matches!(
                function.code[pc],
                Instruction::Jump(_)
                    | Instruction::JumpIf(_)
                    | Instruction::TypeDispatch(_)
                    | Instruction::Return(_)
                    | Instruction::Panic
                    | Instruction::TailCallDirect(_)
            ) || pc + 1 == function.code.len()
                || leaders[pc + 1]
            {
                break;
            }
            pc += 1;
        }
        successors.clear();
        match &function.code[pc] {
            Instruction::Jump(jump) => successors.push(jump.target as usize),
            Instruction::JumpIf(jump) => {
                successors.push(jump.target as usize);
                successors.push(pc + 1);
            }
            Instruction::SwitchValue(dispatch) => {
                successors.push(dispatch.default as usize);
                successors.extend(dispatch.cases.iter().map(|case| case.target as usize));
            }
            Instruction::TypeDispatch(dispatch) => {
                successors.push(dispatch.default as usize);
                successors.extend(dispatch.cases.iter().map(|case| case.target as usize));
            }
            Instruction::Return(_) | Instruction::Panic | Instruction::TailCallDirect(_) => {}
            _ => successors.push(pc + 1),
        }
        for &target in &successors {
            if target == function.code.len() {
                continue;
            }
            let mut changed = false;
            match &mut states[target] {
                None => {
                    states[target] = Some(state.clone());
                    changed = true;
                }
                Some(previous) => {
                    for (previous, &next) in previous.iter_mut().zip(&state) {
                        let shared = *previous & next;
                        changed |= shared != *previous;
                        *previous = shared;
                    }
                }
            }
            if changed && !queued[target] {
                queued[target] = true;
                queue.push(target);
            }
        }
    }
    Ok(())
}
