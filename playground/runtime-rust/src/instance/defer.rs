use super::*;
use crate::managed_storage::{StorageControlLease, StorageResidentLease};
use std::mem::size_of;
use std::sync::Mutex;

struct GroupCall {
    function: FunctionValue,
    _memory: StorageControlLease,
}

pub(super) struct GroupRecords {
    calls: Vec<GroupCall>,
    resident: StorageResidentLease,
}

type GroupCalls = Arc<Mutex<GroupRecords>>;
type Groups = Arc<Mutex<HashMap<Handle, GroupCalls>>>;

pub(super) enum Deferred {
    Call(FunctionValue),
    Group(Box<DeferGroup>),
}

pub(super) struct DeferGroup {
    key: Handle,
    registry: Groups,
    calls: GroupCalls,
    _memory: StorageControlLease,
    _resident: StorageResidentLease,
}

impl DeferGroup {
    fn seal(&self) {
        let mut registry = self.registry.lock().unwrap();
        if registry
            .get(&self.key)
            .is_some_and(|group| Arc::ptr_eq(group, &self.calls))
        {
            registry.remove(&self.key);
            if registry.is_empty() {
                registry.shrink_to_fit();
            }
        }
    }

    pub(super) fn pop(&self) -> Option<FunctionValue> {
        self.seal();
        self.calls
            .lock()
            .unwrap()
            .calls
            .pop()
            .map(|call| call.function)
    }
}

impl Drop for DeferGroup {
    fn drop(&mut self) {
        self.seal();
    }
}

impl Deferred {
    pub(super) fn trace(&self, visit: &mut dyn FnMut(Handle)) {
        let mut function = |function: &FunctionValue| {
            if let Some(anchor) = function.revision_anchor {
                visit(anchor);
            }
            for address in &function.captures {
                visit(address.root);
            }
        };
        match self {
            Self::Call(call) => function(call),
            Self::Group(group) => {
                for call in &group.calls.lock().unwrap().calls {
                    function(&call.function);
                }
                visit(group.key);
            }
        }
    }
}

impl Instance {
    pub(super) fn register_defer(
        &mut self,
        key: Option<Value>,
        function: Option<Value>,
    ) -> Result<(), RuntimeError> {
        let key = match key {
            None => None,
            Some(Value {
                data: Data::Pointer(address),
                ..
            }) if address.path.is_empty()
                && address
                    .identity
                    .numeric
                    .is_none_or(|(offset, _, _)| offset == 0)
                && self.heap.is_live(address.root) =>
            {
                Some(address.root)
            }
            _ => {
                return Err(RuntimeError::new(
                    "invalid_defer",
                    "defer",
                    "invalid defer group key",
                ));
            }
        };
        let function = match function {
            None => None,
            Some(Value {
                data: Data::Function(function),
                ..
            }) => Some(Arc::unwrap_or_clone(function)),
            _ => {
                return Err(RuntimeError::new(
                    "nil_function",
                    "defer",
                    "value is not callable",
                ));
            }
        };
        let deferred = match (key, function) {
            (None, Some(function)) => Deferred::Call(function),
            (Some(key), Some(function)) => {
                let calls = self
                    .defer_groups
                    .lock()
                    .unwrap()
                    .get(&key)
                    .cloned()
                    .ok_or_else(|| {
                        RuntimeError::new(
                            "invalid_defer",
                            "defer",
                            "defer group is no longer active",
                        )
                    })?;
                let memory = self
                    .heap
                    .reserve_control_capacity(wire::STORAGE_CONTROL_RECORD)?;
                let mut records = calls.lock().unwrap();
                let capacity = records.calls.capacity();
                let length = records.calls.len();
                if capacity == length {
                    let new_capacity = memory::grow_frame_buffer(capacity, length + 1)?;
                    records
                        .resident
                        .ensure_capacity((new_capacity * size_of::<GroupCall>()) as u64)?;
                    records.calls.reserve_exact(new_capacity - length);
                }
                records.calls.push(GroupCall {
                    function,
                    _memory: memory.commit(),
                });
                return Ok(());
            }
            (Some(key), None) => {
                let memory = self
                    .heap
                    .reserve_control_capacity(wire::STORAGE_CONTROL_RECORD)?;
                let resident = self
                    .heap
                    .reserve_resident((size_of::<DeferGroup>() + 96) as u64)?;
                let mut registry = self.defer_groups.lock().unwrap();
                if registry.contains_key(&key) {
                    return Err(RuntimeError::new(
                        "invalid_defer",
                        "defer",
                        "duplicate defer group key",
                    ));
                }
                let calls = Arc::new(Mutex::new(GroupRecords {
                    calls: Vec::new(),
                    resident: self.heap.reserve_resident(0)?,
                }));
                registry.insert(key, calls.clone());
                Deferred::Group(Box::new(DeferGroup {
                    key,
                    calls,
                    registry: self.defer_groups.clone(),
                    _memory: memory.commit(),
                    _resident: resident,
                }))
            }
            (None, None) => unreachable!("defer instruction has no input"),
        };
        let frame = self.running.frames.last_mut().unwrap();
        let old_capacity = frame.memory.deferred;
        let new_capacity = memory::grow_frame_buffer(old_capacity, frame.defers.len() + 1)?;
        frame.ensure_resident_growth(old_capacity, new_capacity, size_of::<Deferred>())?;
        frame.memory.deferred = new_capacity;
        frame.defers.push(deferred);
        Ok(())
    }
}

pub(super) type DeferGroups = Groups;
