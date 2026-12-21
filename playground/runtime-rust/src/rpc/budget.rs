use super::*;
use std::sync::Arc;
use tokio::sync::{OwnedSemaphorePermit, Semaphore};

/// Shared wire storage and admitted handler limits for a group of endpoints.
pub struct Budget {
    pub(crate) bytes: Arc<Semaphore>,
    pub(crate) calls: Arc<Semaphore>,
    data: Arc<Semaphore>,
}

pub(crate) struct BudgetBytes {
    _total: OwnedSemaphorePermit,
    _data: Option<OwnedSemaphorePermit>,
}
impl Budget {
    pub fn new(max_bytes: usize, max_calls: usize) -> Result<Arc<Self>> {
        if max_bytes == 0
            || max_bytes > u32::MAX as usize
            || max_calls == 0
            || max_calls > u32::MAX as usize
        {
            return Err(Status::new("invalid_argument", "invalid RPC shared budget"));
        }
        Ok(Arc::new(Self {
            bytes: Arc::new(Semaphore::new(max_bytes)),
            calls: Arc::new(Semaphore::new(max_calls)),
            data: Arc::new(Semaphore::new(max_bytes - max_bytes / 8)),
        }))
    }
    pub(crate) fn reserve_bytes(&self, bytes: usize) -> Result<BudgetBytes> {
        let total = self
            .bytes
            .clone()
            .try_acquire_many_owned(bytes as u32)
            .map_err(|_| Status::exhausted("RPC shared byte budget exhausted"))?;
        let data = self
            .data
            .clone()
            .try_acquire_many_owned(bytes as u32)
            .map_err(|_| Status::exhausted("RPC shared data budget exhausted"))?;
        Ok(BudgetBytes {
            _total: total,
            _data: Some(data),
        })
    }
    pub(crate) fn reserve_control_bytes(&self, bytes: usize) -> Result<BudgetBytes> {
        let total = self
            .bytes
            .clone()
            .try_acquire_many_owned(bytes as u32)
            .map_err(|_| Status::exhausted("RPC shared control budget exhausted"))?;
        Ok(BudgetBytes {
            _total: total,
            _data: None,
        })
    }
}

/// Resource lookahead is bounded independently of the active send window.
#[derive(Clone)]
pub(crate) struct ResourceStorage {
    local: Arc<Semaphore>,
    shared: Option<Arc<Budget>>,
}

impl ResourceStorage {
    pub fn new(limits: &Limits, shared: Option<Arc<Budget>>) -> Self {
        Self {
            local: Arc::new(Semaphore::new(limits.max_message_bytes)),
            shared,
        }
    }
}
/// Drop this guard when the resource consumes or abandons its buffered data.
pub struct RetainedBytes {
    _grant: WriteGrant,
}
impl CallContext {
    /// Charge data retained across calls against binding and shared capacity.
    pub fn retain_bytes(&self, n: usize) -> Result<RetainedBytes> {
        let storage = self.storage.as_ref().ok_or_else(|| {
            Status::new("failed_precondition", "RPC resource storage unavailable")
        })?;
        let grant = WriteGrant::reserve(&storage.local, storage.shared.as_ref(), n)?;
        Ok(RetainedBytes {
            _grant: grant.settle(n)?,
        })
    }
}

pub(crate) struct WriteGrant {
    pub bytes: OwnedSemaphorePermit,
    pub shared: Option<BudgetBytes>,
}

impl WriteGrant {
    pub fn reserve(
        pool: &Arc<Semaphore>,
        shared: Option<&Arc<Budget>>,
        size: usize,
    ) -> Result<Self> {
        let mut n = size.min(pool.available_permits());
        if let Some(b) = shared {
            n = n
                .min(b.bytes.available_permits())
                .min(b.data.available_permits());
        }
        let bytes = pool
            .clone()
            .try_acquire_many_owned(n as u32)
            .map_err(|_| Status::exhausted("RPC reply budget exhausted"))?;
        let shared = shared.map(|b| b.reserve_bytes(n)).transpose()?;
        Ok(Self { bytes, shared })
    }
    pub fn settle(mut self, n: usize) -> Result<Self> {
        let extra = self
            .bytes
            .num_permits()
            .checked_sub(n)
            .ok_or_else(|| Status::exhausted("RPC reply exceeds grant"))?;
        drop(self.bytes.split(extra));
        if let Some(s) = &mut self.shared {
            drop(s._total.split(extra));
            if let Some(data) = &mut s._data {
                drop(data.split(extra));
            }
        }
        Ok(self)
    }
}

pub(crate) fn raw_size(n: usize) -> usize {
    n.saturating_add((usize::BITS - n.leading_zeros()).div_ceil(7).max(1) as usize)
}
pub(crate) fn raw_capacity(space: usize) -> usize {
    let mut n = space.saturating_sub(1);
    while n > 0 && raw_size(n) > space {
        n -= 1
    }
    n
}
