use super::{
    Instruction, LOCAL_OUTPUT, PreparedFunction, PreparedInstruction, Program, RuntimeError, wire,
};
use std::collections::{BTreeMap, HashMap, HashSet};

/// Check each demand with that operation assumed absent. A query containing
/// the operation is then false. Any path still reaching the demand is invalid.
pub(super) fn verify(program: &Program) -> Result<(), RuntimeError> {
    let required = |module: &str, id: &str| {
        program
            .functions
            .get(&(module.to_owned(), id.to_owned()))
            .map(|&i| &program.function_table[i].declaration.required_ops[..])
            .unwrap_or_default()
    };
    for entry in program.image().entries.iter() {
        if !required(&entry.module_path, &entry.function_id).is_empty() {
            return Err(RuntimeError::new(
                "invalid_function",
                &entry.name,
                "guarded entry",
            ));
        }
    }
    for (module, artifact) in program.decoded.artifacts() {
        for method in artifact
            .type_table
            .nodes
            .iter()
            .flat_map(|node| node.methods.iter())
        {
            let owner = if method.module_path.is_empty() {
                module
            } else {
                &method.module_path
            };
            if !required(owner, &method.function_id).is_empty() {
                return Err(RuntimeError::new(
                    "invalid_function",
                    &method.name,
                    "guarded method",
                ));
            }
        }
    }
    for f in &program.function_table {
        let entry = &f.declaration.required_ops;
        if entry.iter().any(|op| {
            !crate::instructions::known(&program.decoded.artifacts()[f.module.as_ref()], op)
        }) || entry.windows(2).any(|p| p[0] >= p[1])
            || f.name.as_ref() == "fn.init" && !entry.is_empty()
        {
            return Err(RuntimeError::new(
                "invalid_function",
                &*f.name,
                "invalid required operations",
            ));
        }
        let mut demands = BTreeMap::<&str, HashSet<usize>>::new();
        let mut escaped: HashSet<u32> = f
            .addressable_locals
            .iter()
            .enumerate()
            .filter(|(_, yes)| **yes)
            .map(|(i, _)| LOCAL_OUTPUT | i as u32)
            .collect();
        let owner = |name: &str| {
            if name.is_empty() {
                f.module.to_string()
            } else {
                name.to_owned()
            }
        };
        for (pc, inst) in f.code.iter().enumerate() {
            match inst {
                Instruction::Extension(p) => {
                    let a = &program.decoded.artifacts()[f.module.as_ref()];
                    demands
                        .entry(&a.instructions[p.index as usize].key)
                        .or_default()
                        .insert(pc);
                }
                Instruction::CallDirect(c) | Instruction::TailCallDirect(c) => {
                    for op in required(&owner(&c.module_path), &c.function) {
                        demands.entry(op).or_default().insert(pc);
                    }
                }
                Instruction::MakeClosure(c)
                    if !required(&owner(&c.module_path), &c.function).is_empty() =>
                {
                    return Err(RuntimeError::new(
                        "invalid_function",
                        &*f.name,
                        "guarded closure",
                    ));
                }
                Instruction::Spawn(c)
                    if !required(&owner(&c.module_path), &c.function).is_empty() =>
                {
                    return Err(RuntimeError::new(
                        "invalid_function",
                        &*f.name,
                        "guarded spawn",
                    ));
                }
                Instruction::LoadExport(e) => {
                    if let Some(export) = program
                        .decoded
                        .artifacts()
                        .get(&e.module_path)
                        .and_then(|a| a.exports.iter().find(|x| x.name == e.export))
                        && export.kind == "function"
                        && !required(&e.module_path, &export.id).is_empty()
                    {
                        return Err(RuntimeError::new(
                            "invalid_function",
                            &*f.name,
                            "guarded export",
                        ));
                    }
                }
                Instruction::Select(d) => {
                    for id in std::iter::once(&d.index)
                        .chain(d.cases.iter().flat_map(|c| [&c.value, &c.ok]))
                    {
                        if let Some(i) = f.locals.get(id) {
                            escaped.insert(LOCAL_OUTPUT | *i as u32);
                        }
                    }
                }
                Instruction::TypeDispatch(d) => {
                    for id in
                        std::iter::once(&d.default_local).chain(d.cases.iter().map(|c| &c.binding))
                    {
                        if let Some(i) = f.locals.get(id) {
                            escaped.insert(LOCAL_OUTPUT | *i as u32);
                        }
                    }
                }
                _ if wire::optional_operation(inst.opcode()).is_some() => {
                    demands.entry(inst.opcode()).or_default().insert(pc);
                }
                _ => {}
            }
        }
        let mut work = 0;
        for (op, sites) in demands {
            if !entry.iter().any(|name| name == op) {
                verify_absent(f, op, &sites, &escaped, &mut work)?;
            }
        }
    }
    Ok(())
}

