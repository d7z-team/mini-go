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
fn fixed_programs_preserve_globals_and_patch_failure_keeps_revision() {
    let vectors: Vec<Vector> = serde_json::from_reader(flate2::read::GzDecoder::new(
        &include_bytes!(concat!(
            env!("CARGO_MANIFEST_DIR"),
            "/../../testdata/runtime/execution.json.gz"
        ))[..],
    ))
    .unwrap();
    for vector in vectors.iter().filter(|v| {
        v.optimization == 2 && (v.name == "typed_places" || v.name == "optimization_calls")
    }) {
        let mut image: wire::ExecutionImage = serde_json::from_str(vector.image.get()).unwrap();
        image.code_mode = 0;
        image.hash = crate::contract::execution_image_hash(&image);
        let program = Arc::new(
            Program::load(
                &crate::contract::canonical_json(&image).unwrap(),
                Default::default(),
            )
            .unwrap(),
        );
        let mut expected_steps = None;
        for quantum in [1, 64] {
            let mut vm = Instance::new(program.clone(), ExecutionLimits::default()).unwrap();
            vm.start("default", &[]).unwrap();
            while vm.poll_steps(quantum).unwrap() == PollStatus::Running {}
            assert_eq!(
                vm.snapshot_results(Default::default()).unwrap().roots[0]
                    .integer()
                    .unwrap(),
                42
            );
            if let Some(steps) = expected_steps {
                assert_eq!(vm.steps(), steps);
            } else {
                expected_steps = Some(vm.steps());
            }
            let current = vm.revision();
            let target =
                Arc::new(Program::load(vector.image.get().as_bytes(), Default::default()).unwrap());
            assert_eq!(vm.prepare_patch(target).err().unwrap().code, "code_mode");
            assert_eq!(vm.revision(), current);
            vm.close().unwrap();
            assert_eq!(vm.heap_stats().live_objects, 0);
        }
    }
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
