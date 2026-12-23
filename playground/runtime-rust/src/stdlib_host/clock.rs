use super::clock_binding::{self, ClockHandler};
use crate::{
    RuntimeError,
    environment::{Clock, ElapsedClock, SystemClock},
    ffi, rpc,
    rpc::protocol::{FfiRequest, FfiResponse},
};
use std::{
    sync::Arc,
    time::{Duration, Instant},
};

impl ClockHandler for SystemClock {
    fn sample(&self, _: rpc::CallContext) -> rpc::BoxFuture<'_, rpc::Result<(i64, i32)>> {
        Box::pin(async move {
            let (seconds, nanos) = self.unix_time();
            Ok((seconds, nanos as i32))
        })
    }
}

/// Opt in by adding the returned provider to HostBuilder.
pub fn provider(handler: Arc<dyn ClockHandler>) -> rpc::Result<super::Provider> {
    Ok(super::Provider {
        capability: "clock".into(),
        rpc: clock_binding::clock_provider(handler)?,
        close: None,
    })
}

// Use the instance session so the normal admission, interceptors, observer and
// lease cleanup also cover setup. No owner task or guest lock is held here.
pub(super) fn sample(
    session: &dyn ffi::Session,
    cancel: &ffi::Cancellation,
    max_bytes: usize,
    contract: &rpc::Contract,
) -> Result<Option<ElapsedClock>, RuntimeError> {
    let deadline = Instant::now() + Duration::from_secs(10);
    let wake = Arc::new(ffi::Wake::default());
    let mut pending = ffi::PendingCalls::new(1, max_bytes, wake.clone());
    let limits = rpc::Limits::default();
    let failure = |err: rpc::Status| RuntimeError::new("clock", "Sample", err.to_string());
    let mut exchange = |request: FfiRequest| -> Result<FfiResponse, RuntimeError> {
        let binding = request.operation == "open";
        let request = ffi::Request {
            route: rpc::FFI_ROUTE.into(),
            payload: request.encode(),
        };
        let (id, cancellation, completion) =
            pending.reserve(request.route.len() + request.payload.len(), max_bytes)?;
        pending.started(id, session.start(cancellation, request, completion))?;
        loop {
            let observed = wake.epoch();
            let remaining = deadline.saturating_duration_since(Instant::now());
            if cancel.is_cancelled() || remaining.is_zero() {
                pending.cancel(id);
                let code = if cancel.is_cancelled() {
                    "canceled"
                } else {
                    "deadline_exceeded"
                };
                return Err(RuntimeError::new(
                    code,
                    "clock",
                    "clock sampling interrupted",
                ));
            }
            if let Some(reply) = pending.take(id) {
                let response = FfiResponse::decode(&reply.consume()?, &limits).map_err(failure)?;
                if response.version != rpc::FFI_PROTOCOL {
                    return Err(RuntimeError::new(
                        "protocol",
                        "clock",
                        "invalid clock response version",
                    ));
                }
                if !response.code.is_empty() && !(binding && response.code == "unimplemented") {
                    return Err(failure(rpc::Status::new(response.code, response.message)));
                }
                return Ok(response);
            }
            wake.wait(observed, remaining.min(Duration::from_millis(10)));
        }
    };
    let schema = rpc::Schema::new(&contract.value_types, &limits).map_err(failure)?;
    let method = contract.methods[0].clone();
    let bound = exchange(FfiRequest {
        operation: "open".into(),
        contract: contract.clone(),
        ..Default::default()
    })?;
    if bound.code == "unimplemented" {
        return Ok(None);
    }
    let reply = exchange(FfiRequest {
        operation: "call_data".into(),
        method,
        lease: bound.lease,
        payload: schema.encode(&[], &limits).map_err(failure)?,
        ..Default::default()
    })?;
    let values = schema.decode(&reply.payload, &limits).map_err(failure)?;
    let [
        rpc::Value {
            typ: sec_type,
            data: rpc::Data::Int(seconds),
        },
        rpc::Value {
            typ: ns_type,
            data: rpc::Data::Int(nanos),
        },
    ] = &values[..]
    else {
        return Err(RuntimeError::new(
            "protocol",
            "clock",
            "invalid clock response",
        ));
    };
    if sec_type != "int64" || ns_type != "int32" || !(0..1_000_000_000).contains(nanos) {
        return Err(RuntimeError::new(
            "protocol",
            "clock",
            "invalid clock sample",
        ));
    }
    let clock = ElapsedClock::new(*seconds, *nanos as u32);
    exchange(FfiRequest {
        operation: "close".into(),
        lease: bound.lease,
        ..Default::default()
    })?;
    Ok(Some(clock))
}
