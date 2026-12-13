//! Reflection exchanges the ordinary structs/interfaces owned by the current
//! `.mgo` reflect package. Runtime type identities remain structural internally.

use super::*;

impl Instance {
    fn reflect_assignable(
        &self,
        source: &TypeIdentity,
        target: &TypeIdentity,
        explicit: bool,
    ) -> Result<bool, RuntimeError> {
        let types = &self.types;
        if types.is_interface(target)? {
            return types.implements(source, target);
        }
        let unnamed =
            !matches!(source, TypeIdentity::Named(_)) || !matches!(target, TypeIdentity::Named(_));
        if types.identical(source, target)?
            || types.channel_assignable(source, target)?
            || unnamed && types.identical(&types.underlying(source)?, &types.underlying(target)?)?
        {
            return Ok(true);
        }
        if !explicit || types.is_interface(source)? {
            return Ok(false);
        }
        if types.conversion_underlying_identical(source, target)? {
            return Ok(true);
        }
        let from = Self::reflect_kind(types, source)?;
        let to = Self::reflect_kind(types, target)?;
        Ok(match (from, to) {
            (2..=14, 2..=14) | (15..=16, 15..=16) | (2..=12, 24) => true,
            (24, 23) | (23, 24) => matches!(
                types.underlying(&self.element_type(if from == 23 {
                    source
                } else {
                    target
                })?)?,
                TypeIdentity::Primitive(wire::PrimitiveUint8 | wire::PrimitiveInt32)
            ),
            (22, 22)
                if !matches!(source, TypeIdentity::Named(_))
                    && !matches!(target, TypeIdentity::Named(_)) =>
            {
                types.conversion_underlying_identical(
                    &self.element_type(source)?,
                    &self.element_type(target)?,
                )?
            }
            (23, 17 | 22) => {
                let array = types
                    .pointer_element(target)?
                    .unwrap_or_else(|| target.clone());
                Self::reflect_kind(types, &array)? == 17
                    && types.identical(&self.element_type(source)?, &self.element_type(&array)?)?
            }
            _ => false,
        })
    }

