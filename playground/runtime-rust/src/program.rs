//! Immutable execution plans shared by instances. Preparation validates
//! control flow and operands, then releases redundant decoded bodies.

use crate::{
    contract_generated as wire,
    error::RuntimeError,
    heap::Handle,
    loader::{DecodedImage, LoadLimits},
};
use std::collections::{BTreeMap, HashMap};
use std::sync::Arc;

#[derive(Debug)]
pub(crate) struct Revision {
    pub generation: u64,
    pub available_queries: Vec<bool>,
    pub handlers: Vec<Option<crate::instructions::Handler>>,
    pub program: Arc<Program>,
    pub globals: Arc<BTreeMap<(String, String), Handle>>,
}

impl Revision {
    pub(crate) fn new(
        generation: u64,
        program: Arc<Program>,
        allowed: Option<&[String]>,
        instructions: &crate::InstructionSet,
        globals: Arc<BTreeMap<(String, String), Handle>>,
    ) -> Self {
        let handlers = program
            .instructions
            .iter()
            .map(|plan| {
                let key = &plan.contract.key;
                instructions.get(key).filter(|_| {
                    program
                        .decoded
                        .supported_extensions
                        .as_deref()
                        .is_none_or(|names| names.contains(key))
                        && allowed.is_none_or(|names| names.contains(key))
                })
            })
            .collect();
        let available_queries = program
            .operation_sets
            .iter()
            .map(|set| {
                set.iter().all(|op| {
                    (instructions.get(op).is_some()
                        || program
                            .implemented_operations
                            .iter()
                            .any(|name| *name == op))
                        && program
                            .decoded
                            .supported_extensions
                            .as_deref()
                            .is_none_or(|names| names.contains(op))
                        && allowed.is_none_or(|names| names.contains(op))
                })
            })
            .collect();
        Self {
            generation,
            program,
            available_queries,
            handlers,
            globals,
        }
    }
    pub(crate) fn function_by_index(
        &self,
        index: usize,
    ) -> Result<Arc<PreparedFunction>, RuntimeError> {
        self.program.function_by_index(index)
    }
}

mod assembly;
mod value_switch;
use value_switch::PreparedValueSwitch;
mod constant;
#[cfg(test)]
mod operation_tests;
pub(crate) use constant::PreparedConstant;
mod construct;
pub(crate) use construct::StructLayout;
mod globals;
mod slots;
use slots::PreparedOperands;

#[derive(Clone)]
pub(crate) struct PreparedField {
    pub index: usize,
    pub indirect: bool,
}

#[derive(Clone)]
pub(crate) struct PreparedFieldPath {
    pub steps: Vec<PreparedField>,
    pub direct: Option<Vec<usize>>,
}

pub(crate) use wire::Instruction;

pub(crate) const LOCAL_OUTPUT: u32 = 1 << 31;

// Only operations still dispatched through their wire descriptor retain one
// after preparation. Typed operators, locals, branches and intrinsics execute
// exclusively from PreparedInstruction. PCs remain stable for symbols/retry.
#[derive(Clone, Default)]
pub(crate) struct PreparedCode {
    indices: Vec<u32>,
    descriptors: Vec<Instruction>,
}

impl PreparedCode {
    fn push(&mut self, instruction: Instruction) {
        self.indices.push(self.descriptors.len() as u32);
        self.descriptors.push(instruction);
    }

    pub(crate) fn len(&self) -> usize {
        self.indices.len()
    }
    pub(crate) fn is_empty(&self) -> bool {
        self.indices.is_empty()
    }

    pub(crate) fn descriptor(&self, pc: usize) -> Option<&Instruction> {
        self.descriptors.get(self.indices[pc] as usize)
    }

    // Used only by loader validation, before compacting prepared operations.
    fn iter(&self) -> impl Iterator<Item = &Instruction> {
        self.descriptors.iter()
    }

    fn compact(&mut self, execution: &[PreparedInstruction]) {
        let previous = std::mem::take(&mut self.descriptors);
        self.descriptors = Vec::with_capacity(
            execution
                .iter()
                .filter(|instruction| {
                    matches!(
                        instruction,
                        PreparedInstruction::Operand | PreparedInstruction::Construct(_)
                    )
                })
                .count(),
        );
        for (pc, instruction) in previous.into_iter().enumerate() {
            self.indices[pc] = if matches!(
                execution[pc],
                PreparedInstruction::Operand | PreparedInstruction::Construct(_)
            ) {
                let index = self.descriptors.len() as u32;
                self.descriptors.push(instruction);
                index
            } else {
                u32::MAX
            };
        }
    }
}

impl std::ops::Index<usize> for PreparedCode {
    type Output = Instruction;
    fn index(&self, pc: usize) -> &Instruction {
        self.descriptor(pc)
            .expect("operation requires a wire descriptor")
    }
}

#[derive(Clone)]
pub(crate) struct PreparedFunction {
    pub stable_globals: Option<Arc<[bool]>>,
    pub index: usize,
    pub module: Arc<str>,
    pub name: Arc<str>,
    pub local_types: Vec<crate::types::TypeIdentity>,
    pub addressable_locals: Vec<bool>,
    pub result_types: Vec<crate::types::TypeIdentity>,
    pub result_locals: Vec<usize>,
    pub execution: Vec<PreparedInstruction>,
    pub scalar_operations: Vec<Option<PreparedScalarOperation>>,
    pub memory_operations: Vec<Option<PreparedMemoryOperation>>,
    pub effects: Vec<u16>,
    pub costs: Vec<u32>,
    pub conversions: Vec<Option<(u8, u8)>>,
    pub blocks: Vec<wire::BasicBlock>,
    pub block_at_pc: Vec<u32>,
    pub operand_types: Vec<Option<crate::types::TypeIdentity>>,
    pub type_dispatches: Vec<PreparedTypeDispatch>,
    pub value_switches: Vec<PreparedValueSwitch>,
    pub aggregates: Vec<StructLayout>,
    pub field_paths: Vec<PreparedFieldPath>,
    pub globals: Vec<String>,
    pub targets: Vec<Option<usize>>,
    pub locations: Vec<Vec<wire::Location>>,
    pub inline_sites: Vec<wire::InlineSite>,
    pub inline_at_pc: HashMap<usize, usize>,
    pub declaration: wire::Function,
    pub code: PreparedCode,
    pub opcodes: Vec<&'static str>,
    pub locals: HashMap<String, usize>,
    pub upvalues: HashMap<String, usize>,
    pub slot_types: Vec<crate::types::TypeIdentity>,
    pub operands: PreparedOperands,
    /// Map iterator storage is indexed by the prepared local used by the
    /// instruction. The instruction payload keeps the source name for
    /// diagnostics, but execution never hashes that name on each iteration.
    pub map_iterator_indices: Vec<Option<usize>>,
    pub map_iterator_count: usize,
    // Only direct locals and non-scalar constants may need owner-side loading.
    pub lazy_slot_inputs: Vec<bool>,
    /// Interned precise guest roots at each instruction boundary. Bits address
    /// frame locals, prepared temporary slots, and captured upvalue cells in
    /// that order. The frame owner also visits captured cells directly.
    pub reference_maps: Arc<Vec<Vec<u64>>>,
    pub reference_at_pc: Arc<Vec<u32>>,
}

#[derive(Clone, Copy, Debug)]
pub(crate) enum PreparedInstruction {
    GetPath(usize),
    Construct(usize),
    TypeDispatch(usize),
    Intrinsic(wire::Intrinsic),
    Compute {
        intrinsic: wire::Intrinsic,
        implementation: Option<crate::instance::ComputeImplementation>,
    },
    HasOps(usize),
    Extension(usize),
    Unary(crate::operators::PreparedOperator),
    Binary(crate::operators::PreparedOperator),
    MinMax {
        kind: crate::operators::MinMaxKind,
        choose_min: bool,
        arg_count: usize,
    },
    ValueSwitch(usize),
    Local {
        index: usize,
        // A single temporary released on every successor can be transferred
        // after the private store's checks. u32::MAX means borrow/copy.
        move_source: u32,
        store: bool,
        rebind: bool,
    },
    Upvalue {
        index: usize,
        store: bool,
    },
    Global {
        index: usize,
        store: bool,
    },
    Jump {
        target: usize,
        conditional: bool,
        negate: bool,
    },
    Operand,
}

#[derive(Clone, Copy, Debug)]
pub(crate) struct PreparedWord {
    pub local: bool,
    pub index: usize,
    pub offset: usize,
}

#[derive(Clone, Copy, Debug)]
pub(crate) enum PreparedWordInput {
    Constant(u64),
    Bank(PreparedWord),
}

