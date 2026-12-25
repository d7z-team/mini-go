use super::*;
use scheduler::Resource;

#[derive(Clone)]
pub(super) struct SelectCase {
    pub channel: Value,
    pub send: Option<Value>,
    pub zero: Option<Value>,
}

#[derive(Clone)]
pub(super) enum SelectDestination {
    Locals(wire::SelectPayload),
    Receive(bool),
    Send,
    Reflect {
        indexes: Vec<usize>,
        default: Option<usize>,
    },
}

#[derive(Clone)]
pub(super) struct Selection {
    pub cases: Vec<SelectCase>,
    pub destination: SelectDestination,
    pub outcome: Option<SelectOutcome>,
}

#[derive(Clone)]
pub(super) struct SelectOutcome {
    pub index: i64,
    pub value: Option<Value>,
    pub received: bool,
    pub error: Option<RuntimeError>,
}

impl Trace for Selection {
    fn trace(&self, visit: &mut dyn FnMut(Handle)) {
        for case in &self.cases {
            case.channel.trace(visit);
            if let Some(value) = &case.send {
                value.trace(visit);
            }
            if let Some(value) = &case.zero {
                value.trace(visit);
            }
        }
        if let Some(outcome) = &self.outcome
            && let Some(value) = &outcome.value
        {
            value.trace(visit);
        }
    }
}

impl Instance {
    pub(super) fn execute_select(
        &mut self,
        payload: wire::SelectPayload,
    ) -> Result<(), RuntimeError> {
        let locals = self.running.frames.last().unwrap().prepared.locals.clone();
        let mut cases = Vec::with_capacity(payload.cases.len());
        for case in payload.cases.iter() {
            let channel = self.load_local(locals[&case.channel])?;
            let send = if case.send.is_empty() {
                None
            } else {
                Some(self.load_local(locals[&case.send])?)
            };
            cases.push(SelectCase {
                channel,
                send,
                zero: None,
            });
        }
        let fallback = payload.default;
        let selection = Selection {
            cases,
            destination: SelectDestination::Locals(payload),
            outcome: None,
        };
        self.start_selection(selection, fallback, None)
    }

    pub(super) fn start_selection(
        &mut self,
        selection: Selection,
        fallback: bool,
        continuation: Option<frame::Continuation>,
    ) -> Result<(), RuntimeError> {
        let mut selection = self.prepare_selection(selection)?;
        let bytes = wire::checked_storage_bytes(
            wire::STORAGE_CONTROL_RECORD,
            selection.cases.len() as u64,
            wire::STORAGE_CONTROL_RECORD + 3 * wire::STORAGE_DYNAMIC,
        )
        .ok_or_else(|| {
            RuntimeError::new("allocation_limit", "select", "selection cost overflows")
        })?;
        // Admission can collect. Keep the evaluated operands rooted until
        // either the blocked task or the completion owns them.
        selection.trace(&mut |handle| self.running.transient_roots.push(handle));
        let lease = self.acquire_owner_lease(bytes)?;
        let ready = self.try_selection(&mut selection)?;
        if !ready && !fallback {
            self.running.selection_lease = Some(lease);
            self.running.frames.last_mut().unwrap().continuation = continuation;
            self.park(scheduler::Blocked::Select(Box::new(selection)));
            return Ok(());
        }
        if !ready {
            selection.outcome = Some(SelectOutcome {
                index: -1,
                value: None,
                received: false,
                error: None,
            });
        }
        self.running.selection_completion = Some(Box::new(selection));
        self.finish_selection()?;
        // A failed immediate send must not resume as a successful intrinsic.
        if let Some(continuation) = continuation {
            self.running.frames.last_mut().unwrap().continuation = Some(continuation);
        }
        Ok(())
    }

