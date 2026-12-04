use super::{contract, wire};
use serde_json::json;

/// Completes hand-written test artifacts with basic blocks and encodes their
/// typed execution sections. Explicit block fixtures retain their own ranges.
pub fn prepare_code(artifact: &mut serde_json::Value) {
    let constants: std::collections::HashMap<String, usize> = artifact["constants"]
        .as_array()
        .into_iter()
        .flatten()
        .enumerate()
        .filter_map(|(index, constant)| {
            constant["id"].as_str().map(|name| (name.to_owned(), index))
        })
        .collect();
    let Some(functions) = artifact
        .get_mut("functions")
        .and_then(|value| value.as_array_mut())
    else {
        return;
    };
    for function in functions {
        let Some(code) = function
            .get_mut("code")
            .and_then(|value| value.as_object_mut())
        else {
            continue;
        };
        let mut blocks = Vec::new();
        if !code.contains_key("blocks")
            && let Some(instructions) = code.get("instructions").and_then(|value| value.as_array())
        {
            for instruction in instructions {
                let words = instruction.as_array().unwrap();
                blocks.push(json!({
                    "first": blocks.len(),
                    "count": 1,
                    "fallthrough": u32::MAX,
                    "cost": words[3]
                }));
            }
        }
        code.entry("blocks").or_insert_with(|| blocks.into());
        if code
            .get("instructions")
            .is_some_and(|value| value.is_array())
        {
            let records = serde_json::from_value(code["instructions"].clone()).unwrap();
            code.insert(
                "instructions".into(),
                contract::sections::instructions::serialize(
                    &records,
                    serde_json::value::Serializer,
                )
                .unwrap(),
            );
        }
        if code.get("blocks").is_some_and(|value| value.is_array()) {
            let records = serde_json::from_value(code["blocks"].clone()).unwrap();
            code.insert(
                "blocks".into(),
                contract::sections::blocks::serialize(&records, serde_json::value::Serializer)
                    .unwrap(),
            );
        }
        if code.get("operands").is_some_and(|value| value.is_array()) {
            for flow in code["operands"].as_array_mut().unwrap() {
                if let Some(inputs) = flow["inputs"].as_array_mut() {
                    for input in inputs {
                        if input[0] == 1
                            && let Some(name) = input[1].as_str()
                        {
                            input[1] =
                                json!(constants.get(name).copied().unwrap_or(u32::MAX as usize));
                        }
                    }
                }
            }
            let records = serde_json::from_value(code["operands"].clone()).unwrap();
            code.insert(
                "operands".into(),
                contract::sections::operands::serialize(&records, serde_json::value::Serializer)
                    .unwrap(),
            );
        }
    }
}

/// Assemble explicit micro-instructions using the generated opcode catalog.
/// Every input, output and release is supplied by the behavioral fixture.
#[allow(dead_code)]
pub fn micro_code(
    types: serde_json::Value,
    operations: &[(&str, serde_json::Value, serde_json::Value)],
) -> serde_json::Value {
    let contract: serde_json::Value = serde_json::from_str(wire::CONTRACT_JSON).unwrap();
    let catalog = contract["spec"]["opcodes"].as_array().unwrap();
    let mut code = json!({"types":types,"instructions":[],"operands":[],"descriptors":{}});
    for (pc, (name, payload, operands)) in operations.iter().enumerate() {
        let payload = if *name == "convert" && payload.get("type").is_none() {
            json!({"type":types[operands["outputs"][0].as_u64().unwrap() as usize]})
        } else if *name == "jump" && payload.get("target").is_none() {
            json!({"target":pc+1})
        } else {
            payload.clone()
        };
        let opcode = catalog
            .iter()
            .position(|entry| entry["op"] == *name)
            .unwrap();
        let mut descriptor = 0;
        if let Some(kind) = catalog[opcode]["payload"].as_str() {
            let key = kind.replace('_', "");
            let table = code["descriptors"]
                .as_object_mut()
                .unwrap()
                .entry(key)
                .or_insert_with(|| json!([]))
                .as_array_mut()
                .unwrap();
            descriptor = table.len();
            table.push(payload);
        }
        code["instructions"]
            .as_array_mut()
            .unwrap()
            .push(json!([opcode + 1, descriptor, pc, 1]));
        code["operands"]
            .as_array_mut()
            .unwrap()
            .push(operands.clone());
    }
    code
}
