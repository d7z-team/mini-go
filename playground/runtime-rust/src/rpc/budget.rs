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
