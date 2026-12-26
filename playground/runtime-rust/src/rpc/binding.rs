use super::platform::Handle;
use super::*;
use crate::ffi::Cancellation;
use std::collections::BTreeMap;
use std::sync::{
    Arc, Mutex, Weak,
    atomic::{AtomicBool, AtomicU64, Ordering},
};
use tokio::sync::{Notify, Semaphore, oneshot, watch};

pub(crate) async fn invoke_user<T>(
    future: impl std::future::Future<Output = Result<T>>,
) -> Result<T> {
    let mut future = std::pin::pin!(future);
    std::future::poll_fn(|context| {
        std::panic::catch_unwind(std::panic::AssertUnwindSafe(|| {
            future.as_mut().poll(context)
        }))
        .unwrap_or_else(|_| {
            std::task::Poll::Ready(Err(Status::new("internal", "RPC handler panicked")))
        })
    })
    .await
}

pub trait Provider: Send + Sync {
    fn contract(&self) -> Contract;
    fn provider_id(&self) -> String {
        self.contract()
            .methods
            .into_iter()
            .filter(|method| method.resource_type_hash.is_empty())
            .map(|method| method.service)
            .min()
            .unwrap_or_default()
    }
    fn bind(
        &self,
        context: CallContext,
        request: BindRequest,
    ) -> BoxFuture<'_, Result<Arc<dyn ProviderLease>>>;
}
pub trait ProviderLease: Send + Sync {
    fn delivery_limits(&self, _method: &Method) -> (usize, usize) {
        (usize::MAX, 0)
    }
    fn invoke_encoded(
        &self,
        context: CallContext,
        method: Method,
        arguments: EncodedValues,
    ) -> BoxFuture<'_, Result<ProviderResult>> {
        Box::pin(async move { self.invoke(context, method, arguments.values()?).await })
    }
    fn invoke(
        &self,
        context: CallContext,
        method: Method,
        arguments: Vec<Value>,
    ) -> BoxFuture<'_, Result<ProviderResult>>;
    fn close(&self) -> BoxFuture<'_, Result<()>>;
}
pub trait Resource: Send + Sync + std::any::Any {
    fn invoke_encoded(
        &self,
        context: CallContext,
        method: String,
        arguments: EncodedValues,
    ) -> BoxFuture<'_, Result<EncodedValues>> {
        Box::pin(async move {
            let values = self.invoke(context, method, arguments.values()?).await?;
            arguments
                .schema()
                .encode_values(&values, arguments.limits())
        })
    }
    fn invoke(
        &self,
        context: CallContext,
        method: String,
        arguments: Vec<Value>,
    ) -> BoxFuture<'_, Result<Vec<Value>>>;
    fn close(&self) -> BoxFuture<'_, Result<()>>;
}
pub trait Binder: Send + Sync {
    fn bind(
        &self,
        context: CallContext,
        request: BindRequest,
    ) -> BoxFuture<'_, Result<Arc<RouteSet>>>;
}

pub type MethodHandler =
    Arc<dyn Fn(CallContext, Vec<Value>) -> BoxFuture<'static, Result<Vec<Value>>> + Send + Sync>;
pub struct MethodBinding {
    pub method: Method,
    pub invoke: Option<MethodHandler>,
}
pub type EncodedMethodHandler = Arc<
    dyn Fn(CallContext, EncodedValues) -> BoxFuture<'static, Result<EncodedValues>> + Send + Sync,
>;
pub struct EncodedMethodBinding {
    pub reply_bytes: usize,
    pub method: Method,
    pub invoke: Option<EncodedMethodHandler>,
}
#[derive(Clone)]
enum Handler {
    Dynamic(MethodHandler),
    Encoded(EncodedMethodHandler),
}

