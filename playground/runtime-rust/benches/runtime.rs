//! Fixed workloads; counts are observations, not machine-dependent pass limits.
use mini_go::{
    Executor, HostValue, InstanceOptions, LoadOptions, Program,
    contract_generated::Instruction,
    ffi::Cancellation,
    instance::{ExecutionLimits, Instance, PollStatus},
    loader::DecodedImage,
    snapshot::HostData,
};
use serde_json::json;
use std::{
    alloc::{GlobalAlloc, Layout, System},
    collections::BTreeMap,
    sync::{
        Arc,
        atomic::{AtomicU64, Ordering},
    },
    time::Instant,
};

#[path = "../tests/support/mod.rs"]
mod support;

struct CountingAllocator;
static ALLOCATIONS: AtomicU64 = AtomicU64::new(0);
static BYTES: AtomicU64 = AtomicU64::new(0);

// This standalone benchmark is single-threaded. The allocator delegates storage
// and layout ownership unchanged to System; only successful requests are counted.
unsafe impl GlobalAlloc for CountingAllocator {
    unsafe fn alloc(&self, layout: Layout) -> *mut u8 {
        let pointer = unsafe { System.alloc(layout) };
        if !pointer.is_null() {
            ALLOCATIONS.fetch_add(1, Ordering::Relaxed);
            BYTES.fetch_add(layout.size() as u64, Ordering::Relaxed);
        }
        pointer
    }
    unsafe fn dealloc(&self, pointer: *mut u8, layout: Layout) {
        unsafe { System.dealloc(pointer, layout) }
    }
    unsafe fn alloc_zeroed(&self, layout: Layout) -> *mut u8 {
        let pointer = unsafe { System.alloc_zeroed(layout) };
        if !pointer.is_null() {
            ALLOCATIONS.fetch_add(1, Ordering::Relaxed);
            BYTES.fetch_add(layout.size() as u64, Ordering::Relaxed);
        }
        pointer
    }
    unsafe fn realloc(&self, pointer: *mut u8, layout: Layout, size: usize) -> *mut u8 {
        let next = unsafe { System.realloc(pointer, layout, size) };
        if !next.is_null() {
            ALLOCATIONS.fetch_add(1, Ordering::Relaxed);
            BYTES.fetch_add(size as u64, Ordering::Relaxed);
        }
        next
    }
}

#[global_allocator]
static ALLOCATOR: CountingAllocator = CountingAllocator;

fn run(name: &str, image: &[u8], expected: i64, profile: bool) {
    let program = Arc::new(Program::load(image, LoadOptions::default()).unwrap());
    let mut instance = Instance::new(program, ExecutionLimits::default()).unwrap();
    if profile {
        instance.start_profile(4096, 128).unwrap();
    }
    for iteration in 0..2 {
        if iteration == 1 {
            ALLOCATIONS.store(0, Ordering::Relaxed);
            BYTES.store(0, Ordering::Relaxed);
        }
        let before = Instant::now();
        let start_steps = instance.steps();
        let heap = instance.heap_stats();
        // A separate warmed batch excludes loading and initial frame allocation.
        let repetitions = if iteration == 1 { 100 } else { 1 };
        for _ in 0..repetitions {
            instance.start("default", &[HostValue::int(1000)]).unwrap();
            let mut budget = 100_000;
            loop {
                let quantum = budget.min(1024);
                assert_ne!(quantum, 0, "bounded benchmark work");
                budget -= quantum;
                match instance.poll_steps(quantum).unwrap() {
                    PollStatus::Running => {}
                    PollStatus::Ready => break,
                    status => panic!("unexpected benchmark state: {status:?}"),
                }
            }
            assert_eq!(
                instance.snapshot_results(Default::default()).unwrap().roots[0]
                    .integer()
                    .unwrap(),
                expected
            );
        }
        if iteration == 1 {
            let allocations = ALLOCATIONS.load(Ordering::Relaxed);
            let bytes = BYTES.load(Ordering::Relaxed);
            let after = instance.heap_stats();
            let elapsed = before.elapsed().as_secs_f64();
            let steps = instance.steps() - start_steps;
            println!(
                "{}",
                json!({"workload":name,"mode":if profile {"sampled"} else {"normal"},"calls":100,"elapsed_s":elapsed,"steps":steps,"steps_s":steps as f64/elapsed,"allocations":allocations,"allocated_bytes":bytes,"guest_allocated_bytes":after.total_allocated_bytes-heap.total_allocated_bytes,"collections":after.collections-heap.collections})
            );
        }
    }
    if !profile {
        instance.start_profile(1, 100_000).unwrap();
        let before = instance.steps();
        instance.start("default", &[HostValue::int(1000)]).unwrap();
        while instance.poll_steps(1024).unwrap() != PollStatus::Ready {}
        assert_eq!(
            instance.snapshot_results(Default::default()).unwrap().roots[0]
                .integer()
                .unwrap(),
            expected
        );
        report_exact_profile(name, image, &instance, instance.steps() - before);
    }
    instance.close().unwrap();
}