    pub(super) fn wait_channel(
        &mut self,
        channel: Value,
        send: Option<Value>,
        with_ok: bool,
        continuation: Option<frame::Continuation>,
    ) -> Result<(), RuntimeError> {
        let destination = if send.is_some() {
            SelectDestination::Send
        } else {
            SelectDestination::Receive(with_ok)
        };
        self.start_selection(
            Selection {
                cases: vec![SelectCase {
                    channel,
                    send,
                    zero: None,
                }],
                destination,
                outcome: None,
            },
            false,
            continuation,
        )
    }

    pub(super) fn finish_selection(&mut self) -> Result<(), RuntimeError> {
        let selection = self.running.selection_completion.as_ref().unwrap();
        let outcome = selection.outcome.clone().expect("committed selection");
        let destination = selection.destination.clone();
        let result = (|| {
            if let SelectDestination::Reflect { indexes, default } = destination {
                let (index, value, received, message, success) = match outcome.error {
                    Some(error) if matches!(error.code, "panic" | "type_error") => {
                        (0, None, false, error.message, false)
                    }
                    Some(error) => return Err(error),
                    None if outcome.index < 0 => {
                        (default.unwrap(), None, false, String::new(), true)
                    }
                    None => {
                        let index = outcome.index as usize;
                        (
                            indexes[index],
                            outcome.value,
                            outcome.received,
                            String::new(),
                            true,
                        )
                    }
                };
                let value = match value {
                    Some(value) => {
                        self.reflect_snapshot(reflect_value::ReflectedValue::owned(value))?
                    }
                    None => self.reflect_struct("Value", [])?,
                };
                self.extend_results([
                    Value::int(index as i64),
                    value,
                    Value::boolean(received),
                    Value::string(message),
                    Value::boolean(success),
                ])?;
                return Ok(());
            }
            if let Some(error) = outcome.error {
                return Err(error);
            }
            match destination {
                SelectDestination::Locals(payload) => {
                    let locals = self.running.frames.last().unwrap().prepared.locals.clone();
                    self.store_local(locals[&payload.index], Value::int(outcome.index), false)?;
                    if outcome.index >= 0 {
                        let case = &payload.cases[outcome.index as usize];
                        if case.send.is_empty() {
                            self.store_local(locals[&case.value], outcome.value.unwrap(), false)?;
                            self.store_local(
                                locals[&case.ok],
                                Value::boolean(outcome.received),
                                false,
                            )?;
                        }
                    }
                }
                SelectDestination::Receive(with_ok) => {
                    self.push_result(outcome.value.unwrap())?;
                    if with_ok {
                        self.push_result(Value::boolean(outcome.received))?;
                    }
                }
                SelectDestination::Send => {}
                SelectDestination::Reflect { .. } => unreachable!(),
            }
            Ok(())
        })();
        self.running.selection_completion = None;
        self.running.selection_lease.take();
        result
    }

    pub(super) fn prepare_selection(
        &mut self,
        mut selection: Selection,
    ) -> Result<Selection, RuntimeError> {
        let root_start = self.running.allocation_roots.len();
        for case in &selection.cases {
            self.running.allocation_roots.push(case.channel.clone());
            if let Some(value) = &case.send {
                self.running.allocation_roots.push(value.clone());
            }
        }
        let prepared = (|| {
            for case in &mut selection.cases {
                let (_, node) = self
                    .types
                    .node(&case.channel.typ)?
                    .filter(|(_, node)| node.kind == wire::Waitable)
                    .ok_or_else(|| RuntimeError::new("type_error", "select", "expected channel"))?;
                if case.send.is_some() && node.direction == wire::ChannelReceive
                    || case.send.is_none() && node.direction == wire::ChannelSend
                {
                    return Err(RuntimeError::new(
                        "type_error",
                        "select",
                        "channel direction mismatch",
                    ));
                }
                let element = self.element_type(&case.channel.typ)?;
                if let Some(value) = case.send.take() {
                    let value = self.coerce(value, &element)?;
                    self.running.allocation_roots.push(value.clone());
                    case.send = Some(value);
                } else {
                    let value = self.zero(&element)?;
                    self.running.allocation_roots.push(value.clone());
                    case.zero = Some(value);
                }
            }
            Ok::<_, RuntimeError>(())
        })();
        self.running.allocation_roots.truncate(root_start);
        prepared?;
        Ok(selection)
    }

