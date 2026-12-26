mod support;

use mini_go::{
    HostValue,
    instance::{ExecutionLimits, Instance, PollStatus},
    loader::LoadLimits,
    program::Program,
};
use serde_json::json;
use std::sync::Arc;

#[test]
fn entry_admission_counts_background_tasks_after_root_completion() {
    let boolean = json!({"kind":3,"primitive":1});
    let integer = json!({"kind":3,"primitive":3});
    let callable = json!({"kind":10,"node":"action"});
    let channel = json!({"kind":9,"node":"channel"});
    let mut worker = Vec::new();
    // Keep the worker private for one complete scheduling quantum. The parent
    // then completes before the worker reaches its second spawn.
    for _ in 0..256 {
        worker.push(("zero", json!({"type":boolean}), json!({"outputs":[0]})));
        worker.push(("jump", json!({}), json!({"release":[0]})));
    }
    worker.extend([
        (
            "make_closure",
            json!({"function":"child"}),
            json!({"outputs":[1]}),
        ),
        (
            "spawn",
            json!({"arg_count":0}),
            json!({"inputs":[[0,1]],"release":[1]}),
        ),
        ("zero", json!({"type":channel}), json!({"outputs":[2]})),
        (
            "waitable_recv",
            json!({}),
            json!({"inputs":[[0,2]],"outputs":[3],"release":[2]}),
        ),
        ("jump", json!({}), json!({"release":[3]})),
    ]);
    let worker = support::micro_code(json!([boolean, callable, channel, integer]), &worker);
    let main = support::micro_code(
        json!([callable]),
        &[
            (
                "make_closure",
                json!({"function":"worker"}),
                json!({"outputs":[0]}),
            ),
            (
                "spawn",
                json!({"arg_count":0}),
                json!({"inputs":[[0,0]],"release":[0]}),
            ),
            ("return", json!({"result_count":0}), json!({})),
        ],
    );
    let child = support::micro_code(
        json!([channel, integer]),
        &[
            ("zero", json!({"type":channel}), json!({"outputs":[0]})),
            (
                "waitable_recv",
                json!({}),
                json!({"inputs":[[0,0]],"outputs":[1],"release":[0]}),
            ),
            ("jump", json!({}), json!({"release":[1]})),
        ],
    );
    let image = support::image(json!({
        "type_table":{"nodes":[{"id":"action","kind":10,"signature":{}},{"id":"channel","kind":9,"direction":1,"elem":integer}]},
        "functions":[
            {"id":"fn.Main","code":main},
            {"id":"worker","code":worker},
            {"id":"child","code":child}
        ]
    }));
    let program = Arc::new(Program::load(&image, LoadLimits::default()).unwrap());
    let mut instance = Instance::new(
        program,
        ExecutionLimits {
            max_tasks: 2,
            ..ExecutionLimits::default()
        },
    )
    .unwrap();
    instance.start("default", &[]).unwrap();
    assert_eq!(instance.poll_steps(1000).unwrap(), PollStatus::Ready);
    assert_eq!(instance.poll_background(1000).unwrap(), PollStatus::Pending);
    assert_eq!(instance.stats().blocked_tasks, 2);
    let before = instance.heap_stats();
    assert_eq!(
        instance.start("default", &[]).unwrap_err().code,
        "task_limit"
    );
    assert_eq!(
        instance.heap_stats().total_allocated_bytes,
        before.total_allocated_bytes
    );
    assert_eq!(instance.stats().blocked_tasks, 2);
    instance.close().unwrap();
    assert_eq!(instance.heap_stats().live_objects, 0);
}

