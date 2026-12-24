use super::*;
use crate::instance::{COMPUTE_IMPLEMENTATIONS, ExecutionLimits, Instance, PollStatus};
use serde::Deserialize;

#[allow(dead_code)]
mod ops {
    include!(concat!(
        env!("CARGO_MANIFEST_DIR"),
        "/../../testdata/asm/generated/ops.rs"
    ));
}

#[test]
fn library_instructions_reject_rehashed_contract_descriptor_and_guard_changes() {
    use crate::contract::{GoSlice, binary, canonical_json, execution_image_hash};
    use sha2::{Digest, Sha256};
    let bytes = include_bytes!(concat!(
        env!("CARGO_MANIFEST_DIR"),
        "/../../testdata/asm/o2.json"
    ));
    for variant in 0..3 {
        let mut image: wire::ExecutionImage = serde_json::from_slice(bytes).unwrap();
        let archive = image
            .packages
            .as_mut()
            .unwrap()
            .get_mut(&image.root)
            .unwrap();
        let encoded: &str = serde_json::from_str(archive.artifact.as_ref().unwrap().get()).unwrap();
        let mut pkg = binary::decode_package(encoded).unwrap();
        let code = pkg
            .functions
            .iter_mut()
            .find(|f| f.id == "fn.Mixed")
            .unwrap()
            .code
            .as_mut()
            .unwrap();
        match variant {
            0 => pkg.instructions[0].cost += 1,
            1 => code.descriptors.extension[0].index = pkg.instructions.len() as u32,
            _ => code.descriptors.opset[0].ops = GoSlice(Some(vec![ops::SUM_U32_SPEC.key.into()])),
        }
        let data = binary::encode_package(&pkg).unwrap();
        archive.artifact_hash = format!("{:x}", Sha256::digest(&data));
        archive.artifact = Some(serde_json::from_slice(&data).unwrap());
        image.hash = execution_image_hash(&image);
        let err = Program::load(&canonical_json(&image).unwrap(), Default::default())
            .err()
            .unwrap();
        assert_eq!(
            err.code,
            if variant == 2 {
                "invalid_function"
            } else {
                "invalid_instruction"
            },
            "{err}"
        );
    }
}

#[test]
fn library_instructions_reject_slice_as_scalar() {
    use crate::{InstructionBinding, InstructionSet, execution::InstanceOptions};
    let bytes = include_bytes!(concat!(
        env!("CARGO_MANIFEST_DIR"),
        "/../../testdata/asm/o2.json"
    ));
    let p = Arc::new(Program::load(bytes, Default::default()).unwrap());
    let mut vm = Instance::with_options(
        p,
        &InstanceOptions {
            instructions: InstructionSet::new([InstructionBinding {
                spec: ops::SUM_U32_SPEC,
                execute: |f| f.set_bits(0, f.bits(0)),
            }])
            .unwrap(),
            ..Default::default()
        },
    )
    .unwrap();
    vm.start("main", &[]).unwrap();
    let err = vm.poll_steps(10000).unwrap_err();
    assert_eq!(err.code, "instruction_failure");
    assert!(err.path.contains(ops::SUM_U32_SPEC.key));
    vm.close().unwrap();
}