    pub(super) fn try_selection(
        &mut self,
        selection: &mut Selection,
    ) -> Result<bool, RuntimeError> {
        if selection.outcome.is_some() {
            return Ok(true);
        }
        let mut ready = Vec::new();
        for (index, case) in selection.cases.iter().enumerate() {
            if matches!(case.channel.data, Data::Nil) {
                continue;
            }
            let handle = Self::resource_handle(&case.channel)?;
            let resource = self.resource(handle)?;
            let Resource::Channel { channel } = &*resource else {
                return Err(RuntimeError::new(
                    "type_error",
                    "select",
                    "expected channel",
                ));
            };
            let channel = channel
                .lock()
                .map_err(|_| RuntimeError::new("runtime", "select", "channel lock poisoned"))?;
            let sending = case.send.is_some();
            let ring_ready = if sending {
                channel.is_closed() || channel.ready_to_send()
            } else {
                channel.ready_to_receive()
            };
            if ring_ready || self.blocked.select_peer(handle, sending).is_some() {
                ready.push(index);
            }
        }
        let index = self.choose_ready(&ready);
        if index < 0 {
            return Ok(false);
        }
        let case = &selection.cases[index as usize];
        let mut outcome = SelectOutcome {
            index,
            value: None,
            received: false,
            error: None,
        };
        if let Some(value) = &case.send {
            match self.try_send_coerced(&case.channel, value) {
                Ok(true) => {}
                Ok(false) => return Ok(false),
                Err(error) if error.code == "panic" => outcome.error = Some(error),
                Err(error) => return Err(error),
            }
        } else {
            let Some((value, received)) = self.try_receive(&case.channel, case.zero.as_ref())?
            else {
                return Ok(false);
            };
            outcome.value = Some(value);
            outcome.received = received;
        }
        selection.outcome = Some(outcome);
        Ok(true)
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn running_instance() -> Instance {
        let program = test_helpers::program_with_artifact(|artifact| {
            artifact["functions"] = serde_json::json!([
                {"id":"fn.Main", "code":{"descriptors":{}}}
            ]);
        });
        let mut vm = Instance::new(program, ExecutionLimits::default()).unwrap();
        vm.start("default", &[]).unwrap();
        vm
    }

    fn buffered_channel(vm: &mut Instance, element: TypeIdentity) -> Value {
        let resource = vm.new_channel_resource(&element, 2).unwrap();
        let handle = vm
            .allocate(Value {
                typ: TypeIdentity::Any,
                data: Data::Resource(Box::new(resource.clone())),
            })
            .unwrap();
        vm.register_channel_resource(handle, &resource);
        Arc::make_mut(&mut vm.globals).insert(("test".into(), "channel".into()), handle);
        Value {
            typ: TypeIdentity::Slice(Arc::new(element)),
            data: Data::ResourceRef(handle),
        }
    }

    #[test]
    fn parked_selection_retains_its_continuation_until_cancellation() {
        let mut vm = running_instance();
        let scope = vm.running.scope;
        let selection = Selection {
            cases: vec![],
            destination: SelectDestination::Send,
            outcome: None,
        };
        let continuation = Some(frame::Continuation::Intrinsic(
            reflect_async::IntrinsicResume::Send,
        ));
        let before = vm.heap_stats().guest_bytes;
        vm.start_selection(selection, false, continuation).unwrap();
        assert_eq!(
            vm.heap_stats().guest_bytes - before,
            crate::contract_generated::STORAGE_CONTROL_RECORD
        );
        assert_eq!(vm.blocked.len(), 1);
        assert!(matches!(
            vm.blocked.iter().next().unwrap().frames[0].continuation,
            Some(frame::Continuation::Intrinsic(
                reflect_async::IntrinsicResume::Send
            ))
        ));
        vm.cancel_scope(scope).unwrap();
        assert!(vm.blocked.is_empty());
        vm.close().unwrap();
    }

    #[test]
    fn self_selection_waits_for_a_peer_and_releases_payload_on_cancellation() {
        let mut vm = running_instance();
        let scope = vm.running.scope;
        let resource = vm.new_channel_resource(&TypeIdentity::Any, 0).unwrap();
        let handle = vm
            .allocate(Value {
                typ: TypeIdentity::Any,
                data: Data::Resource(Box::new(resource)),
            })
            .unwrap();
        let value = vm.allocate(Value::int(42)).unwrap();
        let channel = Value {
            typ: TypeIdentity::Any,
            data: Data::ResourceRef(handle),
        };
        let sent = Value {
            typ: TypeIdentity::Any,
            data: Data::Pointer(std::sync::Arc::new(Address {
                identity: Arc::default(),
                root: value,
                path: vec![],
            })),
        };
        vm.park(scheduler::Blocked::Select(Box::new(Selection {
            cases: vec![
                SelectCase {
                    channel: channel.clone(),
                    send: Some(sent),
                    zero: None,
                },
                SelectCase {
                    channel,
                    send: None,
                    zero: Some(Value::int(0)),
                },
            ],
            destination: SelectDestination::Send,
            outcome: None,
        })));
        vm.resume_blocked().unwrap();
        assert_eq!(vm.blocked.len(), 1);
        assert!(vm.runnable.is_empty());
        vm.collect_at_boundary().unwrap();
        assert!(vm.heap.get(value).is_ok());
        vm.cancel_scope(scope).unwrap();
        assert!(vm.blocked.is_empty());
        assert!(vm.blocked.select_peer(handle, true).is_none());
        assert!(vm.blocked.select_peer(handle, false).is_none());
        vm.collect_garbage().unwrap();
        assert!(!vm.heap.is_live(value));
        vm.close().unwrap();
    }

    #[test]
    fn crossing_selections_commit_both_winners_and_withdraw_every_other_case() {
        let mut vm = running_instance();
        let mut channels = Vec::new();
        for _ in 0..2 {
            let resource = vm.new_channel_resource(&TypeIdentity::Any, 0).unwrap();
            let handle = vm
                .allocate(Value {
                    typ: TypeIdentity::Any,
                    data: Data::Resource(Box::new(resource)),
                })
                .unwrap();
            channels.push(Value {
                typ: TypeIdentity::Any,
                data: Data::ResourceRef(handle),
            });
        }
        let first = Selection {
            cases: vec![
                SelectCase {
                    channel: channels[0].clone(),
                    send: Some(Value::int(41)),
                    zero: None,
                },
                SelectCase {
                    channel: channels[1].clone(),
                    send: None,
                    zero: Some(Value::int(0)),
                },
            ],
            destination: SelectDestination::Send,
            outcome: None,
        };
        vm.park(scheduler::Blocked::Select(Box::new(first)));
        vm.collect_at_boundary().unwrap();
        let mut second = Selection {
            cases: vec![
                SelectCase {
                    channel: channels[1].clone(),
                    send: Some(Value::int(42)),
                    zero: None,
                },
                SelectCase {
                    channel: channels[0].clone(),
                    send: None,
                    zero: Some(Value::int(0)),
                },
            ],
            destination: SelectDestination::Send,
            outcome: None,
        };
        assert!(vm.try_selection(&mut second).unwrap());
        let second = second.outcome.unwrap();
        let scheduler::Blocked::Select(first) =
            vm.blocked.iter().next().unwrap().blocked.as_ref().unwrap()
        else {
            panic!("selection")
        };
        let first = first.outcome.as_ref().unwrap();
        assert_eq!(first.index + second.index, 1);
        let received = if first.received {
            first.value.as_ref().unwrap()
        } else {
            second.value.as_ref().unwrap()
        };
        assert_eq!(
            received.integer().unwrap(),
            if first.received { 42 } else { 41 }
        );
        for channel in &channels {
            let handle = Instance::resource_handle(channel).unwrap();
            assert!(vm.blocked.select_peer(handle, true).is_none());
            assert!(vm.blocked.select_peer(handle, false).is_none());
            assert!(vm.try_receive(channel, None).unwrap().is_none());
        }
        vm.close().unwrap();
        assert_eq!(vm.heap_stats().live_objects, 0);
    }

    #[test]
    fn receiving_from_a_full_ring_commits_the_waiting_sender_in_fifo_order() {
        let mut vm = running_instance();
        let channel = buffered_channel(&mut vm, TypeIdentity::Primitive(wire::PrimitiveInt));
        assert!(vm.try_send(&channel, Value::int(41)).unwrap());
        assert!(vm.try_send(&channel, Value::int(42)).unwrap());
        assert!(!vm.try_send(&channel, Value::int(43)).unwrap());
        vm.park(scheduler::Blocked::Select(Box::new(Selection {
            cases: vec![SelectCase {
                channel: channel.clone(),
                send: Some(Value::int(43)),
                zero: None,
            }],
            destination: SelectDestination::Send,
            outcome: None,
        })));
        let (first, ok) = vm.try_receive(&channel, None).unwrap().unwrap();
        assert!(ok);
        assert_eq!(first.integer().unwrap(), 41);
        let handle = Instance::resource_handle(&channel).unwrap();
        assert!(vm.blocked.select_peer(handle, false).is_none());
        assert!(!vm.try_send(&channel, Value::int(44)).unwrap());
        for expected in [42, 43] {
            let (value, ok) = vm.try_receive(&channel, None).unwrap().unwrap();
            assert!(ok);
            assert_eq!(value.integer().unwrap(), expected);
        }
        assert!(vm.try_receive(&channel, None).unwrap().is_none());
        vm.close().unwrap();
    }

    #[test]
    fn channel_charges_the_logical_element_size() {
        let mut vm = running_instance();
        for typ in [
            TypeIdentity::Primitive(wire::PrimitiveBool),
            TypeIdentity::Primitive(wire::PrimitiveInt8),
            TypeIdentity::Primitive(wire::PrimitiveString),
        ] {
            let resource = vm.new_channel_resource(&typ, 2).unwrap();
            let Resource::Channel { channel } = &resource else {
                unreachable!("new_channel_resource must create a channel");
            };
            assert_eq!(
                channel.lock().unwrap().logical_bytes(),
                vm.types.storage_logical_bytes(&typ).unwrap()
            );
        }
        vm.close().unwrap();
    }

    #[test]
    fn dynamic_string_channel_uses_managed_descriptor_ring() {
        let mut vm = running_instance();
        let channel = buffered_channel(&mut vm, TypeIdentity::Primitive(wire::PrimitiveString));
        assert!(vm.try_send(&channel, Value::string("hello")).unwrap());
        vm.collect_garbage().unwrap();
        let (received, ok) = vm.try_receive(&channel, None).unwrap().unwrap();
        assert!(ok);
        assert_eq!(received.to_string(), "hello");
        vm.close().unwrap();
    }

    #[test]
    fn any_channel_preserves_runtime_type_in_descriptor_slot() {
        let mut vm = running_instance();
        let channel = buffered_channel(&mut vm, TypeIdentity::Any);
        assert!(vm.try_send(&channel, Value::int(7)).unwrap());
        assert!(vm.try_send(&channel, Value::string("seven")).unwrap());
        vm.collect_garbage().unwrap();
        let (number, ok) = vm.try_receive(&channel, None).unwrap().unwrap();
        assert!(ok);
        let Data::Interface(number) = number.data else {
            panic!("any channel value must preserve its runtime type")
        };
        assert_eq!(number.integer().unwrap(), 7);
        let (text, ok) = vm.try_receive(&channel, None).unwrap().unwrap();
        assert!(ok);
        assert_eq!(text.to_string(), "seven");
        vm.close().unwrap();
    }
}