#[derive(Clone, Copy, Debug)]
pub(crate) enum ScalarOperation {
    Query(usize),
    Copy,
    Unary(crate::operators::PreparedOperator),
    Binary(crate::operators::PreparedOperator),
    Convert(u8, u8),
    Jump(usize),
    Branch { target: usize, negate: bool },
}

#[derive(Clone, Copy, Debug)]
pub(crate) struct PreparedScalarOperation {
    pub operation: ScalarOperation,
    pub left: PreparedWordInput,
    pub right: PreparedWordInput,
    pub output: Option<PreparedWord>,
    pub cost: u32,
    pub branch: Option<(usize, bool, u32)>,
}

#[derive(Clone, Copy)]
pub(crate) enum MemoryAccess {
    Constant(usize),
    Field(u32),
    Array { length: usize, stride: u32 },
    Slice { stride: u32 },
    Length { offset: u32 },
    Indirect { store: bool },
}

#[derive(Clone, Copy)]
pub(crate) struct PreparedMemoryOperation {
    pub access: MemoryAccess,
    pub primitive: u8,
}

#[derive(Clone)]
pub(crate) struct PreparedTypeDispatch {
    pub subject: usize,
    pub fallback: usize,
    pub fallback_local: Option<usize>,
    pub cases: Vec<PreparedTypeCase>,
    pub concrete: HashMap<Option<crate::types::TypeIdentity>, usize>,
    pub concrete_end: usize,
}

pub(crate) fn concrete_dispatch_identity(
    types: &crate::types::TypeRegistry,
    typ: &crate::types::TypeIdentity,
) -> Result<bool, RuntimeError> {
    use crate::types::TypeIdentity;
    let (leaf, pointer) = match typ {
        TypeIdentity::Pointer(element) => (element.as_ref(), true),
        _ => (typ, false),
    };
    Ok(match leaf {
        TypeIdentity::Primitive(primitive) => {
            (wire::PrimitiveBool..=wire::PrimitiveComplex128).contains(primitive)
        }
        TypeIdentity::Named(_) => {
            pointer
                || (types.underlying(leaf)? != TypeIdentity::Any
                    && types.underlying(leaf)? != TypeIdentity::Primitive(wire::PrimitiveError)
                    && !types.node(leaf)?.is_some_and(|(_, node)| {
                        matches!(node.kind, wire::Interface | wire::Function)
                    }))
        }
        _ => false,
    })
}

#[derive(Clone)]
pub(crate) struct PreparedTypeCase {
    pub typ: Option<crate::types::TypeIdentity>,
    pub target: usize,
    pub binding: Option<usize>,
    pub original: bool,
}

fn prepare_reference_plan(function: &PreparedFunction) -> (Vec<Vec<u64>>, Vec<u32>) {
    let local_count = function.local_types.len();
    let slot_count = function.slot_types.len();
    let upvalue_count = function.upvalues.len();
    let upvalue_base = local_count + slot_count;
    let storage_count = upvalue_base + upvalue_count;
    let words = storage_count.div_ceil(64);
    let count = function.execution.len();
    if count == 0 {
        return (vec![vec![0; words]], vec![0]);
    }
    let mut uses = vec![vec![0_u64; words]; count];
    let mut defs = vec![vec![0_u64; words]; count];
    let mut successors = vec![Vec::<(usize, Option<usize>)>::new(); count];
    let set = |bitmap: &mut [u64], index: usize| {
        if index < storage_count {
            bitmap[index / 64] |= 1_u64 << (index % 64);
        }
    };
    let mut result_roots = vec![0_u64; words];
    for &index in &function.result_locals {
        set(&mut result_roots, index);
    }
    for (pc, execution) in function.execution.iter().enumerate() {
        let use_map = &mut uses[pc];
        let def_map = &mut defs[pc];
        for (word, value) in result_roots.iter().enumerate() {
            use_map[word] |= value;
        }
        for input in function.operands.inputs_at(pc) {
            match input.kind {
                0 => set(use_map, local_count + input.index as usize),
                2 => set(use_map, input.index as usize),
                _ => {}
            }
        }
        for &output in function.operands.outputs_at(pc) {
            if output & LOCAL_OUTPUT != 0 {
                let local = (output & !LOCAL_OUTPUT) as usize;
                // A direct result updates the same private storage as
                // StoreLocal. Keep its existing managed identity until
                // publication, including while a callee is suspended.
                set(use_map, local);
                set(def_map, local);
            } else {
                set(def_map, local_count + output as usize);
            }
        }
        let read_address = |address: &wire::AddressPayload, bitmap: &mut [u64]| {
            match address.kind.as_str() {
                "local" => {
                    if let Some(index) = function.locals.get(&address.local) {
                        set(bitmap, *index);
                    }
                }
                "upvalue" => {
                    if let Some(index) = function.upvalues.get(&address.upvalue) {
                        set(bitmap, upvalue_base + *index);
                    }
                }
                _ => {}
            }
            for segment in address.path.iter() {
                if segment.kind == "index"
                    && let Some(index) = function.locals.get(&segment.local)
                {
                    set(bitmap, *index);
                }
            }
        };
        match execution {
            PreparedInstruction::Local {
                index,
                store,
                rebind,
                ..
            } => {
                if *store {
                    if function.addressable_locals[*index] || !*rebind {
                        set(use_map, *index);
                    }
                    set(def_map, *index);
                } else {
                    set(use_map, *index);
                }
                if pc + 1 < count {
                    successors[pc].push((pc + 1, None));
                }
            }
            PreparedInstruction::Upvalue { index, .. } => {
                // Upvalue cells retain identity across stores and unwind; a
                // store therefore reads the cell even when its new payload is
                // scalar. The frame owner also visits these roots directly.
                set(use_map, upvalue_base + *index);
                if pc + 1 < count {
                    successors[pc].push((pc + 1, None));
                }
            }
            PreparedInstruction::TypeDispatch(index) => {
                let dispatch = &function.type_dispatches[*index];
                set(use_map, dispatch.subject);
                let kill = dispatch.fallback_local.filter(|local| {
                    if function.addressable_locals[*local] {
                        set(use_map, *local);
                        false
                    } else {
                        true
                    }
                });
                successors[pc].push((dispatch.fallback, kill));
                for case in &dispatch.cases {
                    let kill = case.binding.filter(|binding| {
                        if function.addressable_locals[*binding] {
                            set(use_map, *binding);
                            false
                        } else {
                            true
                        }
                    });
                    successors[pc].push((case.target, kill));
                }
            }
            PreparedInstruction::ValueSwitch(index) => {
                let switch = &function.value_switches[*index];
                successors[pc].extend(switch.targets().map(|target| (target, None)));
            }
            PreparedInstruction::Jump {
                target,
                conditional,
                ..
            } => {
                successors[pc].push((*target, None));
                if *conditional && pc + 1 < count {
                    successors[pc].push((pc + 1, None));
                }
            }
            PreparedInstruction::Operand => {
                // Return, panic, and tail call terminate the current linear
                // frame. All other wire operations resume at the next PC.
                let terminal = matches!(
                    function.code.descriptor(pc),
                    Some(
                        Instruction::Return(_)
                            | Instruction::Panic
                            | Instruction::TailCallDirect(_)
                    )
                );
                if !terminal && pc + 1 < count {
                    successors[pc].push((pc + 1, None));
                }
            }
            PreparedInstruction::Construct(_)
            | PreparedInstruction::GetPath(_)
            | PreparedInstruction::HasOps(_)
            | PreparedInstruction::Extension(_)
            | PreparedInstruction::Compute { .. }
            | PreparedInstruction::Intrinsic(_)
            | PreparedInstruction::Unary(_)
            | PreparedInstruction::Binary(_)
            | PreparedInstruction::MinMax { .. }
            | PreparedInstruction::Global { .. } => {
                if pc + 1 < count {
                    successors[pc].push((pc + 1, None));
                }
            }
        }
        if let Some(descriptor) = function.code.descriptor(pc) {
            match descriptor {
                Instruction::AddressOf(address) => read_address(address, use_map),
                Instruction::MakeClosure(closure) => {
                    for address in closure.captures.iter() {
                        read_address(address, use_map);
                    }
                }
                Instruction::Select(select) => {
                    if let Some(index) = function.locals.get(&select.index) {
                        set(def_map, *index);
                        if function.addressable_locals[*index] {
                            set(use_map, *index);
                        }
                    }
                    for case in select.cases.iter() {
                        if let Some(index) = function.locals.get(&case.channel) {
                            set(use_map, *index);
                        }
                        if !case.send.is_empty() {
                            if let Some(index) = function.locals.get(&case.send) {
                                set(use_map, *index);
                            }
                        } else {
                            for name in [&case.value, &case.ok] {
                                if !name.is_empty()
                                    && let Some(index) = function.locals.get(name)
                                    && function.addressable_locals[*index]
                                {
                                    set(use_map, *index);
                                }
                            }
                        }
                    }
                }
                _ => {}
            }
        }
    }
    let mut incoming = vec![vec![0_u64; words]; count + 1];
    incoming[count].copy_from_slice(&result_roots);
    loop {
        let mut changed = false;
        for pc in (0..count).rev() {
            let mut outgoing = vec![0_u64; words];
            for &(target, kill) in &successors[pc] {
                if target >= count {
                    continue;
                }
                for (word, value) in outgoing.iter_mut().enumerate() {
                    let mut edge = incoming[target][word];
                    if kill.is_some_and(|index| index / 64 == word) {
                        edge &= !(1_u64 << (kill.unwrap() % 64));
                    }
                    *value |= edge;
                }
            }
            for word in 0..words {
                let next = uses[pc][word] | (outgoing[word] & !defs[pc][word]);
                if incoming[pc][word] != next {
                    incoming[pc][word] = next;
                    changed = true;
                }
            }
        }
        if !changed {
            break;
        }
    }
    let mut maps = Vec::<Vec<u64>>::new();
    let mut interned = HashMap::<Vec<u64>, u32>::new();
    let mut at_pc = Vec::with_capacity(count + 1);
    for bitmap in incoming {
        let id = if let Some(id) = interned.get(&bitmap) {
            *id
        } else {
            let id = maps.len() as u32;
            interned.insert(bitmap.clone(), id);
            maps.push(bitmap);
            id
        };
        at_pc.push(id);
    }
    (maps, at_pc)
}