#[test]
fn backing_capacity_overflow_returns_a_resource_error() {
    for primitive in [3, 9] {
        let code = support::micro_code(
            json!([{"kind":3,"primitive":3},{"kind":5,"node":"slice"}]),
            &[
                (
                    "convert",
                    json!({}),
                    json!({"inputs":[[1,"length"]],"outputs":[0]}),
                ),
                (
                    "make_slice",
                    json!({"type":{"kind":5,"node":"slice"}}),
                    json!({"inputs":[[0,0]],"outputs":[1],"release":[0]}),
                ),
                ("jump", json!({}), json!({"release":[1]})),
            ],
        );
        let image = support::image(json!({
            "type_table":{"nodes":[{"id":"slice","kind":5,"elem":{"kind":3,"primitive":primitive}}]},
            "constants":[{"id":"length","type":{"kind":3,"primitive":3},"value":i64::MAX}],
            "functions":[{"id":"fn.Main","code":code}]
        }));
        let program = Arc::new(Program::load(&image, LoadLimits::default()).unwrap());
        let mut instance = Instance::new(
            program,
            ExecutionLimits {
                max_guest_bytes: u64::MAX,
                max_boundary_elements: usize::MAX,
                ..ExecutionLimits::default()
            },
        )
        .unwrap();
        let idle_bytes = instance.heap_stats().live_bytes;
        instance.start("default", &[]).unwrap();
        assert_eq!(instance.poll_steps(2).unwrap_err().code, "allocation_limit");
        assert_eq!(instance.heap_stats().live_bytes, idle_bytes);
        instance.close().unwrap();
    }
}

#[test]
fn concatenation_and_snapshot_use_their_own_storage_budgets() {
    let string = json!({"kind":3,"primitive":2});
    let code = support::micro_code(
        json!([string, string, string]),
        &[
            (
                "convert",
                json!({}),
                json!({"inputs":[[1,"left"]],"outputs":[0]}),
            ),
            (
                "convert",
                json!({}),
                json!({"inputs":[[1,"right"]],"outputs":[1]}),
            ),
            (
                "binary",
                json!({"operator":"+"}),
                json!({"inputs":[[0,0],[0,1]],"outputs":[2],"release":[0,1]}),
            ),
            (
                "return",
                json!({"result_count":1}),
                json!({"inputs":[[0,2]],"release":[2]}),
            ),
        ],
    );
    let image = support::image(json!({
        "constants":[{"id":"left","type":{"kind":3,"primitive":2},"value":"ab"},
            {"id":"right","type":{"kind":3,"primitive":2},"value":"cd"}],
        "functions":[{"id":"fn.Main","signature":{"results":[string]},"code":code}]
    }));
    let program = Arc::new(Program::load(&image, LoadLimits::default()).unwrap());
    let mut instance = Instance::new(
        program,
        ExecutionLimits {
            max_boundary_bytes: 3,
            ..ExecutionLimits::default()
        },
    )
    .unwrap();
    instance.start("default", &[]).unwrap();
    assert_eq!(instance.poll_steps(4).unwrap(), PollStatus::Ready);
    let error = instance
        .snapshot_results(mini_go::snapshot::SnapshotLimits {
            max_bytes: 3,
            ..Default::default()
        })
        .unwrap_err();
    assert_eq!(error.code, "snapshot_limit");
    let snapshot = instance.snapshot_results(Default::default()).unwrap();
    assert_eq!(snapshot.bytes(&snapshot.roots[0]).unwrap(), b"abcd");
    instance.close().unwrap();
    assert_eq!(instance.heap_stats().live_bytes, 0);
}

