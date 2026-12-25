use mini_go::{
    InstanceOptions, InstructionBinding, InstructionSet, LoadOptions, OperandData, Program,
    contract::{GoSlice, binary, canonical_json, execution_image_hash},
    contract_generated as wire,
    instance::{Instance, PollStatus},
    snapshot::HostData,
};
use std::sync::Arc;

#[rustfmt::skip]
#[allow(dead_code)]
#[path = "../../../testdata/asm/generated/ops.rs"]
mod ops;

const IMAGES: [&[u8]; 3] = [
    include_bytes!("../../../testdata/asm/o0.json"),
    include_bytes!("../../../testdata/asm/o1.json"),
    include_bytes!("../../../testdata/asm/o2.json"),
];

#[test]
fn library_instructions_reject_rehashed_contract_descriptor_and_query_changes() {
    use sha2::{Digest, Sha256};
    for variant in 0..3 {
        let mut image: wire::ExecutionImage = serde_json::from_slice(IMAGES[2]).unwrap();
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
            0 => pkg.instructions[0].fingerprint.clear(),
            1 => code.descriptors.extension[0].index = pkg.instructions.len() as u32,
            _ => code.descriptors.opset[0].ops = GoSlice(Some(vec!["unknown#op@1".into()])),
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
                "invalid_code"
            } else {
                "invalid_instruction"
            },
            "{err}"
        );
    }
}

