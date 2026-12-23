#![cfg(feature = "stdlib-host")]
use mini_go::{
    InstanceOptions, contract_generated as wire,
    environment::ElapsedClock,
    ffi::Cancellation,
    loader::LoadLimits,
    program::Program,
    rpc::{self, VmExecutor},
    snapshot::HostData,
    stdlib_host::{
        self as host,
        clock_binding::{ClockClient, ClockHandler},
    },
};
use std::sync::{
    Arc,
    atomic::{AtomicUsize, Ordering},
};

#[path = "support/execution_vectors.rs"]
mod execution_vectors;

#[derive(serde::Deserialize)]
struct Vector {
    name: String,
    image: wire::ExecutionImage,
}

struct Source {
    calls: AtomicUsize,
    days: i64,
}
impl ClockHandler for Source {
    fn sample(&self, _: rpc::CallContext) -> rpc::BoxFuture<'_, rpc::Result<(i64, i32)>> {
        self.calls.fetch_add(1, Ordering::SeqCst);
        Box::pin(async move { Ok((self.days * 86400, if self.days < 0 { -1 } else { 123 })) })
    }
}

#[tokio::test]
async fn clock_is_selected_before_initialization_and_releases_the_binding() {
    let runtime = tokio::runtime::Handle::current();
    let executor = VmExecutor::new(runtime.clone(), 1).unwrap();
    let vector = execution_vectors::load::<Vector>()
        .into_iter()
        .find(|v| v.name == "instance_clock")
        .unwrap();
    let program = Arc::new(
        Program::load(
            &mini_go::contract::canonical_json(&vector.image).unwrap(),
            LoadLimits::default(),
        )
        .unwrap(),
    );
    let mut incompatible = ClockClient::contract();
    incompatible.methods[0].contract_hash = "0".repeat(64);
    let scoped = Some(vec![ClockClient::contract()]);
    for (local, contracts, inject, days, expected, calls) in [
        (false, None, false, 2, Ok(42), 0),
        (false, Some(vec![]), false, 2, Ok(42), 0),
        (false, scoped.clone(), false, 0, Ok(42), 0),
        (false, scoped.clone(), false, 2, Ok(44), 1),
        (true, scoped, false, 3, Ok(45), 1),
        (true, None, true, 3, Ok(46), 0),
        (true, None, false, -1, Err("invalid clock sample"), 1),
        (
            false,
            Some(vec![incompatible]),
            false,
            2,
            Err("failed_precondition"),
            0,
        ),
    ] {
        let source = Arc::new(Source {
            calls: AtomicUsize::new(0),
            days,
        });
        let mut builder = host::HostBuilder::new(runtime.clone());
        if local {
            builder
                .providers
                .push(host::clock::provider(source.clone()).unwrap());
        }
        builder.fallback_contracts = contracts;
        let providers = if days == 0 || local {
            vec![]
        } else {
            vec![host::clock_binding::clock_provider(source.clone()).unwrap()]
        };
        builder.rpc.fallback = Some(Arc::new(
            rpc::LocalBinder::new(runtime.clone(), rpc::Limits::default(), providers).unwrap(),
        ));
        let bridge = builder.build().await.unwrap();
        let worker = bridge.clone();
        let program = program.clone();
        executor
            .run(move || {
                let result = program.instantiate(InstanceOptions {
                    bridge: Some(worker.clone()),
                    clock: if inject {
                        Some(Arc::new(ElapsedClock::new(4 * 86400, 0)))
                    } else {
                        None
                    },
                    ..Default::default()
                });
                let expected = match expected {
                    Ok(value) => value,
                    Err(message) => {
                        let error = result.err().expect("clock setup must fail");
                        assert!(error.to_string().contains(message), "{error}");
                        return;
                    }
                };
                let instance = result.unwrap();
                assert_eq!(worker.stats().leases, 0);
                for _ in 0..2 {
                    let execution = instance.start("default", &[]).unwrap();
                    let snapshot = execution.wait(&Cancellation::default()).unwrap();
                    assert!(matches!(snapshot.roots[0].data,HostData::Integer(n) if n==expected));
                    execution.wait_scope(&Cancellation::default()).unwrap();
                }
                instance.shutdown(&Cancellation::default()).unwrap();
            })
            .await
            .unwrap();
        assert_eq!(source.calls.load(Ordering::SeqCst), calls);
        bridge.shutdown().await.unwrap();
        assert_eq!(bridge.stats().sessions, 0);
    }
}
