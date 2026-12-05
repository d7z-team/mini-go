use super::*;
use std::collections::HashSet;

impl Program {
    pub(super) fn prepare_stable_globals(&mut self) {
        if self.image().code_mode != 0 {
            return;
        }
        let mut stable: BTreeMap<String, Vec<bool>> = self
            .decoded
            .artifacts()
            .iter()
            .map(|(module, artifact)| {
                let mask = artifact
                    .globals
                    .iter()
                    .map(|global| {
                        self.types()
                            .resolve(module, &global.r#type)
                            .and_then(|typ| self.types().underlying(&typ))
                            .is_ok_and(|typ| {
                                matches!(
                                    typ,
                                    crate::types::TypeIdentity::Primitive(
                                        wire::PrimitiveBool..=wire::PrimitiveFloat64
                                    ) | crate::types::TypeIdentity::Slice(_)
                                )
                            })
                    })
                    .collect();
                (module.clone(), mask)
            })
            .collect();
        let mut called_init = HashSet::new();
        for entry in self.image().entries.iter() {
            if entry.function_id == "fn.init" {
                called_init.insert(entry.module_path.clone());
            }
        }
        for (module, artifact) in self.decoded.artifacts() {
            for export in artifact.exports.iter() {
                if export.kind == "function" && export.id == "fn.init" {
                    called_init.insert(module.clone());
                }
            }
        }
        for function in &self.function_table {
            let module = function.module.as_ref();
            let mut escape = |address: &wire::AddressPayload| {
                if address.kind != "global" && address.kind != "export" {
                    return;
                }
                let owner = if address.kind == "export" {
                    address.module_path.as_str()
                } else {
                    module
                };
                let artifact = &self.decoded.artifacts()[owner];
                let id = if address.kind == "export" {
                    artifact
                        .exports
                        .iter()
                        .find(|e| e.name == address.export && e.kind == "global")
                        .map(|e| e.id.as_str())
                } else {
                    Some(address.global.as_str())
                };
                let Some((index, global)) = artifact
                    .globals
                    .iter()
                    .enumerate()
                    .find(|(_, global)| Some(global.id.as_str()) == id)
                else {
                    return;
                };
                if address
                    .path
                    .first()
                    .is_some_and(|step| step.kind == "index")
                    && self
                        .types()
                        .resolve(owner, &global.r#type)
                        .and_then(|typ| self.types().underlying(&typ))
                        .is_ok_and(|typ| matches!(typ, crate::types::TypeIdentity::Slice(_)))
                {
                    return;
                }
                stable.get_mut(owner).unwrap()[index] = false;
            };
            for instruction in function.code.iter() {
                match instruction {
                    Instruction::AddressOf(address) => escape(address),
                    Instruction::MakeClosure(closure) => {
                        for capture in closure.captures.iter() {
                            escape(capture)
                        }
                        if closure.function == "fn.init" {
                            called_init.insert(if closure.module_path.is_empty() {
                                module.to_owned()
                            } else {
                                closure.module_path.clone()
                            });
                        }
                    }
                    Instruction::CallDirect(call)
                    | Instruction::TailCallDirect(call)
                    | Instruction::Spawn(call)
                        if call.function == "fn.init" =>
                    {
                        called_init.insert(if call.module_path.is_empty() {
                            module.to_owned()
                        } else {
                            call.module_path.clone()
                        });
                    }
                    _ => {}
                }
            }
        }
        for function in &self.function_table {
            if function.name.as_ref() == "fn.init"
                && !called_init.contains(function.module.as_ref())
            {
                continue;
            }
            for instruction in &function.execution {
                if let PreparedInstruction::Global { index, store: true } = instruction {
                    stable.get_mut(function.module.as_ref()).unwrap()[*index] = false;
                }
            }
        }
        let stable: BTreeMap<_, Arc<[bool]>> = stable
            .into_iter()
            .map(|(module, mask)| (module, mask.into()))
            .collect();
        for function in &mut self.function_table {
            let function = Arc::get_mut(function).expect("program preparation owns functions");
            function.stable_globals = Some(stable[function.module.as_ref()].clone());
        }
    }
}