#[test]
fn library_instructions() {
    use crate::{InstructionBinding, InstructionSet, execution::InstanceOptions};
    use ops::*;
    let set = InstructionSet::new([
        InstructionBinding {
            spec: RELAY_SPEC,
            execute: |f| {
                f.copy_from((0, 0, &[]), (1, 0, &[]));
                assert!(f.same((0, 0, &[1]), (1, 0, &[1])));
                assert!(!f.nil_at(0, 0, &[3]));
                assert!(f.same_dynamic_type((0, 0, &[3]), (1, 0, &[3])));
                for i in 0..5 {
                    f.set_from(i, 1, 0, &[i as u32]);
                }
            },
        },
        InstructionBinding {
            spec: INSPECT_SPEC,
            execute: |f| {
                f.write(
                    1,
                    0,
                    &[],
                    f.read(1, 0, &[]) + f.read(0, 0, &[]) + f.read(2, 0, &[]) * f.bits(3),
                );
                let (re, im) = f.complex(5, 0, &[]);
                f.set_complex(0, re + f32::from_bits(f.bits(4) as u32) as f64, im);
                f.copy_result(1, 2);
            },
        },
        InstructionBinding {
            spec: SUM_U32_SPEC,
            execute: |f| f.set_bits(0, (0..f.len(0)).map(|i| f.read(0, i, &[])).sum()),
        },
        InstructionBinding {
            spec: MOVE_U32_SPEC,
            execute: |f| {
                for i in 0..f.len(1) {
                    f.copy_from((0, i, &[]), (1, i, &[]))
                }
                f.set_bits(0, f.len(1) as u64)
            },
        },
        InstructionBinding {
            spec: BUMP_N_SPEC,
            execute: |f| {
                for i in 0..f.len(0) {
                    f.write(0, i, &[0], f.read(0, i, &[0]) + f.bits(1))
                }
            },
        },
        InstructionBinding {
            spec: REPLACE_BYTE_SPEC,
            execute: |f| {
                let mut n = 0;
                for i in 0..f.len(0) {
                    if f.read(0, i, &[]) == f.bits(1) {
                        f.write(0, i, &[], f.bits(2));
                        n += 1
                    }
                }
                f.set_bits(0, n)
            },
        },
        InstructionBinding {
            spec: MUL_WIDE_SPEC,
            execute: |f| {
                let product = f.bits(0) as u128 * f.bits(1) as u128;
                f.set_bits(0, (product >> 64) as u64);
                f.set_bits(1, product as u64)
            },
        },
        InstructionBinding {
            spec: ROTATE_LEFT_SPEC,
            execute: |f| f.set_bits(0, f.bits(0).rotate_left(f.bits(1) as u32)),
        },
        InstructionBinding {
            spec: PEEK_SPEC,
            execute: |f| f.set_bits(0, 4),
        },
        InstructionBinding {
            spec: OFFSET_SPEC,
            execute: |f| f.set_bits(0, f.bits(0)),
        },
        InstructionBinding {
            spec: TRANSFER_SPEC,
            execute: |f| {
                for field in [2, 3] {
                    f.copy_from((0, 0, &[field]), (1, 0, &[field]))
                }
            },
        },
    ])
    .unwrap();
    for level in 0..=2 {
        let bytes = std::fs::read(format!(
            "{}/../../testdata/asm/o{level}.json",
            env!("CARGO_MANIFEST_DIR")
        ))
        .unwrap();
        for policy in ["enabled", "missing", "load disabled", "instance disabled"] {
            let p = Arc::new(
                Program::load(
                    &bytes,
                    LoadLimits {
                        supported_extensions: (policy == "load disabled").then(Arc::default),
                        ..Default::default()
                    },
                )
                .unwrap(),
            );
            let mut vm = Instance::with_options(
                p,
                &InstanceOptions {
                    instructions: if policy == "missing" {
                        InstructionSet::default()
                    } else {
                        set.clone()
                    },
                    supported_extensions: (policy == "instance disabled").then(Arc::default),
                    ..Default::default()
                },
            )
            .unwrap();
            for (entry, enabled, fallback) in [
                ("main", 106, 6),
                ("mixed", 58, 0),
                ("references", 34, 0),
                ("relay", 30, 0),
                ("values", 271, 0),
            ] {
                vm.start(entry, &[]).unwrap();
                while vm.poll_steps(1).unwrap() == PollStatus::Running {}
                assert_eq!(
                    vm.snapshot_results(Default::default()).unwrap().roots[0]
                        .integer()
                        .unwrap(),
                    if policy == "enabled" {
                        enabled
                    } else {
                        fallback
                    },
                    "{entry} O{level} policy {policy}"
                );
            }
            if policy == "enabled" {
                if level == 0 {
                    let target = Program::load(
                        include_bytes!(concat!(
                            env!("CARGO_MANIFEST_DIR"),
                            "/../../testdata/asm/o2.json"
                        )),
                        Default::default(),
                    )
                    .unwrap();
                    let patch = vm.prepare_patch(Arc::new(target)).unwrap();
                    vm.apply_patch(patch).unwrap();
                    vm.start("main", &[]).unwrap();
                    while vm.poll_steps(1).unwrap() == PollStatus::Running {}
                    assert_eq!(
                        vm.snapshot_results(Default::default()).unwrap().roots[0]
                            .integer()
                            .unwrap(),
                        106
                    );
                }
                for (entry, key) in [
                    ("tooLong", SUM_U32_SPEC.key),
                    ("aliased", TRANSFER_SPEC.key),
                ] {
                    vm.start(entry, &[]).unwrap();
                    let e = vm.poll_steps(10000).unwrap_err();
                    assert_eq!(e.code, "instruction_constraint", "{e}");
                    assert!(e.path.contains(key), "{e}");
                }
            }
            vm.close().unwrap();
        }
    }
}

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
