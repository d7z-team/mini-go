mod support;

use mini_go::{loader::LoadLimits, program::Program};
use serde_json::json;
use support::micro_code;

#[test]
fn package_payload_requires_canonical_base64_json_bytes() {
    use mini_go::contract::{canonical_json, execution_image_hash};
    use mini_go::contract_generated::ExecutionImage;
    use sha2::{Digest, Sha256};

    let bytes = support::image(json!({"functions":[{"id":"fn.Main","code":{"descriptors":{}}}]}));
    Program::load(&bytes, LoadLimits::default()).unwrap();
    let mut image: ExecutionImage = serde_json::from_slice(&bytes).unwrap();
    let archive = image.packages.as_mut().unwrap().get_mut("test").unwrap();
    let raw = archive.artifact.as_ref().unwrap().get();
    let escaped = format!("\"\\u{:04x}{}", raw.as_bytes()[1], &raw[2..]);
    archive.artifact_hash = format!("{:x}", Sha256::digest(escaped.as_bytes()));
    archive.artifact = Some(serde_json::value::RawValue::from_string(escaped).unwrap());
    image.hash = execution_image_hash(&image);
    let error = Program::load(&canonical_json(&image).unwrap(), LoadLimits::default()).unwrap_err();
    assert_eq!(error.code, "invalid_image");
}

#[test]
fn missing_dependency_export_is_rejected_at_load() {
    use mini_go::{contract::canonical_json, contract_generated::ExecutionImage};
    let dependency: ExecutionImage = serde_json::from_slice(&support::image(json!({
        "module": {"path": "dependency", "package": "dependency"},
        "functions": [{"id": "fn.Main", "code":{"descriptors":{}}}]
    })))
    .unwrap();
    let mut image: ExecutionImage = serde_json::from_slice(&support::image(json!({
        "requirements": [{"kind": "source", "module_path": "dependency", "exports": ["Missing"]}],
        "functions": [{"id": "fn.Main", "code":{"descriptors":{}}}]
    })))
    .unwrap();
    image
        .packages
        .as_mut()
        .unwrap()
        .extend(dependency.packages.unwrap());
    image.hash.clear();
    image.hash = mini_go::contract::execution_image_hash(&image);
    let error = Program::load(&canonical_json(&image).unwrap(), LoadLimits::default())
        .err()
        .unwrap();
    assert_eq!(error.code, "missing_export");
}

#[test]
fn dependency_cycles_are_rejected_before_preparation() {
    let image = support::image(
        json!({"requirements":[{"kind":"source","module_path":"test"}], "functions":[{"id":"fn.Main","code":{"descriptors":{}}}]}),
    );
    assert_eq!(
        Program::load(&image, LoadLimits::default())
            .err()
            .unwrap()
            .code,
        "dependency_cycle"
    );
}

#[test]
fn rejects_invalid_control_flow_and_captures_before_instantiation() {
    let cases = [
        (
            json!({"id": "fn.Main", "code":micro_code(json!([]), &[("unary",json!({"operator":"!"}),json!({}))])}),
            "invalid_operand",
        ),
        (
            json!({"id": "fn.Main", "code":micro_code(json!([]), &[("jump",json!({"target":4294967295u32}),json!({}))])}),
            "invalid_jump",
        ),
        (
            json!({"id": "fn.Main", "result_locals": ["missing"], "signature": {"results": [{"kind": 3, "primitive": 3}]},"code":{"descriptors":{}}}),
            "invalid_result_local",
        ),
        (
            json!({"id": "fn.Main", "code":micro_code(json!([{"kind":2}]), &[
                ("make_closure",json!({"function":"fn.Main","captures":[{"kind":"local","local":"missing"}]}),json!({"outputs":[0]})),
                ("jump",json!({}),json!({"release":[0]}))])}),
            "invalid_operand",
        ),
        (
            json!({"id": "fn.Main", "code":micro_code(json!([]), &[("call_import",json!({"name":"host.call_bytes_v1","signature":"function(String) Int"}),json!({}))])}),
            "invalid_operand",
        ),
    ];
    for (function, code) in cases {
        let image = support::image(json!({"functions": [function]}));
        assert_eq!(
            Program::load(&image, LoadLimits::default())
                .err()
                .unwrap()
                .code,
            code
        );
    }
}

