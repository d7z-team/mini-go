//! Injectable wall/monotonic time and entropy for deterministic owner polling.

use crate::{
    error::RuntimeError,
    ffi::{Call, Cancellation, Completion},
};
use std::sync::{Arc, mpsc};
use std::time::{Instant, SystemTime, UNIX_EPOCH};

pub trait Clock: Send + Sync {
    fn unix_time(&self) -> (i64, u32);
    fn monotonic_ns(&self) -> u64;
}

/// Advances a wall reading using only local monotonic time.
pub struct ElapsedClock {
    origin: Instant,
    seconds: i64,
    nanoseconds: u32,
}

impl ElapsedClock {
    pub fn new(seconds: i64, nanoseconds: u32) -> Self {
        Self {
            origin: Instant::now(),
            seconds,
            nanoseconds,
        }
    }
}

impl Clock for ElapsedClock {
    fn unix_time(&self) -> (i64, u32) {
        let elapsed = self.origin.elapsed();
        let nanos = u64::from(self.nanoseconds) + u64::from(elapsed.subsec_nanos());
        let seconds = i128::from(self.seconds)
            + i128::from(elapsed.as_secs())
            + i128::from(nanos / 1_000_000_000);
        if seconds > i128::from(i64::MAX) {
            return (i64::MAX, 999_999_999);
        }
        (seconds as i64, (nanos % 1_000_000_000) as u32)
    }
    fn monotonic_ns(&self) -> u64 {
        self.origin.elapsed().as_nanos().min(u128::from(u64::MAX)) as u64
    }
}

pub struct SystemClock {
    origin: Instant,
}
impl Default for SystemClock {
    fn default() -> Self {
        Self {
            origin: Instant::now(),
        }
    }
}
impl Clock for SystemClock {
    fn unix_time(&self) -> (i64, u32) {
        match SystemTime::now().duration_since(UNIX_EPOCH) {
            Ok(duration) => (duration.as_secs() as i64, duration.subsec_nanos()),
            Err(error) => {
                let duration = error.duration();
                if duration.subsec_nanos() == 0 {
                    (-(duration.as_secs() as i64), 0)
                } else {
                    (
                        -(duration.as_secs() as i64) - 1,
                        1_000_000_000 - duration.subsec_nanos(),
                    )
                }
            }
        }
    }
    fn monotonic_ns(&self) -> u64 {
        self.origin.elapsed().as_nanos().min(u128::from(u64::MAX)) as u64
    }
}

pub trait Entropy: Send + Sync {
    /// Returns a partial count and an optional failure; successful bytes remain
    /// observable even when the provider subsequently reports an error.
    fn read(&self, bytes: &mut [u8]) -> (usize, Option<RuntimeError>);

    /// Blocking providers can observe scope cancellation while reading.
    fn read_cancelable(
        &self,
        bytes: &mut [u8],
        _cancel: &Cancellation,
    ) -> (usize, Option<RuntimeError>) {
        self.read(bytes)
    }
}

pub struct SystemEntropy;
impl Entropy for SystemEntropy {
    fn read(&self, bytes: &mut [u8]) -> (usize, Option<RuntimeError>) {
        match getrandom::fill(bytes) {
            Ok(()) => (bytes.len(), None),
            Err(error) => (
                0,
                Some(RuntimeError::new("entropy", "host", error.to_string())),
            ),
        }
    }
}

struct EntropyRequest {
    provider: Arc<dyn Entropy>,
    length: usize,
    cancel: Cancellation,
    completion: Completion,
}

pub(crate) struct EntropyWorker {
    requests: mpsc::SyncSender<EntropyRequest>,
    finished: Cancellation,
}

impl Call for Cancellation {
    fn cancel(&self) {
        Cancellation::cancel(self);
    }
}

impl EntropyWorker {
    pub fn new(capacity: usize) -> Result<Self, RuntimeError> {
        let (requests, queue) = mpsc::sync_channel::<EntropyRequest>(capacity);
        let finished = Cancellation::default();
        let terminal = finished.clone();
        std::thread::Builder::new()
            .name("mini-go-entropy".into())
            .spawn(move || {
                for request in queue {
                    if request.cancel.is_cancelled() {
                        continue;
                    }
                    let mut bytes = vec![0; request.length];
                    let read = std::panic::catch_unwind(std::panic::AssertUnwindSafe(|| {
                        request
                            .provider
                            .read_cancelable(&mut bytes, &request.cancel)
                    }));
                    let (count, error) = match read {
                        Ok((count, _)) if count > bytes.len() => (
                            0,
                            Some(RuntimeError::new("entropy", "read", "invalid read count")),
                        ),
                        Ok((0, None)) => {
                            (0, Some(RuntimeError::new("entropy", "read", "no progress")))
                        }
                        Ok(result) => result,
                        Err(_) => (
                            0,
                            Some(RuntimeError::new(
                                "entropy",
                                "read",
                                "entropy provider panicked",
                            )),
                        ),
                    };
                    bytes.truncate(count);
                    request.completion.complete_entropy(bytes, error);
                }
                terminal.cancel();
            })
            .map_err(|e| RuntimeError::new("entropy", "worker", e.to_string()))?;
        Ok(Self { requests, finished })
    }

    pub fn start(
        &self,
        provider: Arc<dyn Entropy>,
        length: usize,
        cancel: Cancellation,
        completion: Completion,
    ) -> Result<Box<dyn Call>, RuntimeError> {
        self.requests
            .try_send(EntropyRequest {
                provider,
                length,
                cancel: cancel.clone(),
                completion,
            })
            .map_err(|_| {
                RuntimeError::new("pending_limit", "entropy", "entropy queue unavailable")
            })?;
        Ok(Box::new(cancel))
    }

    pub async fn shutdown(self) {
        drop(self.requests);
        self.finished.cancelled().await;
    }
}
