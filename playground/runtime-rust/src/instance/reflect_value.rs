//! Reflection snapshots retain explicit guest addresses for live, writable views.

use super::*;

pub(super) struct ReflectedValue {
    pub(super) current: Option<Value>,
    target: Option<Address>,
    addressable: bool,
    settable: bool,
    interfaceable: bool,
    embedded_read_only: bool,
    /// ValueOf starts from an erased argument and may recover a concrete map
    /// owner. Views produced by Field/Elem must retain the interface type.
    normalize_any_map: bool,
}

impl Instance {
    pub(super) fn reflected_value(
        &mut self,
        value: &Value,
    ) -> Result<ReflectedValue, RuntimeError> {
        if !matches!(&value.typ, TypeIdentity::Named(key) if key.module_path == "reflect" && key.decl_id == "Value")
        {
            return Err(RuntimeError::new(
                "reflect",
                "Value",
                "reflect: expected Value",
            ));
        }
        if !value
            .data
            .aggregate_shape()
            .is_some_and(|(array, _)| !array)
        {
            return Err(RuntimeError::new(
                "reflect",
                "Value",
                "reflect: invalid Value",
            ));
        }
        let flags = match value.field("flags")?.data {
            Data::Unsigned(flags) => flags,
            _ => {
                return Err(RuntimeError::new(
                    "reflect",
                    "Value",
                    "reflect: invalid flags",
                ));
            }
        };
        let data_value = value.field("data")?;
        let target_value = value.field("target")?;
        if data_value.typ != TypeIdentity::Any || target_value.typ != TypeIdentity::Any {
            return Err(RuntimeError::new(
                "reflect",
                "Value",
                "reflect: invalid interface payload",
            ));
        }
        let type_value = value.field("valueType")?;
        if !matches!(&type_value.typ, TypeIdentity::Named(key) if key.module_path == "reflect" && key.decl_id == "Type")
            && !self
                .types
                .node(&type_value.typ)?
                .is_some_and(|(_, node)| node.kind == wire::Interface)
        {
            return Err(RuntimeError::new(
                "reflect",
                "Value",
                "reflect: invalid valueType",
            ));
        }
        // `valueType` describes the value represented by this snapshot.  In
        // particular, an interface field has an erased payload in `data`,
        // while ValueOf has already unwrapped its argument and records the
        // concrete payload type.  Use this authoritative type to decide
        // whether the interface boundary must be retained below.
        let valid = flags & 1 != 0;
        let reflected_type = valid
            .then(|| self.reflected_type(&type_value))
            .transpose()?;
        let target = match &target_value.data {
            Data::Interface(value) => match &value.data {
                Data::Pointer(address) => Some((**address).clone()),
                _ => {
                    return Err(RuntimeError::new(
                        "reflect",
                        "Value",
                        "reflect: invalid target",
                    ));
                }
            },
            _ => None,
        };
        let current = if !valid {
            None
        } else if let Some(target) = &target {
            Some(self.read_address(target)?)
        } else {
            match &data_value.data {
                Data::Interface(value) => {
                    let mut value = Arc::unwrap_or_clone(value.clone());
                    let reflected_type = reflected_type.as_ref().ok_or_else(|| {
                        RuntimeError::new("reflect", "Value", "reflect: invalid Value")
                    })?;
                    if self.types.is_interface(reflected_type)? {
                        // Coercing the snapshot's erased `data` lane can
                        // leave one redundant interface wrapper around the
                        // concrete payload.  Collapse exactly that wrapper,
                        // preserving the interface described by valueType so
                        // Elem can unwrap it later.
                        if let Data::Interface(inner) = &value.data {
                            value = Value {
                                typ: reflected_type.clone(),
                                data: Data::Interface(inner.clone()),
                            };
                        } else {
                            value = Value {
                                typ: reflected_type.clone(),
                                data: Data::Interface(Arc::new(value)),
                            };
                        }
                    } else {
                        // ValueOf strips argument interface boxes before
                        // snapshotting.  A non-interface value can still
                        // acquire an erased wrapper while crossing a nested
                        // reflection operation; remove those wrappers before
                        // dispatching Kind, Call, and the scalar accessors.
                        while let Data::Interface(inner) = &value.data {
                            value = Arc::unwrap_or_clone(inner.clone());
                        }
                    }
                    Some(value)
                }
                Data::Nil => Some(self.zero(&self.reflected_type(&type_value)?)?),
                _ if data_value.typ == TypeIdentity::Any => {
                    // Managed dynamic records may decode directly into the
                    // erased Any lane (function/method/resource records do
                    // not need an additional interface box).  The concrete
                    // runtime type is recovered from valueType/function
                    // metadata by the reflection operations below.
                    Some(data_value)
                }
                _ => {
                    return Err(RuntimeError::new(
                        "reflect",
                        "Value",
                        "reflect: invalid data",
                    ));
                }
            }
        };
        let current = current.map(|mut current| {
            // Managed dynamic records may decode directly into the
            // erased Any lane.  The snapshot's valueType is the
            // authoritative outer function/interface identity; restore
            // it before an intrinsic asks the type registry for a
            // callable node (MakeFunc in particular needs this before
            // it can start the callback).
            if current.typ == TypeIdentity::Any
                && let Some(reflected_type) = &reflected_type
                && *reflected_type != TypeIdentity::Void
            {
                current.typ = reflected_type.clone();
            }
            current
        });
        Ok(ReflectedValue {
            current,
            target,
            addressable: 2 & flags != 0,
            settable: 4 & flags != 0,
            interfaceable: 8 & flags != 0,
            embedded_read_only: 16 & flags != 0,
            normalize_any_map: false,
        })
    }

