use crate::ffi::Cancellation;
use std::collections::BTreeMap;
use std::fmt;
use std::future::Future;
use std::pin::Pin;
use std::sync::Arc;
use std::time::Instant;

pub const CONTRACT_PROTOCOL: &str = "minigo.rpc.contract.v4";
pub const FFI_PROTOCOL: &str = "minigo.mrpc.ffi/v7";
pub const FFI_ROUTE: &str = "minigo.mrpc/v2";
pub const ENDPOINT_PROTOCOL: &str = "minigo.rpc.endpoint.v14";

/// Stable wire codes. Status retains a String so unknown peer codes can be forwarded.
pub mod codes {
    pub const UNKNOWN: &str = "unknown";
    pub const ABORTED: &str = "aborted";
    pub const OUT_OF_RANGE: &str = "out_of_range";
    pub const DATA_LOSS: &str = "data_loss";
    pub const UNAUTHENTICATED: &str = "unauthenticated";
    pub const CANCELED: &str = "canceled";
    pub const INVALID_ARGUMENT: &str = "invalid_argument";
    pub const DEADLINE_EXCEEDED: &str = "deadline_exceeded";
    pub const NOT_FOUND: &str = "not_found";
    pub const ALREADY_EXISTS: &str = "already_exists";
    pub const PERMISSION_DENIED: &str = "permission_denied";
    pub const RESOURCE_EXHAUSTED: &str = "resource_exhausted";
    pub const FAILED_PRECONDITION: &str = "failed_precondition";
    pub const UNIMPLEMENTED: &str = "unimplemented";
    pub const INTERNAL: &str = "internal";
    pub const UNAVAILABLE: &str = "unavailable";
    pub const PROTOCOL: &str = "protocol";
}

pub type BoxFuture<'a, T> = Pin<Box<dyn Future<Output = T> + Send + 'a>>;
pub type Result<T> = std::result::Result<T, Status>;

#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Status {
    pub code: String,
    pub message: String,
    pub metadata: BTreeMap<String, String>,
    pub trailers: BTreeMap<String, String>,
}

impl Status {
    pub fn new(code: impl Into<String>, message: impl Into<String>) -> Self {
        Self {
            code: code.into(),
            message: message.into(),
            metadata: BTreeMap::new(),
            trailers: BTreeMap::new(),
        }
    }
    pub fn with_metadata(
        mut self,
        metadata: BTreeMap<String, String>,
        trailers: BTreeMap<String, String>,
    ) -> Self {
        self.metadata = metadata;
        self.trailers = trailers;
        self
    }
    pub(crate) fn protocol(message: impl Into<String>) -> Self {
        Self::new("protocol", message)
    }
    pub(crate) fn exhausted(message: impl Into<String>) -> Self {
        Self::new("resource_exhausted", message)
    }
}
impl fmt::Display for Status {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(f, "{}: {}", self.code, self.message)
    }
}
impl std::error::Error for Status {}

#[derive(Clone, Debug, Default, PartialEq, Eq, PartialOrd, Ord)]
pub struct Method {
    pub id: String,
    pub service: String,
    pub name: String,
    pub contract_hash: String,
    pub resource_type_hash: String,
    pub final_result: bool,
}
impl Method {
    pub fn validate(&self) -> Result<()> {
        if self.service.is_empty()
            || self.name.is_empty()
            || self.id != format!("{}.{}", self.service, self.name)
            || self.contract_hash.len() != 64
            || ![0, 64].contains(&self.resource_type_hash.len())
        {
            return Err(Status::new("invalid_argument", "invalid RPC method"));
        }
        Ok(())
    }
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Contract {
    pub protocol: String,
    pub methods: Vec<Method>,
    pub value_types: Vec<String>,
}
impl Contract {
    pub fn new(methods: Vec<Method>) -> Self {
        Self {
            protocol: CONTRACT_PROTOCOL.into(),
            methods,
            value_types: Vec::new(),
        }
    }
    pub fn with_value_types(mut self, types: Vec<String>) -> Self {
        self.value_types = types;
        self
    }
    pub fn normalized(&self, limits: &Limits) -> Result<Self> {
        if self.protocol != CONTRACT_PROTOCOL {
            return Err(Status::protocol("unsupported RPC contract protocol"));
        }
        if self.methods.is_empty() {
            return Err(Status::new("invalid_argument", "RPC contract is empty"));
        }
        if self.methods.len() > limits.max_methods || self.value_types.len() > limits.max_methods {
            return Err(Status::exhausted("RPC contract limit exceeded"));
        }
        let mut methods = self.methods.clone();
        for method in &methods {
            method.validate()?;
        }
        methods.sort();
        if methods.windows(2).any(|pair| pair[0] == pair[1]) {
            return Err(Status::new("invalid_argument", "duplicate RPC method"));
        }
        let types = self.value_types.clone();
        if types.iter().any(String::is_empty)
            || types
                .iter()
                .collect::<std::collections::BTreeSet<_>>()
                .len()
                != types.len()
        {
            return Err(Status::new(
                "invalid_argument",
                "invalid RPC schema vocabulary",
            ));
        }
        Ok(Self::new(methods).with_value_types(types))
    }
    pub fn check_support(&self, required: &Contract) -> Result<()> {
        let mut missing = None;
        for method in &required.methods {
            if self.methods.contains(method) {
                continue;
            }
            if self
                .methods
                .iter()
                .any(|available| available.id == method.id)
            {
                return Err(Status::new(
                    "failed_precondition",
                    format!("RPC method contract does not match: {}", method.id),
                ));
            }
            missing = Some(Status::new(
                "unimplemented",
                format!("RPC method is not implemented: {}", method.id),
            ));
        }
        missing.map_or(Ok(()), Err)
    }
}

#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct BindOptions {
    pub affinity_key: String,
    pub labels: BTreeMap<String, String>,
}
impl BindOptions {
    pub fn validate(&self, limits: &Limits) -> Result<()> {
        if self.labels.len() > limits.max_methods {
            return Err(Status::exhausted("RPC label limit exceeded"));
        }
        if self.labels.keys().any(String::is_empty) {
            return Err(Status::new("invalid_argument", "invalid RPC label"));
        }
        Ok(())
    }
}
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct PeerInfo {
    pub identity: String,
    pub attributes: BTreeMap<String, String>,
}
#[derive(Clone, Debug)]
pub struct BindRequest {
    pub contract: Contract,
    pub options: BindOptions,
    pub peer: PeerInfo,
    pub provider: String,
    pub hops: i64,
}
impl BindRequest {
    pub fn new(contract: Contract) -> Self {
        Self {
            contract,
            options: BindOptions::default(),
            peer: PeerInfo::default(),
            provider: String::new(),
            hops: 0,
        }
    }
}