/// Immutable provider declarations; each binding owns its selected handler set.
pub struct StaticProvider {
    replies: BTreeMap<Method, usize>,
    contract: Contract,
    handlers: BTreeMap<Method, Handler>,
}
impl StaticProvider {
    pub fn new(bindings: Vec<MethodBinding>) -> Result<Self> {
        let mut methods = Vec::new();
        let mut handlers = BTreeMap::new();
        for binding in bindings {
            if binding.invoke.is_none() && binding.method.resource_type_hash.is_empty() {
                return Err(Status::new("invalid_argument", "RPC method has no handler"));
            }
            methods.push(binding.method.clone());
            if let Some(handler) = binding.invoke {
                handlers.insert(binding.method, Handler::Dynamic(handler));
            }
        }
        Ok(Self {
            replies: BTreeMap::new(),
            contract: Contract::new(methods).normalized(&Limits::default())?,
            handlers,
        })
    }
    pub fn new_encoded(bindings: Vec<EncodedMethodBinding>) -> Result<Self> {
        let mut replies = BTreeMap::new();
        let mut methods = Vec::new();
        let mut handlers = BTreeMap::new();
        for binding in bindings {
            if binding.invoke.is_none() && binding.method.resource_type_hash.is_empty() {
                return Err(Status::new("invalid_argument", "RPC method has no handler"));
            }
            methods.push(binding.method.clone());
            if let Some(handler) = binding.invoke {
                handlers.insert(binding.method.clone(), Handler::Encoded(handler));
            }
            if binding.reply_bytes > 0 {
                if !binding.method.final_result {
                    return Err(Status::new(
                        "invalid_argument",
                        "reserved RPC replies require Final",
                    ));
                }
                replies.insert(binding.method, binding.reply_bytes);
            }
        }
        Ok(Self {
            replies,
            contract: Contract::new(methods).normalized(&Limits::default())?,
            handlers,
        })
    }
}
impl Provider for StaticProvider {
    fn contract(&self) -> Contract {
        self.contract.clone()
    }
    fn bind(
        &self,
        context: CallContext,
        request: BindRequest,
    ) -> BoxFuture<'_, Result<Arc<dyn ProviderLease>>> {
        Box::pin(async move {
            context.check()?;
            self.contract.check_support(&request.contract)?;
            let handlers = self
                .handlers
                .iter()
                .filter(|(method, _)| request.contract.methods.contains(method))
                .map(|(m, h)| (m.clone(), h.clone()))
                .collect();
            Ok(Arc::new(StaticLease {
                replies: self.replies.clone(),
                handlers,
                closed: AtomicBool::new(false),
            }) as Arc<dyn ProviderLease>)
        })
    }
}
struct StaticLease {
    replies: BTreeMap<Method, usize>,
    handlers: BTreeMap<Method, Handler>,
    closed: AtomicBool,
}
impl ProviderLease for StaticLease {
    fn delivery_limits(&self, m: &Method) -> (usize, usize) {
        (usize::MAX, self.replies.get(m).copied().unwrap_or(0))
    }
    fn invoke(
        &self,
        context: CallContext,
        method: Method,
        arguments: Vec<Value>,
    ) -> BoxFuture<'_, Result<ProviderResult>> {
        Box::pin(async move {
            if self.closed.load(Ordering::Acquire) {
                return Err(Status::new("unavailable", "RPC provider lease closed"));
            }
            let handler = self
                .handlers
                .get(&method)
                .ok_or_else(|| Status::new("unimplemented", "RPC handler unavailable"))?;
            match handler {
                Handler::Dynamic(handler) => {
                    Ok(ProviderResult::new(handler(context, arguments).await?))
                }
                Handler::Encoded(handler) => {
                    let schema = Schema::new(&[], &Limits::default())?;
                    let arguments = schema.encode_values(&arguments, &Limits::default())?;
                    Ok(ProviderResult::new(
                        handler(context, arguments).await?.values()?,
                    ))
                }
            }
        })
    }
    fn invoke_encoded(
        &self,
        context: CallContext,
        method: Method,
        arguments: EncodedValues,
    ) -> BoxFuture<'_, Result<ProviderResult>> {
        Box::pin(async move {
            if self.closed.load(Ordering::Acquire) {
                return Err(Status::new("unavailable", "RPC provider lease closed"));
            }
            match self
                .handlers
                .get(&method)
                .ok_or_else(|| Status::new("unimplemented", "RPC handler unavailable"))?
            {
                Handler::Dynamic(handler) => Ok(ProviderResult::new(
                    handler(context, arguments.values()?).await?,
                )),
                Handler::Encoded(handler) => {
                    Ok(ProviderResult::encoded(handler(context, arguments).await?))
                }
            }
        })
    }
    fn close(&self) -> BoxFuture<'_, Result<()>> {
        Box::pin(async {
            self.closed.store(true, Ordering::Release);
            Ok(())
        })
    }
}

/// Proxy providers retain a downstream decision until their caller decides.
pub struct ProviderResult {
    pub values: Vec<Value>,
    pub encoded: Option<EncodedValues>,
    pub decision: Option<PendingResult>,
}
impl ProviderResult {
    pub fn new(values: Vec<Value>) -> Self {
        Self {
            values,
            encoded: None,
            decision: None,
        }
    }
    pub fn encoded(values: EncodedValues) -> Self {
        Self {
            values: Vec::new(),
            encoded: Some(values),
            decision: None,
        }
    }
    pub fn proxy(result: PendingResult) -> Self {
        Self {
            values: result.values.clone(),
            encoded: result.encoded.clone(),
            decision: Some(result),
        }
    }
}

#[derive(Clone, Debug)]
pub struct Call {
    pub method: Method,
    pub receiver: Option<ResourceRef>,
    pub arguments: Vec<Value>,
}

type Decision = (bool, oneshot::Sender<Result<AcceptedResult>>);

/// A provisional reply; dropping it requests discard from its existing owner.
pub struct PendingResult {
    pub values: Vec<Value>,
    pub encoded: Option<EncodedValues>,
    pub metadata: BTreeMap<String, String>,
    pub trailers: BTreeMap<String, String>,
    pub(crate) decision: Option<oneshot::Sender<Decision>>,
}
impl PendingResult {
    pub async fn accept(mut self) -> Result<AcceptedResult> {
        if self.decision.is_none() {
            return Ok(AcceptedResult {
                values: std::mem::take(&mut self.values),
                encoded: self.encoded.take(),
                release: None,
                forwarded: Vec::new(),
            });
        }
        let (sender, receiver) = oneshot::channel();
        self.decision
            .take()
            .ok_or_else(|| Status::protocol("RPC result already decided"))?
            .send((true, sender))
            .map_err(|_| Status::new("unavailable", "RPC result owner closed"))?;
        receiver
            .await
            .map_err(|_| Status::new("unavailable", "RPC result owner closed"))?
    }
    pub async fn discard(mut self) -> Result<()> {
        let (sender, receiver) = oneshot::channel();
        if let Some(decision) = self.decision.take() {
            if decision.send((false, sender)).is_err() {
                return Ok(());
            }
            receiver
                .await
                .map_err(|_| Status::new("unavailable", "RPC result owner closed"))??;
        }
        Ok(())
    }
}

impl Drop for PendingResult {
    fn drop(&mut self) {
        let Some(decision) = self.decision.take() else {
            return;
        };
        let (sender, _receiver) = oneshot::channel();
        let _ = decision.send((false, sender));
    }
}