    pub(super) fn reflect_snapshot(&mut self, view: ReflectedValue) -> Result<Value, RuntimeError> {
        let Some(value) = view.current else {
            return self.reflect_struct("Value", []);
        };
        let value = match (&value.typ, &value.data) {
            (TypeIdentity::Any, Data::Map(handle)) if view.normalize_any_map => self
                .managed_maps
                .type_of(*handle)
                .map_or(value.clone(), |typ| Value {
                    typ,
                    data: value.data.clone(),
                }),
            _ => value,
        };
        let typ = self.reflect_value_type(&value)?;
        let value_type = self.reflect_type(&typ)?;
        let target = match view.target {
            Some(address) => Value {
                typ: TypeIdentity::Any,
                data: Data::Interface(std::sync::Arc::new(Value {
                    typ: TypeIdentity::Pointer(std::sync::Arc::new(value.typ.clone())),
                    data: Data::Pointer(std::sync::Arc::new(address)),
                })),
            },
            None => self.zero(&TypeIdentity::Any)?,
        };
        let flags = 1
            | (u64::from(view.addressable) << 1)
            | (u64::from(view.settable) << 2)
            | (u64::from(view.interfaceable) << 3)
            | (u64::from(view.embedded_read_only) << 4);
        let fields = vec![
            (
                "flags",
                Value {
                    typ: TypeIdentity::Primitive(wire::PrimitiveUint),
                    data: Data::Unsigned(flags),
                },
            ),
            ("valueType", value_type),
            (
                "data",
                Value {
                    // Keep the concrete dynamic type on the value that is
                    // boxed into the erased interface.  Marking this inner
                    // value as Any makes the managed codec classify methods
                    // as the primitive function lane and loses the receiver
                    // signature after a heap round trip.
                    typ: value.typ.clone(),
                    data: Data::Interface(std::sync::Arc::new(value.clone())),
                },
            ),
            ("target", target),
        ];
        self.reflect_struct("Value", fields)
    }

