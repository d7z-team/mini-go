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
            BytesFind => {
                let Data::String(text) = &arguments[0].data else {
                    return Err(RuntimeError::new("type_error", id, "expected string"));
                };
                let start = arguments[1].integer()?;
                let end = arguments[2].integer()?;
                let Data::Unsigned(needle) = arguments[3].data else {
                    return Err(RuntimeError::new("type_error", id, "expected byte"));
                };
                if start < 0
                    || end < start
                    || end as u64 > text.len() as u64
                    || end - start > 4096
                    || !(0..=255).contains(&needle)
                {
                    return Err(RuntimeError::new("intrinsic", id, "invalid bounded search"));
                }
                let offset = text[start as usize..end as usize]
                    .iter()
                    .position(|byte| *byte == needle as u8)
                    .map_or(-1, |offset| start + offset as i64);
                results.push(Value::int(offset));
            }
            Sha256Compress => {
                if arguments[0].data.aggregate_shape() != Some((true, 8)) {
                    return Err(RuntimeError::new(
                        "type_error",
                        id,
                        "SHA256 state requires eight words",
                    ));
                }
                let mut words = [0u32; 8];
                for (index, word) in words.iter_mut().enumerate() {
                    let Data::Unsigned(value) = arguments[0].element(index)?.data else {
                        return Err(RuntimeError::new(
                            "type_error",
                            id,
                            "expected unsigned state word",
                        ));
                    };
                    *word = value as u32;
                }
                if !matches!(&arguments[1].data,Data::Slice(slice) if slice.length==64) {
                    return Err(RuntimeError::new(
                        "type_error",
                        id,
                        "SHA256 requires one 64-byte block",
                    ));
                }
                let bytes = self.read_byte_range(&arguments[1], 0, 64)?;
                let block: [u8; 64] = bytes.try_into().unwrap();
                sha2::compress256(&mut words, &[block.into()]);
                results.push(Value {
                    typ: arguments[0].typ.clone(),
                    data: Data::Array(
                        words
                            .into_iter()
                            .map(|word| Value {
                                typ: TypeIdentity::Primitive(wire::PrimitiveUint32),
                                data: Data::Unsigned(u64::from(word)),
                            })
                            .collect::<Vec<_>>()
                            .into(),
                    ),
                });
            }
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