#[test]
fn library_instructions_reject_slice_as_scalar() {
    let p = Arc::new(Program::load(IMAGES[2], Default::default()).unwrap());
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
fn library_and_standard_instructions_follow_load_and_instance_policies() {
    use ops::*;
    let set = InstructionSet::new([
        InstructionBinding {
            spec: INCREMENT_SPEC,
            execute: |f| {
                f.data_mut(0)[1] += 1;
                f.set_bits(0, u64::from(f.data(1)[0]));
            },
        },
        InstructionBinding {
            spec: RELAY_SPEC,
            execute: |f| {
                f.copy_bytes(0, 1, f.input(1).stride);
                let layout = f.input(1).elem.clone();
                for (i, field) in layout.fields.iter().enumerate() {
                    let offset = field.offset as usize;
                    let bytes = f.data(1)[offset..offset + field.layout.stride as usize].to_vec();
                    f.result(i).copy_from_slice(&bytes);
                }
            },
        },
        InstructionBinding {
            spec: INSPECT_SPEC,
            execute: |f| {
                let mut n = u64::from_le_bytes(f.data(1).try_into().unwrap());
                n += u64::from(f.data(0)[0])
                    + u64::from_le_bytes(f.data(2)[..8].try_into().unwrap()) * f.bits(3);
                f.data_mut(1).copy_from_slice(&n.to_le_bytes());
                let OperandData::Complex { real, imag } = *f.input(5).raw.data() else {
                    panic!()
                };
                f.set_complex(0, real + f32::from_bits(f.bits(4) as u32) as f64, imag);
                f.set_value(1, f.input(2).raw.clone());
            },
        },
        InstructionBinding {
            spec: SUM_U32_SPEC,
            execute: |f| {
                let n = f
                    .data(0)
                    .chunks_exact(f.input(0).stride)
                    .map(|p| u64::from(u32::from_le_bytes(p[..4].try_into().unwrap())))
                    .sum();
                f.set_bits(0, n)
            },
        },
        InstructionBinding {
            spec: MOVE_U32_SPEC,
            execute: |f| {
                f.copy_bytes(0, 1, f.data(1).len());
                f.set_bits(0, f.input(1).len as u64)
            },
        },
        InstructionBinding {
            spec: BUMP_N_SPEC,
            execute: |f| {
                let stride = f.input(0).stride;
                let offset = f
                    .input(0)
                    .elem
                    .fields
                    .iter()
                    .find(|field| field.name == "N")
                    .unwrap()
                    .offset as usize;
                let delta = f.bits(1) as u32;
                for row in f.data_mut(0).chunks_exact_mut(stride) {
                    let p = &mut row[offset..offset + 4];
                    let n = u32::from_le_bytes(p.try_into().unwrap());
                    p.copy_from_slice(&n.wrapping_add(delta).to_le_bytes())
                }
            },
        },
        InstructionBinding {
            spec: REPLACE_BYTE_SPEC,
            execute: |f| {
                let mut n = 0;
                let (old, next, stride) = (f.bits(1) as u8, f.bits(2) as u8, f.input(0).stride);
                for b in f.data_mut(0).iter_mut().step_by(stride) {
                    if *b == old {
                        *b = next;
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
                // Exercise raw and typed writes in both orders.
                f.result(0)[0] = 1;
                f.set_bits(0, (product >> 64) as u64);
                f.set_bits(1, 0);
                f.result(1).copy_from_slice(&(product as u64).to_le_bytes());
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
                let layout = f.input(1).elem.clone();
                for field in &layout.fields {
                    if !matches!(&*field.name, "V" | "P") {
                        continue;
                    }
                    let lo = field.offset as usize;
                    let range = lo..lo + field.layout.stride as usize;
                    let src = f.data(1)[range.clone()].to_vec();
                    f.data_mut(0)[range].copy_from_slice(&src);
                }
            },
        },
    ])
    .unwrap();
    for (level, bytes) in IMAGES.into_iter().enumerate() {
        let none = Some(Arc::<[String]>::default());
        let only_sum = Some(Arc::from([SUM_U32_SPEC.key.to_owned()]));
        for (instructions, load, instance, has_sum, has_find) in [
            (set.clone(), None, None, true, true),
            (InstructionSet::default(), None, None, false, true),
            (set.clone(), none.clone(), None, false, false),
            (set.clone(), None, none, false, false),
            (set.clone(), None, only_sum, true, false),
        ] {
            let program = Program::load(
                bytes,
                LoadOptions {
                    supported_extensions: load,
                    ..Default::default()
                },
            )
            .unwrap();
            let mut vm = Instance::with_options(
                Arc::new(program),
                &InstanceOptions {
                    instructions,
                    supported_extensions: instance,
                    ..Default::default()
                },
            )
            .unwrap();

            let both = has_sum && has_find;
            vm.start("available", &[]).unwrap();
            while vm.poll_steps(1).unwrap() == PollStatus::Running {}
            assert!(matches!(
                vm.snapshot_results(Default::default()).unwrap().roots[0].data,
                HostData::Bool(value) if value == both
            ));
            for (entry, expected) in [
                ("main", if has_sum { 106 } else { 6 }),
                ("mixed", if both { 58 } else { 0 }),
                ("references", if both { 34 } else { 0 }),
                ("relay", if both { 30 } else { 0 }),
                ("values", if both { 271 } else { 0 }),
                ("windows", if both { 455 } else { 0 }),
                ("aliased", if both { 1 } else { 0 }),
            ] {
                vm.start(entry, &[]).unwrap();
                while vm.poll_steps(1).unwrap() == PollStatus::Running {}
                assert_eq!(
                    vm.snapshot_results(Default::default()).unwrap().roots[0]
                        .integer()
                        .unwrap(),
                    expected,
                    "{entry} O{level} sum={has_sum} find={has_find}"
                );
            }
            if both && level == 0 {
                let target = Program::load(IMAGES[2], Default::default()).unwrap();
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
            for (entry, key, enabled, expected) in [
                ("find", "vm/asm/ops#find_byte@1", has_find, 2),
                ("large", SUM_U32_SPEC.key, has_sum, 7),
            ] {
                vm.start(entry, &[]).unwrap();
                if enabled {
                    while vm.poll_steps(10000).unwrap() == PollStatus::Running {}
                    assert_eq!(
                        vm.snapshot_results(Default::default()).unwrap().roots[0]
                            .integer()
                            .unwrap(),
                        expected
                    );
                } else {
                    let err = vm.poll_steps(10000).unwrap_err();
                    assert_eq!(err.code, "unavailable_operation", "{err}");
                    assert!(err.path.ends_with(key), "{err}");
                }
            }
            vm.close().unwrap();
        }
    }
}