#[test]
fn surviving_tasks_keep_their_scope_budget_across_new_invocations() {
    let integer = json!({"kind":3,"primitive":3});
    let main = support::micro_code(
        json!([{"kind":10,"node":"action"},integer]),
        &[
            (
                "make_closure",
                json!({"function":"worker"}),
                json!({"outputs":[0]}),
            ),
            (
                "spawn",
                json!({"arg_count":0}),
                json!({"inputs":[[0,0]],"release":[0]}),
            ),
            (
                "convert",
                json!({}),
                json!({"inputs":[[1,"answer"]],"outputs":[1]}),
            ),
            (
                "return",
                json!({"result_count":1}),
                json!({"inputs":[[0,1]],"release":[1]}),
            ),
        ],
    );
    let worker = support::micro_code(json!([]), &[("jump", json!({"target":0}), json!({}))]);
    let quick = support::micro_code(
        json!([integer]),
        &[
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
        ],
    );
    // 128 prepared integer lanes alone consume the 1024-byte limit.
    let failing_locals = (0..128)
        .map(|index| json!({"id":format!("slot{index}"),"type":{"kind":3,"primitive":3}}))
        .collect::<Vec<_>>();
    let image = support::image(json!({
        "type_table":{"nodes":[{"id":"action","kind":10,"signature":{}}]},
        "constants":[{"id":"answer","type":{"kind":3,"primitive":3},"value":42}],
        "functions":[
            {"id":"fn.Main","signature":{"results":[integer]},"code":main},
            {"id":"worker","code":worker},
            {"id":"quick","signature":{"results":[integer]},"code":quick},
            {"id":"large","locals":failing_locals,"code":{"descriptors":{}}}
        ]
    }));
    let mut image: mini_go::contract_generated::ExecutionImage =
        serde_json::from_slice(&image).unwrap();
    image.entries.0.as_mut().unwrap().push(
        serde_json::from_value(json!({"name":"quick","module_path":"test","function_id":"quick"}))
            .unwrap(),
    );
    image.entries.0.as_mut().unwrap().push(
        serde_json::from_value(json!({"name":"large","module_path":"test","function_id":"large"}))
            .unwrap(),
    );
    image.hash.clear();
    image.hash = mini_go::contract::execution_image_hash(&image);
    let program = Arc::new(
        Program::load(
            &mini_go::contract::canonical_json(&image).unwrap(),
            LoadLimits::default(),
        )
        .unwrap(),
    );
    let mut instance = Instance::new(
        program,
        ExecutionLimits {
            max_steps: 548,
            max_guest_bytes: 1024,
            ..ExecutionLimits::default()
        },
    )
    .unwrap();
    for entry in ["default", "quick"] {
        instance.start(entry, &[]).unwrap();
        assert_eq!(instance.poll_steps(548).unwrap(), PollStatus::Ready);
        assert_eq!(
            instance.snapshot_results(Default::default()).unwrap().roots[0]
                .integer()
                .unwrap(),
            42
        );
        // Failed admission may collect garbage left by a completed call.
        // Compare retained storage at the same explicit collection boundary.
        let before = instance.collect_garbage().unwrap();
        assert_eq!(
            instance
                .start("quick", &[mini_go::HostValue::int(1)])
                .unwrap_err()
                .code,
            "invalid_call"
        );
        assert_eq!(
            instance.start("large", &[]).unwrap_err().code,
            "allocation_limit"
        );
        assert_eq!(
            instance.snapshot_results(Default::default()).unwrap().roots[0]
                .integer()
                .unwrap(),
            42
        );
        let after = instance.collect_garbage().unwrap();
        assert_eq!(after.live_objects, before.live_objects);
        assert_eq!(after.live_bytes, before.live_bytes);
        assert!(after.total_allocated_bytes >= before.total_allocated_bytes);
        assert!(after.peak_bytes <= 1024);
    }
    // The child owns a full 512-step quantum, independent of the parent's two
    // spawn instructions. Main executes four instructions and quick two.
    assert_eq!(instance.steps(), 512 + 4 + 2);
    assert_eq!(instance.poll_background(100).unwrap(), PollStatus::Ready);
    assert_eq!(instance.steps(), 550);
    assert_eq!(
        instance.heap_stats().live_bytes,
        mini_go::contract_generated::STORAGE_RECORD_HEADER
    );
    instance.start("quick", &[]).unwrap();
    assert_eq!(instance.poll_steps(2).unwrap(), PollStatus::Ready);
    assert_eq!(
        instance.snapshot_results(Default::default()).unwrap().roots[0]
            .integer()
            .unwrap(),
        42
    );
    instance.close().unwrap();
}