pub struct Program {
    pub(crate) instructions: Vec<crate::instructions::Plan>,
    operation_sets: Vec<Vec<String>>,
    implemented_operations: Vec<&'static str>,
    pub(crate) symbols: Option<wire::ProgramSymbols>,
    pub(crate) decoded: DecodedImage,
    pub(crate) functions: BTreeMap<(String, String), usize>,
    function_lookup: HashMap<String, HashMap<String, usize>>,
    pub(crate) function_table: Vec<Arc<PreparedFunction>>,
    pub(crate) reads_clock: bool,
    pub(crate) constants: BTreeMap<(String, String), usize>,
    pub(crate) constant_data: Vec<PreparedConstant>,
}

impl std::fmt::Debug for Program {
    fn fmt(&self, formatter: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        formatter
            .debug_struct("Program")
            .field("hash", &self.image().hash)
            .finish_non_exhaustive()
    }
}

impl Program {
    pub fn types(&self) -> &crate::types::TypeRegistry {
        self.decoded.types()
    }
    pub fn load(bytes: &[u8], limits: LoadLimits) -> Result<Self, RuntimeError> {
        Self::prepare(DecodedImage::decode(bytes, limits)?)
    }

    pub fn prepare(decoded: DecodedImage) -> Result<Self, RuntimeError> {
        Self::prepare_with_compute(decoded, crate::instance::COMPUTE_IMPLEMENTATIONS)
    }

