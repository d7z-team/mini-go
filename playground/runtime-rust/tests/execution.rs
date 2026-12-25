use mini_go::{
    Executor, InstanceOptions, contract,
    contract_generated::ExecutionImage,
    ffi::Cancellation,
    instance::{ExecutionLimits, Instance, PollStatus},
    loader::LoadLimits,
    program::Program,
};
use serde::Deserialize;
use std::sync::{Arc, OnceLock};

#[path = "support/execution_vectors.rs"]
mod execution_vectors;

#[derive(Deserialize)]
struct Vector {
    name: String,
    optimization: u8,
    image: Box<serde_json::value::RawValue>,
    result_integer: String,
}

#[test]
fn core_instance_preserves_its_extension_policy_across_patches() {
    let vectors = vectors();
    let load = |level, allowed| {
        let v = vectors
            .iter()
            .find(|v| v.name == "stdlib_asm_dispatch" && v.optimization == level)
            .unwrap();
        Arc::new(
            Program::load(
                v.image.get().as_bytes(),
                LoadLimits {
                    supported_extensions: allowed,
                    ..Default::default()
                },
            )
            .unwrap(),
        )
    };
    for (ops, expected) in [
        (vec![], 17),
        (vec!["vm/asm/ops#find_byte@1"], 2),
        (vec!["vm/asm/ops#sha256_compress@1"], 66),
        (
            vec!["vm/asm/ops#find_byte@1", "vm/asm/ops#sha256_compress@1"],
            41,
        ),
    ] {
        let base = load(0, None);
        let mut vm = Instance::with_operation_policy(
            base,
            ExecutionLimits::default(),
            Some(ops.into_iter().map(str::to_owned).collect()),
        )
        .unwrap();
        for level in [0, 1, 2] {
            if level != 0 {
                let allowed = (level == 1).then(Arc::default);
                let plan = vm.prepare_patch(load(level, allowed)).unwrap();
                vm.apply_patch(plan).unwrap();
            }
            vm.start("default", &[]).unwrap();
            while vm.poll_steps(1).unwrap() == PollStatus::Running {}
            assert_eq!(
                vm.snapshot_results(Default::default()).unwrap().roots[0]
                    .integer()
                    .unwrap(),
                if level == 1 { 17 } else { expected }
            );
        }
        vm.close().unwrap();
    }
}

#[test]
fn reflection_budget_failure_preserves_registered_metadata_until_close() {
    let vector = vectors()
        .iter()
        .find(|vector| vector.name == "stdlib_reflect_dynamic" && vector.optimization == 2)
        .unwrap();
    let program =
        Arc::new(Program::load(vector.image.get().as_bytes(), LoadLimits::default()).unwrap());
    for (limits, code, registered) in [
        (
            ExecutionLimits {
                max_dynamic_types: 1,
                ..Default::default()
            },
            "dynamic_type_limit",
            1,
        ),
        (
            ExecutionLimits {
                max_dynamic_type_bytes: 1,
                ..Default::default()
            },
            "dynamic_type_bytes_limit",
            0,
        ),
    ] {
        let mut instance = Instance::new(program.clone(), limits).unwrap();
        instance
            .start(&program.image().entries[0].name, &[])
            .unwrap();
        let error = loop {
            match instance.poll_steps(4096) {
                Ok(PollStatus::Running) => {}
                Err(error) => break error,
                status => panic!("expected reflection budget failure, got {status:?}"),
            }
        };
        assert_eq!(error.code, code);
        assert_eq!(instance.stats().dynamic_types, registered);
        assert_eq!(instance.stats().dynamic_type_bytes == 0, registered == 0);
        instance.close().unwrap();
        assert_eq!(instance.stats().dynamic_types, 0);
        assert_eq!(instance.stats().dynamic_type_bytes, 0);
        assert_eq!(instance.heap_stats().live_bytes, 0);
    }
}

#[test]
fn reflection_callbacks_run_through_the_public_parallel_runtime() {
    for vector in vectors().iter().filter(|vector| {
        vector.optimization == 2
            && matches!(
                vector.name.as_str(),
                "stdlib_reflect_select" | "stdlib_reflect_callback_recover"
            )
    }) {
        let program =
            Arc::new(Program::load(vector.image.get().as_bytes(), LoadLimits::default()).unwrap());
        for workers in [1, 2] {
            let executor = Executor::new(workers).unwrap();
            let instance = program
                .clone()
                .instantiate(InstanceOptions {
                    parallelism: workers,
                    executor: Some(executor.clone()),
                    ..Default::default()
                })
                .unwrap();
            let execution = instance
                .start(&program.image().entries[0].name, &[])
                .unwrap();
            let result = execution.wait(&Cancellation::default()).unwrap();
            let mini_go::snapshot::HostData::Integer(value) = result.roots[0].data else {
                panic!("{} returned a non-integer result", vector.name);
            };
            assert_eq!(value.to_string(), vector.result_integer, "{}", vector.name);
            execution.wait_scope(&Cancellation::default()).unwrap();
            instance.shutdown(&Cancellation::default()).unwrap();
            executor.shutdown(&Cancellation::default()).unwrap();
        }
    }
}