#[test]
fn named_string_conversion_preserves_binary_bytes_and_detached_results() {
    let named = json!({"kind":4,"named":{"module_path":"test","decl_id":"Tag"}});
    let string = json!({"kind":3,"primitive":2});
    let code = support::micro_code(
        json!([named, string, string, string]),
        &[
            ("load_local", json!({"local":"tag"}), json!({"outputs":[0]})),
            (
                "convert",
                json!({"type":string}),
                json!({"inputs":[[0,0]],"outputs":[1],"release":[0]}),
            ),
            (
                "convert",
                json!({}),
                json!({"inputs":[[1,"suffix"]],"outputs":[2]}),
            ),
            (
                "binary",
                json!({"operator":"+"}),
                json!({"inputs":[[0,1],[0,2]],"outputs":[3],"release":[1,2]}),
            ),
            (
                "return",
                json!({"result_count":1}),
                json!({"inputs":[[0,3]],"release":[3]}),
            ),
        ],
    );
    let image = support::image(json!({
        "type_table":{"nodes":[
            {"id":"tag","kind":4,"identity":{"module_path":"test","decl_id":"Tag"},"underlying":{"kind":3,"primitive":2}}
        ]},
        "constants":[{"id":"suffix","type":{"kind":3,"primitive":2},"value":"!"}],
        "functions":[{"id":"fn.Main","signature":{"params":[{"type":named}],"results":[string]},"locals":[{"id":"tag","type":named}],"code":code}]
    }));
    let program = Arc::new(Program::load(&image, LoadLimits::default()).unwrap());
    let mut instance = Instance::new(program, ExecutionLimits::default()).unwrap();
    let argument = mini_go::HostValue::string(vec![255, 0, 128]);
    instance
        .start("default", std::slice::from_ref(&argument))
        .unwrap();
    assert_eq!(instance.poll_steps(10).unwrap(), PollStatus::Ready);
    let result = instance.snapshot_results(Default::default()).unwrap();
    instance.close().unwrap();
    assert_eq!(
        result.bytes(&result.roots[0]).unwrap(),
        vec![255, 0, 128, b'!']
    );
    if let mini_go::snapshot::HostData::String(bytes) = &argument.data {
        assert_eq!(bytes, &[255, 0, 128]);
    } else {
        panic!("expected original string");
    }
}

#[test]
fn invalid_binary_entry_reclaims_its_argument_and_closed_start_allocates_nothing() {
    let image = support::image(json!({"functions":[{"id":"fn.Main","code":{"descriptors":{}}}]}));
    let program = Arc::new(Program::load(&image, LoadLimits::default()).unwrap());
    let mut instance = Instance::new(program, ExecutionLimits::default()).unwrap();
    let idle_bytes = instance.heap_stats().live_bytes;
    assert!(
        instance
            .start("missing", &[HostValue::bytes([0, 255])])
            .is_err()
    );
    assert_eq!(instance.heap_stats().live_bytes, idle_bytes);
    instance.close().unwrap();
    let allocated = instance.heap_stats().total_allocated_bytes;
    assert_eq!(
        instance
            .start("default", &[HostValue::bytes([1, 2])])
            .unwrap_err()
            .code,
        "closed"
    );
    assert_eq!(instance.heap_stats().total_allocated_bytes, allocated);
    assert_eq!(instance.heap_stats().live_objects, 0);
}

#[test]
fn root_task_and_frame_admission_is_atomic() {
    let code = support::micro_code(
        json!([]),
        &[("return", json!({"result_count": 0}), json!({}))],
    );
    let image = support::image(json!({
        "functions": [{"id": "fn.Main", "code": code}]
    }));
    let program = Arc::new(Program::load(&image, LoadLimits::default()).unwrap());
    let mut instance = Instance::new(
        program,
        ExecutionLimits {
            // Current revision anchor + task + empty frame, one byte short.
            max_guest_bytes: mini_go::contract_generated::STORAGE_RECORD_HEADER
                + mini_go::contract_generated::STORAGE_CONTROL_RECORD
                + mini_go::contract_generated::STORAGE_FRAME_HEADER
                - 1,
            ..ExecutionLimits::default()
        },
    )
    .unwrap();
    instance.collect_garbage().unwrap();
    let before = instance.memory_stats();
    for _ in 0..3 {
        assert_eq!(
            instance.start("default", &[]).unwrap_err().code,
            "allocation_limit"
        );
        assert_eq!(instance.memory_stats(), before);
    }
    instance.close().unwrap();
}