/// Accepted resources remain protected until their final consumer commits delivery.
pub struct AcceptedResult {
    pub values: Vec<Value>,
    pub encoded: Option<EncodedValues>,
    pub(crate) release: Option<Box<dyn FnOnce() + Send>>,
    pub(crate) forwarded: Vec<AcceptedResult>,
}
impl AcceptedResult {
    pub fn consume_encoded(mut self, schema: &Schema, limits: &Limits) -> Result<EncodedValues> {
        let values = if let Some(values) = self.encoded.take() {
            schema.convert(&values, limits)?
        } else {
            schema.encode_values(&self.values, limits)?
        };
        self.release = None;
        for forwarded in std::mem::take(&mut self.forwarded) {
            forwarded.commit();
        }
        Ok(values)
    }
    pub fn consume(mut self) -> Vec<Value> {
        self.release = None;
        for forwarded in std::mem::take(&mut self.forwarded) {
            forwarded.commit();
        }
        if let Some(encoded) = self.encoded.take() {
            return encoded.values().expect("validated RPC payload");
        }
        std::mem::take(&mut self.values)
    }
    /// Commits ownership without materializing dynamic values.
    pub fn commit(mut self) {
        self.release = None;
        for forwarded in std::mem::take(&mut self.forwarded) {
            forwarded.commit();
        }
    }
}
impl Drop for AcceptedResult {
    fn drop(&mut self) {
        if let Some(release) = self.release.take() {
            release();
        }
    }
}

pub(crate) trait Binding: Send + Sync {
    fn invoke_encoded(
        &self,
        context: CallContext,
        call: Call,
        arguments: EncodedValues,
    ) -> BoxFuture<'_, Result<PendingResult>> {
        Box::pin(async move {
            self.invoke(
                context,
                Call {
                    arguments: arguments.values()?,
                    ..call
                },
            )
            .await
        })
    }
    fn resource_count(&self) -> usize;
    fn drain(&self);
    fn invoke(&self, context: CallContext, call: Call) -> BoxFuture<'_, Result<PendingResult>>;
    fn validate_resource(&self, reference: &ResourceRef) -> Result<()>;
    fn drop_resource(
        &self,
        context: CallContext,
        reference: ResourceRef,
    ) -> BoxFuture<'_, Result<()>>;
    fn begin_shutdown(&self);
    fn shutdown(&self) -> BoxFuture<'_, Result<()>>;
}

pub(crate) struct Delivery {
    pub args: usize,
    pub replies: BTreeMap<Method, usize>,
    pub limits: Limits,
}