#[test]
fn host_import_requires_a_known_symbol_and_signature() {
    for (id, signature) in [
        ("host.unknown_v1", "function() tuple(Int64, Int64)"),
        ("host.clock_wall_v1", "function(Int) Bool"),
    ] {
        let code = micro_code(
            json!([]),
            &[(
                "call_import",
                json!({"name":id,"signature":signature}),
                json!({}),
            )],
        );
        let image = support::image(json!({"functions":[{"id":"fn.Main","code":code}]}));
        let error = Program::load(&image, LoadLimits::default()).unwrap_err();
        assert_eq!(error.code, "invalid_operand", "{id} {signature}: {error}");
    }
}

#[test]
fn rejects_invalid_min_max_operator_types_and_result_shapes() {
    use mini_go::contract_generated as wire;

    let integer = json!({"kind":wire::Primitive,"primitive":wire::PrimitiveInt});
    let boolean = json!({"kind":wire::Primitive,"primitive":wire::PrimitiveBool});
    let complex = json!({"kind":wire::Primitive,"primitive":wire::PrimitiveComplex64});
    let cases = [
        (
            "operator",
            integer.clone(),
            integer.clone(),
            "median",
            2,
            false,
        ),
        (
            "zero_args",
            integer.clone(),
            integer.clone(),
            "min",
            0,
            false,
        ),
        ("bool", boolean.clone(), boolean.clone(), "min", 2, true),
        ("complex", complex.clone(), complex.clone(), "max", 2, true),
        (
            "result_type",
            integer.clone(),
            boolean.clone(),
            "max",
            2,
            false,
        ),
    ];
    for (name, typ, result_type, operator, arg_count, constants_valid) in cases {
        let mut artifact = json!({
            "functions": [{
                "id":"fn.Main",
                "signature":{"results":[result_type]},
                "code": micro_code(
                    if name == "result_type" {
                        json!([typ, typ, result_type])
                    } else {
                        json!([typ])
                    },
                    &[(
                        "min_max",
                        json!({"type":typ,"operator":operator,"arg_count":arg_count}),
                        if arg_count == 0 {
                            json!({"outputs":[0]})
                        } else {
                            json!({"inputs":[[1,0],[1,1]],"outputs":[if name == "result_type" {2} else {0}]})
                        },
                    )],
                )
            }]
        });
        if arg_count > 0 {
            let value = if name == "complex" {
                json!({"real":1,"imag":2})
            } else if name == "bool" {
                json!(true)
            } else {
                json!(1)
            };
            artifact["constants"] = json!([
                {"id":"left","type":typ,"value":value},
                {"id":"right","type":typ,"value":value}
            ]);
        }
        let loaded = Program::load(&support::image(artifact), LoadLimits::default());
        assert!(loaded.is_err(), "{name} must be rejected");
        // Keep this assertion tied to the intended typed-input cases so a
        // malformed constant cannot make the test pass for the wrong reason.
        if constants_valid {
            assert_ne!(loaded.unwrap_err().code, "invalid_constant", "{name}");
        }
    }
}

#[test]
fn branch_join_requires_inputs_initialized_on_every_predecessor() {
    let image = support::image(json!({
        "constants": [{"id": "condition", "type": {"kind": 3, "primitive": 1}, "value": true}],
        "functions": [{"id": "fn.Main", "signature":{"results":[{"kind":3,"primitive":3}]}, "code":micro_code(json!([{"kind":3,"primitive":1},{"kind":3,"primitive":3}]), &[
            ("convert", json!({}), json!({"inputs":[[1,"condition"]],"outputs":[0]})),
            ("jump_if",json!({"target":3}),json!({"inputs":[[0,0]],"release":[0]})),
            ("zero",json!({"type":{"kind":3,"primitive":3}}),json!({"outputs":[1]})),

            ("return",json!({"result_count":1}),json!({"inputs":[[0,1]],"release":[1]}))])}]
    }));
    assert_eq!(
        Program::load(&image, LoadLimits::default())
            .err()
            .unwrap()
            .code,
        "invalid_operand"
    );
}
