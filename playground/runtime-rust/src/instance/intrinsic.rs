use super::*;

impl Instance {
    pub(super) fn execute_intrinsic(
        &mut self,
        intrinsic: wire::Intrinsic,
    ) -> Result<(), RuntimeError> {
        use wire::Intrinsic::*;
        let (arg_count, result_count) = intrinsic.arity();
        let id = intrinsic.id();
        let mut arguments = self.running.pop_values(&self.frame_pool, arg_count)?;
        if matches!(
            intrinsic,
            ReflectMakeChan
                | ReflectValueSend
                | ReflectValueRecv
                | ReflectValueTrySend
                | ReflectValueTryRecv
                | ReflectValueClose
                | ReflectValueCall
                | ReflectMakeFunc
                | ReflectSelect
        ) {
            return self.execute_reflect_async(intrinsic, arguments);
        }
        if intrinsic.is_reflect() {
            let results = self.execute_reflect(intrinsic, arguments)?;
            if results.len() != result_count {
                return Err(RuntimeError::new(
                    "invalid_intrinsic",
                    id,
                    "result count mismatch",
                ));
            }
            self.extend_results(results)?;
            return Ok(());
        }
        let mut results = Vec::new();
        match intrinsic {
            HostEntropyReadV1 => {
                let value = arguments.pop().unwrap();
                let length = match &value.data {
                    Data::Slice(slice) => slice.length,
                    Data::Nil => 0,
                    _ => {
                        return Err(RuntimeError::new("type_error", id, "expected byte slice"));
                    }
                };
                if length != 0 {
                    if self.entropy_worker.is_none() {
                        self.entropy_worker = Some(crate::environment::EntropyWorker::new(
                            self.limits.max_pending_events,
                        )?);
                    }
                    let (call, cancel, completion) = self.ffi_calls.reserve(length, length)?;
                    let started = self.entropy_worker.as_ref().unwrap().start(
                        self.entropy.clone(),
                        length,
                        cancel,
                        completion,
                    );
                    self.ffi_calls.started(call, started)?;
                    self.park(super::scheduler::Blocked::Ffi(call, Some(Box::new(value))));
                    return Ok(());
                }
                results.extend([Value::int(0), Value::string(""), Value::boolean(true)]);
            }
            HostClockWallV1 => {
                let (seconds, nanos) = self.clock.unix_time();
                results.extend([seconds, i64::from(nanos)].map(|value| Value {
                    typ: TypeIdentity::Primitive(wire::PrimitiveInt64),
                    data: Data::Integer(value),
                }));
            }
            _ => {
                return Err(RuntimeError::new(
                    "unsupported_intrinsic",
                    id,
                    "unrecognized intrinsic dispatch",
                ));
            }
        }
        if results.len() != result_count {
            return Err(RuntimeError::new(
                "invalid_intrinsic",
                id,
                "result count mismatch",
            ));
        }
        self.extend_results(results.drain(..))?;
        self.frame_pool
            .recycle_operands(arguments, self.limits.max_frame_cache_bytes);
        self.frame_pool
            .recycle_operands(results, self.limits.max_frame_cache_bytes);
        Ok(())
    }
}