pub struct RouteSet {
    pub(crate) delivery: Delivery,
    storage: ResourceStorage,
    slots: BTreeMap<Method, u64>,
    pub contract: Contract,
    pub epoch: u64,
    schema: Schema,
    pub(crate) binding: Arc<dyn Binding>,
    handles: Mutex<BTreeMap<u64, Weak<ResourceHandle>>>,
}
impl RouteSet {
    pub fn resource_count(&self) -> usize {
        self.binding.resource_count()
    }
    /// Stops new service calls; existing resources keep their binding until released.
    pub fn close(&self) {
        self.binding.drain();
    }
    pub(crate) fn new(
        contract: Contract,
        epoch: u64,
        binding: Arc<dyn Binding>,
        schema: Schema,
        delivery: Delivery,
    ) -> Arc<Self> {
        Arc::new(Self {
            storage: ResourceStorage::new(&delivery.limits, None),
            delivery,
            slots: contract
                .methods
                .iter()
                .cloned()
                .enumerate()
                .map(|(i, m)| (m, i as u64))
                .collect(),
            schema,
            contract,
            epoch,
            binding,
            handles: Mutex::new(BTreeMap::new()),
        })
    }
    pub fn schema(&self) -> &Schema {
        &self.schema
    }
    pub async fn invoke(&self, context: CallContext, call: Call) -> Result<PendingResult> {
        let mut result = self.invoke_prepared(context, call, None).await?;
        if let Some(encoded) = result.encoded.take() {
            result.values = encoded.values()?;
        }
        Ok(result)
    }
    pub async fn invoke_encoded(
        &self,
        context: CallContext,
        method: Method,
        receiver: Option<ResourceRef>,
        arguments: EncodedValues,
    ) -> Result<PendingResult> {
        self.invoke_prepared(
            context,
            Call {
                method,
                receiver,
                arguments: Vec::new(),
            },
            Some(arguments),
        )
        .await
    }
    pub(crate) fn method_slot(&self, method: &Method) -> Result<u64> {
        self.slots
            .get(method)
            .copied()
            .ok_or_else(|| Status::new("unimplemented", "RPC method is not bound"))
    }
    async fn invoke_prepared(
        &self,
        mut context: CallContext,
        call: Call,
        arguments: Option<EncodedValues>,
    ) -> Result<PendingResult> {
        context.check()?;
        validate_metadata(&context.metadata)?;
        context.slot = self.method_slot(&call.method)?;
        if let Some(want) = self.delivery.replies.get(&call.method) {
            let n = context
                .reply_bytes
                .unwrap_or(*want)
                .min(*want)
                .min(self.delivery.limits.max_message_bytes);
            if n == 0 {
                return Err(Status::exhausted("RPC reply does not fit"));
            }
            context.storage.get_or_insert_with(|| self.storage.clone());
            context.reply_bytes = Some(n);
            let limits = match context.reply_schema.take() {
                Some((schema, limits)) => {
                    if self.schema.types != schema.types {
                        return Err(Status::new(
                            "failed_precondition",
                            "reserved reply requires the same type table",
                        ));
                    }
                    limits.intersect(&self.delivery.limits)
                }
                None => self.delivery.limits.clone(),
            };
            context.reply_schema = Some((self.schema.clone(), limits));
        }
        let grant = context
            .reply_bytes
            .zip(context.reply_schema.as_ref().map(|(_, l)| l.clone()));
        let final_result = call.method.final_result;
        let response_metadata = context.response_metadata.clone();
        let result = if let Some(arguments) = arguments {
            let arguments = if let Some((_, limits)) = &grant {
                self.schema.convert(&arguments, limits)?
            } else {
                arguments
            };
            self.binding.invoke_encoded(context, call, arguments).await
        } else {
            self.binding.invoke(context, call).await
        };
        let mut result = result.map_err(|mut error| {
            let response = response_metadata.lock().unwrap();
            if error.metadata.is_empty() {
                error.metadata = response.headers.clone();
            }
            if error.trailers.is_empty() {
                error.trailers = response.trailers.clone();
            }
            match validate_metadata(&error.metadata)
                .and_then(|_| validate_metadata(&error.trailers))
            {
                Ok(()) => error,
                Err(invalid) => invalid,
            }
        })?;
        if final_result {
            let response = response_metadata.lock().unwrap();
            if !response.headers.is_empty() {
                result.metadata.clone_from(&response.headers);
            }
            if !response.trailers.is_empty() {
                result.trailers.clone_from(&response.trailers);
            }
        }
        if let Err(invalid) =
            validate_metadata(&result.metadata).and_then(|_| validate_metadata(&result.trailers))
        {
            result.discard().await?;
            return Err(invalid);
        }
        if let Some((max, limits)) = grant {
            let length = if let Some(encoded) = &result.encoded {
                self.schema.convert(encoded, &limits)?.bytes().len()
            } else {
                self.schema.encode(&result.values, &limits)?.len()
            };
            if length > max || !result.metadata.is_empty() || !result.trailers.is_empty() {
                result.discard().await?;
                return Err(Status::exhausted("RPC reply exceeds grant"));
            }
        }
        if !final_result {
            return Ok(result);
        }
        if result
            .encoded
            .as_ref()
            .is_some_and(|values| values.resources().next().is_some())
            || result
                .values
                .iter()
                .any(|value| matches!(value.data, Data::Resource(_)))
        {
            result.discard().await?;
            return Err(Status::new(
                "failed_precondition",
                "RPC final delivery requires data-only results",
            ));
        }
        let metadata = std::mem::take(&mut result.metadata);
        let trailers = std::mem::take(&mut result.trailers);
        let mut accepted = result.accept().await?;
        let encoded = accepted.encoded.take();
        let values = accepted.consume();
        Ok(PendingResult {
            values,
            encoded,
            metadata,
            trailers,
            decision: None,
        })
    }
    pub fn bind_resource(self: &Arc<Self>, reference: ResourceRef) -> Result<Arc<ResourceHandle>> {
        self.binding.validate_resource(&reference)?;
        let mut handles = self.handles.lock().unwrap();
        handles.retain(|_, value| value.strong_count() != 0);
        if let Some(handle) = handles.get(&reference.object_id).and_then(Weak::upgrade) {
            return Ok(handle);
        }
        let handle = Arc::new(ResourceHandle {
            routes: self.clone(),
            reference,
            closed: AtomicBool::new(false),
        });
        handles.insert(handle.reference.object_id, Arc::downgrade(&handle));
        Ok(handle)
    }
    pub async fn drop_resource(&self, context: CallContext, reference: ResourceRef) -> Result<()> {
        self.binding.drop_resource(context, reference).await
    }
    pub async fn shutdown(&self) -> Result<()> {
        self.binding.begin_shutdown();
        self.binding.shutdown().await
    }
}
impl Drop for RouteSet {
    fn drop(&mut self) {
        self.binding.begin_shutdown();
    }
}

pub struct ResourceHandle {
    routes: Arc<RouteSet>,
    reference: ResourceRef,
    closed: AtomicBool,
}
impl ResourceHandle {
    pub fn routes(&self) -> &Arc<RouteSet> {
        &self.routes
    }
    pub fn reference(&self, owner: &Arc<RouteSet>) -> Result<ResourceRef> {
        if !Arc::ptr_eq(owner, &self.routes) || self.closed.load(Ordering::Acquire) {
            return Err(Status::new(
                "invalid_argument",
                "RPC resource belongs to another binding or is closed",
            ));
        }
        self.routes.binding.validate_resource(&self.reference)?;
        Ok(self.reference.clone())
    }
    pub async fn close(&self, context: CallContext) -> Result<()> {
        if self.closed.load(Ordering::Acquire) {
            return Ok(());
        }
        let result = self
            .routes
            .drop_resource(context, self.reference.clone())
            .await;
        if self.closed.load(Ordering::Acquire) {
            return Ok(());
        }
        result?;
        self.closed.store(true, Ordering::Release);
        Ok(())
    }
}

struct ResourceEntry {
    reference: ResourceRef,
    resource: Arc<dyn Resource>,
    active: AtomicBool,
    closing: Cancellation,
    calls: Arc<Semaphore>,
    capacity: u32,
    attempt: Mutex<watch::Sender<Option<Result<()>>>>,
    retry: Notify,
    finished: AtomicBool,
}

impl ResourceEntry {
    fn close_attempt(&self) -> watch::Receiver<Option<Result<()>>> {
        let mut attempt = self.attempt.lock().unwrap();
        if !self.finished.load(Ordering::Acquire) && matches!(&*attempt.borrow(), Some(Err(_))) {
            *attempt = watch::channel(None).0;
            self.retry.notify_one();
        }
        self.closing.cancel();
        attempt.subscribe()
    }
}

