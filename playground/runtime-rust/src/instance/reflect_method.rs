//! Method descriptors and bound callable values share the ordinary frame dispatcher.

use super::{reflect_value::ReflectedValue, *};

impl Instance {
    pub(super) fn project_method_fields(
        &mut self,
        mut receiver: Value,
        fields: &[String],
    ) -> Result<Value, RuntimeError> {
        for field in fields {
            if let Data::Pointer(pointer) = receiver.data {
                let mut address = (*pointer).clone();
                address.path.push(PathElement::Field(field.clone()));
                let value = self.read_address(&address)?;
                receiver = if self.types.is_interface(&value.typ)?
                    || self.types.pointer_element(&value.typ)?.is_some()
                {
                    value
                } else {
                    Value {
                        typ: TypeIdentity::Pointer(Arc::new(value.typ)),
                        data: Data::Pointer(Arc::new(address)),
                    }
                };
            } else {
                receiver = receiver.field(field)?;
            }
        }
        Ok(receiver)
    }

    pub(super) fn method_receiver(
        &mut self,
        receiver: Value,
        expected: &TypeIdentity,
    ) -> Result<Value, RuntimeError> {
        let mut level = vec![(receiver, None::<Address>, HashSet::new())];
        for _ in 0..self.types.traversal_limit(self.limits.max_dynamic_types) {
            let mut next = Vec::new();
            let mut found = None;
            for (mut value, mut address, mut seen) in level {
                if !seen.insert(value.typ.clone()) {
                    continue;
                }
                let candidate = if self.types.identical(&value.typ, expected)? {
                    Some(value.clone())
                } else if let Some(address) = &address
                    && self.types.identical(
                        &TypeIdentity::Pointer(std::sync::Arc::new(value.typ.clone())),
                        expected,
                    )?
                {
                    Some(Value {
                        typ: expected.clone(),
                        data: Data::Pointer(std::sync::Arc::new(address.clone())),
                    })
                } else {
                    None
                };
                if let Some(candidate) = candidate {
                    if found.replace(candidate).is_some() {
                        return Err(RuntimeError::new(
                            "panic",
                            "method",
                            "ambiguous embedded receiver",
                        ));
                    }
                    continue;
                }
                if let Data::Pointer(pointer) = &value.data {
                    address = Some((**pointer).clone());
                    value = self.read_address(pointer)?;
                    if self.types.identical(&value.typ, expected)? {
                        if found.replace(value).is_some() {
                            return Err(RuntimeError::new(
                                "panic",
                                "method",
                                "ambiguous embedded receiver",
                            ));
                        }
                        continue;
                    }
                }
                if value
                    .data
                    .aggregate_shape()
                    .is_some_and(|(array, _)| !array)
                    && let Some((_, node)) = self.types.node(&value.typ)?
                {
                    for field in node.fields.iter().filter(|field| field.embedded) {
                        if let Ok(value) = value.field(&field.name) {
                            let address = address.as_ref().map(|address| {
                                let mut address = address.clone();
                                address.path.push(PathElement::Field(field.name.clone()));
                                address
                            });
                            next.push((value, address, seen.clone()));
                        }
                    }
                }
            }
            if let Some(value) = found {
                return self.coerce(value, expected);
            }
            if next.is_empty() {
                break;
            }
            level = next;
        }
        Err(RuntimeError::new(
            "panic",
            "method",
            "nil or incompatible method receiver",
        ))
    }