    fn reflect_read_property(
        &mut self,
        value: Value,
        property: usize,
    ) -> Result<Value, RuntimeError> {
        let primitive = match (&value.data, property) {
            (Data::Bool(_), 0) => Some(wire::PrimitiveBool),
            (Data::Integer(_), 1) => Some(wire::PrimitiveInt64),
            (Data::Unsigned(_), 2) => Some(wire::PrimitiveUint64),
            (Data::Float(_), 3) => Some(wire::PrimitiveFloat64),
            (Data::Complex { .. }, 4) => Some(wire::PrimitiveComplex128),
            (Data::String(_), 5) => Some(wire::PrimitiveString),
            _ => None,
        };
        if let Some(primitive) = primitive {
            return Ok(Value {
                typ: TypeIdentity::Primitive(primitive),
                data: value.data,
            });
        }
        if property == 6 || property == 7 {
            return Ok(Value::int(self.container_length(value, property == 7)?));
        }
        if property == 10 {
            use std::hash::BuildHasher;
            let address_id = |address: &Address| -> Result<u64, RuntimeError> {
                // Stored pointers may be compact root/offset pairs while the
                // same slice element is still expressed as an index path.
                let id = match self.numeric_location(address)? {
                    Some((offset, _, _)) => self.reference_seed.hash_one((address.root, offset)),
                    None => self.reference_seed.hash_one(address),
                };
                Ok(id.max(1))
            };
            let id = match &value.data {
                Data::Nil => 0,
                Data::Pointer(address) => address_id(address)?,
                Data::Slice(slice) => {
                    let mut address = slice.storage.clone();
                    address.path.push(PathElement::Index(slice.start));
                    address_id(&address)?
                }
                Data::Map(handle) | Data::ResourceRef(handle) => {
                    self.reference_seed.hash_one(handle).max(1)
                }
                Data::Function(function) | Data::Method { function, .. } => self
                    .reference_seed
                    .hash_one((&function.module, &function.function))
                    .max(1),
                Data::DynamicFunction(handler) => {
                    return self.reflect_read_property(handler.as_ref().clone(), property);
                }
                _ => {
                    return Err(RuntimeError::new(
                        "reflect",
                        "value_read",
                        "unsupported reference kind",
                    ));
                }
            };
            return Ok(Value {
                typ: TypeIdentity::Primitive(wire::PrimitiveUint64),
                data: Data::Unsigned(id),
            });
        }
        if property == 9 {
            return Ok(Value::boolean(matches!(value.data, Data::Nil)));
        }
        if property == 8 {
            let mut pending = vec![value.clone()];
            let mut zero = true;
            while let Some(value) = pending.pop() {
                match &value.data {
                    Data::Nil => (),
                    Data::Bool(value) => zero &= !value,
                    Data::Integer(value) => zero &= *value == 0,
                    Data::Unsigned(value) => zero &= *value == 0,
                    Data::Float(value) => zero &= *value == 0.0,
                    Data::Complex { real, imag } => zero &= *real == 0.0 && *imag == 0.0,
                    Data::String(value) => zero &= value.is_empty(),
                    Data::Array(values) => pending.extend(values.iter().cloned()),
                    Data::Struct(fields) => pending.extend(
                        fields
                            .iter()
                            .filter(|(name, _)| *name != "_")
                            .map(|(_, value)| value.clone()),
                    ),
                    Data::Aggregate(aggregate) => {
                        for index in 0..aggregate.len() {
                            if aggregate.field_name(index) != Some("_") {
                                pending.push(aggregate.get(index)?);
                            }
                        }
                    }
                    _ => zero = false,
                }
                if !zero {
                    break;
                }
            }
            return Ok(Value::boolean(zero));
        }
        Err(RuntimeError::new(
            "reflect",
            "value_read",
            "reflect: value does not support requested property",
        ))
    }