    pub(crate) fn prepare_with_compute(
        decoded: DecodedImage,
        implementations: &[(
            &'static str,
            wire::Intrinsic,
            crate::instance::ComputeImplementation,
        )],
    ) -> Result<Self, RuntimeError> {
        let instructions = crate::instructions::prepare(&decoded)?;
        let mut operation_sets = Vec::new();
        let (mut set_count, mut member_count) = (0usize, 0usize);
        let mut query_ids = HashMap::<Vec<String>, usize>::new();
        let mut functions = BTreeMap::new();
        let mut prepared_constants = BTreeMap::new();
        let mut constant_data = Vec::new();
        let mut constant_types = Vec::new();
        let signatures: BTreeMap<(&str, &str), &wire::FunctionSignature> = decoded
            .artifacts()
            .iter()
            .flat_map(|(module, artifact)| {
                artifact.functions.iter().map(move |function| {
                    ((module.as_str(), function.id.as_str()), &function.signature)
                })
            })
            .collect();
        for (module, artifact) in decoded.artifacts() {
            unique_ids(artifact.constants.iter().map(|value| &value.id), module)?;
            let globals = unique_ids(artifact.globals.iter().map(|value| &value.id), module)?;
            unique_ids(artifact.functions.iter().map(|value| &value.id), module)?;
            unique_ids(artifact.exports.iter().map(|value| &value.name), module)?;
            for constant in artifact.constants.iter() {
                prepared_constants
                    .insert((module.clone(), constant.id.clone()), constant_data.len());
                constant_data.push(PreparedConstant::decode(decoded.types(), module, constant)?);
                constant_types.push(decoded.types().resolve(module, &constant.r#type)?);
            }
            for declaration in artifact.functions.iter() {
                let path = format!("{module}/{}", declaration.id);
                let code = declaration
                    .code
                    .as_ref()
                    .ok_or_else(|| RuntimeError::new("invalid_code", &path, "missing microcode"))?;
                if code
                    .descriptors
                    .extension
                    .iter()
                    .any(|e| e.index as usize >= artifact.instructions.len())
                {
                    return Err(crate::instructions::invalid(&path));
                }
                set_count += code.descriptors.opset.len();
                member_count += declaration.required_ops.len();
                for set in code.descriptors.opset.iter() {
                    member_count += set.ops.len();
                    if set
                        .ops
                        .iter()
                        .any(|op| !crate::instructions::known(artifact, op))
                        || set.ops.windows(2).any(|p| p[0] >= p[1])
                    {
                        return Err(RuntimeError::new(
                            "invalid_code",
                            &path,
                            "invalid operation set",
                        ));
                    }
                }
                if set_count > wire::MAX_OPERATION_SETS
                    || member_count > wire::MAX_OPERATION_MEMBERS
                {
                    return Err(RuntimeError::new(
                        "load_limit",
                        &path,
                        "operation set limit exceeded",
                    ));
                }
                let locals = unique_ids(declaration.locals.iter().map(|value| &value.id), &path)?;
                let upvalues =
                    unique_ids(declaration.upvalues.iter().map(|value| &value.id), &path)?;
                for local in declaration.locals.iter() {
                    decoded.types().resolve(module, &local.r#type)?;
                }
                for upvalue in declaration.upvalues.iter() {
                    decoded.types().resolve(module, &upvalue.r#type)?;
                }
                if declaration.signature.params.len() > locals.len() {
                    return Err(RuntimeError::new(
                        "invalid_function",
                        &path,
                        "missing parameter locals",
                    ));
                }
                let mut function = PreparedFunction {
                    addressable_locals: vec![false; declaration.locals.len()],
                    targets: Vec::new(),
                    execution: Vec::new(),
                    scalar_operations: Vec::new(),
                    stable_globals: None,
                    memory_operations: Vec::new(),
                    effects: Vec::new(),
                    costs: Vec::new(),
                    conversions: vec![None; code.instructions.len()],
                    blocks: code.blocks.iter().cloned().collect(),
                    block_at_pc: Vec::new(),
                    operand_types: Vec::new(),
                    type_dispatches: Vec::new(),
                    value_switches: Vec::new(),
                    aggregates: Vec::new(),
                    field_paths: Vec::new(),
                    globals: artifact
                        .globals
                        .iter()
                        .map(|global| global.id.clone())
                        .collect(),
                    index: functions.len(),
                    module: module.as_str().into(),
                    name: declaration.id.as_str().into(),
                    local_types: declaration
                        .locals
                        .iter()
                        .map(|local| decoded.types().resolve(module, &local.r#type))
                        .collect::<Result<_, _>>()?,
                    result_locals: Vec::new(),
                    result_types: declaration
                        .signature
                        .results
                        .iter()
                        .map(|typ| decoded.types().resolve(module, typ))
                        .collect::<Result<_, _>>()?,
                    locations: Vec::new(),
                    inline_sites: Vec::new(),
                    inline_at_pc: HashMap::new(),
                    declaration: declaration.clone(),
                    code: PreparedCode::default(),
                    opcodes: Vec::new(),
                    locals,
                    upvalues,
                    slot_types: code
                        .types
                        .iter()
                        .map(|typ| decoded.types().resolve(module, typ))
                        .collect::<Result<Vec<_>, _>>()?,
                    operands: PreparedOperands::default(),
                    map_iterator_indices: Vec::new(),
                    map_iterator_count: 0,
                    lazy_slot_inputs: Vec::new(),
                    reference_maps: Arc::default(),
                    reference_at_pc: Arc::default(),
                };
                if !declaration.result_locals.is_empty() {
                    let results = unique_ids(declaration.result_locals.iter(), &path)?;
                    if results.len() != declaration.signature.results.len()
                        || results.keys().any(|id| !function.locals.contains_key(id))
                    {
                        return Err(RuntimeError::new(
                            "invalid_result_local",
                            &path,
                            "result locals do not match signature or local slots",
                        ));
                    }
                    function.result_locals = declaration
                        .result_locals
                        .iter()
                        .map(|id| function.locals[id])
                        .collect();
                }
                let operations = {
                    code.instructions
                        .iter()
                        .map(|instruction| {
                            code.descriptors
                                .instruction(instruction.op, instruction.descriptor)
                                .ok_or_else(|| {
                                    RuntimeError::new(
                                        "invalid_descriptor",
                                        &path,
                                        "unknown operation or descriptor",
                                    )
                                })
                        })
                        .collect::<Result<Vec<_>, _>>()?
                };
                for (position, raw) in operations.iter().enumerate() {
                    let instruction = raw.clone();
                    {
                        let record = &code.instructions[position];
                        let mut operands = code
                            .operands
                            .get(record.operands as usize)
                            .ok_or_else(|| {
                                RuntimeError::new(
                                    "invalid_operand",
                                    &path,
                                    "operand descriptor out of range",
                                )
                            })?
                            .clone();
                        if let Instruction::Extension(e) = &instruction {
                            let c = &artifact.instructions[e.index as usize];
                            if record.mode != 0
                                || record.cost != c.cost
                                || c.inputs.len() != operands.inputs.len()
                                || c.outputs.len() != operands.outputs.len()
                            {
                                return Err(crate::instructions::invalid(&path));
                            }
                        }
                        for input in operands.inputs.iter_mut() {
                            match input.kind {
                                0 if (input.index as usize) < function.slot_types.len() => {}
                                2 if (input.index as usize) < function.local_types.len() => {}
                                1 => {
                                    let constant = artifact
                                        .constants
                                        .get(input.index as usize)
                                        .ok_or_else(|| {
                                            RuntimeError::new(
                                                "invalid_operand",
                                                &path,
                                                "constant index out of range",
                                            )
                                        })?;
                                    if constant.untyped {
                                        return Err(RuntimeError::new(
                                            "invalid_operand",
                                            &path,
                                            "untyped constant is not an execution operand",
                                        ));
                                    }
                                    input.index = u32::try_from(
                                        prepared_constants[&(module.clone(), constant.id.clone())],
                                    )
                                    .map_err(|_| {
                                        RuntimeError::new(
                                            "load_limit",
                                            &path,
                                            "constant index exceeds u32",
                                        )
                                    })?;
                                }
                                _ => {
                                    return Err(RuntimeError::new(
                                        "invalid_operand",
                                        &path,
                                        "input slot or kind out of range",
                                    ));
                                }
                            }
                        }
                        if matches!(
                            instruction,
                            Instruction::DeferGroup
                                | Instruction::DeferPush
                                | Instruction::DeferPushTo
                        ) {
                            let input_type = |position: usize| {
                                let input = &operands.inputs[position];
                                match input.kind {
                                    0 => &function.slot_types[input.index as usize],
                                    1 => &constant_types[input.index as usize],
                                    _ => &function.local_types[input.index as usize],
                                }
                            };
                            let types = decoded.types();
                            if !matches!(instruction, Instruction::DeferPush)
                                && types.pointer_element(input_type(0))?
                                    != Some(crate::types::TypeIdentity::Primitive(
                                        wire::PrimitiveInt,
                                    ))
                            {
                                return Err(RuntimeError::new(
                                    "invalid_operand",
                                    &path,
                                    "defer group requires a pointer to int",
                                ));
                            }
                            if !matches!(instruction, Instruction::DeferGroup) {
                                let callee =
                                    types.underlying(input_type(operands.inputs.len() - 1))?;
                                if !types.node(&callee)?.is_some_and(|(_, node)| {
                                    node.kind == wire::Function
                                        && node.signature.as_ref().is_some_and(|signature| {
                                            signature.params.is_empty()
                                                && signature.results.is_empty()
                                        })
                                }) {
                                    return Err(RuntimeError::new(
                                        "invalid_operand",
                                        &path,
                                        "defer requires a parameterless function with no results",
                                    ));
                                }
                            }
                        }
                        for &output in operands.outputs.iter() {
                            let valid = if output & LOCAL_OUTPUT != 0 {
                                matches!(
                                    instruction,
                                    Instruction::Unary(_)
                                        | Instruction::Binary(_)
                                        | Instruction::Zero(_)
                                        | Instruction::Len
                                        | Instruction::Cap
                                        | Instruction::GetPath(_)
                                        | Instruction::Convert(_)
                                        | Instruction::LoadIndex
                                        | Instruction::StringDecodeRune
                                        | Instruction::CallDirect(_)
                                        | Instruction::MapIterNext(_)
                                        | Instruction::MinMax(_)
                                ) && (operands.outputs.len() == 1
                                    || matches!(
                                        instruction,
                                        Instruction::CallDirect(_)
                                            | Instruction::MapIterNext(_)
                                            | Instruction::StringDecodeRune
                                    ))
                                    && ((output & !LOCAL_OUTPUT) as usize)
                                        < function.local_types.len()
                            } else {
                                (output as usize) < function.slot_types.len()
                            };
                            if !valid {
                                return Err(RuntimeError::new(
                                    "invalid_operand",
                                    &path,
                                    "invalid output destination",
                                ));
                            }
                        }
                        for slot in operands
                            .release
                            .iter()
                            .chain(operands.release_before.iter())
                        {
                            if *slot as usize >= function.slot_types.len() {
                                return Err(RuntimeError::new(
                                    "invalid_operand",
                                    &path,
                                    "output or release slot out of range",
                                ));
                            }
                        }
                        for slots in [
                            &operands.outputs,
                            &operands.release,
                            &operands.release_before,
                        ] {
                            if slots.len() <= 1 {
                                continue;
                            }
                            let mut seen = std::collections::HashSet::with_capacity(slots.len());
                            if slots.iter().any(|slot| !seen.insert(*slot)) {
                                return Err(RuntimeError::new(
                                    "invalid_operand",
                                    &path,
                                    "duplicate output or release slot",
                                ));
                            }
                        }
                        if operands.outputs.iter().any(|output| {
                            operands
                                .inputs
                                .iter()
                                .any(|input| input.kind == 0 && input.index == *output)
                        }) {
                            return Err(RuntimeError::new(
                                "invalid_operand",
                                &path,
                                "output aliases an input slot",
                            ));
                        }
                        function
                            .lazy_slot_inputs
                            .push(operands.inputs.iter().any(|input| {
                                input.kind == 2
                                    || input.kind == 1
                                        && !matches!(
                                            constant_data[input.index as usize],
                                            PreparedConstant::Scalar(_)
                                        )
                            }));
                        function.operands.push(operands);
                    }
                    let valid = match &instruction {
                        Instruction::TypeDispatch(payload) => {
                            function.locals.contains_key(&payload.subject)
                                && (payload.default_local.is_empty()
                                    || function.locals.contains_key(&payload.default_local))
                                && payload.cases.iter().all(|case| {
                                    (case.binding.is_empty()
                                        || function.locals.contains_key(&case.binding))
                                        && (case.r#type.kind != 0
                                            || (case.r#type == wire::TypeRef::default()
                                                && case.original))
                                })
                        }
                        Instruction::Select(payload) => {
                            function.locals.contains_key(&payload.index)
                                && payload.cases.iter().all(|case| {
                                    function.locals.contains_key(&case.channel)
                                        && if case.send.is_empty() {
                                            function.locals.contains_key(&case.value)
                                                && function.locals.contains_key(&case.ok)
                                        } else {
                                            case.value.is_empty()
                                                && case.ok.is_empty()
                                                && function.locals.contains_key(&case.send)
                                        }
                                })
                        }
                        Instruction::LoadLocal(value)
                        | Instruction::StoreLocal(value)
                        | Instruction::MapIterInit(value)
                        | Instruction::MapIterNext(value)
                        | Instruction::MapIterClose(value) => {
                            function.locals.contains_key(&value.local)
                        }
                        Instruction::LoadUpvalue(value) | Instruction::StoreUpvalue(value) => {
                            function.upvalues.contains_key(&value.upvalue)
                        }
                        Instruction::LoadGlobal(value) | Instruction::StoreGlobal(value) => {
                            globals.contains_key(&value.global)
                        }
                        Instruction::Zero(value)
                        | Instruction::Convert(value)
                        | Instruction::TypeAssert(value)
                        | Instruction::TypeAssertOk(value) => {
                            decoded.types().resolve(module, &value.r#type)?;
                            true
                        }
                        Instruction::MakeStruct(value) => {
                            decoded.types().resolve(module, &value.r#type)?;
                            true
                        }
                        Instruction::MakeSequence(value) => {
                            decoded.types().resolve(module, &value.r#type)?;
                            value.element_count >= 0
                        }
                        Instruction::MinMax(value) => {
                            decoded.types().resolve(module, &value.r#type)?;
                            value.arg_count >= 1 && matches!(value.operator.as_str(), "min" | "max")
                        }
                        Instruction::MakeSlice(value) => {
                            decoded.types().resolve(module, &value.r#type)?;
                            true
                        }
                        Instruction::MakeMap(value) => {
                            decoded.types().resolve(module, &value.r#type)?;
                            value.entry_count >= 0 && value.entry_count.checked_mul(2).is_some()
                        }
                        Instruction::Append(value) => {
                            value.count >= 0 && (!value.expand || value.count == 1)
                        }
                        Instruction::AddressOf(value) => valid_address(value, &function, &globals),
                        Instruction::MakeClosure(value) => value
                            .captures
                            .iter()
                            .all(|value| valid_address(value, &function, &globals)),
                        Instruction::CallInterface(value) => {
                            let typ = decoded.types().resolve(module, &value.interface_type)?;
                            value.arg_count >= 0
                                && value.result_count >= 0
                                && decoded.types().is_interface(&typ)?
                                && decoded.types().declared_methods(&typ)?.iter().any(
                                    |(_, method)| {
                                        method.name == value.method
                                            && method.signature.params.len()
                                                == value.arg_count as usize
                                            && method.signature.results.len()
                                                == value.result_count as usize
                                    },
                                )
                        }
                        Instruction::CallImport(value) => value.import_arity().is_some(),
                        _ => true,
                    };
                    if !valid {
                        return Err(RuntimeError::new(
                            "invalid_operand",
                            &path,
                            format!("{:?}", instruction),
                        ));
                    }
                    let addresses: &[wire::AddressPayload] = match &instruction {
                        Instruction::AddressOf(address) => std::slice::from_ref(address),
                        Instruction::MakeClosure(closure) => &closure.captures,
                        _ => &[],
                    };
                    for address in addresses {
                        if address.kind == "local" {
                            function.addressable_locals[function.locals[&address.local]] = true;
                        }
                    }
                    function.code.push(instruction);
                    function.opcodes.push(raw.opcode());
                    function.effects.push(wire::operation_effects(raw.opcode()));
                    function.costs.push(code.instructions[position].cost);
                }
                let mut covered = 0usize;
                function.block_at_pc = vec![0; function.code.len()];
                for (block_index, block) in function.blocks.iter().enumerate() {
                    let first = block.first as usize;
                    let count = block.count as usize;
                    if first != covered
                        || count == 0
                        || first.saturating_add(count) > function.code.len()
                    {
                        return Err(RuntimeError::new(
                            "invalid_code",
                            &path,
                            "invalid basic block range",
                        ));
                    }
                    let cost = function.costs[first..first + count]
                        .iter()
                        .try_fold(0u32, |sum, value| sum.checked_add(*value))
                        .ok_or_else(|| {
                            RuntimeError::new("invalid_code", &path, "basic block cost overflow")
                        })?;
                    if cost != block.cost
                        || block.fallthrough != u32::MAX
                            && block.fallthrough as usize >= function.blocks.len()
                    {
                        return Err(RuntimeError::new(
                            "invalid_code",
                            &path,
                            "invalid basic block metadata",
                        ));
                    }
                    function.block_at_pc[first..first + count].fill(block_index as u32);
                    covered += count;
                }
                if !function.code.is_empty()
                    && (function.blocks.is_empty() || covered != function.code.len())
                {
                    return Err(RuntimeError::new(
                        "invalid_code",
                        &path,
                        "basic blocks do not cover executable code",
                    ));
                }
                verify_control_flow(&function, &path)?;
                for (pc, instruction) in function.code.iter().enumerate() {
                    use Instruction::*;
                    function.execution.push(match instruction {
                        GetPath(payload) => {
                            if payload.fields.is_empty() || payload.fields.len() > 16 {
                                return Err(RuntimeError::new(
                                    "invalid_operand",
                                    &path,
                                    "field path requires 1 to 16 fields",
                                ));
                            }
                            let mut typ = decoded.types().resolve(module, &payload.r#type)?;
                            let mut steps = Vec::with_capacity(payload.fields.len());
                            for &index in payload.fields.iter() {
                                let element = decoded.types().pointer_element(&typ)?;
                                let indirect = element.is_some();
                                if let Some(element) = element {
                                    typ = element;
                                }
                                let (owner, node) = decoded
                                    .types()
                                    .node(&typ)?
                                    .filter(|(_, node)| node.kind == wire::Struct)
                                    .ok_or_else(|| {
                                        RuntimeError::new(
                                            "invalid_operand",
                                            &path,
                                            "field path requires struct",
                                        )
                                    })?;
                                let field = node
                                    .fields
                                    .get(index as usize)
                                    .filter(|field| field.name != "_")
                                    .ok_or_else(|| {
                                        RuntimeError::new(
                                            "invalid_operand",
                                            &path,
                                            "field path index out of range",
                                        )
                                    })?;
                                steps.push(PreparedField {
                                    indirect,
                                    index: index as usize,
                                });
                                typ = decoded.types().resolve(owner, &field.r#type)?;
                            }
                            let index = function.field_paths.len();
                            let direct = steps
                                .iter()
                                .all(|step| !step.indirect)
                                .then(|| steps.iter().map(|step| step.index).collect());
                            function
                                .field_paths
                                .push(PreparedFieldPath { steps, direct });
                            PreparedInstruction::GetPath(index)
                        }
                        MakeStruct(payload) => {
                            let index = function.aggregates.len();
                            function.aggregates.push(StructLayout::prepare(
                                decoded.types(),
                                &decoded.types().resolve(module, &payload.r#type)?,
                                &payload.fields,
                            )?);
                            PreparedInstruction::Construct(index)
                        }
                        MakeSequence(payload) => {
                            construct::validate_aggregate_layout(
                                decoded.types(),
                                &decoded.types().resolve(module, &payload.r#type)?,
                            )?;
                            PreparedInstruction::Operand
                        }
                        TypeDispatch(payload) => {
                            let index = function.type_dispatches.len();
                            let subject = &function.local_types[function.locals[&payload.subject]];
                            let underlying = decoded.types().underlying(subject)?;
                            if underlying != crate::types::TypeIdentity::Any
                                && underlying
                                    != crate::types::TypeIdentity::Primitive(wire::PrimitiveError)
                                && !decoded
                                    .types()
                                    .node(subject)?
                                    .is_some_and(|(_, node)| node.kind == wire::Interface)
                            {
                                return Err(RuntimeError::new(
                                    "invalid_operand",
                                    &path,
                                    "type dispatch subject must be an interface",
                                ));
                            }
                            if let Some(binding) = function.locals.get(&payload.default_local)
                                && !decoded
                                    .types()
                                    .identical(&function.local_types[*binding], subject)?
                            {
                                return Err(RuntimeError::new(
                                    "invalid_operand",
                                    &path,
                                    "type dispatch default binding must match subject type",
                                ));
                            }
                            let mut cases = Vec::with_capacity(payload.cases.len());
                            let mut concrete = HashMap::new();
                            let mut concrete_end = 0;
                            for case in payload.cases.iter() {
                                cases.push(PreparedTypeCase {
                                    typ: if case.r#type.kind == 0 {
                                        None
                                    } else {
                                        Some(decoded.types().resolve(module, &case.r#type)?)
                                    },
                                    target: case.target as usize,
                                    binding: function.locals.get(&case.binding).copied(),
                                    original: case.original,
                                });
                                let entry = cases.last().unwrap();
                                if let Some(binding) = entry.binding {
                                    let expected = if entry.original {
                                        subject
                                    } else {
                                        entry.typ.as_ref().unwrap()
                                    };
                                    if !decoded
                                        .types()
                                        .identical(&function.local_types[binding], expected)?
                                    {
                                        return Err(RuntimeError::new(
                                            "invalid_operand",
                                            &path,
                                            "type dispatch case binding has incompatible type",
                                        ));
                                    }
                                }
                                if concrete_end + 1 == cases.len()
                                    && match &entry.typ {
                                        None => true,
                                        Some(typ) => {
                                            concrete_dispatch_identity(decoded.types(), typ)?
                                        }
                                    }
                                {
                                    concrete.entry(entry.typ.clone()).or_insert(concrete_end);
                                    concrete_end += 1;
                                }
                            }
                            function.type_dispatches.push(PreparedTypeDispatch {
                                subject: function.locals[&payload.subject],
                                fallback: payload.default as usize,
                                fallback_local: function
                                    .locals
                                    .get(&payload.default_local)
                                    .copied(),
                                cases,
                                concrete,
                                concrete_end,
                            });
                            PreparedInstruction::TypeDispatch(index)
                        }
                        instruction if wire::optional_operation(instruction.opcode()).is_some() => {
                            PreparedInstruction::Compute {
                                intrinsic: instruction.primitive().unwrap(),
                                implementation: implementations
                                    .iter()
                                    .find(|(name, _, _)| *name == instruction.opcode())
                                    .map(|(_, _, implementation)| *implementation),
                            }
                        }
                        instruction if instruction.primitive().is_some() => {
                            PreparedInstruction::Intrinsic(instruction.primitive().unwrap())
                        }
                        CallImport(value)
                            if value.route.is_empty() && value.name != "host.call_bytes_v1" =>
                        {
                            PreparedInstruction::Intrinsic(
                                wire::Intrinsic::host_import(&value.name, &value.signature)
                                    .unwrap(),
                            )
                        }
                        Unary(value) => PreparedInstruction::Unary(
                            crate::operators::PreparedOperator::parse(&value.operator)?,
                        ),
                        Binary(value) => PreparedInstruction::Binary(
                            crate::operators::PreparedOperator::parse(&value.operator)?,
                        ),
                        MinMax(value) => {
                            let typ = decoded.types().resolve(module, &value.r#type)?;
                            let kind = crate::operators::min_max_kind(&typ, decoded.types())?;
                            let arg_count = usize::try_from(value.arg_count).map_err(|_| {
                                RuntimeError::new(
                                    "invalid_operand",
                                    &path,
                                    "min/max argument count is out of range",
                                )
                            })?;
                            if arg_count == 0 {
                                return Err(RuntimeError::new(
                                    "invalid_operand",
                                    &path,
                                    "min/max requires at least one argument",
                                ));
                            }
                            PreparedInstruction::MinMax {
                                kind,
                                choose_min: match value.operator.as_str() {
                                    "min" => true,
                                    "max" => false,
                                    _ => {
                                        return Err(RuntimeError::new(
                                            "invalid_operand",
                                            &path,
                                            "min/max operator must be min or max",
                                        ));
                                    }
                                },
                                arg_count,
                            }
                        }
                        SwitchValue(payload) => {
                            let index = function.value_switches.len();
                            function.value_switches.push(PreparedValueSwitch::new(
                                payload,
                                artifact,
                                decoded.types(),
                                &path,
                            )?);
                            PreparedInstruction::ValueSwitch(index)
                        }
                        LoadLocal(value) | StoreLocal(value) => PreparedInstruction::Local {
                            index: function.locals[&value.local],
                            move_source: {
                                let operands = function.operands.at(pc);
                                match operands.inputs {
                                    [input]
                                        if matches!(instruction, StoreLocal(_))
                                            && input.kind == 0
                                            && operands.release.contains(&input.index) =>
                                    {
                                        input.index
                                    }
                                    _ => u32::MAX,
                                }
                            },
                            store: matches!(instruction, StoreLocal(_)),
                            rebind: value.rebind,
                        },
                        LoadUpvalue(value) | StoreUpvalue(value) => PreparedInstruction::Upvalue {
                            index: function.upvalues[&value.upvalue],
                            store: matches!(instruction, StoreUpvalue(_)),
                        },
                        LoadGlobal(value) | StoreGlobal(value) => PreparedInstruction::Global {
                            index: globals[&value.global],
                            store: matches!(instruction, StoreGlobal(_)),
                        },
                        Jump(value) | JumpIf(value) => PreparedInstruction::Jump {
                            target: value.target as usize,
                            conditional: matches!(instruction, JumpIf(_)),
                            negate: value.negate,
                        },
                        Instruction::Extension(p) => {
                            let key = &artifact.instructions[p.index as usize].key;
                            PreparedInstruction::Extension(
                                instructions
                                    .binary_search_by(|plan| plan.contract.key.cmp(key))
                                    .map_err(|_| crate::instructions::invalid(key))?,
                            )
                        }
                        Instruction::HasOps(query) => {
                            let index = *query_ids.entry(query.ops.to_vec()).or_insert_with(|| {
                                let index = operation_sets.len();
                                operation_sets.push(query.ops.to_vec());
                                index
                            });
                            PreparedInstruction::HasOps(index)
                        }
                        _ => PreparedInstruction::Operand,
                    });
                    let typ = match instruction {
                        Zero(value) | Convert(value) | TypeAssert(value) | TypeAssertOk(value) => {
                            Some(&value.r#type)
                        }
                        MakeStruct(value) => Some(&value.r#type),
                        MakeSequence(value) => Some(&value.r#type),
                        MakeSlice(value) => Some(&value.r#type),
                        MakeMap(value) => Some(&value.r#type),
                        _ => None,
                    };
                    function.operand_types.push(
                        typ.map(|typ| decoded.types().resolve(module, typ))
                            .transpose()?,
                    );
                }
                {
                    slots::verify_types(&function, &decoded, &constant_types, &signatures, &path)?;
                    for (pc, operands) in function.operands.iter().enumerate() {
                        if matches!(function.code[pc], Instruction::Convert(_)) {
                            let input = &operands.inputs[0];
                            let source = match input.kind {
                                0 => &function.slot_types[input.index as usize],
                                2 => &function.local_types[input.index as usize],
                                _ => &constant_types[input.index as usize],
                            };
                            if let (
                                crate::types::TypeIdentity::Primitive(source),
                                crate::types::TypeIdentity::Primitive(target),
                            ) = (
                                decoded.types().underlying(source)?,
                                decoded
                                    .types()
                                    .underlying(function.operand_types[pc].as_ref().unwrap())?,
                            ) && crate::operators::convert_word(source, target, 0).is_some()
                            {
                                function.conversions[pc] = Some((source, target));
                            }
                        }
                        if let Instruction::LoadField(payload) = &function.code[pc] {
                            let input = &operands.inputs[0];
                            let typ = match input.kind {
                                0 => &function.slot_types[input.index as usize],
                                2 => &function.local_types[input.index as usize],
                                _ => &constant_types[input.index as usize],
                            };
                            if let Some(crate::types::StorageTypeLayout::Struct { fields }) =
                                decoded.types().storage_layout(typ)?
                                && let Some(index) =
                                    fields.iter().position(|(name, _)| name == &payload.field)
                            {
                                let path = function.field_paths.len();
                                function.field_paths.push(PreparedFieldPath {
                                    steps: vec![PreparedField {
                                        indirect: false,
                                        index,
                                    }],
                                    direct: Some(vec![index]),
                                });
                                function.execution[pc] = PreparedInstruction::GetPath(path);
                            }
                        }
                        let operation = match &mut function.execution[pc] {
                            PreparedInstruction::Unary(operation)
                            | PreparedInstruction::Binary(operation) => operation,
                            _ => continue,
                        };
                        for (index, input) in operands.inputs.iter().enumerate() {
                            let typ = match input.kind {
                                0 => &function.slot_types[input.index as usize],
                                2 => &function.local_types[input.index as usize],
                                _ => &constant_types[input.index as usize],
                            };
                            operation.bind(index, typ, decoded.types())?;
                        }
                    }
                }
                function.scalar_operations =
                    slots::prepare_scalar_operations(&function, &constant_data);
                function.memory_operations =
                    slots::prepare_memory_operations(&function, &constant_types, decoded.types())?;
                function.declaration.code = None;
                functions.insert((module.clone(), declaration.id.clone()), Arc::new(function));
            }
        }
        let mut function_table = vec![None; functions.len()];
        let mut reads_clock = false;
        let mut function_lookup: HashMap<String, HashMap<String, usize>> = HashMap::new();
        let mut function_indices = BTreeMap::new();
        for ((module, name), function) in functions {
            let index = function.index;
            function_lookup
                .entry(module.clone())
                .or_default()
                .insert(name.clone(), index);
            function_indices.insert((module, name), index);
            reads_clock |= function.execution.iter().any(|instruction| {
                matches!(
                    instruction,
                    PreparedInstruction::Intrinsic(wire::Intrinsic::HostClockWallV1)
                )
            });
            function_table[index] = Some(function);
        }
        let mut program = Self {
            instructions,
            operation_sets,
            implemented_operations: implementations.iter().map(|(name, _, _)| *name).collect(),
            symbols: None,
            decoded,
            functions: function_indices,
            function_lookup,
            function_table: function_table.into_iter().map(Option::unwrap).collect(),
            reads_clock,
            constants: prepared_constants,
            constant_data,
        };
        for ((module, id), index) in &program.functions {
            let function = &program.function_table[*index];
            for instruction in function.code.iter() {
                match instruction {
                    Instruction::CallDirect(call) | Instruction::TailCallDirect(call) => {
                        let target = program.function(
                            if call.module_path.is_empty() {
                                module
                            } else {
                                &call.module_path
                            },
                            &call.function,
                        )?;
                        if call.arg_count != target.declaration.signature.params.len() as i64
                            || call.result_count
                                != target.declaration.signature.results.len() as i64
                            || !target.declaration.upvalues.is_empty()
                        {
                            return Err(RuntimeError::new(
                                "invalid_call",
                                id,
                                "direct call signature mismatch",
                            ));
                        }
                    }
                    Instruction::MakeClosure(closure) => {
                        let target = program.function(
                            if closure.module_path.is_empty() {
                                module
                            } else {
                                &closure.module_path
                            },
                            &closure.function,
                        )?;
                        if closure.captures.len() != target.declaration.upvalues.len() {
                            return Err(RuntimeError::new(
                                "invalid_capture",
                                id,
                                "capture count mismatch",
                            ));
                        }
                    }
                    Instruction::LoadExport(export) => {
                        program.export(&export.module_path, &export.export)?;
                    }
                    Instruction::InitModule(init)
                        if !program.decoded.artifacts().contains_key(&init.module_path) =>
                    {
                        return Err(RuntimeError::new("missing_module", id, &init.module_path));
                    }
                    _ => {}
                }
            }
        }
        assembly::verify(&program)?;
        program.prepare_stable_globals();
        for index in 0..program.function_table.len() {
            let function = &program.function_table[index];
            let targets = function
                .code
                .iter()
                .map(|instruction| {
                    let (module, name) = match instruction {
                        Instruction::CallDirect(call) | Instruction::TailCallDirect(call) => {
                            (&call.module_path, &call.function)
                        }
                        Instruction::MakeClosure(closure) => {
                            (&closure.module_path, &closure.function)
                        }
                        _ => return Ok(None),
                    };
                    Ok(Some(
                        program
                            .function(
                                if module.is_empty() {
                                    &function.module
                                } else {
                                    module
                                },
                                name,
                            )?
                            .index,
                    ))
                })
                .collect::<Result<Vec<_>, RuntimeError>>()?;
            let function = Arc::get_mut(&mut program.function_table[index]).unwrap();
            function.targets = targets;
            let mut iterator_indices = HashMap::new();
            function.map_iterator_indices = (0..function.execution.len())
                .map(|pc| match &function.code[pc] {
                    Instruction::MapIterInit(payload)
                    | Instruction::MapIterNext(payload)
                    | Instruction::MapIterClose(payload) => {
                        let next = iterator_indices.len();
                        Some(
                            *iterator_indices
                                .entry(payload.local.clone())
                                .or_insert(next),
                        )
                    }
                    _ => None,
                })
                .collect();
            function.map_iterator_count = iterator_indices.len();
            function.code.compact(&function.execution);
            let (maps, at_pc) = prepare_reference_plan(function);
            if at_pc.len() != function.execution.len() + 1
                || at_pc
                    .iter()
                    .any(|map| usize::try_from(*map).map_or(true, |index| index >= maps.len()))
            {
                return Err(RuntimeError::new(
                    "invalid_reference_plan",
                    format!("{}.{}", function.module, function.name),
                    "prepared function has an incomplete reference map",
                ));
            }
            function.reference_maps = Arc::new(maps);
            function.reference_at_pc = Arc::new(at_pc);
        }
        program.decoded.release_function_bodies();
        Ok(program)
    }

    pub fn image(&self) -> &wire::ExecutionImage {
        self.decoded.image()
    }

    pub fn with_symbols(mut self, symbols: wire::ProgramSymbols) -> Result<Self, RuntimeError> {
        crate::symbols::validate(&self, &symbols)?;
        if let Some(packages) = &symbols.packages {
            for (module, package) in packages {
                for symbol in package.functions.iter() {
                    if let Some(function) =
                        self.functions.get_mut(&(module.clone(), symbol.id.clone()))
                    {
                        let function = Arc::make_mut(&mut self.function_table[*function]);
                        function.locations = vec![Vec::new(); function.code.len()];
                        function.inline_sites = symbol.inline_sites.to_vec();
                        function.inline_at_pc.clear();
                        for location in symbol.locations.iter() {
                            if location.inline > 0 {
                                function
                                    .inline_at_pc
                                    .insert(location.pc as usize, location.inline as usize);
                            }
                            if let Some(points) = function.locations.get_mut(location.pc as usize) {
                                *points = location.points.to_vec();
                            }
                        }
                    }
                }
            }
        }
        self.symbols = Some(symbols);
        Ok(self)
    }

    pub fn symbols(&self) -> Option<&wire::ProgramSymbols> {
        self.symbols.as_ref()
    }

    pub(crate) fn function(
        &self,
        module: &str,
        id: &str,
    ) -> Result<&Arc<PreparedFunction>, RuntimeError> {
        self.function_lookup
            .get(module)
            .and_then(|functions| functions.get(id))
            .map(|index| &self.function_table[*index])
            .ok_or_else(|| RuntimeError::new("missing_function", module, id))
    }

    pub(crate) fn function_by_index(
        &self,
        index: usize,
    ) -> Result<Arc<PreparedFunction>, RuntimeError> {
        self.function_table.get(index).cloned().ok_or_else(|| {
            RuntimeError::new(
                "missing_function",
                "program",
                format!("numeric function id {index} is out of range"),
            )
        })
    }

    pub(crate) fn function_index(&self, module: &str, id: &str) -> Option<usize> {
        self.function_lookup
            .get(module)
            .and_then(|functions| functions.get(id))
            .copied()
    }

    pub(crate) fn export(&self, module: &str, name: &str) -> Result<&wire::Export, RuntimeError> {
        self.decoded
            .artifacts()
            .get(module)
            .and_then(|artifact| artifact.exports.iter().find(|export| export.name == name))
            .ok_or_else(|| RuntimeError::new("missing_export", module, name))
    }
}

fn unique_ids<'a>(
    ids: impl Iterator<Item = &'a String>,
    path: &str,
) -> Result<HashMap<String, usize>, RuntimeError> {
    let mut index = HashMap::new();
    for (position, id) in ids.enumerate() {
        if id.is_empty() || index.insert(id.clone(), position).is_some() {
            return Err(RuntimeError::new(
                "invalid_id",
                path,
                "empty or duplicate identifier",
            ));
        }
    }
    Ok(index)
}

fn valid_address(
    address: &wire::AddressPayload,
    function: &PreparedFunction,
    globals: &HashMap<String, usize>,
) -> bool {
    let valid = match address.kind.as_str() {
        "local" => function.locals.contains_key(&address.local),
        "upvalue" => function.upvalues.contains_key(&address.upvalue),
        "global" => globals.contains_key(&address.global),
        "export" => !address.module_path.is_empty() && !address.export.is_empty(),
        _ => false,
    };
    valid
        && address
            .path
            .iter()
            .all(|segment| match segment.kind.as_str() {
                "field" => !segment.field.is_empty(),
                "index" => function.locals.contains_key(&segment.local),
                "indirect" => true,
                _ => false,
            })
}

fn verify_control_flow(function: &PreparedFunction, path: &str) -> Result<(), RuntimeError> {
    // Validate branch targets and counts even in unreachable instructions.
    for instruction in function.code.iter() {
        match instruction {
            Instruction::TypeDispatch(payload) => {
                if payload.default as usize > function.code.len()
                    || payload
                        .cases
                        .iter()
                        .any(|case| case.target as usize > function.code.len())
                {
                    return Err(RuntimeError::new(
                        "invalid_jump",
                        path,
                        "type dispatch target outside function",
                    ));
                }
            }
            Instruction::SwitchValue(payload)
                if payload.default as usize > function.code.len()
                    || payload
                        .cases
                        .iter()
                        .any(|case| case.target as usize > function.code.len()) =>
            {
                return Err(RuntimeError::new(
                    "invalid_jump",
                    path,
                    "switch target outside function",
                ));
            }
            Instruction::Jump(jump) | Instruction::JumpIf(jump)
                if jump.target as usize > function.code.len() =>
            {
                return Err(RuntimeError::new(
                    "invalid_jump",
                    path,
                    "jump target outside function",
                ));
            }
            Instruction::Spawn(call)
            | Instruction::CallDirect(call)
            | Instruction::CallValue(call)
            | Instruction::TailCallDirect(call)
                if call.arg_count < 0 || call.result_count < 0 =>
            {
                return Err(RuntimeError::new(
                    "invalid_call",
                    path,
                    "negative call count",
                ));
            }
            Instruction::Return(ret)
                if ret.result_count != function.declaration.signature.results.len() as i64 =>
            {
                return Err(RuntimeError::new(
                    "invalid_return",
                    path,
                    "result count mismatch",
                ));
            }
            _ => {}
        }
    }
    slots::verify(function, path)
}

impl wire::CallImportPayload {
    fn import_arity(&self) -> Option<(usize, usize)> {
        if self.route.is_empty() {
            if !self.contract_hash.is_empty()
                || !self.receiver_hash.is_empty()
                || !self.ownership.is_empty()
            {
                return None;
            }
            return wire::Intrinsic::host_import(&self.name, &self.signature).map(|d| d.arity());
        }
        let is_hash = |v: &str| {
            v.len() == 64
                && v.bytes()
                    .all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b))
        };
        (!self.name.is_empty()
            && is_hash(&self.contract_hash)
            && (self.receiver_hash.is_empty() || is_hash(&self.receiver_hash))
            && matches!(self.ownership.as_str(), "data" | "owned")
            && self.signature == wire::BOUND_IMPORT_SIGNATURE)
            .then_some((5, 3))
    }
}

fn instruction_arity(
    instruction: &Instruction,
    path: &str,
) -> Result<(usize, usize), RuntimeError> {
    if let Some(arity) = instruction.fixed_arity() {
        return Ok(arity);
    }
    use Instruction::*;
    let arity = match instruction {
        Reflect(payload) => {
            return Err(RuntimeError::new(
                "invalid_operand",
                path,
                format!("unknown reflection operation {}", payload.op),
            ));
        }
        MakeSlice(value) => (if value.has_capacity { 2 } else { 1 }, 1),
        MakeMap(value) => (
            value.entry_count as usize * 2 + usize::from(value.has_capacity),
            1,
        ),
        Append(value) => (value.count as usize + 1, 1),
        MakeStruct(value) => (value.fields.len(), 1),
        MakeSequence(value) => (value.element_count as usize, 1),
        CallInterface(value) => (value.arg_count as usize + 1, value.result_count as usize),
        CallImport(value) => value
            .import_arity()
            .ok_or_else(|| RuntimeError::new("invalid_operand", path, "unresolved host import"))?,
        Spawn(value) => (value.arg_count as usize + 1, 0),
        CallDirect(value) => (value.arg_count as usize, value.result_count as usize),
        TailCallDirect(value) => (value.arg_count as usize, 0),
        CallValue(value) => (value.arg_count as usize + 1, value.result_count as usize),
        Return(value) => (value.result_count as usize, 0),
        MinMax(value) => (value.arg_count as usize, 1),
        _ => {
            return Err(RuntimeError::new(
                "invalid_operand",
                path,
                "missing payload operand arity",
            ));
        }
    };
    Ok(arity)
}

#[cfg(test)]
mod reference_plan_tests {
    use super::*;

    fn empty_operands(count: usize) -> PreparedOperands {
        let mut operands = PreparedOperands::default();
        for _ in 0..count {
            operands.push(wire::RegisterFlow::default());
        }
        operands
    }

    fn prepared_function(
        local_types: Vec<crate::types::TypeIdentity>,
        locals: HashMap<String, usize>,
        upvalues: HashMap<String, usize>,
        execution: Vec<PreparedInstruction>,
        code: Vec<Instruction>,
        operands: PreparedOperands,
    ) -> PreparedFunction {
        let mut prepared_code = PreparedCode::default();
        for instruction in code {
            prepared_code.push(instruction);
        }
        let operand_count = execution.len();
        PreparedFunction {
            index: 0,
            module: "test".into(),
            name: "main".into(),
            addressable_locals: vec![false; local_types.len()],
            local_types,
            result_types: Vec::new(),
            result_locals: Vec::new(),
            execution,
            scalar_operations: Vec::new(),
            stable_globals: None,
            memory_operations: Vec::new(),
            effects: vec![0; operand_count],
            costs: vec![1; operand_count],
            conversions: vec![None; operand_count],
            blocks: Vec::new(),
            block_at_pc: vec![0; operand_count],
            operand_types: vec![None; operand_count],
            type_dispatches: Vec::new(),
            value_switches: Vec::new(),
            aggregates: Vec::new(),
            field_paths: Vec::new(),
            globals: Vec::new(),
            targets: Vec::new(),
            locations: Vec::new(),
            inline_sites: Vec::new(),
            inline_at_pc: HashMap::new(),
            declaration: wire::Function::default(),
            code: prepared_code,
            opcodes: Vec::new(),
            locals,
            upvalues,
            slot_types: Vec::new(),
            operands,
            map_iterator_indices: Vec::new(),
            map_iterator_count: 0,
            lazy_slot_inputs: Vec::new(),
            reference_maps: Arc::default(),
            reference_at_pc: Arc::default(),
        }
    }

    fn is_live(function: &PreparedFunction, pc: usize, slot: usize) -> bool {
        let (maps, at_pc) = prepare_reference_plan(function);
        maps[at_pc[pc] as usize]
            .get(slot / 64)
            .is_some_and(|word| word & (1_u64 << (slot % 64)) != 0)
    }

    #[test]
    fn direct_result_keeps_destination_identity_live_until_publication() {
        let mut operands = PreparedOperands::default();
        operands.push(wire::RegisterFlow {
            outputs: crate::contract::GoSlice(Some(vec![LOCAL_OUTPUT])),
            ..Default::default()
        });
        let function = prepared_function(
            vec![crate::types::TypeIdentity::Any],
            HashMap::from([(String::from("result"), 0)]),
            HashMap::new(),
            vec![PreparedInstruction::Operand],
            vec![Instruction::CallDirect(wire::CallPayload::default())],
            operands,
        );
        assert!(is_live(&function, 0, 0));
    }

    #[test]
    fn local_fallthrough_preserves_later_reference() {
        let local_function = prepared_function(
            vec![crate::types::TypeIdentity::Any; 2],
            HashMap::from([(String::from("x"), 0), (String::from("y"), 1)]),
            HashMap::new(),
            vec![
                PreparedInstruction::Operand,
                PreparedInstruction::Local {
                    index: 0,
                    move_source: u32::MAX,
                    store: true,
                    rebind: true,
                },
                PreparedInstruction::Local {
                    index: 1,
                    move_source: u32::MAX,
                    store: false,
                    rebind: false,
                },
            ],
            vec![
                Instruction::Zero(wire::TypePayload::default()),
                Instruction::StoreLocal(wire::LocalPayload::default()),
                Instruction::LoadLocal(wire::LocalPayload::default()),
            ],
            empty_operands(3),
        );
        assert!(is_live(&local_function, 0, 1));
    }

    #[test]
    fn upvalue_fallthrough_preserves_later_reference() {
        let upvalue_function = prepared_function(
            Vec::new(),
            HashMap::new(),
            HashMap::from([(String::from("x"), 0), (String::from("y"), 1)]),
            vec![
                PreparedInstruction::Operand,
                PreparedInstruction::Upvalue {
                    index: 0,
                    store: true,
                },
                PreparedInstruction::Upvalue {
                    index: 1,
                    store: false,
                },
            ],
            vec![
                Instruction::Zero(wire::TypePayload::default()),
                Instruction::StoreUpvalue(wire::UpvaluePayload::default()),
                Instruction::LoadUpvalue(wire::UpvaluePayload::default()),
            ],
            empty_operands(3),
        );
        assert!(is_live(&upvalue_function, 0, 1));
    }

    #[test]
    fn terminal_instructions_do_not_retain_unreachable_successors() {
        for terminal in [
            Instruction::Return(wire::ReturnPayload::default()),
            Instruction::Panic,
            Instruction::TailCallDirect(wire::CallPayload::default()),
        ] {
            let function = prepared_function(
                vec![crate::types::TypeIdentity::Any],
                HashMap::from([(String::from("x"), 0)]),
                HashMap::new(),
                vec![
                    PreparedInstruction::Operand,
                    PreparedInstruction::Local {
                        index: 0,
                        move_source: u32::MAX,
                        store: false,
                        rebind: false,
                    },
                ],
                vec![
                    terminal,
                    Instruction::LoadLocal(wire::LocalPayload::default()),
                ],
                empty_operands(2),
            );
            let (maps, at_pc) = prepare_reference_plan(&function);
            let live = |pc| {
                let map = &maps[at_pc[pc] as usize];
                map[0] & 1 != 0
            };
            assert!(!live(0), "terminal retained an unreachable successor root");
            assert!(live(1), "reachable local use was omitted from its boundary");
        }
    }
}