#[derive(Clone, Default)]
pub struct CallContext {
    pub(crate) storage: Option<super::ResourceStorage>,
    pub(crate) reply_bytes: Option<usize>,
    pub(crate) reply_schema: Option<(super::Schema, Limits)>,
    pub(crate) slot: u64,
    pub(crate) observation: Option<Arc<super::observation::Observation>>,
    pub metadata: BTreeMap<String, String>,
    pub response_metadata: Arc<std::sync::Mutex<ResponseMetadata>>,
    pub cancellation: Cancellation,
    pub deadline: Option<Instant>,
    pub peer: PeerInfo,
    pub provider: String,
    pub(crate) resources: Option<std::sync::Arc<super::binding::CallResources>>,
}

#[derive(Clone, Debug, Default)]
pub struct ResponseMetadata {
    pub headers: BTreeMap<String, String>,
    pub trailers: BTreeMap<String, String>,
}

pub fn validate_metadata(metadata: &BTreeMap<String, String>) -> Result<()> {
    if metadata.len() > 64
        || metadata
            .iter()
            .map(|(key, value)| key.len() + value.len())
            .sum::<usize>()
            > 16 * 1024
    {
        return Err(Status::exhausted("RPC metadata limit exceeded"));
    }
    if metadata.keys().any(|key| {
        key.is_empty()
            || !key.bytes().all(|ch| {
                ch.is_ascii_lowercase() || ch.is_ascii_digit() || matches!(ch, b'-' | b'_' | b'.')
            })
    }) {
        return Err(Status::new("invalid_argument", "invalid RPC metadata key"));
    }
    Ok(())
}

#[derive(Clone, Debug)]
pub struct CallEvent {
    pub phase: &'static str,
    pub call_id: u64,
    pub session_id: u64,
    pub result_id: u64,
    pub method: Method,
    pub side: &'static str,
    pub duration: std::time::Duration,
    pub code: String,
    pub request_bytes: usize,
    pub response_bytes: usize,
    pub sent_bytes: usize,
    pub stages: super::CallStages,
}
pub type CallObserver = Arc<dyn Fn(CallEvent) + Send + Sync>;
impl CallContext {
    pub fn with_cancellation(cancellation: Cancellation) -> Self {
        Self {
            cancellation,
            ..Self::default()
        }
    }
    pub fn with_deadline(deadline: Instant) -> Self {
        Self {
            deadline: Some(deadline),
            ..Self::default()
        }
    }
    pub fn check(&self) -> Result<()> {
        if self.cancellation.is_cancelled() {
            return Err(Status::new("canceled", "RPC call canceled"));
        }
        if self
            .deadline
            .is_some_and(|deadline| deadline <= Instant::now())
        {
            return Err(Status::new("deadline_exceeded", "RPC deadline exceeded"));
        }
        Ok(())
    }
    pub async fn run<T>(&self, future: impl Future<Output = Result<T>>) -> Result<T> {
        self.check()?;
        let timeout = async {
            match self.deadline {
                Some(deadline) => super::platform::sleep_until(deadline).await,
                None => std::future::pending().await,
            }
        };
        tokio::select! {
            biased;
            _ = self.cancellation.cancelled() => Err(Status::new("canceled", "RPC call canceled")),
            _ = timeout => Err(Status::new("deadline_exceeded", "RPC deadline exceeded")),
            result = future => result,
        }
    }
}

#[derive(Clone, Debug)]
pub struct Limits {
    pub max_frame_bytes: usize,
    pub max_message_bytes: usize,
    pub max_in_flight_bytes: usize,
    pub max_bindings: usize,
    pub max_pending_calls: usize,
    pub max_pending_results: usize,
    pub max_pending_controls: usize,
    pub max_resources: usize,
    pub max_methods: usize,
    pub max_value_depth: usize,
    pub max_value_elements: usize,
}
impl Default for Limits {
    fn default() -> Self {
        Self {
            max_frame_bytes: 1 << 20,
            max_message_bytes: 8 << 20,
            max_in_flight_bytes: 16 << 20,
            max_bindings: 4096,
            max_pending_calls: 1024,
            max_pending_results: 1024,
            max_pending_controls: 4096,
            max_resources: 65536,
            max_methods: 4096,
            max_value_depth: 128,
            max_value_elements: 1_000_000,
        }
    }
}