    pub(super) fn execute_reflect_value(
        &mut self,
        operation: wire::Intrinsic,
        mut arguments: Vec<Value>,
    ) -> Result<Vec<Value>, RuntimeError> {
        use wire::Intrinsic::*;
        let id = operation.id();
        if operation == ReflectSameReference || operation == ReflectValueEqual {
            let left = self.reflected_value(&arguments[0])?.current;
            let right = self.reflected_value(&arguments[1])?.current;
            let answer = match (left, right) {
                (Some(left), Some(right)) if self.types.identical(&left.typ, &right.typ)? => {
                    if operation == ReflectValueEqual {
                        crate::operators::equal(&left, &right, &self.types)
                    } else {
                        Ok(match (&left.data, &right.data) {
                            (Data::Pointer(left), Data::Pointer(right)) => left == right,
                            (Data::Map(left), Data::Map(right)) => left == right,
                            (Data::Slice(left), Data::Slice(right)) => {
                                left.storage == right.storage
                                    && left.start == right.start
                                    && left.length == right.length
                            }
                            (Data::Nil, Data::Nil) => {
                                matches!(
                                    left.typ,
                                    TypeIdentity::Pointer(_) | TypeIdentity::Slice(_)
                                ) || self.types.node(&left.typ)?.is_some_and(|(_, node)| {
                                    matches!(node.kind, wire::Pointer | wire::Slice | wire::Map)
                                })
                            }
                            _ => false,
                        })
                    }
                }
                (None, None) => Ok(operation == ReflectValueEqual),
                _ => Ok(false),
            };
            if operation == ReflectSameReference {
                return Ok(vec![Value::boolean(answer?)]);
            }
            return match answer {
                Ok(answer) => Ok(vec![
                    Value::boolean(answer),
                    Value::string(""),
                    Value::boolean(true),
                ]),
                Err(error) => Ok(vec![
                    Value::boolean(false),
                    Value::string(error.message),
                    Value::boolean(false),
                ]),
            };
        }
        if operation == ReflectValueOf {
            let mut value = arguments.remove(0);
            while let Data::Interface(inner) = value.data {
                value = Arc::unwrap_or_clone(inner);
            }
            let view = if matches!(value.data, Data::Nil)
                && (value.typ == TypeIdentity::Any
                    || self
                        .types
                        .node(&value.typ)?
                        .is_some_and(|(_, node)| node.kind == wire::Interface))
            {
                ReflectedValue {
                    current: None,
                    ..ReflectedValue::owned(value)
                }
            } else {
                ReflectedValue::direct(value)
            };
            return Ok(vec![self.reflect_snapshot(view)?]);
        }
        let mutation = matches!(
            operation,
            ReflectValueSet
                | ReflectValueWrite
                | ReflectValueClear
                | ReflectValueSetLen
                | ReflectValueSetCap
                | ReflectValueSetMapIndex
                | ReflectValueGrow
        );
        let type_result = matches!(operation, ReflectPointerTo | ReflectSliceOf);
        let read_type = match operation {
            ReflectValueReadBool => Some(TypeIdentity::Primitive(wire::PrimitiveBool)),
            ReflectValueReadInt => Some(TypeIdentity::Primitive(wire::PrimitiveInt)),
            ReflectValueReadInt64 => Some(TypeIdentity::Primitive(wire::PrimitiveInt64)),
            ReflectValueReadUint64 => Some(TypeIdentity::Primitive(wire::PrimitiveUint64)),
            ReflectValueReadFloat64 => Some(TypeIdentity::Primitive(wire::PrimitiveFloat64)),
            ReflectValueReadComplex128 => Some(TypeIdentity::Primitive(wire::PrimitiveComplex128)),
            ReflectValueReadString => Some(TypeIdentity::Primitive(wire::PrimitiveString)),
            _ => None,
        };
        let outcome = (|| -> Result<Option<Value>, RuntimeError> {
            if type_result {
                let element = self.reflected_type(&arguments[0])?;
                let typ = if operation == ReflectPointerTo {
                    TypeIdentity::Pointer(std::sync::Arc::new(element))
                } else {
                    TypeIdentity::Slice(std::sync::Arc::new(element))
                };
                self.publish_dynamic_type(self.types.clone(), &typ)?;
                return Ok(Some(self.reflect_type(&typ)?));
            }
            if matches!(
                operation,
                ReflectZero | ReflectNew | ReflectMakeSlice | ReflectMakeMap
            ) {
                let typ = self.reflected_type(&arguments[0])?;
                let mut value = self.zero(&typ)?;
                let mut target = None;
                if operation == ReflectMakeSlice {
                    let length = usize::try_from(arguments[1].integer()?).map_err(|_| {
                        RuntimeError::new("reflect", id, "reflect: negative length")
                    })?;
                    let capacity = usize::try_from(arguments[2].integer()?).map_err(|_| {
                        RuntimeError::new("reflect", id, "reflect: negative capacity")
                    })?;
                    if length > capacity {
                        return Err(RuntimeError::new(
                            "value_limit",
                            id,
                            "invalid slice dimensions",
                        ));
                    }
                    value = self.make_slot_slice(typ.clone(), length, capacity, Vec::new())?;
                    target = Some(Address {
                        identity: std::sync::Arc::default(),
                        root: self.allocate(value.clone())?,
                        path: Vec::new(),
                    });
                } else if operation == ReflectMakeMap {
                    if !self
                        .types
                        .node(&typ)?
                        .is_some_and(|(_, node)| node.kind == wire::Map)
                    {
                        return Err(RuntimeError::new(
                            "reflect",
                            id,
                            "reflect: MakeMap of non-map type",
                        ));
                    }
                    value = self.make_empty_map(typ)?;
                    target = Some(Address {
                        identity: std::sync::Arc::default(),
                        root: self.allocate(value.clone())?,
                        path: Vec::new(),
                    });
                } else if operation == ReflectNew {
                    let pointer = TypeIdentity::Pointer(std::sync::Arc::new(typ));
                    self.publish_dynamic_type(self.types.clone(), &pointer)?;
                    value = Value {
                        typ: pointer,
                        data: Data::Pointer(std::sync::Arc::new(Address {
                            identity: std::sync::Arc::default(),
                            root: self.allocate(value)?,
                            path: Vec::new(),
                        })),
                    };
                }
                let mut view = ReflectedValue::owned(value);
                if let Some(target) = target {
                    view.target = Some(target);
                    view.addressable = true;
                    view.settable = true;
                }
                return Ok(Some(self.reflect_snapshot(view)?));
            }
            let mut view = self.reflected_value(&arguments[0])?;
            match operation {
                ReflectValueReadBool
                | ReflectValueReadInt
                | ReflectValueReadInt64
                | ReflectValueReadUint64
                | ReflectValueReadFloat64
                | ReflectValueReadComplex128
                | ReflectValueReadString => {
                    let current = view.current.ok_or_else(|| {
                        RuntimeError::new("reflect", id, "reflect: read of invalid Value")
                    })?;
                    let result = self.reflect_read_property(current, arguments[1].index()?)?;
                    if Some(&result.typ) != read_type.as_ref() {
                        return Err(RuntimeError::new(
                            "reflect",
                            id,
                            "reflect: property result type mismatch",
                        ));
                    }
                    return Ok(Some(result));
                }
                ReflectValueCurrent => (),
                ReflectValueSlice | ReflectValueSlice3 => {
                    let mut current = view.current.take().ok_or_else(|| {
                        RuntimeError::new("reflect", id, "reflect: Slice of invalid Value")
                    })?;
                    if current
                        .data
                        .aggregate_shape()
                        .is_some_and(|(array, _)| array)
                    {
                        let address = view.target.take().ok_or_else(|| {
                            RuntimeError::new(
                                "reflect",
                                id,
                                "reflect: Slice of unaddressable array",
                            )
                        })?;
                        current = Value {
                            typ: TypeIdentity::Pointer(std::sync::Arc::new(current.typ)),
                            data: Data::Pointer(std::sync::Arc::new(address)),
                        };
                    }
                    let maximum = if operation == ReflectValueSlice3 {
                        Some(arguments[3].index()?)
                    } else {
                        None
                    };
                    let value = self.slice_value(
                        current,
                        arguments[1].index()?,
                        arguments[2].index()?,
                        maximum,
                    )?;
                    view.target = None;
                    view.addressable = false;
                    view.settable = false;
                    view.current = Some(value);
                }
                ReflectValueSetMapIndex => {
                    if !view.interfaceable {
                        return Err(RuntimeError::new(
                            "reflect",
                            id,
                            "reflect: SetMapIndex using unexported field",
                        ));
                    }
                    let current = view.current.ok_or_else(|| {
                        RuntimeError::new("reflect", id, "reflect: invalid map Value")
                    })?;
                    let key = self
                        .reflected_value(&arguments[1])?
                        .current
                        .ok_or_else(|| {
                            RuntimeError::new("reflect", id, "reflect: invalid map key Value")
                        })?;
                    match self.reflected_value(&arguments[2])?.current {
                        Some(value) => self.store_index(current, key, value)?,
                        None => self.delete_key(current, key)?,
                    }
                    return Ok(None);
                }
                ReflectValueGrow => {
                    if !view.settable {
                        return Err(RuntimeError::new(
                            "reflect",
                            id,
                            "reflect: Grow of unsettable Value",
                        ));
                    }
                    let current = view.current.ok_or_else(|| {
                        RuntimeError::new("reflect", id, "reflect: Grow of invalid Value")
                    })?;
                    let count = usize::try_from(arguments[1].integer()?).map_err(|_| {
                        RuntimeError::new("reflect", id, "reflect: Grow: negative len")
                    })?;
                    let (length, capacity) = match &current.data {
                        Data::Slice(slice) => (slice.length, slice.capacity),
                        Data::Nil
                            if self
                                .types
                                .node(&current.typ)?
                                .is_some_and(|(_, node)| node.kind == wire::Slice)
                                || matches!(current.typ, TypeIdentity::Slice(_)) =>
                        {
                            (0, 0)
                        }
                        _ => {
                            return Err(RuntimeError::new(
                                "reflect",
                                id,
                                "reflect: Grow of non-slice Value",
                            ));
                        }
                    };
                    if count > capacity - length {
                        let new_capacity = length
                            .checked_add(count)
                            .and_then(|needed| {
                                capacity.checked_mul(2).map(|doubled| needed.max(doubled))
                            })
                            .ok_or_else(|| {
                                RuntimeError::new(
                                    "allocation_limit",
                                    id,
                                    "slice capacity overflows",
                                )
                            })?;
                        let compact = match &current.data {
                            Data::Slice(slice) => {
                                matches!(
                                    self.snapshot_address(&slice.storage)?.data,
                                    Data::Bytes(_)
                                )
                            }
                            _ => false,
                        };
                        let grown = if compact {
                            let bytes = self.slice_bytes(&current)?;
                            self.make_bytes(current.typ, length, new_capacity, &bytes)?
                        } else {
                            let initial = self.slice_values(&current)?;
                            self.make_slot_slice(current.typ, length, new_capacity, initial)?
                        };
                        self.write_address(
                            &view.target.ok_or_else(|| {
                                RuntimeError::new("reflect", id, "reflect: missing target")
                            })?,
                            grown,
                        )?;
                    }
                    return Ok(None);
                }
                ReflectValueAppend | ReflectValueAppendSlice | ReflectValueCopy => {
                    let current = view.current.take().ok_or_else(|| {
                        RuntimeError::new("reflect", id, "reflect: invalid collection Value")
                    })?;
                    if operation == ReflectValueCopy {
                        let source =
                            self.reflected_value(&arguments[1])?
                                .current
                                .ok_or_else(|| {
                                    RuntimeError::new(
                                        "reflect",
                                        id,
                                        "reflect: invalid source Value",
                                    )
                                })?;
                        return Ok(Some(Value::int(self.copy_values(current, source)? as i64)));
                    }
                    let values = if operation == ReflectValueAppendSlice {
                        let source =
                            self.reflected_value(&arguments[1])?
                                .current
                                .ok_or_else(|| {
                                    RuntimeError::new(
                                        "reflect",
                                        id,
                                        "reflect: invalid source Value",
                                    )
                                })?;
                        self.slice_values(&source)?
                    } else {
                        self.slice_values(&arguments[1])?
                            .iter()
                            .map(|value| {
                                self.reflected_value(value)?.current.ok_or_else(|| {
                                    RuntimeError::new(
                                        "reflect",
                                        id,
                                        "reflect: invalid append Value",
                                    )
                                })
                            })
                            .collect::<Result<Vec<_>, _>>()?
                    };
                    view = ReflectedValue::owned(self.append_values(current, values)?);
                }
                ReflectValueFieldByIndex => {
                    let path = self.slice_values(&arguments[1])?;
                    if path.is_empty() {
                        return Err(RuntimeError::new(
                            "reflect",
                            id,
                            "reflect: empty field index",
                        ));
                    }
                    let mut current = view.current.take().ok_or_else(|| {
                        RuntimeError::new("reflect", id, "reflect: FieldByIndex of invalid Value")
                    })?;
                    let mut accessible = view.interfaceable || view.embedded_read_only;
                    for index in path {
                        if let Data::Pointer(address) = current.data {
                            current = self.read_address(&address)?;
                            view.target = Some(Arc::unwrap_or_clone(address));
                        }
                        let index = usize::try_from(index.integer()?).map_err(|_| {
                            RuntimeError::new("reflect", id, "reflect: negative field index")
                        })?;
                        let (module, node) = self
                            .types
                            .node(&current.typ)?
                            .filter(|(_, node)| node.kind == wire::Struct)
                            .ok_or_else(|| {
                                RuntimeError::new(
                                    "reflect",
                                    id,
                                    "reflect: non-struct field in index path",
                                )
                            })?;
                        let field = node.fields.get(index).ok_or_else(|| {
                            RuntimeError::new("reflect", id, "reflect: field index out of range")
                        })?;
                        let exported = crate::types::names::is_exported(&field.name);
                        view.interfaceable = accessible && exported;
                        view.embedded_read_only = accessible && !exported && field.embedded;
                        accessible &= exported || field.embedded;
                        let field_value = current.field(&field.name)?;
                        let field_type = self.types.resolve(module, &field.r#type)?;
                        current = if (field_type == TypeIdentity::Any
                            || self.types.is_interface(&field_type)?)
                            && !matches!(field_value.data, Data::Interface(_) | Data::Nil)
                        {
                            Value {
                                typ: field_type,
                                data: Data::Interface(Arc::new(field_value)),
                            }
                        } else {
                            field_value
                        };
                        if let Some(target) = &mut view.target {
                            target.path.push(PathElement::Field(field.name.clone()));
                        }
                    }
                    view.addressable = view.target.is_some();
                    view.settable = view.addressable && view.interfaceable;
                    view.current = Some(current);
                }
                ReflectValueIndex => {
                    let current = view.current.take().ok_or_else(|| {
                        RuntimeError::new("reflect", id, "reflect: Index of invalid Value")
                    })?;
                    let index = usize::try_from(arguments[1].integer()?)
                        .map_err(|_| RuntimeError::new("reflect", id, "reflect: negative index"))?;
                    if !matches!(
                        current.data,
                        Data::Array(_) | Data::Aggregate(_) | Data::Slice(_) | Data::String(_)
                    ) {
                        return Err(RuntimeError::new(
                            "reflect",
                            id,
                            "reflect: Index of non-array/slice/string Value",
                        ));
                    }
                    let (item, _) = self.index_value(&current, &arguments[1])?;
                    match current.data {
                        Data::Slice(slice) => {
                            let mut target = slice.storage.clone();
                            target.path.push(PathElement::Index(slice.start + index));
                            view.target = Some(target);
                        }
                        Data::Array(_) | Data::Aggregate(_) => {
                            if let Some(target) = &mut view.target {
                                target.path.push(PathElement::Index(index));
                            }
                        }
                        _ => view.target = None,
                    }
                    view.addressable = view.target.is_some();
                    view.settable = view.addressable && view.interfaceable;
                    view.current = Some(item);
                }
                ReflectValueClear => {
                    let value = view
                        .current
                        .take()
                        .ok_or_else(|| RuntimeError::new("reflect", id, "invalid Value"))?;
                    self.clear_value(value)?;
                    return Ok(None);
                }
                ReflectValueConvert | ReflectValueByteView => {
                    let typ = self.reflected_type(&arguments[1])?;
                    let value = view.current.take().ok_or_else(|| {
                        RuntimeError::new("reflect", id, "reflect: Convert of invalid Value")
                    })?;
                    let converted = if operation == ReflectValueByteView {
                        for slice in [&value.typ, &typ] {
                            if Self::reflect_kind(&self.types, slice)? != 23
                                || self.types.underlying(&self.element_type(slice)?)?
                                    != TypeIdentity::Primitive(wire::PrimitiveUint8)
                            {
                                return Err(RuntimeError::new("reflect", id, "invalid byte view"));
                            }
                        }
                        view.interfaceable = true;
                        Value {
                            typ,
                            data: value.data,
                        }
                    } else {
                        self.convert_value(value, typ)?
                    };
                    view.current = Some(converted);
                    view.target = None;
                    view.addressable = false;
                    view.settable = false;
                }
                ReflectValueElem => {
                    let value = view.current.take().ok_or_else(|| {
                        RuntimeError::new("reflect", id, "reflect: Elem of invalid Value")
                    })?;
                    match value.data {
                        Data::Pointer(address) => {
                            view.current = Some(self.read_address(&address)?);
                            view.target = Some(Arc::unwrap_or_clone(address));
                            view.addressable = true;
                            view.settable = view.interfaceable;
                        }
                        Data::Interface(value) => {
                            view.current = Some(Arc::unwrap_or_clone(value));
                            view.target = None;
                            view.addressable = false;
                            view.settable = false;
                        }
                        Data::Nil => {
                            view.current = None;
                            view.target = None;
                            view.addressable = false;
                            view.settable = false;
                        }
                        _ => {
                            return Err(RuntimeError::new(
                                "reflect",
                                id,
                                "reflect: Elem of non-pointer Value",
                            ));
                        }
                    }
                }
                ReflectValueAddr => {
                    if !view.addressable {
                        return Err(RuntimeError::new(
                            "reflect",
                            id,
                            "reflect: Addr of unaddressable Value",
                        ));
                    }
                    let target = view.target.take().ok_or_else(|| {
                        RuntimeError::new("reflect", id, "reflect: missing target")
                    })?;
                    let current = view.current.take().ok_or_else(|| {
                        RuntimeError::new("reflect", id, "reflect: invalid Value")
                    })?;
                    view.current = Some(Value {
                        typ: TypeIdentity::Pointer(std::sync::Arc::new(current.typ)),
                        data: Data::Pointer(std::sync::Arc::new(target)),
                    });
                    view.addressable = false;
                    view.settable = false;
                }
                ReflectValueSet | ReflectValueWrite | ReflectValueSetLen | ReflectValueSetCap => {
                    if !view.settable {
                        return Err(RuntimeError::new(
                            "reflect",
                            id,
                            "reflect: mutation of unsettable Value",
                        ));
                    }
                    let target = view.target.ok_or_else(|| {
                        RuntimeError::new("reflect", id, "reflect: missing target")
                    })?;
                    let mut current = view.current.ok_or_else(|| {
                        RuntimeError::new("reflect", id, "reflect: invalid Value")
                    })?;
                    if operation == ReflectValueSet || operation == ReflectValueWrite {
                        let source = if operation == ReflectValueWrite {
                            self.reflect_dynamic_value(&arguments[1])?
                                .cloned()
                                .ok_or_else(|| {
                                    RuntimeError::new(
                                        "reflect",
                                        id,
                                        "reflect: invalid scalar assignment",
                                    )
                                })?
                        } else {
                            self.reflected_value(&arguments[1])?
                                .current
                                .ok_or_else(|| {
                                    RuntimeError::new(
                                        "reflect",
                                        id,
                                        "reflect: Set from invalid Value",
                                    )
                                })?
                        };
                        if operation == ReflectValueWrite {
                            let property = arguments[2].index()?;
                            let valid = matches!(
                                (property, &current.data, &source.data),
                                (0, Data::Bool(_), Data::Bool(_))
                                    | (1, Data::Integer(_), Data::Integer(_))
                                    | (2, Data::Unsigned(_), Data::Unsigned(_))
                                    | (3, Data::Float(_), Data::Float(_))
                                    | (4, Data::Complex { .. }, Data::Complex { .. })
                                    | (5, Data::String(_), Data::String(_))
                            );
                            if !valid {
                                return Err(RuntimeError::new(
                                    "reflect",
                                    id,
                                    "reflect: scalar assignment kind mismatch",
                                ));
                            }
                        }
                        current = crate::operators::convert(
                            source.clone(),
                            current.typ.clone(),
                            &self.types,
                        )
                        .or_else(|_| self.coerce(source, &current.typ))?;
                    } else {
                        let count = usize::try_from(arguments[1].integer()?).map_err(|_| {
                            RuntimeError::new("reflect", id, "reflect: negative count")
                        })?;
                        if matches!(current.data, Data::Nil)
                            && (matches!(current.typ, TypeIdentity::Slice(_))
                                || self
                                    .types
                                    .node(&current.typ)?
                                    .is_some_and(|(_, node)| node.kind == wire::Slice))
                        {
                            return if count == 0 {
                                Ok(None)
                            } else {
                                Err(RuntimeError::new(
                                    "reflect",
                                    id,
                                    "reflect: slice bounds out of range",
                                ))
                            };
                        }
                        let Data::Slice(slice) = &mut current.data else {
                            return Err(RuntimeError::new(
                                "reflect",
                                id,
                                "reflect: mutation of non-slice Value",
                            ));
                        };
                        if count > slice.capacity
                            || operation == ReflectValueSetCap && count < slice.length
                        {
                            return Err(RuntimeError::new(
                                "reflect",
                                id,
                                "reflect: slice bounds out of range",
                            ));
                        }
                        if operation == ReflectValueSetLen {
                            Arc::make_mut(slice).length = count;
                        } else {
                            Arc::make_mut(slice).capacity = count;
                        }
                        Arc::make_mut(slice).identity = Arc::default();
                    }
                    self.write_address(&target, current)?;
                    return Ok(None);
                }
                _ => {
                    return Err(RuntimeError::new(
                        "unsupported_intrinsic",
                        id,
                        "unrecognized reflection operation",
                    ));
                }
            }
            Ok(Some(self.reflect_snapshot(view)?))
        })();
        let mut results = Vec::new();
        match outcome {
            Ok(value) => {
                results.extend(value);
                results.push(Value::string(""));
                results.push(Value::boolean(true));
            }
            Err(error) => {
                if !matches!(
                    error.code,
                    "reflect" | "type_error" | "invalid_operation" | "panic"
                ) {
                    return Err(error);
                }
                if !mutation {
                    results.push(if let Some(typ) = &read_type {
                        self.zero(typ)?
                    } else if operation == ReflectValueCopy {
                        Value::int(0)
                    } else if type_result {
                        self.reflect_type(&TypeIdentity::Void)?
                    } else {
                        self.reflect_struct("Value", [])?
                    });
                }
                results.push(Value::string(error.message));
                results.push(Value::boolean(false));
            }
        }
        Ok(results)
    }
}

impl ReflectedValue {
    pub(super) fn owned(value: Value) -> Self {
        Self {
            current: Some(value),
            target: None,
            addressable: false,
            settable: false,
            interfaceable: true,
            embedded_read_only: false,
            normalize_any_map: false,
        }
    }

    pub(super) fn direct(value: Value) -> Self {
        Self {
            normalize_any_map: true,
            ..Self::owned(value)
        }
    }
}