fn report_exact_profile(name: &str, image: &[u8], vm: &Instance, steps: u64) {
    let profile = vm.profile();
    assert_eq!(profile.dropped, 0);
    let decoded = DecodedImage::decode(image, LoadOptions::default()).unwrap();
    let mut executable_costs = BTreeMap::new();
    for (module, artifact) in decoded.artifacts() {
        for function in artifact.functions.iter() {
            if let Some(code) = &function.code {
                // Profile PCs index executable instructions; labels occupy no PC.
                let costs: Vec<_> = code
                    .instructions
                    .iter()
                    .filter_map(|word| {
                        let op = code
                            .descriptors
                            .instruction(word.op, word.descriptor)
                            .unwrap();
                        (!matches!(op, Instruction::Label(_))).then_some(u64::from(word.cost))
                    })
                    .collect();
                executable_costs.insert((module.as_str(), function.id.as_str()), costs);
            }
        }
    }
    let mut opcode_dispatches = BTreeMap::<String, u64>::new();
    let mut function_steps = BTreeMap::<String, u64>::new();
    for sample in profile.samples {
        let cost = executable_costs[&(sample.module.as_str(), sample.function.as_str())][sample.pc];
        *opcode_dispatches.entry(sample.opcode).or_default() += sample.count;
        *function_steps
            .entry(format!("{}::{}", sample.module, sample.function))
            .or_default() += sample.count * cost;
    }
    assert_eq!(function_steps.values().sum::<u64>(), steps);
    println!(
        "{}",
        json!({"workload":name,"mode":"exact","steps":steps,"dispatches":opcode_dispatches.values().sum::<u64>(),"opcodes":opcode_dispatches,"function_steps":function_steps})
    );
}