fn verify_absent(
    f: &PreparedFunction,
    op: &str,
    sites: &HashSet<usize>,
    escaped: &HashSet<u32>,
    work: &mut usize,
) -> Result<(), RuntimeError> {
    let mut states = HashMap::<usize, HashMap<u32, bool>>::from([(0, HashMap::new())]);
    let mut queue = vec![0];
    let mut queued = HashSet::from([0]);
    while let Some(pc) = queue.pop() {
        queued.remove(&pc);
        if sites.contains(&pc) {
            return Err(RuntimeError::new(
                "invalid_function",
                &*f.name,
                format!("instruction {pc} requires {op}"),
            ));
        }
        let mut facts = states[&pc].clone();
        *work += 1 + facts.len();
        if *work > 1048576 + 64 * f.code.len() {
            return Err(RuntimeError::new(
                "load_limit",
                &*f.name,
                "capability verification work limit",
            ));
        }
        let flow = f.operands.at(pc);
        let source = flow
            .inputs
            .first()
            .and_then(|i| match i.kind {
                0 => facts.get(&i.index),
                2 => facts.get(&(LOCAL_OUTPUT | i.index)),
                _ => None,
            })
            .copied();
        let produced = match &f.code[pc] {
            Instruction::HasOps(query) if query.ops.iter().any(|name| name == op) => Some(false),
            Instruction::Unary(u) if u.operator == "!" => source.map(|b| !b),
            Instruction::LoadLocal(l) => facts
                .get(&(LOCAL_OUTPUT | f.locals[&l.local] as u32))
                .copied(),
            Instruction::StoreLocal(l) => {
                let key = LOCAL_OUTPUT | f.locals[&l.local] as u32;
                facts.remove(&key);
                if !escaped.contains(&key)
                    && let Some(v) = source
                {
                    facts.insert(key, v);
                }
                None
            }
            _ => None,
        };
        for key in flow.release_before {
            facts.remove(key);
        }
        for key in flow.outputs {
            facts.remove(key);
            if !escaped.contains(key)
                && let Some(v) = produced
            {
                facts.insert(*key, v);
            }
        }
        for key in flow.release {
            facts.remove(key);
        }
        let mut merge = |next: usize| {
            if next >= f.code.len() {
                return;
            }
            let changed = if let Some(prior) = states.get_mut(&next) {
                let n = prior.len();
                prior.retain(|k, v| facts.get(k) == Some(v));
                n != prior.len()
            } else {
                states.insert(next, facts.clone());
                true
            };
            if changed && queued.insert(next) {
                queue.push(next);
            }
        };
        match f.execution[pc] {
            PreparedInstruction::Jump {
                target,
                conditional,
                negate,
            } => {
                if !conditional || source.is_none_or(|b| b != negate) {
                    merge(target);
                }
                if conditional && source.is_none_or(|b| b == negate) {
                    merge(pc + 1);
                }
            }
            PreparedInstruction::ValueSwitch(i) => {
                for target in f.value_switches[i].targets() {
                    merge(target);
                }
            }
            PreparedInstruction::TypeDispatch(i) => {
                let d = &f.type_dispatches[i];
                merge(d.fallback);
                for c in &d.cases {
                    merge(c.target);
                }
            }
            _ if !matches!(
                f.code[pc],
                Instruction::Return(_) | Instruction::Panic | Instruction::TailCallDirect(_)
            ) =>
            {
                merge(pc + 1)
            }
            _ => {}
        }
    }
    Ok(())
}