pub(crate) struct CallResources {
    owner: Weak<LocalState>,
    borrowed: Mutex<BTreeMap<u64, Arc<ResourceEntry>>>,
    entries: Mutex<Option<Vec<Arc<ResourceEntry>>>>,
}
impl CallContext {
    pub fn export(
        &self,
        resource: Arc<dyn Resource>,
        type_hash: impl Into<String>,
    ) -> Result<Value> {
        let exports = self
            .resources
            .as_ref()
            .ok_or_else(|| Status::new("invalid_argument", "RPC call cannot export resources"))?;
        let owner = exports
            .owner
            .upgrade()
            .ok_or_else(|| Status::new("unavailable", "RPC binding closed"))?;
        let mut entries = exports.entries.lock().unwrap();
        let entries = entries
            .as_mut()
            .ok_or_else(|| Status::new("unavailable", "RPC call finished"))?;
        let mut registry = owner.resources.lock().unwrap();
        if owner.closing.is_cancelled() {
            return Err(Status::new("unavailable", "RPC binding closed"));
        }
        let permit = owner
            .resource_slots
            .clone()
            .try_acquire_owned()
            .map_err(|_| Status::exhausted("RPC resource limit exceeded"))?;
        let id = owner
            .next_resource
            .try_update(Ordering::AcqRel, Ordering::Acquire, |id| id.checked_add(1))
            .map_err(|_| Status::exhausted("RPC resource ID space exhausted"))?;
        let reference = ResourceRef {
            epoch: owner.epoch,
            object_id: id,
            type_hash: type_hash.into(),
        };
        reference.validate()?;
        let (done, _) = watch::channel(None);
        let entry = Arc::new(ResourceEntry {
            reference: reference.clone(),
            resource,
            active: AtomicBool::new(false),
            closing: Cancellation::default(),
            calls: Arc::new(Semaphore::new(owner.limits.max_pending_calls)),
            capacity: owner.limits.max_pending_calls as u32,
            attempt: Mutex::new(done),
            retry: Notify::new(),
            finished: AtomicBool::new(false),
        });
        registry.insert(id, entry.clone());
        entries.push(entry.clone());
        let weak = Arc::downgrade(&owner);
        let shutdown = owner.closing.clone();
        owner.runtime.spawn(async move {
            tokio::select! { _ = shutdown.cancelled() => {}, _ = entry.closing.cancelled() => {} }
            entry.closing.cancel();
            let _calls = entry.calls.acquire_many(entry.capacity).await;
            loop {
                let done = entry.attempt.lock().unwrap().clone();
                let final_attempt = shutdown.is_cancelled();
                let result = invoke_user(async { entry.resource.close().await }).await;
                let terminal = result.is_ok() || final_attempt;
                if terminal {
                    entry.finished.store(true, Ordering::Release);
                }
                if terminal && let Some(owner) = weak.upgrade() {
                    if let Err(error) = &result {
                        *owner.cleanup_error.lock().unwrap() = Some(error.clone());
                    }
                    owner.resources.lock().unwrap().remove(&id);
                    owner.finalize_if_idle();
                }
                if terminal {
                    // A caller observing closure may immediately export again.
                    drop(permit);
                    done.send_replace(Some(result));
                    break;
                }
                done.send_replace(Some(result));
                tokio::select! { _ = shutdown.cancelled() => {}, _ = entry.retry.notified() => {} }
                let mut attempt = entry.attempt.lock().unwrap();
                if matches!(&*attempt.borrow(), Some(Err(_))) {
                    *attempt = watch::channel(None).0;
                }
            }
        });
        Ok(Value::resource(reference))
    }
    pub fn resolve(&self, reference: &ResourceRef) -> Result<Arc<dyn Resource>> {
        reference.validate()?;
        if let Some(resources) = &self.resources
            && let Some(entry) = resources.borrowed.lock().unwrap().get(&reference.object_id)
            && entry.reference == *reference
        {
            return Ok(entry.resource.clone());
        }
        let owner = self
            .resources
            .as_ref()
            .and_then(|resources| resources.owner.upgrade())
            .ok_or_else(|| Status::new("unavailable", "RPC binding closed"))?;
        Ok(owner.resource(reference, true)?.resource.clone())
    }
}

struct LocalState {
    runtime: Handle,
    limits: Limits,
    epoch: u64,
    leases: BTreeMap<String, Arc<dyn ProviderLease>>,
    resources: Mutex<BTreeMap<u64, Arc<ResourceEntry>>>,
    next_resource: AtomicU64,
    resource_slots: Arc<Semaphore>,
    call_slots: Arc<Semaphore>,
    result_slots: Arc<Semaphore>,
    closing: Cancellation,
    draining: AtomicBool,
    cleanup_error: Mutex<Option<Status>>,
    done: watch::Receiver<Option<Result<()>>>,
    peer: PeerInfo,
    provider: String,
}
impl LocalState {
    async fn deliver(
        &self,
        context: &CallContext,
        final_result: bool,
        response: ProviderResult,
        entries: Vec<Arc<ResourceEntry>>,
        send: oneshot::Sender<Result<PendingResult>>,
    ) {
        let ProviderResult {
            values,
            encoded,
            decision: proxy,
        } = response;
        let mut metadata = context.response_metadata.lock().unwrap().clone();
        if let Some(proxy) = &proxy {
            if metadata.headers.is_empty() {
                metadata.headers.clone_from(&proxy.metadata);
            }
            if metadata.trailers.is_empty() {
                metadata.trailers.clone_from(&proxy.trailers);
            }
        }
        let mut pending = PendingResult {
            values,
            encoded,
            metadata: metadata.headers,
            trailers: metadata.trailers,
            decision: None,
        };
        if final_result && proxy.is_none() {
            let _ = send.send(Ok(pending));
            return;
        }
        let (decision, decisions) = oneshot::channel();
        pending.decision = Some(decision);
        let values = pending.values.clone();
        let encoded = pending.encoded.clone();
        let _ = send.send(Ok(pending));
        let decision = tokio::select! {
            _ = self.closing.cancelled() => None,
            decision = decisions => decision.ok(),
        };
        let Some((true, ack)) = decision else {
            let result = discard_exports(entries, proxy).await;
            if let Some((false, ack)) = decision {
                let _ = ack.send(result.map(|()| AcceptedResult {
                    values: Vec::new(),
                    encoded: None,
                    release: None,
                    forwarded: Vec::new(),
                }));
            }
            return;
        };
        let mut forwarded = Vec::new();
        if let Some(proxy) = proxy {
            match proxy.accept().await {
                Ok(accepted) => forwarded.push(accepted),
                Err(error) => {
                    let _ = discard_exports(entries, None).await;
                    let _ = ack.send(Err(error));
                    return;
                }
            }
        }
        for entry in &entries {
            entry.active.store(true, Ordering::Release);
        }
        let _ = ack.send(Ok(AcceptedResult {
            values,
            encoded,
            forwarded,
            release: Some(Box::new(move || {
                for entry in entries {
                    entry.closing.cancel();
                }
            })),
        }));
    }