#[test]
fn nested_array_layout_fails_within_budget_before_materialization() {
    let code = support::micro_code(
        json!([{"kind":6,"node":"outer"}]),
        &[
            (
                "load_local",
                json!({"local":"large"}),
                json!({"outputs":[0]}),
            ),
            ("jump", json!({}), json!({"release":[0]})),
        ],
    );
    let image = support::image(json!({
        "type_table":{"nodes":[
            {"id":"inner","kind":6,"length":1000000,"elem":{"kind":3,"primitive":3}},
            {"id":"outer","kind":6,"length":1000000,"elem":{"kind":6,"node":"inner"}}
        ]},
        "functions":[{"id":"fn.Main","locals":[{"id":"large","type":{"kind":6,"node":"outer"}}],
            "code":code}]
    }));
    let program = Arc::new(Program::load(&image, LoadLimits::default()).unwrap());
    let mut instance = Instance::new(
        program,
        ExecutionLimits {
            max_guest_bytes: 1024,
            ..ExecutionLimits::default()
        },
    )
    .unwrap();
    let idle_bytes = instance.heap_stats().live_bytes;
    instance.start("default", &[]).unwrap();
    assert_eq!(instance.poll_steps(1).unwrap_err().code, "allocation_limit");
    assert_eq!(instance.heap_stats().live_bytes, idle_bytes);
    assert!(instance.heap_stats().peak_bytes <= 1024);
    instance.close().unwrap();
}

#[test]
fn unused_array_slots_do_not_materialize_their_layout() {
    let code = support::micro_code(
        json!([{"kind":3,"primitive":3}]),
        &[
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
        ],
    );
    let image = support::image(json!({
        "type_table":{"nodes":[{"id":"large","kind":6,"length":1024,"elem":{"kind":3,"primitive":3}}]},
        "constants":[{"id":"answer","type":{"kind":3,"primitive":3},"value":42}],
        "functions":[{"id":"fn.Main","signature":{"results":[{"kind":3,"primitive":3}]},
            "locals":[{"id":"unused","type":{"kind":6,"node":"large"}}],"code":code}]
    }));
    let program = Arc::new(Program::load(&image, LoadLimits::default()).unwrap());
    let mut instance = Instance::new(
        program,
        ExecutionLimits {
            max_guest_bytes: 1024,
            ..ExecutionLimits::default()
        },
    )
    .unwrap();
    instance.start("default", &[]).unwrap();
    assert_eq!(instance.poll_steps(2).unwrap(), PollStatus::Ready);
    assert_eq!(
        instance.snapshot_results(Default::default()).unwrap().roots[0]
            .integer()
            .unwrap(),
        42
    );
    instance.close().unwrap();
    assert_eq!(instance.heap_stats().live_bytes, 0);
}

#[test]
fn unrecovered_guest_panic_faults_the_instance_and_releases_frames() {
    let code = support::micro_code(
        json!([{"kind":3,"primitive":2}]),
        &[
            (
                "convert",
                json!({}),
                json!({"inputs":[[1,"message"]],"outputs":[0]}),
            ),
            ("panic", json!({}), json!({"inputs":[[0,0]],"release":[0]})),
        ],
    );
    let image = support::image(json!({
        "constants": [{"id": "message", "type": {"kind": 3, "primitive": 2}, "value": {"bytes": "ZmFpbHVyZf8A"}}],
        "functions": [{"id": "fn.Main", "code":code}]
    }));
    let program = Arc::new(Program::load(&image, LoadLimits::default()).unwrap());
    let entry = program.image().entries[0].name.clone();
    let mut instance = Instance::new(program, ExecutionLimits::default()).unwrap();
    let idle_bytes = instance.heap_stats().live_bytes;
    instance.start(&entry, &[]).unwrap();
    assert_eq!(instance.poll_steps(1).unwrap(), PollStatus::Running);
    let error = instance.poll_steps(2).unwrap_err();
    assert_eq!(error.code, "panic");
    assert_eq!(error.message, r#""failure\xff\x00""#);
    assert_eq!(instance.heap_stats().live_bytes, idle_bytes);
    assert_eq!(instance.start(&entry, &[]).unwrap_err().code, "faulted");
    instance.close().unwrap();
    instance.close().unwrap();
}
