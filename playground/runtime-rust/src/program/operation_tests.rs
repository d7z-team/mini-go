use super::*;
use crate::instance::{COMPUTE_IMPLEMENTATIONS, ExecutionLimits, Instance, PollStatus};
use serde::Deserialize;

#[derive(Deserialize)]
struct Vector {
    name: String,
    optimization: u8,
    image: Box<serde_json::value::RawValue>,
}

#[test]
fn backend_implementations_and_instance_policy_select_guarded_fallbacks() {
    let vectors: Vec<Vector> = serde_json::from_reader(flate2::read::GzDecoder::new(
        &include_bytes!(concat!(
            env!("CARGO_MANIFEST_DIR"),
            "/../../testdata/runtime/execution.json.gz"
        ))[..],
    ))
    .unwrap();
    let expected = [17, 2, 66, 41];
    for implemented in 0..4 {
        let implementations: Vec<_> = COMPUTE_IMPLEMENTATIONS
            .iter()
            .enumerate()
            .filter(|(index, _)| implemented & (1 << index) != 0)
            .map(|(_, implementation)| *implementation)
            .collect();
        for vector in vectors
            .iter()
            .filter(|v| v.name == "stdlib_asm_dispatch" && v.optimization != 1)
        {
            let prepare = |level| {
                let selected = vectors
                    .iter()
                    .find(|v| v.name == "stdlib_asm_dispatch" && v.optimization == level)
                    .unwrap();
                Arc::new(
                    Program::prepare_with_compute(
                        DecodedImage::decode(
                            selected.image.get().as_bytes(),
                            LoadLimits::default(),
                        )
                        .unwrap(),
                        &implementations,
                    )
                    .unwrap(),
                )
            };
            for enabled in [false, true] {
                let policy = if enabled {
                    None
                } else {
                    Some(Vec::<String>::new().into())
                };
                let mut vm = Instance::with_operation_policy(
                    prepare(vector.optimization),
                    ExecutionLimits::default(),
                    policy,
                )
                .unwrap();
                for patched in [false, true] {
                    if patched {
                        let plan = vm
                            .prepare_patch(prepare(if vector.optimization == 0 { 2 } else { 0 }))
                            .unwrap();
                        vm.apply_patch(plan).unwrap();
                    }
                    vm.start("default", &[]).unwrap();
                    while vm.poll_steps(1).unwrap() == PollStatus::Running {}
                    assert_eq!(
                        vm.snapshot_results(Default::default()).unwrap().roots[0]
                            .integer()
                            .unwrap(),
                        expected[if enabled { implemented } else { 0 }]
                    );
                }
                vm.close().unwrap();
                assert_eq!(vm.heap_stats().live_objects, 0);
            }
        }
    }
}
