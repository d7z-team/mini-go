//! Trusted, statically linked instructions. An image only requests a contract.
use crate::{
    contract_generated as w, error::RuntimeError, loader::DecodedImage, types::TypeIdentity,
};
use sha2::{Digest, Sha256};
use std::collections::{BTreeMap, HashMap, HashSet};
use std::fmt::Write;
use std::sync::Arc;

#[derive(Clone, Copy, Debug)]
pub struct InstructionSpec {
    pub key: &'static str,
    pub fingerprint: &'static str,
}
pub type Handler = fn(&mut crate::OpFrame<'_>);
#[derive(Clone, Copy, Debug)]
pub struct InstructionBinding {
    pub spec: InstructionSpec,
    pub execute: Handler,
}
#[derive(Clone, Default)]
pub struct InstructionSet(Arc<HashMap<&'static str, InstructionBinding>>);

pub(crate) fn invalid(key: &str) -> RuntimeError {
    RuntimeError::new(
        "invalid_instruction",
        key,
        "invalid instruction contract or operands",
    )
}
fn owner(key: &str) -> Option<&str> {
    let (module, rest) = key.split_once('#')?;
    let (name, v) = rest.split_once('@')?;
    let version = v.parse::<u32>().ok()?;
    if key.len() > 1024
        || module.is_empty()
        || module.contains(['@', '#'])
        || module.chars().any(|c| c.is_control() || c.is_whitespace())
        || name.is_empty()
        || w::reserved_instruction_name(name)
        || !name
            .chars()
            .enumerate()
            .all(|(i, c)| c == '_' || c.is_alphabetic() || i > 0 && c.is_numeric())
        || version == 0
        || version.to_string() != v
    {
        return None;
    }
    Some(module)
}
impl InstructionSet {
    pub fn new(
        bindings: impl IntoIterator<Item = InstructionBinding>,
    ) -> Result<Self, RuntimeError> {
        let mut map = HashMap::new();
        for b in bindings {
            let s = b.spec;
            if owner(s.key).is_none()
                || s.fingerprint.len() != 64
                || !s
                    .fingerprint
                    .bytes()
                    .all(|c| c.is_ascii_hexdigit() && !c.is_ascii_uppercase())
                || map.insert(s.key, b).is_some()
            {
                return Err(invalid(s.key));
            }
        }
        Ok(Self(Arc::new(map)))
    }
    pub(crate) fn check(&self, plans: &[Plan]) -> Result<(), RuntimeError> {
        for p in plans {
            if let Some(b) = self.0.get(p.contract.key.as_str())
                && b.spec.fingerprint != p.contract.fingerprint
            {
                return Err(invalid(&p.contract.key));
            }
        }
        Ok(())
    }
    pub(crate) fn get(&self, key: &str) -> Option<Handler> {
        self.0.get(key).map(|b| b.execute)
    }
}
#[derive(Debug)]
pub(crate) struct Plan {
    pub contract: w::InstructionContract,
    pub outputs: Vec<TypeIdentity>,
    pub primitives: Vec<u8>,
}
pub(crate) fn known(a: &w::Artifact, key: &str) -> bool {
    w::optional_operation(key).is_some()
        || a.instructions
            .binary_search_by(|c| c.key.as_str().cmp(key))
            .is_ok()
}
pub(crate) fn prepare(image: &DecodedImage) -> Result<Vec<Plan>, RuntimeError> {
    let mut plans = BTreeMap::new();
    for (module, a) in image.artifacts() {
        if a.instructions.len() > 1024 || a.instructions.windows(2).any(|p| p[0].key >= p[1].key) {
            return Err(invalid(module));
        }
        if a.instructions.is_empty() {
            continue;
        }
        let nodes: HashMap<_, _> = a
            .type_table
            .nodes
            .iter()
            .map(|n| (n.id.as_str(), n))
            .collect();
        let named: HashMap<_, _> = a
            .type_table
            .nodes
            .iter()
            .filter(|n| n.kind == w::Named)
            .map(|n| (&n.identity, n))
            .collect();
        for c in a.instructions.iter() {
            let key = &c.key;
            let m = owner(key).ok_or_else(|| invalid(key))?;
            let source = image.artifacts().get(m).ok_or_else(|| invalid(key))?;
            let index = source
                .instructions
                .binary_search_by(|s| s.key.cmp(key))
                .map_err(|_| invalid(key))?;
            if source.instructions[index].fingerprint != c.fingerprint {
                return Err(invalid(key));
            }
            let mut graph = Graph {
                nodes: &nodes,
                named: &named,
                seen: HashSet::new(),
                text: String::new(),
                work: 0,
                bytes: 0,
                refs: 0,
            };
            graph.check(c, m).ok_or_else(|| invalid(key))?;
            for t in c.inputs.iter().map(|i| &i.r#type).chain(c.outputs.iter()) {
                image.types().resolve(module, t)?;
            }
            if m == module {
                let outputs = c
                    .outputs
                    .iter()
                    .map(|t| image.types().resolve(module, t))
                    .collect::<Result<Vec<_>, _>>()?;
                let primitives = outputs
                    .iter()
                    .map(|t| {
                        Ok(match image.types().underlying(t)? {
                            TypeIdentity::Primitive(p) => p,
                            _ => 0,
                        })
                    })
                    .collect::<Result<Vec<_>, RuntimeError>>()?;
                plans.insert(
                    key,
                    Plan {
                        contract: c.clone(),
                        outputs,
                        primitives,
                    },
                );
                if plans.len() > 4096 {
                    return Err(invalid(module));
                }
            }
        }
    }
    Ok(plans.into_values().collect())
}

struct Graph<'a> {
    nodes: &'a HashMap<&'a str, &'a w::TypeNode>,
    named: &'a HashMap<&'a w::TypeKey, &'a w::TypeNode>,
    seen: HashSet<w::TypeKey>,
    text: String,
    work: usize,
    bytes: u64,
    refs: u64,
}
impl<'a> Graph<'a> {
    fn num(&mut self, n: impl std::fmt::Display) {
        write!(self.text, "{n};").unwrap()
    }
    fn text(&mut self, s: &str) {
        self.num(s.len());
        self.text.push_str(s)
    }
    fn node(&self, t: &w::TypeRef) -> Option<&'a w::TypeNode> {
        if t.kind == w::Named && t.node.is_empty() {
            return self.named.get(&t.named).copied();
        }
        let n = *self.nodes.get(t.node.as_str())?;
        (n.kind == t.kind
            && (t.kind != w::Named || t.named.module_path.is_empty() || t.named == n.identity))
            .then_some(n)
    }
    fn underlying<'b>(&self, mut t: &'b w::TypeRef) -> Option<&'b w::TypeRef>
    where
        'a: 'b,
    {
        for _ in 0..=64 {
            if t.kind != w::Named {
                return Some(t);
            }
            let n = self.node(t)?;
            t = if n.alias {
                &n.alias_target
            } else {
                &n.underlying
            };
        }
        None
    }
    fn signature(&mut self, s: &w::FunctionSignature, d: usize) -> Option<()> {
        self.num(s.variadic as u8);
        self.num(s.params.len());
        self.num(s.results.len());
        for t in s.params.iter().map(|p| &p.r#type).chain(s.results.iter()) {
            self.encode(t, d + 1)?;
        }
        Some(())
    }
    fn encode(&mut self, t: &w::TypeRef, d: usize) -> Option<()> {
        self.work += 1;
        if d > 64 || self.work > 8192 || self.text.len() > 262144 {
            return None;
        }
        if t.kind == w::Named && self.node(t)?.alias {
            return self.encode(&self.node(t)?.alias_target, d + 1);
        }
        self.num(t.kind);
        match t.kind {
            w::Any => return Some(()),
            w::Primitive if t.primitive > 0 && t.primitive <= w::PrimitiveFunction => {
                self.num(t.primitive);
                return Some(());
            }
            _ => {}
        }
        let n = self.node(t)?;
        match n.kind {
            w::Named => {
                self.text(&n.identity.module_path);
                self.text(&n.identity.decl_id);
                if !self.seen.insert(n.identity.clone()) {
                    return Some(());
                }
                self.num(n.type_args.len());
                for arg in n.type_args.iter() {
                    self.encode(arg, d + 1)?
                }
                self.encode(&n.underlying, d + 1)?;
            }
            w::Struct => {
                self.num(n.fields.len());
                for f in n.fields.iter() {
                    self.text(&f.name);
                    self.text(&f.package_path);
                    self.num(f.tag.len() * 2);
                    for byte in &f.tag {
                        write!(self.text, "{byte:02x}").unwrap()
                    }
                    self.num(f.embedded as u8);
                    self.encode(&f.r#type, d + 1)?
                }
                return Some(());
            }
            w::Interface if !n.type_set => {}
            w::Function => return self.signature(n.signature.as_ref()?, d),
            w::Map => {
                self.encode(&n.key, d + 1)?;
                return self.encode(&n.elem, d + 1);
            }
            w::Array if (0..=1048576).contains(&n.length) => {
                self.num(n.length);
                return self.encode(&n.elem, d + 1);
            }
            w::Waitable => {
                self.num(n.direction);
                return self.encode(&n.elem, d + 1);
            }
            w::Slice | w::Pointer => return self.encode(&n.elem, d + 1),
            _ => return None,
        }
        let mut methods = n.methods.iter().collect::<Vec<_>>();
        methods.sort_by_key(|m| &m.name);
        self.num(methods.len());
        for m in methods {
            self.text(&m.name);
            self.num((m.receiver.kind == w::Pointer) as u8);
            self.signature(&m.signature, d)?
        }
        Some(())
    }
    fn account(&mut self, t: &w::TypeRef, count: u64, d: usize) -> Option<()> {
        self.work += 1;
        if self.work > 16384 || count > 65536 || d > 64 {
            return None;
        }
        let t = self.underlying(t)?;
        match t.kind {
            w::Array => {
                let n = self.node(t)?;
                if n.length > 65536 {
                    return None;
                }
                self.account(&n.elem, count * n.length as u64, d + 1)?
            }
            w::Struct => {
                for f in self.node(t)?.fields.iter() {
                    self.account(&f.r#type, count, d + 1)?
                }
            }
            w::Primitive => {
                self.bytes += w::STORAGE_PRIMITIVE_BYTES[t.primitive as usize] * count;
                if t.primitive == w::PrimitiveString || t.primitive >= w::PrimitiveError {
                    self.refs += count
                }
            }
            _ => {
                self.bytes += 32 * count;
                self.refs += count
            }
        }
        (self.refs <= 16384 && self.bytes <= 1048576).then_some(())
    }
    fn check(&mut self, c: &w::InstructionContract, module: &str) -> Option<()> {
        if c.cost == 0 || c.cost > 1048576 || c.inputs.len() + c.outputs.len() > 64 {
            return None;
        }
        self.text(&c.key);
        self.num(c.cost);
        self.num(c.snapshot as u8);
        self.num(c.inputs.len());
        self.num(c.outputs.len());
        let mut writes = 0;
        let mut elements = 0;
        for i in c.inputs.iter() {
            self.encode(&i.r#type, 0)?;
            self.num(i.limit);
            self.num(i.immediate as u8);
            self.num(i.write as u8);
            self.num(i.fields.len());
            let t = self.underlying(&i.r#type)?;
            let string = t.kind == w::Primitive && t.primitive == w::PrimitiveString;
            if (t.kind == w::Slice || string) != (i.limit > 0)
                || i.limit > 65536
                || i.immediate
                    && (t.kind != w::Primitive || string || t.primitive >= w::PrimitiveError)
                || i.fields.len() > 64
                || i.write && !i.fields.is_empty()
            {
                return None;
            }
            if i.write || i.fields.iter().any(|f| f.write) {
                writes += 1;
                if !matches!(t.kind, w::Slice | w::Pointer) {
                    return None;
                }
            }
            let byte = w::TypeRef {
                kind: w::Primitive,
                primitive: w::PrimitiveUint8,
                ..Default::default()
            };
            let (item, count) = match t.kind {
                w::Slice => (&self.node(t)?.elem, u64::from(i.limit)),
                w::Array => (&self.node(t)?.elem, self.node(t)?.length as u64),
                w::Pointer => (&self.node(t)?.elem, 1),
                _ if string => (&byte, u64::from(i.limit)),
                _ => (t, 1),
            };
            elements += count;
            if elements > 65536 {
                return None;
            }
            if i.fields.is_empty() {
                self.account(item, count, 0)?
            }
            let mut previous: Option<&[u32]> = None;
            for f in i.fields.iter() {
                if f.path.is_empty()
                    || f.path.len() > 16
                    || previous.is_some_and(|p| p >= &f.path[..] || f.path.starts_with(p))
                {
                    return None;
                }
                previous = Some(&f.path);
                self.num(f.write as u8);
                self.num(f.path.len());
                let mut field = item;
                for &index in f.path.iter() {
                    self.num(index);
                    let node = self.node(self.underlying(field)?)?;
                    if node.kind != w::Struct {
                        return None;
                    }
                    let selected = node.fields.get(index as usize)?;
                    if selected.name == "_"
                        || !selected.package_path.is_empty()
                            && selected.package_path != module
                            && !selected.name.starts_with(char::is_uppercase)
                    {
                        return None;
                    }
                    field = &selected.r#type;
                }
                self.account(field, count, 0)?;
            }
        }
        for output in c.outputs.iter() {
            self.encode(output, 0)?;
            self.account(output, 1, 0)?
        }
        if self.text.len() > 262144 || c.snapshot && (writes != 1 || c.inputs.len() < 2) {
            return None;
        }
        (format!("{:x}", Sha256::digest(self.text.as_bytes())) == c.fingerprint).then_some(())
    }
}