fn main() {
    let contract: serde_json::Value =
        serde_json::from_str(mini_go::contract_generated::CONTRACT_JSON).unwrap();
    let operation = |name: &str, descriptor, operands| {
        let opcode = contract["spec"]["opcodes"]
            .as_array()
            .unwrap()
            .iter()
            .position(|entry| entry["op"] == name)
            .unwrap()
            + 1;
        json!([opcode, descriptor, operands, 1])
    };
    let integer = json!({"kind":3,"primitive":3});
    let mut instructions = Vec::new();
    for _ in 0..1000 {
        instructions.extend([
            operation("load_local", 0, 0),
            operation("store_local", 0, 1),
        ]);
    }
    instructions.extend([operation("load_local", 0, 0), operation("return", 0, 1)]);
    let scalar = support::image(json!({"functions":[{
        "id":"fn.Main",
        "signature":{"params":[{"type":{"kind":3,"primitive":3}}],"results":[{"kind":3,"primitive":3}]},
        "locals":[{"id":"n","type":{"kind":3,"primitive":3}}],
        "code":{"types":[integer], "instructions":instructions,
            "descriptors":{"local":[{"local":"n"}],"return":[{"result_count":1}]},
            "operands":[{"outputs":[0]},{"inputs":[[0,0]],"release":[0]}]}
    }]}));
    run("scalar-slots", &scalar, 1000, false);
    let program = Arc::new(Program::load(&scalar, LoadOptions::default()).unwrap());
    let executor = Executor::new(1).unwrap();
    let shared_instance = program
        .instantiate(InstanceOptions {
            parallelism: 1,
            executor: Some(executor.clone()),
            ..Default::default()
        })
        .unwrap();
    let cancel = Cancellation::default();
    for _ in 0..10 {
        let execution = shared_instance
            .start("default", &[HostValue::int(1000)])
            .unwrap();
        execution.wait(&cancel).unwrap();
    }
    let before_steps = shared_instance.stats().executed_steps;
    ALLOCATIONS.store(0, Ordering::Relaxed);
    BYTES.store(0, Ordering::Relaxed);
    let started = Instant::now();
    for _ in 0..1000 {
        let execution = shared_instance
            .start("default", &[HostValue::int(1000)])
            .unwrap();
        let result = execution.wait(&cancel).unwrap();
        assert!(matches!(&result.roots[0].data, HostData::Integer(1000)));
    }
    let elapsed = started.elapsed().as_secs_f64();
    let allocations = ALLOCATIONS.load(Ordering::Relaxed);
    let bytes = BYTES.load(Ordering::Relaxed);
    let steps = shared_instance.stats().executed_steps - before_steps;
    println!(
        "{}",
        json!({"workload":"shared-scalar-slots","mode":"normal","calls":1000,"elapsed_s":elapsed,"steps":steps,"steps_s":steps as f64/elapsed,"allocations":allocations,"allocated_bytes":bytes})
    );
    shared_instance.shutdown(&cancel).unwrap();
    executor.shutdown(&cancel).unwrap();
    run("sparse-profile", &scalar, 1000, true);
    let mut calls = Vec::new();
    for _ in 0..1000 {
        calls.extend([
            operation("call_direct", 0, 0),
            operation("store_local", 0, 1),
        ]);
    }
    calls.push(operation("return", 0, 2));
    let tiny_artifact = json!({"functions":[
        {"id":"fn.Main","signature":{"params":[{"type":integer}],"results":[integer]},"locals":[{"id":"n","type":integer}],
            "code":{"types":[integer],"instructions":calls,
                "descriptors":{"call":[{"function":"Id","arg_count":1,"result_count":1}],"local":[{"local":"n"}],"return":[{"result_count":1}]},
                "operands":[{"inputs":[[2,0]],"outputs":[0]},{"inputs":[[0,0]],"release":[0]},{"inputs":[[2,0]]}]}},
        {"id":"Id","signature":{"params":[{"type":integer}],"results":[integer]},"locals":[{"id":"n","type":integer}],
            "code":{"instructions":[operation("return",0,0)],"descriptors":{"return":[{"result_count":1}]},"operands":[{"inputs":[[2,0]]}]}}
    ]});
    run(
        "tiny-call",
        &support::image(tiny_artifact.clone()),
        1000,
        false,
    );
    let mut nested_call = tiny_artifact.clone();
    let mut target = nested_call["functions"][1].clone();
    target["id"] = json!("CallTarget");
    nested_call["functions"]
        .as_array_mut()
        .unwrap()
        .push(target);
    nested_call["functions"][1]["code"] = json!({
        "types":[integer],
        "instructions":[operation("call_direct",0,0),operation("return",0,1)],
        "descriptors":{"call":[{"function":"CallTarget","arg_count":1,"result_count":1}],"return":[{"result_count":1}]},
        "operands":[{"inputs":[[2,0]],"outputs":[0]},{"inputs":[[0,0]],"release":[0]}]
    });
    run(
        "tiny-nested-call",
        &support::image(nested_call),
        1000,
        false,
    );

    let mut tail_call = tiny_artifact.clone();
    let mut target = tail_call["functions"][1].clone();
    target["id"] = json!("TailTarget");
    tail_call["functions"].as_array_mut().unwrap().push(target);
    tail_call["functions"][1]["code"] = json!({
        "types":[integer],
        "instructions":[operation("load_local",0,0),operation("tail_call_direct",0,1)],
        "descriptors":{"local":[{"local":"n"}],"call":[{"function":"TailTarget","arg_count":1,"result_count":1}]},
        "operands":[{"outputs":[0]},{"inputs":[[0,0]],"release":[0]}]
    });
    run("tiny-tail-call", &support::image(tail_call), 1000, false);

    let mut indirect_call = tiny_artifact.clone();
    indirect_call["type_table"] = json!({"nodes":[{"id":"callable","kind":mini_go::contract_generated::Function,"signature":{"params":[{"type":integer}],"results":[integer]}}]});
    let code = &mut indirect_call["functions"][0]["code"];
    code["types"]
        .as_array_mut()
        .unwrap()
        .push(json!({"kind":mini_go::contract_generated::Function,"node":"callable"}));
    code["descriptors"]["closure"] = json!([{"function":"Id"}]);
    code["operands"][0]["inputs"] = json!([[0, 1], [2, 0]]);
    code["operands"][2]["release"] = json!([1]);
    code["operands"]
        .as_array_mut()
        .unwrap()
        .push(json!({"outputs":[1]}));
    let body = code["instructions"].as_array_mut().unwrap();
    for instruction in body.iter_mut().step_by(2).take(1000) {
        *instruction = operation("call_value", 0, 0);
    }
    body.insert(0, operation("make_closure", 0, 3));
    run(
        "tiny-indirect-call",
        &support::image(indirect_call),
        1000,
        false,
    );
    for fused in [false, true] {
        let mut body = vec![operation("label", 0, 0), operation("binary", 0, 1)];
        if !fused {
            body.push(operation("store_local", 0, 2));
        }
        body.extend([
            operation("binary", 1, 3),
            operation("jump_if", 0, 4),
            operation("return", 0, 5),
        ]);
        let image = support::image(
            json!({"constants":[{"id":"one","type":integer,"value":1},{"id":"zero","type":integer,"value":0}],"functions":[{
                "id":"fn.Main","signature":{"params":[{"type":integer}],"results":[integer]},"locals":[{"id":"n","type":integer}],
                "code":{"types":[integer,{"kind":3,"primitive":1}],"instructions":body,
                    "descriptors":{"label":[{"label":"loop"}],"operator":[{"operator":"-"},{"operator":">"}],"local":[{"local":"n"}],"jump":[{"label":"loop"}],"return":[{"result_count":1}]},
                    "operands":[{}, {"inputs":[[2,0],[1,0]],"outputs":[if fused {1u32 << 31} else {0}]},
                        if fused {json!({})} else {json!({"inputs":[[0,0]],"release":[0]})},
                        {"inputs":[[2,0],[1,1]],"outputs":[1]},{"inputs":[[0,1]],"release":[1]},{"inputs":[[2,0]]}]}
            }]}),
        );
        run(
            if fused {
                "local-output-fused"
            } else {
                "local-output-store"
            },
            &image,
            0,
            false,
        );
    }
    run(
        "arithmetic",
        include_bytes!("../examples/blocks/arithmetic.json"),
        500500,
        false,
    );
    run(
        "closure",
        include_bytes!("../examples/blocks/closure.json"),
        2003,
        false,
    );
}