    fn finalize_if_idle(&self) {
        if self.draining.load(Ordering::Acquire)
            && self.call_slots.available_permits() == self.limits.max_pending_calls
            && self.resources.lock().unwrap().is_empty()
        {
            self.closing.cancel();
        }
    }
    fn resource(&self, reference: &ResourceRef, active: bool) -> Result<Arc<ResourceEntry>> {
        reference.validate()?;
        if reference.epoch != self.epoch {
            return Err(Status::new(
                "invalid_argument",
                "RPC resource belongs to another binding",
            ));
        }
        let entry = self
            .resources
            .lock()
            .unwrap()
            .get(&reference.object_id)
            .cloned()
            .ok_or_else(|| Status::new("not_found", "RPC resource is closed"))?;
        if entry.reference != *reference
            || entry.closing.is_cancelled()
            || active && !entry.active.load(Ordering::Acquire)
        {
            return Err(Status::new(
                "invalid_argument",
                "RPC resource is closed or provisional",
            ));
        }
        Ok(entry)
    }
}

async fn discard_exports(
    entries: Vec<Arc<ResourceEntry>>,
    proxy: Option<PendingResult>,
) -> Result<()> {
    for entry in &entries {
        entry.closing.cancel();
    }
    let mut result = match proxy {
        Some(proxy) => proxy.discard().await,
        None => Ok(()),
    };
    for entry in entries {
        let mut done = entry.attempt.lock().unwrap().subscribe();
        if let Ok(closed) = done.wait_for(|v| v.is_some()).await
            && let Some(Err(error)) = &*closed
        {
            result = Err(error.clone());
        }
    }
    result
}