    pub(super) fn execute_reflect_method(
        &mut self,
        operation: wire::Intrinsic,
        arguments: Vec<Value>,
    ) -> Result<Vec<Value>, RuntimeError> {
        use wire::Intrinsic::*;
        let id = operation.id();
        let binding = operation == ReflectValueMethod;
        let outcome = (|| -> Result<Value, RuntimeError> {
            if binding {
                let mut receiver =
                    self.reflected_value(&arguments[0])?
                        .current
                        .ok_or_else(|| {
                            RuntimeError::new("reflect", id, "reflect: Method of invalid Value")
                        })?;
                let Value {
                    data: Data::String(name),
                    ..
                } = arguments[1].field("Name")?
                else {
                    return Err(RuntimeError::new(
                        "reflect",
                        id,
                        "reflect: missing method name",
                    ));
                };
                let name = std::str::from_utf8(&name).map_err(|_| {
                    RuntimeError::new("reflect", id, "reflect: invalid method name")
                })?;
                if let Data::Interface(value) = receiver.data {
                    receiver = Arc::unwrap_or_clone(value);
                }
                let revision = self.type_view_revision(Some(&arguments[0].field("valueType")?));
                let types = self.view_types(&revision, &receiver.typ).clone();
                let (module, method) = types
                    .declared_methods(&receiver.typ)?
                    .into_iter()
                    .find(|(_, method)| method.name == name)
                    .ok_or_else(|| {
                        RuntimeError::new("reflect", id, "reflect: method unavailable")
                    })?;
                let typ = self.reflect_method_signature(&types, &module, &method, false)?;
                let function_module = if method.module_path.is_empty() {
                    module.clone()
                } else {
                    method.module_path.clone()
                };
                let function_index = revision
                    .program
                    .function_index(&function_module, &method.function_id)
                    .ok_or_else(|| {
                        RuntimeError::new(
                            "invalid_function",
                            "reflect",
                            format!(
                                "method {}.{} has no numeric code id",
                                function_module, method.function_id
                            ),
                        )
                    })?;
                let function = FunctionValue {
                    index: Some(function_index),
                    revision: Some(revision.clone()),
                    revision_generation: Some(revision.generation),
                    revision_anchor: self.revision_anchors.get(&revision.generation).copied(),
                    module: function_module.into(),
                    function: method.function_id.into(),
                    captures: Vec::new(),
                };
                let value = Value {
                    typ,
                    data: Data::Method {
                        function: std::sync::Arc::new(function),
                        receiver: Some(Arc::new(receiver)),
                    },
                };
                return self.reflect_snapshot(ReflectedValue::owned(value));
            }
            let typ = self.reflected_type(&arguments[0])?;
            let index = usize::try_from(arguments[1].integer()?).map_err(|_| {
                RuntimeError::new("reflect", id, "reflect: Method index out of range")
            })?;
            let revision = self.type_view_revision(Some(&arguments[0]));
            let types = self.view_types(&revision, &typ).clone();
            let interface = types
                .node(&typ)?
                .is_some_and(|(_, node)| node.kind == wire::Interface);
            let (module, method) = types
                .declared_methods(&typ)?
                .into_iter()
                .filter(|(_, method)| interface || crate::types::names::is_exported(&method.name))
                .nth(index)
                .ok_or_else(|| {
                    RuntimeError::new("reflect", id, "reflect: Method index out of range")
                })?;
            let signature = self.reflect_method_signature(&types, &module, &method, false)?;
            let callable_type = if interface {
                signature.clone()
            } else {
                self.reflect_method_signature(&types, &module, &method, true)?
            };
            let receiver = if interface {
                typ
            } else {
                types.resolve(&module, &method.receiver)?
            };
            let function_module = if method.module_path.is_empty() {
                module.clone()
            } else {
                method.module_path.clone()
            };
            let function = if interface {
                self.reflect_struct("Value", [])?
            } else {
                let function_index = revision
                    .program
                    .function_index(&function_module, &method.function_id)
                    .ok_or_else(|| {
                        RuntimeError::new(
                            "invalid_function",
                            "reflect",
                            format!(
                                "method {}.{} has no numeric code id",
                                function_module, method.function_id
                            ),
                        )
                    })?;
                self.reflect_snapshot(ReflectedValue::owned(Value {
                    typ: callable_type.clone(),
                    data: Data::Method {
                        function: std::sync::Arc::new(FunctionValue {
                            index: Some(function_index),
                            revision: Some(revision.clone()),
                            revision_generation: Some(revision.generation),
                            revision_anchor: self
                                .revision_anchors
                                .get(&revision.generation)
                                .copied(),
                            module: function_module.clone().into(),
                            function: method.function_id.clone().into(),
                            captures: Vec::new(),
                        }),
                        receiver: None,
                    },
                }))?
            };
            let callable_type = self.reflect_type_at(&callable_type, revision.clone())?;
            let signature = self.reflect_type_at(&signature, revision.clone())?;
            let receiver = self.reflect_type_at(&receiver, revision.clone())?;
            let exported = crate::types::names::is_exported(&method.name);
            self.reflect_struct(
                "Method",
                [
                    ("Name", Value::string(method.name)),
                    (
                        "PkgPath",
                        Value::string(if exported { String::new() } else { module }),
                    ),
                    ("Type", callable_type),
                    ("Func", function),
                    ("Index", Value::int(index as i64)),
                    ("modulePath", Value::string(function_module)),
                    ("receiverType", receiver),
                    ("signatureType", signature),
                    ("functionID", Value::string(method.function_id)),
                    ("variadic", Value::boolean(method.signature.variadic)),
                    ("exported", Value::boolean(exported)),
                ],
            )
        })();
        match outcome {
            Ok(value) => Ok(vec![value, Value::string(""), Value::boolean(true)]),
            Err(error) if matches!(error.code, "reflect" | "type_error") => Ok(vec![
                self.reflect_struct(if binding { "Value" } else { "Method" }, [])?,
                Value::string(error.message),
                Value::boolean(false),
            ]),
            Err(error) => Err(error),
        }
    }

    fn reflect_method_signature(
        &mut self,
        source: &TypeRegistry,
        module: &str,
        method: &wire::Method,
        receiver: bool,
    ) -> Result<TypeIdentity, RuntimeError> {
        let mut params = Vec::new();
        if receiver {
            params.push(source.resolve(module, &method.receiver)?);
        }
        for parameter in method.signature.params.iter() {
            params.push(source.resolve(module, &parameter.r#type)?);
        }
        let results = method
            .signature
            .results
            .iter()
            .map(|reference| source.resolve(module, reference))
            .collect::<Result<Vec<_>, _>>()?;
        let typ = self.types.construct(
            crate::types::ConstructedType::Function {
                params,
                results,
                variadic: method.signature.variadic,
            },
            self.limits.max_dynamic_types,
            self.types.traversal_limit(self.limits.max_dynamic_types),
        )?;
        self.publish_dynamic_type(self.types.clone(), &typ)?;
        Ok(typ)
    }
}