    pub(super) fn reflect_dynamic_value<'a>(
        &self,
        mut value: &'a Value,
    ) -> Result<Option<&'a Value>, RuntimeError> {
        while let Data::Interface(inner) = &value.data {
            value = inner;
        }
        if matches!(value.data, Data::Nil) && self.types.is_interface(&value.typ)? {
            Ok(None)
        } else {
            Ok(Some(value))
        }
    }

    pub(super) fn reflect_kind(
        types: &TypeRegistry,
        typ: &TypeIdentity,
    ) -> Result<u64, RuntimeError> {
        let typ = types.underlying(typ)?;
        Ok(match typ {
            TypeIdentity::Void => 0,
            TypeIdentity::Any | TypeIdentity::Primitive(wire::PrimitiveError) => 20,
            TypeIdentity::Primitive(wire::PrimitiveBool) => 1,
            TypeIdentity::Primitive(wire::PrimitiveString) => 24,
            TypeIdentity::Primitive(wire::PrimitiveFunction) => 19,
            TypeIdentity::Primitive(p)
                if (wire::PrimitiveInt..=wire::PrimitiveComplex128).contains(&p) =>
            {
                u64::from(p - 1)
            }
            TypeIdentity::Pointer(_) => 22,
            TypeIdentity::Slice(_) => 23,
            TypeIdentity::Structural { .. } => match types.node(&typ)?.unwrap().1.kind {
                wire::Array => 17,
                wire::Waitable => 18,
                wire::Function => 19,
                wire::Interface => 20,
                wire::Map => 21,
                wire::Pointer => 22,
                wire::Slice => 23,
                wire::Struct => 25,
                _ => 0,
            },
            _ => 0,
        })
    }

    pub(super) fn publish_dynamic_type(
        &mut self,
        mut types: TypeRegistry,
        typ: &TypeIdentity,
    ) -> Result<(), RuntimeError> {
        types.register_dynamic(
            typ,
            self.limits.max_dynamic_types,
            self.limits.max_dynamic_type_bytes,
            types.traversal_limit(self.limits.max_dynamic_types),
        )?;
        let bytes = types.dynamic_stats().1;
        let previous_bytes = self.types.dynamic_stats().1;
        let added = bytes.saturating_sub(previous_bytes);
        if added != 0 {
            let key = types.canonical_text(
                typ,
                types.traversal_limit(self.limits.max_dynamic_types),
                self.limits.max_dynamic_type_bytes,
            )?;
            self.dynamic_type_identities
                .insert(key.clone(), typ.clone());
            self.dynamic_type_costs.insert(key, added);
        }
        self.types = types;
        // Heap decoding and logical sizing use a snapshot owned by Heap. Keep
        // it in lockstep with the instance registry after publishing a
        // runtime-created type; otherwise a later collection can decode a
        // live payload against the pre-reflection catalog.
        self.heap.set_type_registry(self.types.clone());
        Ok(())
    }
    pub(super) fn reflect_value_type(
        &mut self,
        value: &Value,
    ) -> Result<TypeIdentity, RuntimeError> {
        if let Data::DynamicFunction(inner) = &value.data {
            // MakeFunc's outer value owns the public signature; its nested
            // callback has the host-facing `func([]Value) []Value` type.
            // Only use the callback identity when the outer lane was erased
            // by a managed Any/interface decode.
            if value.typ != TypeIdentity::Any {
                return Ok(value.typ.clone());
            }
            if inner.typ != TypeIdentity::Any {
                return Ok(inner.typ.clone());
            }
        }
        let (callee, bound_receiver) = match &value.data {
            Data::Function(callee) => (callee, false),
            Data::Method { function, receiver } => (function, receiver.is_some()),
            _ => return Ok(value.typ.clone()),
        };
        // A function value converted to a defined function type keeps that
        // identity in its value lane.  Reconstructing every callable from
        // its signature would erase the distinction between two defined
        // function types, making reflection assignment accept an invalid
        // named-to-named assignment.
        if matches!(value.typ, TypeIdentity::Named(_))
            && self
                .types
                .node(&value.typ)?
                .is_some_and(|(_, node)| node.kind == wire::Function)
        {
            return Ok(value.typ.clone());
        }
        let revision = callee.revision.as_ref().unwrap_or(&self.revision);
        let function = self.resolve_function_binding(callee, revision)?;
        let module = &function.module;
        let signature = &function.declaration.signature;
        let params = signature
            .params
            .iter()
            .enumerate()
            .filter(|(index, _)| !(bound_receiver && *index == 0))
            .map(|(_, parameter)| revision.program.types().resolve(module, &parameter.r#type))
            .collect::<Result<Vec<_>, _>>()?;
        let results = signature
            .results
            .iter()
            .map(|reference| revision.program.types().resolve(module, reference))
            .collect::<Result<Vec<_>, _>>()?;
        let mut types = self.types.clone();
        let typ = types.construct(
            crate::types::ConstructedType::Function {
                params,
                results,
                variadic: signature.variadic,
            },
            self.limits.max_dynamic_types,
            types.traversal_limit(self.limits.max_dynamic_types),
        )?;
        self.publish_dynamic_type(types, &typ)?;
        Ok(typ)
    }
    pub(super) fn reflect_struct(
        &mut self,
        name: &str,
        entries: impl IntoIterator<Item = (&'static str, Value)>,
    ) -> Result<Value, RuntimeError> {
        let typ = TypeIdentity::Named(std::sync::Arc::new(wire::TypeKey {
            module_path: "reflect".to_owned(),
            decl_id: name.to_owned(),
        }));
        let layout = self.heap.layout_for_type(&typ)?;
        let entries = entries.into_iter().collect::<Vec<_>>();
        if layout.kind != wire::Struct {
            return Err(RuntimeError::new(
                "invalid_reflect_schema",
                name,
                "expected runtime struct",
            ));
        }
        let mut replacements = Vec::with_capacity(entries.len());
        for (field_name, field_value) in entries {
            let index = layout
                .fields
                .iter()
                .position(|field| field.name.as_str() == field_name)
                .ok_or_else(|| {
                    RuntimeError::new(
                        "invalid_reflect_schema",
                        field_name,
                        "missing runtime field",
                    )
                })?;
            let field_value = self.coerce(field_value, &layout.fields[index].typ)?;
            replacements.push((index, field_value));
        }
        self.construct_aggregate(typ, replacements)
    }

    pub(super) fn dynamic_type_owner_keys(
        &self,
        value: &Value,
    ) -> Result<Vec<String>, RuntimeError> {
        let mut keys = Vec::new();
        let mut pending = vec![value.clone()];
        while let Some(value) = pending.pop() {
            // A dynamic identity can be carried by a pointer or slice view
            // without the view itself having been registered as a separate
            // runtimeType.  Walk the type spine so the concrete payload type
            // remains an owner of its metadata through collection.
            let mut types = vec![&value.typ];
            while let Some(typ) = types.pop() {
                if let Some((key, _)) = self
                    .dynamic_type_identities
                    .iter()
                    .find(|(_, identity)| *identity == typ)
                    && !keys.iter().any(|existing| existing == key)
                {
                    keys.push(key.clone());
                }
                match typ {
                    TypeIdentity::Pointer(element) | TypeIdentity::Slice(element) => {
                        types.push(element);
                    }
                    _ => {}
                }
            }
            match &value.data {
                Data::Interface(inner) | Data::DynamicFunction(inner) => {
                    pending.push((**inner).clone())
                }
                Data::Struct(fields) => pending.extend(fields.values().cloned()),
                Data::Array(values) => pending.extend(values.iter().cloned()),
                Data::Aggregate(aggregate) => {
                    for value in aggregate.values() {
                        pending.push(value?);
                    }
                }
                Data::Method {
                    function: _,
                    receiver: Some(receiver),
                } => pending.push((**receiver).clone()),
                _ => {}
            }
        }
        Ok(keys)
    }

    pub(super) fn type_view_revision(&self, value: Option<&Value>) -> Arc<Revision> {
        if let Some(value) = value {
            let concrete = if let Data::Interface(inner) = &value.data {
                inner
            } else {
                value
            };
            if let Ok(mut owner) = concrete.field("owner") {
                if let Data::Interface(inner) = owner.data {
                    owner = Arc::unwrap_or_clone(inner);
                }
                if let Data::Function(reader) = owner.data
                    && let Some(revision) = reader.revision.as_ref().cloned().or_else(|| {
                        reader
                            .revision_generation
                            .and_then(|g| self.retired_revisions.get(&g).cloned())
                    })
                {
                    return revision;
                }
            }
        }
        self.running
            .frames
            .last()
            .map_or_else(|| self.revision.clone(), |frame| frame.revision.clone())
    }

    pub(super) fn reflect_type(&mut self, typ: &TypeIdentity) -> Result<Value, RuntimeError> {
        self.reflect_type_at(typ, self.type_view_revision(None))
    }

    pub(super) fn view_types<'a>(
        &'a self,
        revision: &'a Revision,
        typ: &TypeIdentity,
    ) -> &'a TypeRegistry {
        let registry = revision.program.types();
        if revision.generation != self.revision.generation && registry.contains_static(typ) {
            registry
        } else {
            &self.types
        }
    }

    pub(super) fn reflect_type_at(
        &mut self,
        typ: &TypeIdentity,
        revision: Arc<Revision>,
    ) -> Result<Value, RuntimeError> {
        let interface = TypeIdentity::Named(std::sync::Arc::new(wire::TypeKey {
            module_path: "reflect".to_owned(),
            decl_id: "Type".to_owned(),
        }));
        if *typ == TypeIdentity::Void {
            return self.zero(&interface);
        }
        let types = self.view_types(&revision, typ);
        let mut existing = self.reflected_type_indices.get(typ).copied();
        if existing.is_none() {
            for (index, (candidate, _)) in self.reflected_types.iter().enumerate() {
                if types.identical(typ, candidate)? {
                    existing = Some(index);
                    break;
                }
            }
        }
        let key = if let Some(index) = existing {
            self.reflected_types[index].1.clone()
        } else {
            types.canonical_text(
                typ,
                types.traversal_limit(self.limits.max_dynamic_types),
                self.limits.max_guest_bytes,
            )?
        };
        let (directory, records, field_package, field_count, length) =
            if let Some((module, node)) = types.node(typ)? {
                let records = if node.field_records.is_empty() {
                    types.field_records(module, &node.fields)?
                } else {
                    node.field_records.clone()
                };
                (
                    if node.field_directory.is_empty() {
                        crate::types::field_directory(&node.fields)
                    } else {
                        node.field_directory.clone()
                    },
                    records,
                    node.fields
                        .iter()
                        .find(|field| !field.package_path.is_empty())
                        .map_or_else(|| module.to_owned(), |field| field.package_path.clone()),
                    node.fields.len(),
                    node.length,
                )
            } else {
                (String::new(), Vec::new(), String::new(), 0, 0)
            };
        let kind = Self::reflect_kind(types, typ)?;
        let (align, size, bits) = types.reflect_layout(typ, 0)?;
        let node = types.node(typ)?.map(|(_, node)| node);
        let signature = node.and_then(|node| node.signature.as_ref());
        let inputs = signature.map_or(0, |sig| sig.params.len());
        let outputs = signature.map_or(0, |sig| sig.results.len());
        let variadic = signature.is_some_and(|sig| sig.variadic);
        let direction = match node
            .filter(|node| node.kind == wire::Waitable)
            .map(|node| node.direction)
        {
            Some(wire::ChannelReceive) => 1,
            Some(wire::ChannelSend) => 2,
            Some(_) => 3,
            None => 0,
        };
        let display = Self::reflect_display(
            types,
            &revision,
            typ,
            types.traversal_limit(self.limits.max_dynamic_types),
        )?;
        let (package, name) = match typ {
            TypeIdentity::Named(key) => (
                key.module_path.clone(),
                types
                    .declaration(typ)
                    .map(|(_, node)| node.name.as_str())
                    .filter(|name| !name.is_empty())
                    .unwrap_or(&key.decl_id)
                    .to_owned(),
            ),
            TypeIdentity::Primitive(_) => (String::new(), display.clone()),
            _ => (String::new(), String::new()),
        };
        let methods = types.declared_methods(typ)?;
        let mut method_names = String::new();
        let mut method_count = 0;
        for (_, method) in methods {
            if kind == 20 || crate::types::names::is_exported(&method.name) {
                method_names.push_str(&method.name);
                method_names.push('\0');
                method_count += 1;
            }
        }
        let mut entries = vec![
            ("key", Value::string(key.clone())),
            (
                "kind",
                Value {
                    typ: TypeIdentity::Primitive(wire::PrimitiveUint),
                    data: Data::Unsigned(kind),
                },
            ),
            ("fieldDirectory", Value::string(directory)),
            ("fieldRecords", Value::string(records)),
            ("fieldPackage", Value::string(field_package)),
            ("methodCount", Value::int(method_count)),
            ("methodNames", Value::string(method_names)),
            ("pkgPath", Value::string(package)),
            ("typeName", Value::string(name)),
            ("displayName", Value::string(display)),
            ("variadic", Value::boolean(variadic)),
            ("comparable", Value::boolean(types.comparable(typ)?)),
            ("chanDir", Value::int(direction)),
            ("inputCount", Value::int(inputs as i64)),
            ("outputCount", Value::int(outputs as i64)),
            ("fieldCount", Value::int(field_count as i64)),
            ("length", Value::int(length)),
            ("align", Value::int(align as i64)),
            (
                "size",
                Value {
                    typ: TypeIdentity::Primitive(wire::PrimitiveUint64),
                    data: Data::Unsigned(size),
                },
            ),
            ("bits", Value::int(bits as i64)),
        ];
        if !matches!(typ, TypeIdentity::Primitive(_) | TypeIdentity::Any)
            && let Some(index) = revision.program.function_index("reflect", "fn.methodAt")
        {
            entries.push((
                "owner",
                Value {
                    typ: TypeIdentity::Primitive(wire::PrimitiveFunction),
                    data: Data::Function(Arc::new(FunctionValue {
                        index: Some(index),
                        revision: Some(revision.clone()),
                        revision_generation: Some(revision.generation),
                        revision_anchor: self.revision_anchors.get(&revision.generation).copied(),
                        module: "reflect".into(),
                        function: "fn.methodAt".into(),
                        captures: Vec::new(),
                    })),
                },
            ));
        }
        // A packed reflect.Type may be the only reference to a dynamic
        // signature. Its storage type is always reflect.runtimeType, so the
        // registry needs the lifetime of the managed key, even in a frame.
        let value = if self.dynamic_type_costs.contains_key(&key) {
            self.acquire_dynamic_type_owners(std::slice::from_ref(&key))?;
            let result = self
                .reflect_struct("runtimeType", entries)
                .and_then(|value| {
                    let key_bytes = Self::reflected_type_key(&value)?;
                    let (_, handle, _) = key_bytes.managed_backing().ok_or_else(|| {
                        RuntimeError::new(
                            "invalid_reflect_schema",
                            "key",
                            "missing type key storage",
                        )
                    })?;
                    self.dynamic_type_owners.insert(handle, vec![key.clone()]);
                    Ok(value)
                });
            if result.is_err() {
                self.release_dynamic_type_owner(&key);
            }
            result?
        } else {
            self.reflect_struct("runtimeType", entries)?
        };
        let value = self.coerce(value, &interface)?;
        if existing.is_none() {
            self.reflected_type_keys
                .insert(key.clone(), self.reflected_types.len());
            self.reflected_type_indices
                .insert(typ.clone(), self.reflected_types.len());
            self.reflected_types.push((typ.clone(), key));
        }
        Ok(value)
    }

    fn reflected_type_key(value: &Value) -> Result<crate::value::ByteString, RuntimeError> {
        let value = match &value.data {
            Data::Interface(value) => &**value,
            _ => value,
        };
        let Value {
            data: Data::String(key),
            ..
        } = value.field("key")?
        else {
            return Err(RuntimeError::new(
                "reflect",
                "type",
                "reflect: invalid type key",
            ));
        };
        Ok(key)
    }

    pub(super) fn reflected_type(&self, value: &Value) -> Result<TypeIdentity, RuntimeError> {
        std::str::from_utf8(&Self::reflected_type_key(value)?)
            .ok()
            .and_then(|key| self.reflected_type_keys.get(key))
            .and_then(|index| self.reflected_types.get(*index))
            .map(|(typ, _)| typ.clone())
            .ok_or_else(|| RuntimeError::new("reflect", "type", "reflect: type is unavailable"))
    }

    fn reflect_display(
        types: &TypeRegistry,
        revision: &Revision,
        typ: &TypeIdentity,
        remaining: usize,
    ) -> Result<String, RuntimeError> {
        if remaining == 0 {
            return Err(RuntimeError::new(
                "type_limit",
                "reflect",
                "display depth exceeded",
            ));
        }
        Ok(match typ {
            TypeIdentity::Void => String::new(),
            TypeIdentity::Any => "interface {}".to_owned(),
            TypeIdentity::Primitive(primitive) => match *primitive {
                wire::PrimitiveBool => "bool",
                wire::PrimitiveString => "string",
                wire::PrimitiveInt => "int",
                wire::PrimitiveInt8 => "int8",
                wire::PrimitiveInt16 => "int16",
                wire::PrimitiveInt32 => "int32",
                wire::PrimitiveInt64 => "int64",
                wire::PrimitiveUint => "uint",
                wire::PrimitiveUint8 => "uint8",
                wire::PrimitiveUint16 => "uint16",
                wire::PrimitiveUint32 => "uint32",
                wire::PrimitiveUint64 => "uint64",
                wire::PrimitiveUintptr => "uintptr",
                wire::PrimitiveFloat32 => "float32",
                wire::PrimitiveFloat64 => "float64",
                wire::PrimitiveComplex64 => "complex64",
                wire::PrimitiveComplex128 => "complex128",
                wire::PrimitiveError => "error",
                wire::PrimitiveFunction => "func()",
                _ => "invalid",
            }
            .to_owned(),
            TypeIdentity::Named(key) => format!(
                "{}.{}",
                revision
                    .program
                    .decoded
                    .artifacts()
                    .get(&key.module_path)
                    .map(|artifact| artifact.module.package.as_str())
                    .unwrap_or_else(|| key.module_path.rsplit('/').next().unwrap()),
                types
                    .declaration(typ)
                    .map(|(_, node)| node.name.as_str())
                    .filter(|name| !name.is_empty())
                    .unwrap_or(&key.decl_id)
            ),
            TypeIdentity::Pointer(element) => {
                format!(
                    "*{}",
                    Self::reflect_display(types, revision, element, remaining - 1)?
                )
            }
            TypeIdentity::Slice(element) => {
                format!(
                    "[]{}",
                    Self::reflect_display(types, revision, element, remaining - 1)?
                )
            }
            TypeIdentity::Structural { .. } => {
                let (module, node) = types.node(typ)?.unwrap();
                let render = |reference: &wire::TypeRef| {
                    Self::reflect_display(
                        types,
                        revision,
                        &types.resolve(module, reference)?,
                        remaining - 1,
                    )
                };
                let signature_text =
                    |signature: &wire::FunctionSignature| -> Result<String, RuntimeError> {
                        let mut params = signature
                            .params
                            .iter()
                            .map(|parameter| render(&parameter.r#type))
                            .collect::<Result<Vec<_>, _>>()?;
                        if signature.variadic
                            && let Some(last) = params.last_mut()
                        {
                            *last = format!("...{}", last.strip_prefix("[]").unwrap_or(last));
                        }
                        let results = signature
                            .results
                            .iter()
                            .map(render)
                            .collect::<Result<Vec<_>, _>>()?;
                        Ok(format!(
                            "({}){}",
                            params.join(", "),
                            match results.len() {
                                0 => String::new(),
                                1 => format!(" {}", results[0]),
                                _ => format!(" ({})", results.join(", ")),
                            }
                        ))
                    };
                match node.kind {
                    wire::Pointer => format!("*{}", render(&node.elem)?),
                    wire::Slice => format!("[]{}", render(&node.elem)?),
                    wire::Array => format!("[{}]{}", node.length, render(&node.elem)?),
                    wire::Map => format!("map[{}]{}", render(&node.key)?, render(&node.elem)?),
                    wire::Waitable => format!(
                        "{}{}",
                        match node.direction {
                            wire::ChannelReceive => "<-chan ",
                            wire::ChannelSend => "chan<- ",
                            _ => "chan ",
                        },
                        render(&node.elem)?
                    ),
                    wire::Struct => {
                        let mut fields = Vec::new();
                        for field in node.fields.iter() {
                            let typ = render(&field.r#type)?;
                            let mut text = if field.embedded {
                                typ
                            } else {
                                format!("{} {typ}", field.name)
                            };
                            if !field.tag.is_empty() {
                                text.push(' ');
                                text.push_str(&crate::value::quote_bytes(&field.tag));
                            }
                            fields.push(text);
                        }
                        if fields.is_empty() {
                            "struct {}".to_owned()
                        } else {
                            format!("struct {{ {} }}", fields.join("; "))
                        }
                    }
                    wire::Interface => {
                        let mut methods = node.methods.iter().collect::<Vec<_>>();
                        methods.sort_by(|left, right| left.name.cmp(&right.name));
                        let methods = methods
                            .into_iter()
                            .map(|method| {
                                Ok(format!(
                                    "{}{}",
                                    method.name,
                                    signature_text(&method.signature)?
                                ))
                            })
                            .collect::<Result<Vec<_>, RuntimeError>>()?;
                        if methods.is_empty() {
                            "interface {}".to_owned()
                        } else {
                            format!("interface {{ {} }}", methods.join("; "))
                        }
                    }
                    wire::Function => {
                        format!("func{}", signature_text(node.signature.as_ref().unwrap())?)
                    }
                    _ => {
                        return Err(RuntimeError::new(
                            "reflect",
                            "type",
                            "unsupported display type",
                        ));
                    }
                }
            }
        })
    }

    pub(super) fn execute_reflect(
        &mut self,
        operation: wire::Intrinsic,
        mut arguments: Vec<Value>,
    ) -> Result<Vec<Value>, RuntimeError> {
        use wire::Intrinsic::*;
        let id = operation.id();
        match operation {
            ReflectCollectionSize => {
                let capacity = matches!(arguments[1].data, Data::Bool(true));
                let value = self
                    .reflect_dynamic_value(&arguments[0])?
                    .cloned()
                    .ok_or_else(|| {
                        RuntimeError::new("panic", id, "expected map length or channel size")
                    })?;
                let kind = self.types.node(&value.typ)?.map(|(_, node)| node.kind);
                if kind != Some(wire::Waitable) && (capacity || kind != Some(wire::Map)) {
                    return Err(RuntimeError::new(
                        "panic",
                        id,
                        "expected map length or channel size",
                    ));
                }
                Ok(vec![Value::int(self.container_length(value, capacity)?)])
            }
            ReflectMapLookup | ReflectMapEntryIds | ReflectMapReadEntry => {
                let object = self
                    .reflect_dynamic_value(&arguments[0])?
                    .cloned()
                    .ok_or_else(|| RuntimeError::new("panic", id, "expected map"))?;
                if !self
                    .types
                    .node(&object.typ)?
                    .is_some_and(|(_, n)| n.kind == wire::Map)
                {
                    return Err(RuntimeError::new("panic", id, "expected map"));
                }
                match operation {
                    ReflectMapEntryIds => {
                        let typ = TypeIdentity::Primitive(wire::PrimitiveUint64);
                        let ids: Vec<_> = self
                            .map_entry_ids(&object)?
                            .into_iter()
                            .map(|u| Value {
                                typ: typ.clone(),
                                data: Data::Unsigned(u),
                            })
                            .collect();
                        Ok(vec![self.make_slice(
                            TypeIdentity::Slice(Arc::new(typ)),
                            ids.len(),
                            ids.len(),
                            ids,
                        )?])
                    }
                    ReflectMapReadEntry => {
                        let Data::Unsigned(entry_id) = arguments[1].data else {
                            return Err(RuntimeError::new(
                                "type_error",
                                id,
                                "expected entry identity",
                            ));
                        };
                        let entry = self.read_map_entry(&object, entry_id)?;
                        let found = entry.is_some();
                        let nil = Value {
                            typ: TypeIdentity::Any,
                            data: Data::Nil,
                        };
                        let (key, value) = entry.unwrap_or((nil.clone(), nil));
                        Ok(vec![
                            self.coerce(key, &TypeIdentity::Any)?,
                            self.coerce(value, &TypeIdentity::Any)?,
                            Value::boolean(found),
                        ])
                    }
                    _ => {
                        let key = self
                            .reflect_dynamic_value(&arguments[1])?
                            .unwrap_or(&arguments[1]);
                        let (value, found) = self.index_value(&object, key)?;
                        Ok(vec![
                            self.coerce(value, &TypeIdentity::Any)?,
                            Value::boolean(found),
                        ])
                    }
                }
            }
            ReflectInspectDescribe => {
                let value = self.reflect_dynamic_value(&arguments[0])?;
                let nil = value.is_none_or(|value| matches!(value.data, Data::Nil));
                let typ = if matches!(arguments[1].data, Data::Bool(true)) {
                    value
                        .map(|value| self.types.pointer_element(&value.typ))
                        .transpose()?
                        .flatten()
                } else {
                    value.map(|value| value.typ.clone())
                };
                let (kind, comparable) = if let Some(typ) = typ {
                    (
                        Self::reflect_kind(&self.types, &typ)?,
                        self.types.comparable(&typ)?,
                    )
                } else {
                    (0, false)
                };
                Ok(vec![
                    Value {
                        typ: TypeIdentity::Primitive(wire::PrimitiveUint),
                        data: Data::Unsigned(kind),
                    },
                    Value::boolean(comparable),
                    Value::boolean(nil),
                ])
            }
            ReflectInspectElementImplements => {
                let mut elements = [TypeIdentity::Void, TypeIdentity::Void];
                for (index, value) in arguments.iter().enumerate() {
                    let Some(value) = self.reflect_dynamic_value(value)? else {
                        return Ok(vec![Value::boolean(false)]);
                    };
                    let Some(element) = self.types.pointer_element(&value.typ)? else {
                        return Ok(vec![Value::boolean(false)]);
                    };
                    elements[index] = element;
                }
                Ok(vec![Value::boolean(
                    self.types.implements(&elements[0], &elements[1])?,
                )])
            }
            ReflectInspectAssign => {
                let Some(target) = self.reflect_dynamic_value(&arguments[0])? else {
                    return Ok(vec![Value::boolean(false)]);
                };
                let Data::Pointer(address) = &target.data else {
                    return Ok(vec![Value::boolean(false)]);
                };
                let Some(element) = self.types.pointer_element(&target.typ)? else {
                    return Ok(vec![Value::boolean(false)]);
                };
                let value = match self.reflect_dynamic_value(&arguments[1])? {
                    Some(source)
                        if matches!(source.typ, TypeIdentity::Named(_))
                            && matches!(element, TypeIdentity::Named(_))
                            && !self.types.is_interface(&element)?
                            && !self.types.identical(&source.typ, &element)? =>
                    {
                        return Ok(vec![Value::boolean(false)]);
                    }
                    Some(source) => match self.coerce(source.clone(), &element) {
                        Ok(value) => value,
                        Err(error) if error.code == "type_error" => {
                            return Ok(vec![Value::boolean(false)]);
                        }
                        Err(error) => return Err(error),
                    },
                    None if self.types.nil_assignable(&element)? => self.zero(&element)?,
                    None => return Ok(vec![Value::boolean(false)]),
                };
                self.write_address(address, value)?;
                Ok(vec![Value::boolean(true)])
            }
            ReflectArrayOf | ReflectMapOf | ReflectChanOf | ReflectFuncOf | ReflectStructOf => {
                use crate::types::{ConstructedField, ConstructedType};
                let outcome = (|| -> Result<Value, RuntimeError> {
                    let shape = match operation {
                        ReflectArrayOf => ConstructedType::Array {
                            length: usize::try_from(arguments[0].integer()?).map_err(|_| {
                                RuntimeError::new("reflect", id, "reflect.ArrayOf: negative length")
                            })?,
                            element: self.reflected_type(&arguments[1])?,
                        },
                        ReflectMapOf => ConstructedType::Map {
                            key: self.reflected_type(&arguments[0])?,
                            element: self.reflected_type(&arguments[1])?,
                        },
                        ReflectChanOf => ConstructedType::Channel {
                            direction: match arguments[0].integer()? {
                                1 => wire::ChannelReceive,
                                2 => wire::ChannelSend,
                                3 => wire::ChannelBoth,
                                _ => {
                                    return Err(RuntimeError::new(
                                        "reflect",
                                        id,
                                        "reflect.ChanOf: invalid direction",
                                    ));
                                }
                            },
                            element: self.reflected_type(&arguments[1])?,
                        },
                        ReflectFuncOf => {
                            let params = self
                                .slice_values(&arguments[0])?
                                .iter()
                                .map(|value| self.reflected_type(value))
                                .collect::<Result<Vec<_>, _>>()?;
                            let results = self
                                .slice_values(&arguments[1])?
                                .iter()
                                .map(|value| self.reflected_type(value))
                                .collect::<Result<Vec<_>, _>>()?;
                            let Data::Bool(variadic) = arguments[2].data else {
                                return Err(RuntimeError::new(
                                    "reflect",
                                    id,
                                    "reflect.FuncOf: invalid variadic flag",
                                ));
                            };
                            ConstructedType::Function {
                                params,
                                results,
                                variadic,
                            }
                        }
                        _ => {
                            let mut fields = Vec::new();
                            for value in self.slice_values(&arguments[0])? {
                                let bytes = |name: &str| -> Result<Vec<u8>, RuntimeError> {
                                    let Value {
                                        data: Data::String(bytes),
                                        ..
                                    } = value.field(name)?
                                    else {
                                        return Err(RuntimeError::new(
                                            "reflect",
                                            id,
                                            "reflect.StructOf: invalid field metadata",
                                        ));
                                    };
                                    Ok(bytes.to_vec())
                                };
                                if !bytes("PkgPath")?.is_empty() {
                                    return Err(RuntimeError::new(
                                        "reflect",
                                        id,
                                        "reflect.StructOf: unexported field",
                                    ));
                                }
                                let typ = self.reflected_type(&value.field("Type")?)?;
                                let Value {
                                    data: Data::Bool(embedded),
                                    ..
                                } = value.field("Anonymous")?
                                else {
                                    return Err(RuntimeError::new(
                                        "reflect",
                                        id,
                                        "reflect.StructOf: invalid field flags",
                                    ));
                                };
                                fields.push(ConstructedField {
                                    name: String::from_utf8(bytes("Name")?).map_err(|_| {
                                        RuntimeError::new("reflect", id, "invalid field name")
                                    })?,
                                    typ,
                                    tag: bytes("Tag")?,
                                    embedded,
                                });
                            }
                            ConstructedType::Struct(fields)
                        }
                    };
                    let mut types = self.types.clone();
                    let typ = types.construct(
                        shape,
                        self.limits.max_dynamic_types,
                        self.types.traversal_limit(self.limits.max_dynamic_types),
                    )?;
                    self.publish_dynamic_type(types, &typ)?;
                    self.reflect_type(&typ)
                })();
                match outcome {
                    Ok(value) => Ok(vec![value, Value::string(""), Value::boolean(true)]),
                    Err(error)
                        if matches!(error.code, "reflect" | "invalid_type" | "type_error") =>
                    {
                        Ok(vec![
                            self.reflect_type(&TypeIdentity::Void)?,
                            Value::string(error.message),
                            Value::boolean(false),
                        ])
                    }
                    Err(error) => Err(error),
                }
            }
            ReflectImplements | ReflectAssignableTo | ReflectConvertibleTo => {
                let source = self.reflected_type(&arguments[0])?;
                let target = self.reflected_type(&arguments[1])?;
                let answer = if operation == ReflectImplements {
                    self.types.implements(&source, &target)?
                } else {
                    self.reflect_assignable(&source, &target, operation == ReflectConvertibleTo)?
                };
                Ok(vec![Value::boolean(answer)])
            }
            ReflectTypeOf => {
                let mut value = arguments.remove(0);
                while let Data::Interface(inner) = value.data {
                    value = Arc::unwrap_or_clone(inner);
                }
                let typ = if matches!(value.data, Data::Nil)
                    && (value.typ == TypeIdentity::Any
                        || self
                            .types
                            .node(&value.typ)?
                            .is_some_and(|(_, node)| node.kind == wire::Interface))
                {
                    TypeIdentity::Void
                } else {
                    self.reflect_value_type(&value)?
                };
                Ok(vec![self.reflect_type(&typ)?])
            }
            ReflectTypeChild => {
                let parent = self.reflected_type(&arguments[0])?;
                let edge = arguments[1].integer()?;
                let index = usize::try_from(arguments[2].integer()?).ok();
                let revision = self.type_view_revision(Some(&arguments[0]));
                let types = self.view_types(&revision, &parent);
                let child = match types.underlying(&parent)? {
                    TypeIdentity::Pointer(elem) | TypeIdentity::Slice(elem) if edge == 0 => {
                        Some((*elem).clone())
                    }
                    _ => {
                        if let Some((module, node)) = types.node(&parent)? {
                            let reference = match edge {
                                0 => Some(&node.elem),
                                1 => Some(&node.key),
                                4 => index.and_then(|i| node.fields.get(i).map(|f| &f.r#type)),
                                2 => index.and_then(|i| {
                                    node.signature.as_ref()?.params.get(i).map(|p| &p.r#type)
                                }),
                                3 => index.and_then(|i| node.signature.as_ref()?.results.get(i)),
                                _ => None,
                            };
                            reference
                                .filter(|r| r.kind != wire::Invalid)
                                .map(|r| types.resolve(module, r))
                                .transpose()?
                        } else {
                            None
                        }
                    }
                }
                .ok_or_else(|| RuntimeError::new("reflect", id, "invalid type child"))?;
                Ok(vec![self.reflect_type_at(&child, revision)?])
            }
            ReflectTypeMethod | ReflectValueMethod => {
                self.execute_reflect_method(operation, arguments)
            }
            _ => self.execute_reflect_value(operation, arguments),
        }
    }
}

#[cfg(test)]
mod inspect_tests {
    use super::*;

    #[test]
    fn assignment_budget_failure_preserves_target_and_retry_succeeds() {
        let program = test_helpers::program_with_artifact(|artifact| {
            artifact["functions"] = serde_json::json!([
                {"id":"fn.Main", "code":test_helpers::micro_code(serde_json::json!([]), &[("return",serde_json::json!({}),serde_json::json!({}))])}
            ]);
        });
        let mut vm = Instance::new(
            program,
            ExecutionLimits {
                max_guest_bytes: 4096,
                ..ExecutionLimits::default()
            },
        )
        .unwrap();
        vm.start("default", &[]).unwrap();
        let root = vm.allocate(Value::string("original")).unwrap();
        let filler = vm.allocate(Value::string(vec![b'f'; 2500])).unwrap();
        let target = Value {
            typ: TypeIdentity::Pointer(Arc::new(TypeIdentity::Primitive(wire::PrimitiveString))),
            data: Data::Pointer(Arc::new(Address {
                identity: Arc::default(),
                root,
                path: vec![],
            })),
        };
        // Normal dispatch retains its inputs as operand roots until publication.
        vm.running.allocation_roots.push(target.clone());
        vm.running.transient_roots.push(filler);
        let source = Value::string(vec![b'x'; 2048]);
        let error = vm
            .execute_reflect(
                wire::Intrinsic::ReflectInspectAssign,
                vec![target.clone(), source.clone()],
            )
            .unwrap_err();
        // This calls the handler before the owner safepoint. The handler
        // requests collection without publishing a partial assignment;
        // the dispatch owner decides whether the budget is exhausted.
        assert_eq!(error.code, "collection_required");
        assert!(
            matches!(&vm.heap.get(root).unwrap().data, Data::String(bytes) if bytes.as_ref() == b"original")
        );
        assert!(vm.heap.get(filler).is_ok());
        vm.running.transient_roots.clear();
        vm.collect_at_boundary().unwrap();
        assert!(vm.heap.get(filler).is_err());
        let result = vm
            .execute_reflect(wire::Intrinsic::ReflectInspectAssign, vec![target, source])
            .unwrap();
        assert!(matches!(result[0].data, Data::Bool(true)));
        assert!(
            matches!(&vm.heap.get(root).unwrap().data, Data::String(bytes) if bytes.len() == 2048)
        );
        vm.close().unwrap();
    }
}