struct LocalBinding(Arc<LocalState>);
impl LocalBinding {
    fn invoke_prepared(
        &self,
        mut context: CallContext,
        call: Call,
        arguments: Option<EncodedValues>,
    ) -> BoxFuture<'_, Result<PendingResult>> {
        Box::pin(async move {
            let state = &self.0;
            if state.closing.is_cancelled()
                || call.receiver.is_none() && state.draining.load(Ordering::Acquire)
            {
                return Err(Status::new("unavailable", "RPC binding closed"));
            }
            if let Some(arguments) = &arguments {
                arguments.validate(&state.limits)?;
            } else {
                validate_values(&call.arguments, &state.limits)?;
            }
            let mut borrowed = BTreeMap::new();
            if let Some(arguments) = &arguments {
                for reference in arguments.resources() {
                    borrowed.insert(reference.object_id, state.resource(reference, true)?);
                }
            }
            for value in &call.arguments {
                if let Data::Resource(reference) = &value.data {
                    borrowed.insert(reference.object_id, state.resource(reference, true)?);
                }
            }
            let resource = call
                .receiver
                .as_ref()
                .map(|reference| state.resource(reference, true))
                .transpose()?;
            if let Some(resource) = &resource {
                if call.method.resource_type_hash != resource.reference.type_hash {
                    return Err(Status::new(
                        "invalid_argument",
                        "RPC receiver type mismatch",
                    ));
                }
                borrowed.insert(resource.reference.object_id, resource.clone());
            } else if !call.method.resource_type_hash.is_empty() {
                return Err(Status::new("invalid_argument", "RPC receiver required"));
            }
            let permit = state
                .call_slots
                .clone()
                .try_acquire_owned()
                .map_err(|_| Status::exhausted("RPC pending call limit exceeded"))?;
            let result_permit = state
                .result_slots
                .clone()
                .try_acquire_owned()
                .map_err(|_| Status::exhausted("RPC pending result limit exceeded"))?;
            let exports = Arc::new(CallResources {
                owner: Arc::downgrade(state),
                borrowed: Mutex::new(borrowed.clone()),
                entries: Mutex::new(Some(Vec::new())),
            });
            context.resources = Some(exports.clone());
            context.peer = state.peer.clone();
            context.provider = state.provider.clone();
            let resource_permits = tokio::select! {
                biased;
                _ = state.closing.cancelled() => {
                    return Err(Status::new("unavailable", "RPC binding closed"));
                }
                result = context.run(async {
                    let mut permits = Vec::with_capacity(borrowed.len());
                    for resource in borrowed.values() {
                        let permit = resource
                            .calls
                            .clone()
                            .acquire_owned()
                            .await
                            .map_err(|_| Status::new("internal", "RPC resource owner failed"))?;
                        if resource.closing.is_cancelled() {
                            return Err(Status::new("unavailable", "RPC resource closing"));
                        }
                        permits.push(permit);
                    }
                    Ok(permits)
                }) => result?,
            };
            let (mut send, receive) = oneshot::channel();
            let state = state.clone();
            let wait_context = context.clone();
            self.0.runtime.spawn(async move {
                let final_result = call.method.final_result;
                let invocation = async {
                    if let Some(resource) = resource {
                        let name = call.method.name;
                        return match arguments {
                            Some(values) => resource.resource.invoke_encoded(context.clone(), name, values).await.map(ProviderResult::encoded),
                            None => resource.resource.invoke(context.clone(), name, call.arguments).await.map(ProviderResult::new),
                        };
                    }
                    let lease = state.leases.get(&call.method.service)
                        .ok_or_else(|| Status::new("unimplemented", "RPC service not bound"))?;
                    match arguments {
                        Some(values) => lease.invoke_encoded(context.clone(), call.method, values).await,
                        None => lease.invoke(context.clone(), call.method, call.arguments).await,
                    }
                };
                let response = tokio::select! {
                    _ = send.closed() => Err(Status::new("canceled", "RPC caller dropped")),
                    _ = state.closing.cancelled() => Err(Status::new("unavailable", "RPC binding closed")),
                    response = context.run(invoke_user(invocation)) => response,
                };
                let entries = exports.entries.lock().unwrap().take().unwrap_or_default();
                exports.borrowed.lock().unwrap().clear();
                drop(resource_permits);
                let response = response.and_then(|response| {
                    if final_result && !entries.is_empty() {
                        return Err(Status::new("failed_precondition", "RPC final delivery requires data-only results"));
                    }
                    if let Some(encoded) = &response.encoded {
                        encoded.validate(&state.limits)?;
                    } else {
                        validate_values(&response.values, &state.limits)?;
                    }
                    Ok(response)
                });
                match response {
                    Err(error) => {
                        let _ = discard_exports(entries, None).await;
                        let _ = send.send(Err(error));
                    }
                    Ok(response) => {
                        state.deliver(&context, final_result, response, entries, send).await;
                    }
                }
                drop(permit);
                drop(result_permit);
                state.finalize_if_idle();
            });
            wait_context
                .run(async {
                    receive
                        .await
                        .map_err(|_| Status::new("internal", "RPC provider task failed"))?
                })
                .await
        })
    }
}
impl Binding for LocalBinding {
    fn resource_count(&self) -> usize {
        self.0.resources.lock().unwrap().len()
    }
    fn drain(&self) {
        self.0.draining.store(true, Ordering::Release);
        self.0.finalize_if_idle();
    }
    fn invoke(&self, context: CallContext, call: Call) -> BoxFuture<'_, Result<PendingResult>> {
        self.invoke_prepared(context, call, None)
    }
    fn invoke_encoded(
        &self,
        context: CallContext,
        call: Call,
        arguments: EncodedValues,
    ) -> BoxFuture<'_, Result<PendingResult>> {
        self.invoke_prepared(context, call, Some(arguments))
    }
    fn validate_resource(&self, reference: &ResourceRef) -> Result<()> {
        self.0.resource(reference, false).map(|_| ())
    }
    fn drop_resource(
        &self,
        context: CallContext,
        reference: ResourceRef,
    ) -> BoxFuture<'_, Result<()>> {
        Box::pin(async move {
            if reference.epoch != self.0.epoch {
                return Err(Status::new(
                    "invalid_argument",
                    "RPC resource belongs to another binding",
                ));
            }
            let entry = self
                .0
                .resources
                .lock()
                .unwrap()
                .get(&reference.object_id)
                .cloned();
            if let Some(entry) = entry {
                if entry.reference != reference {
                    return Err(Status::new(
                        "invalid_argument",
                        "RPC resource type mismatch",
                    ));
                }
                if context.resources.as_ref().is_some_and(|resources| {
                    resources
                        .owner
                        .upgrade()
                        .is_some_and(|owner| Arc::ptr_eq(&owner, &self.0))
                        && resources
                            .borrowed
                            .lock()
                            .unwrap()
                            .contains_key(&reference.object_id)
                }) {
                    return Err(Status::new(
                        "failed_precondition",
                        "RPC resource cannot close while borrowed by the current call",
                    ));
                }
                let mut done = entry.close_attempt();
                context
                    .run(async {
                        let result = done
                            .wait_for(|v| v.is_some())
                            .await
                            .map_err(|_| Status::new("internal", "RPC resource owner failed"))?;
                        result.as_ref().unwrap().clone()
                    })
                    .await?;
            } else if self.0.closing.is_cancelled() {
                let mut done = self.0.done.clone();
                return context
                    .run(async {
                        let result = done
                            .wait_for(|value| value.is_some())
                            .await
                            .map_err(|_| Status::new("internal", "RPC binding owner failed"))?;
                        result.as_ref().unwrap().clone()
                    })
                    .await;
            }
            Ok(())
        })
    }
    fn begin_shutdown(&self) {
        self.0.closing.cancel();
    }
    fn shutdown(&self) -> BoxFuture<'_, Result<()>> {
        Box::pin(async move {
            let mut done = self.0.done.clone();
            let result = done
                .wait_for(|v| v.is_some())
                .await
                .map_err(|_| Status::new("internal", "RPC binding owner failed"))?;
            result.as_ref().unwrap().clone()
        })
    }
}

static NEXT_EPOCH: AtomicU64 = AtomicU64::new(1);