fn vectors() -> &'static [Vector] {
    static VECTORS: OnceLock<Vec<Vector>> = OnceLock::new();
    VECTORS.get_or_init(|| {
        let vectors: Vec<Vector> = execution_vectors::load();
        let expected: std::collections::BTreeMap<String, String> = serde_json::from_slice(
            include_bytes!("../../../testdata/runtime/execution_expected.json"),
        )
        .unwrap();
        for vector in &vectors {
            assert_eq!(
                expected.get(&vector.name),
                Some(&vector.result_integer),
                "independent expectation: {}",
                vector.name
            );
        }
        vectors
    })
}

#[test]
fn executes_go_compiler_images_at_every_optimization_level() {
    for vector in vectors() {
        eprintln!("{} O{}", vector.name, vector.optimization);
        let program = Arc::new(
            Program::load(vector.image.get().as_bytes(), LoadLimits::default()).unwrap_or_else(
                |error| panic!("{} O{}: {error}", vector.name, vector.optimization),
            ),
        );
        let entry = program.image().entries[0].name.clone();
        let mut instance = Instance::new(program, ExecutionLimits::default()).unwrap();
        let has_globals = instance.heap_stats().live_objects != 0;
        // Exercise precise polling and a warm instance with a larger quantum.
        for quantum in [1, 64] {
            instance.start(&entry, &[]).unwrap();
            loop {
                let status = instance.poll_steps(quantum).unwrap_or_else(|error| {
                    panic!("{} O{}: {error}", vector.name, vector.optimization)
                });
                if status == PollStatus::Running {
                    continue;
                }
                assert_eq!(status, PollStatus::Ready, "fixture must not deadlock");
                break;
            }
            assert_eq!(
                instance.snapshot_results(Default::default()).unwrap().roots[0]
                    .integer()
                    .unwrap()
                    .to_string(),
                vector.result_integer,
                "{} O{}",
                vector.name,
                vector.optimization
            );
            loop {
                let status = instance.poll_background(64).unwrap();
                if status == PollStatus::Running {
                    continue;
                }
                assert_eq!(status, PollStatus::Ready, "background task must terminate");
                break;
            }
            if !has_globals {
                instance.collect_garbage().unwrap();
                assert_eq!(
                    instance.heap_stats().live_objects,
                    0,
                    "temporary slots and cycles must be reclaimed"
                );
            }
        }
        instance.close().unwrap();
        assert_eq!(instance.heap_stats().live_bytes, 0);
    }
}

#[test]
fn fixed_programs_preserve_globals_and_patch_failure_keeps_revision() {
    for name in ["typed_places", "optimization_calls"] {
        let vector = vectors()
            .iter()
            .find(|v| v.name == name && v.optimization == 2)
            .unwrap_or_else(|| panic!("missing O2 vector {name}"));
        let mut image: ExecutionImage = serde_json::from_str(vector.image.get()).unwrap();
        image.code_mode = 0;
        image.hash = contract::execution_image_hash(&image);
        let program = Arc::new(
            Program::load(
                &contract::canonical_json(&image).unwrap(),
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
fn polling_budget_and_cancellation_preserve_instance_lifecycle() {
    let vector = vectors()
        .iter()
        .find(|vector| vector.name == "arithmetic")
        .unwrap();
    let program =
        Arc::new(Program::load(vector.image.get().as_bytes(), LoadLimits::default()).unwrap());
    let entry = program.image().entries[0].name.clone();
    let mut instance = Instance::new(
        program,
        ExecutionLimits {
            max_steps: 10,
            ..ExecutionLimits::default()
        },
    )
    .unwrap();
    let idle_objects = instance.heap_stats().live_objects;
    instance.start(&entry, &[]).unwrap();
    assert_eq!(instance.poll_steps(0).unwrap(), PollStatus::Running);
    assert_eq!(instance.steps(), 0);
    assert_eq!(instance.poll_steps(3).unwrap(), PollStatus::Running);
    assert_eq!(instance.steps(), 3);
    instance.cancel().unwrap();
    assert_eq!(instance.heap_stats().live_objects, idle_objects);
    instance.start(&entry, &[]).unwrap();
    assert_eq!(instance.poll_steps(11).unwrap_err().code, "step_limit");
    assert_eq!(instance.steps(), 13);
    assert_eq!(instance.heap_stats().live_objects, idle_objects);
    instance.start(&entry, &[]).unwrap();
    assert_eq!(instance.poll_steps(2).unwrap(), PollStatus::Running);
    instance.cancel().unwrap();
    assert_eq!(instance.poll_steps(1).unwrap(), PollStatus::Ready);
    instance.close().unwrap();
    assert_eq!(instance.start(&entry, &[]).unwrap_err().code, "closed");
}
