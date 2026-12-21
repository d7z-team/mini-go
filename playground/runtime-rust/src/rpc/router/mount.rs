use super::super::*;
use std::sync::Arc;

/// A provider reached through another Binder; each local lease pins a remote binding.
pub struct MountedProvider {
    binder: Arc<dyn Binder>,
    contract: Contract,
}
impl MountedProvider {
    pub fn new(binder: Arc<dyn Binder>, contract: Contract, limits: &Limits) -> Result<Self> {
        Ok(Self {
            binder,
            contract: contract.normalized(limits)?,
        })
    }
}
impl Provider for MountedProvider {
    fn contract(&self) -> Contract {
        self.contract.clone()
    }
    fn bind(
        &self,
        context: CallContext,
        mut request: BindRequest,
    ) -> BoxFuture<'_, Result<Arc<dyn ProviderLease>>> {
        Box::pin(async move {
            if request.hops <= 0 {
                return Err(Status::exhausted("RPC Router hop limit exceeded"));
            }
            self.contract.check_support(&request.contract)?;
            for method in &self.contract.methods {
                if !method.resource_type_hash.is_empty()
                    && !request.contract.methods.contains(method)
                {
                    request.contract.methods.push(method.clone());
                }
            }
            let routes = self.binder.bind(context, request).await?;
            Ok(Arc::new(MountedLease { routes }) as Arc<dyn ProviderLease>)
        })
    }
}
struct MountedLease {
    routes: Arc<RouteSet>,
}
impl ProviderLease for MountedLease {
    fn delivery_limits(&self, m: &Method) -> (usize, usize) {
        (
            self.routes.delivery.args,
            self.routes.delivery.replies.get(m).copied().unwrap_or(0),
        )
    }
    fn invoke_encoded(
        &self,
        context: CallContext,
        method: Method,
        arguments: EncodedValues,
    ) -> BoxFuture<'_, Result<ProviderResult>> {
        Box::pin(forward_encoded(
            &self.routes,
            context,
            method,
            None,
            arguments,
        ))
    }
    fn invoke(
        &self,
        context: CallContext,
        method: Method,
        arguments: Vec<Value>,
    ) -> BoxFuture<'_, Result<ProviderResult>> {
        Box::pin(forward(&self.routes, context, method, None, arguments))
    }
    fn close(&self) -> BoxFuture<'_, Result<()>> {
        Box::pin(self.routes.shutdown())
    }
}
struct MountedResource {
    routes: Arc<RouteSet>,
    reference: ResourceRef,
}
impl Resource for MountedResource {
    fn invoke_encoded(
        &self,
        context: CallContext,
        name: String,
        arguments: EncodedValues,
    ) -> BoxFuture<'_, Result<EncodedValues>> {
        Box::pin(async move {
            let method = self
                .routes
                .contract
                .methods
                .iter()
                .find(|m| m.name == name && m.resource_type_hash == self.reference.type_hash)
                .cloned()
                .ok_or_else(|| {
                    Status::new("unimplemented", "mounted resource method unavailable")
                })?;
            let mut result = forward_encoded(
                &self.routes,
                context,
                method,
                Some(self.reference.clone()),
                arguments,
            )
            .await?;
            if let Some(decision) = result.decision.take() {
                decision.accept().await?.commit();
            }
            Ok(result.encoded.unwrap())
        })
    }
    fn invoke(
        &self,
        context: CallContext,
        name: String,
        arguments: Vec<Value>,
    ) -> BoxFuture<'_, Result<Vec<Value>>> {
        Box::pin(async move {
            let method = self
                .routes
                .contract
                .methods
                .iter()
                .find(|m| m.name == name && m.resource_type_hash == self.reference.type_hash)
                .cloned()
                .ok_or_else(|| {
                    Status::new("unimplemented", "mounted resource method unavailable")
                })?;
            let mut result = forward(
                &self.routes,
                context,
                method,
                Some(self.reference.clone()),
                arguments,
            )
            .await?;
            if let Some(decision) = result.decision.take() {
                decision.accept().await?.commit();
            }
            Ok(result.values)
        })
    }
    fn close(&self) -> BoxFuture<'_, Result<()>> {
        Box::pin(
            self.routes
                .drop_resource(CallContext::default(), self.reference.clone()),
        )
    }
}
async fn forward(
    routes: &Arc<RouteSet>,
    context: CallContext,
    method: Method,
    receiver: Option<ResourceRef>,
    arguments: Vec<Value>,
) -> Result<ProviderResult> {
    let arguments = routes
        .schema()
        .encode_values(&arguments, &Limits::default())?;
    let mut result = forward_encoded(routes, context, method, receiver, arguments).await?;
    if let Some(encoded) = result.encoded.take() {
        result.values = encoded.values()?;
    }
    Ok(result)
}
async fn forward_encoded(
    routes: &Arc<RouteSet>,
    context: CallContext,
    method: Method,
    receiver: Option<ResourceRef>,
    arguments: EncodedValues,
) -> Result<ProviderResult> {
    let arguments = arguments.map_resources(|reference| {
        let resource: Arc<dyn std::any::Any + Send + Sync> = context.resolve(reference)?;
        let resource = resource.downcast::<MountedResource>().map_err(|_| {
            Status::new(
                "invalid_argument",
                "resource is not from this mounted provider",
            )
        })?;
        if !Arc::ptr_eq(&resource.routes, routes) {
            return Err(Status::new(
                "invalid_argument",
                "resource belongs to another mounted binding",
            ));
        }
        Ok(resource.reference.clone())
    })?;
    let result = routes
        .invoke_encoded(context.clone(), method, receiver, arguments)
        .await?;
    let values = if let Some(values) = &result.encoded {
        values.clone()
    } else {
        routes
            .schema()
            .encode_values(&result.values, &Limits::default())?
    };
    let mut aliases: std::collections::BTreeMap<ResourceRef, ResourceRef> =
        std::collections::BTreeMap::new();
    let values = values.map_resources(|reference| {
        if let Some(mapped) = aliases.get(reference) {
            return Ok(mapped.clone());
        }
        let value = context.export(
            Arc::new(MountedResource {
                routes: routes.clone(),
                reference: reference.clone(),
            }),
            reference.type_hash.clone(),
        )?;
        let Data::Resource(mapped) = value.data else {
            unreachable!("exported resource")
        };
        aliases.insert(reference.clone(), mapped.clone());
        Ok(mapped)
    })?;
    Ok(ProviderResult {
        values: Vec::new(),
        encoded: Some(values),
        decision: Some(result),
    })
}
