use super::{CallContext, CallEvent};
use std::sync::Mutex;
use std::time::{Duration, Instant};

/// Local measured work. Response waiting includes peer processing.
#[derive(Clone, Copy, Debug, Default)]
pub struct CallStages {
    pub encode: Duration,
    pub queue: Duration,
    pub write: Duration,
    pub wait: Duration,
    pub decode: Duration,
    pub handler: Duration,
    pub decision: Duration,
}
#[derive(Default)]
pub(crate) struct Observation {
    state: Mutex<(CallStages, usize, u64)>,
}
impl Observation {
    pub fn record(&self, phase: &str, duration: Duration) {
        let mut state = self.state.lock().unwrap();
        let stages = &mut state.0;
        match phase {
            "encode" => stages.encode += duration,
            "queue" => stages.queue += duration,
            "write" => stages.write += duration,
            "wait" => stages.wait += duration,
            "decode" => stages.decode += duration,
            "handler" => stages.handler += duration,
            "decision" => stages.decision += duration,
            _ => {}
        }
    }
    pub fn sent(&self, bytes: usize) {
        self.state.lock().unwrap().1 += bytes;
    }
    pub fn identify(&self, id: u64) {
        self.state.lock().unwrap().2 = id;
    }
    pub fn event(&self, mut event: CallEvent) -> CallEvent {
        let state = self.state.lock().unwrap();
        event.stages = state.0;
        event.sent_bytes = state.1;
        if event.call_id == 0 {
            event.call_id = state.2;
        }
        event
    }
}
impl CallContext {
    pub(crate) fn stage(&self) -> Option<Instant> {
        self.observation.as_ref().map(|_| Instant::now())
    }
    pub(crate) fn record(&self, phase: &str, started: Option<Instant>) {
        if let (Some(observation), Some(started)) = (&self.observation, started) {
            observation.record(phase, started.elapsed());
        }
    }
}
