mod support;

use mini_go::{
    LoadOptions, Program,
    instance::{ExecutionLimits, Instance, PollStatus},
};
use serde_json::json;
use std::sync::Arc;
use support::micro_code;

#[test]
fn guarded_call_requires_every_member_of_the_callee_set() {
    let dispatch = |ops| {
        micro_code(
            json!([{"kind":3,"primitive":1}]),
            &[
                ("has_ops", json!({"ops":ops}), json!({"outputs":[0]})),
                (
                    "jump_if",
                    json!({"target":3,"negate":true}),
                    json!({"inputs":[[0,0]],"release":[0]}),
                ),
                (
                    "call_direct",
                    json!({"function":"fn.Kernel","arg_count":0,"result_count":0}),
                    json!({}),
                ),
                ("return", json!({"result_count":0}), json!({})),
            ],
        )
    };
    for (ops, valid) in [
        (vec!["find_byte", "sha256_compress"], true),
        (vec!["find_byte"], false),
    ] {
        let bytes = support::image(json!({"functions":[
            {"id":"fn.Main","signature":{},"code":dispatch(ops)},
            {"id":"fn.Kernel","required_ops":["find_byte","sha256_compress"],"signature":{},"code":micro_code(json!([]),&[("return",json!({"result_count":0}),json!({}))])}
        ]}));
        match Program::load(&bytes, LoadOptions::default()) {
            Ok(_) => assert!(valid),
            Err(error) => assert!(
                !valid && error.to_string().contains("requires sha256_compress"),
                "{error}"
            ),
        }
    }
}

#[test]
fn bounded_image_mutations_and_patch_failures_preserve_the_active_revision() {
    let limits = LoadOptions {
        max_image_bytes: 64 << 10,
        max_artifact_bytes: 32 << 10,
        max_packages: 4,
        max_type_nodes: 64,
        ..Default::default()
    };
    let image = |number: i64, mutation: u64| {
        let mut operations = vec![
            (
                "convert",
                json!({}),
                json!({"inputs":[[1,"answer"]],"outputs":[0]}),
            ),
            (
                "return",
                json!({"result_count":1}),
                json!({"inputs":[[0,0]],"release":[0]}),
            ),
        ];
        match mutation % 8 {
            1 => operations[0].2["inputs"][0][1] = json!("missing"),
            2 => operations[0] = ("jump", json!({"target":4294967295u32}), json!({})),
            3 => {
                operations[0] = (
                    "unary",
                    json!({"operator":"+"}),
                    json!({"inputs":[[0,0]],"outputs":[0]}),
                )
            }
            4 => operations[1].1["result_count"] = json!(2),
            _ => {}
        }
        let mut artifact = json!({
            "constants":[{"id":"answer","type":{"kind":3,"primitive":3},"value":number}],
            "globals":[{"id":"state","type":{"kind":3,"primitive":3}}],
            "functions":[{"id":"fn.Main","signature":{"results":[{"kind":3,"primitive":3}]},
                "code":micro_code(json!([{"kind":3,"primitive":3}]),&operations)}]
        });
        if mutation % 8 == 5 {
            artifact["globals"][0]["type"]["primitive"] = json!(2);
        }
        support::image(artifact)
    };
    let original = Arc::new(Program::load(&image(42, 0), limits.clone()).unwrap());
    let mut instance = Instance::new(
        original,
        ExecutionLimits {
            max_steps: 128,
            max_guest_bytes: 64 << 10,
            ..Default::default()
        },
    )
    .unwrap();
    let mut state = 0x5d68_9e31_81cd_473a_u64;
    let mut expected = 42;
    for iteration in 0..256 {
        state ^= state << 13;
        state ^= state >> 7;
        state ^= state << 17;
        let number = (state >> 8) as i64;
        let mut bytes = image(number, state);
        if state % 8 == 6 {
            let at = (state as usize >> 16) % bytes.len();
            bytes[at] ^= 0x80;
        }
        if state % 8 == 7 {
            bytes.truncate((state as usize >> 16) % bytes.len());
        }
        let revision = instance.revision();
        let heap = instance.heap_stats();
        match Program::load(&bytes, limits.clone()) {
            Ok(program) => match instance.prepare_patch(Arc::new(program)) {
                Ok(plan) => {
                    instance.apply_patch(plan).unwrap();
                    expected = number;
                }
                Err(_) => {
                    assert_eq!(instance.revision(), revision, "mutation {iteration}");
                    assert_eq!(instance.heap_stats(), heap);
                }
            },
            Err(_) => {
                assert_eq!(instance.revision(), revision, "mutation {iteration}");
                assert_eq!(instance.heap_stats(), heap);
            }
        }
        instance.start("default", &[]).unwrap();
        assert_eq!(instance.poll_steps(1).unwrap(), PollStatus::Running);
        assert_eq!(instance.poll_steps(1).unwrap(), PollStatus::Ready);
        assert_eq!(
            instance.snapshot_results(Default::default()).unwrap().roots[0]
                .integer()
                .unwrap(),
            expected
        );
        instance.collect_garbage().unwrap();
        assert_eq!(instance.retained_revisions(), [instance.revision()]);
    }
    instance.close().unwrap();
    assert_eq!(instance.heap_stats().live_objects, 0);
}