pub struct LocalBinder {
    runtime: Handle,
    limits: Limits,
    services: BTreeMap<String, Arc<dyn Provider>>,
}
impl LocalBinder {
    pub fn new(runtime: Handle, limits: Limits, providers: Vec<Arc<dyn Provider>>) -> Result<Self> {
        limits.validate()?;
        let mut services = BTreeMap::new();
        for provider in providers {
            let contract = provider.contract().normalized(&limits)?;
            let names: std::collections::BTreeSet<_> = contract
                .methods
                .iter()
                .filter(|m| m.resource_type_hash.is_empty())
                .map(|m| m.service.clone())
                .collect();
            if names.is_empty() {
                return Err(Status::new(
                    "invalid_argument",
                    "RPC provider has no service methods",
                ));
            }
            for name in names {
                if services.insert(name, provider.clone()).is_some() {
                    return Err(Status::new(
                        "already_exists",
                        "RPC service has multiple providers",
                    ));
                }
            }
        }
        Ok(Self {
            runtime,
            limits,
            services,
        })
    }
}
impl Binder for LocalBinder {
    fn bind(
        &self,
        context: CallContext,
        request: BindRequest,
    ) -> BoxFuture<'_, Result<Arc<RouteSet>>> {
        Box::pin(async move {
            context.check()?;
            request.options.validate(&self.limits)?;
            let contract = request.contract.normalized(&self.limits)?;
            let schema = Schema::new(&contract.value_types, &self.limits)?;
            let mut groups: BTreeMap<String, Vec<Method>> = BTreeMap::new();
            let mut available = Vec::new();
            for method in &contract.methods {
                if method.resource_type_hash.is_empty() {
                    groups
                        .entry(method.service.clone())
                        .or_default()
                        .push(method.clone());
                }
            }
            for (service, methods) in &groups {
                let provider = self.services.get(service).ok_or_else(|| {
                    Status::new(
                        "unimplemented",
                        format!("RPC service is not implemented: {service}"),
                    )
                })?;
                let declared = provider.contract();
                declared.check_support(&Contract::new(methods.clone()))?;
                available.extend(declared.methods);
            }
            Contract::new(available).check_support(&contract)?;
            let runtime = self.runtime.clone();
            let limits = self.limits.clone();
            let services = self.services.clone();
            let wait = context.clone();
            let (mut sender, receiver) = oneshot::channel();
            self.runtime.spawn(async move {
                let mut leases = BTreeMap::new();
                let mut failure = None;
                for (service, methods) in groups {
                    let mut selected = request.clone();
                    selected.contract = Contract::new(methods).with_value_types(contract.value_types.clone());
                    let bound = tokio::select! {
                        _ = sender.closed() => Err(Status::new("canceled", "RPC bind caller dropped")),
                        result = context
                        .run(invoke_user(async {
                            services[&service].bind(context.clone(), selected).await
                        })) => result,
                    };
                    match bound {
                        Ok(lease) => {
                            leases.insert(service, lease);
                        }
                        Err(error) => {
                            failure = Some(error);
                            break;
                        }
                    }
                }
                if let Some(error) = failure {
                    for lease in leases.values() {
                        let _ = lease.close().await;
                    }
                    let _ = sender.send(Err(error));
                    return;
                }
                let epoch =
                    match NEXT_EPOCH
                        .try_update(Ordering::AcqRel, Ordering::Acquire, |v| v.checked_add(1))
                    {
                        Ok(epoch) => epoch,
                        Err(_) => {
                            for lease in leases.values() {
                                let _ = lease.close().await;
                            }
                            let _ =
                                sender.send(Err(Status::exhausted("RPC epoch space exhausted")));
                            return;
                        }
                    };
                let (done, receiver) = watch::channel(None);
                let mut delivery=Delivery{args:limits.max_message_bytes,replies:BTreeMap::new(),limits:limits.clone()};
 for lease in leases.values(){
 for m in &contract.methods{
 let (args,reply)=lease.delivery_limits(m);
 delivery.args=delivery.args.min(args);
 if reply>0{let n=delivery.replies.entry(m.clone()).or_insert(limits.max_message_bytes);*n=(*n).min(reply);}
 }
 }
 let state = Arc::new(LocalState {
                    runtime: runtime.clone(),
                    resource_slots: Arc::new(Semaphore::new(limits.max_resources)),
                    call_slots: Arc::new(Semaphore::new(limits.max_pending_calls)),
                    result_slots: Arc::new(Semaphore::new(limits.max_pending_results)),
                    limits,
                    epoch,
                    leases,
                    resources: Mutex::new(BTreeMap::new()),
                    next_resource: AtomicU64::new(1),
                    closing: Cancellation::default(),
                    draining: AtomicBool::new(false),
                    cleanup_error: Mutex::new(None),
                    done: receiver,
                    peer: request.peer,
                    provider: request.provider,
                });
                let routes = RouteSet::new(contract, epoch, Arc::new(LocalBinding(state.clone())),schema,delivery);
                runtime.spawn(async move {
                    state.closing.cancelled().await;
                    let _calls = state
                        .call_slots
                        .acquire_many(state.limits.max_pending_calls as u32)
                        .await;
                    let _resources = state
                        .resource_slots
                        .acquire_many(state.limits.max_resources as u32)
                        .await;
                    let mut result = state.cleanup_error.lock().unwrap().clone().map_or(Ok(()), Err);
                    for lease in state.leases.values() {
                        if let Err(error) = invoke_user(async { lease.close().await }).await {
                            result = Err(error);
                        }
                    }
                    done.send_replace(Some(result));
                });
                let _ = sender.send(Ok(routes));
            });
            wait.run(async {
                receiver
                    .await
                    .map_err(|_| Status::new("internal", "RPC bind owner failed"))?
            })
            .await
        })
    }
}
