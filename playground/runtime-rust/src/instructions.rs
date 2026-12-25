//! Trusted, statically linked instructions. An image only requests a contract.
use crate::{
    contract_generated as w, error::RuntimeError, loader::DecodedImage, types::TypeIdentity,
};
use sha2::{Digest, Sha256};
use std::collections::{BTreeMap, HashMap, HashSet};
use std::fmt::Write;
use std::sync::{Arc, LazyLock};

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
    if module.is_empty()
        || module.contains(['@', '#'])
        || module.chars().any(|c| c.is_control() || c.is_whitespace())
        || name.is_empty()
        || w::reserved_instruction_name(name)
        || !name
            .chars()
            .enumerate()
            .all(|(i, c)| c == '_' || c.is_alphabetic() || i > 0 && c.is_numeric())
        || v != "1"
        || name == "_"
    {
        return None;
    }
    Some(module)
}
pub(crate) fn validate_policy(keys: Option<&[String]>) -> Result<(), RuntimeError> {
    for key in keys.unwrap_or_default() {
        owner(key).ok_or_else(|| invalid(key))?;
    }
    Ok(())
}

static STANDARD: LazyLock<InstructionSet> = LazyLock::new(|| {
    InstructionSet::new(crate::standard::BINDINGS).expect("valid standard instruction bindings")
});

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

    pub(crate) fn has_custom_bindings(&self) -> bool {
        !self.0.is_empty()
    }

    fn binding(&self, key: &str) -> Option<&InstructionBinding> {
        self.0.get(key).or_else(|| STANDARD.0.get(key))
    }

    pub(crate) fn check(&self, plans: &[Plan]) -> Result<(), RuntimeError> {
        for key in STANDARD.0.keys() {
            if self.0.contains_key(key) {
                return Err(invalid(key));
            }
        }
        for p in plans {
            if let Some(b) = self.binding(&p.contract.key)
                && b.spec.fingerprint != p.contract.fingerprint
            {
                return Err(invalid(&p.contract.key));
            }
        }
        Ok(())
    }

    pub(crate) fn handler(&self, key: &str) -> Option<Handler> {
        self.binding(key).map(|b| b.execute)
    }
}
#[derive(Debug)]
pub(crate) struct Plan {
    pub contract: w::InstructionContract,
    pub outputs: Vec<TypeIdentity>,
    pub primitives: Vec<u8>,
}
pub(crate) fn prepare(image: &DecodedImage) -> Result<Vec<Plan>, RuntimeError> {
    let mut plans = BTreeMap::new();
    for (module, a) in image.artifacts() {
        if a.instructions.windows(2).any(|p| p[0].key >= p[1].key) {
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
            };
            graph.check(c).ok_or_else(|| invalid(key))?;
            for t in c.inputs.iter().chain(c.outputs.iter()) {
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
        if d > self.nodes.len() || self.work > 100_000 || self.text.len() > 64 << 20 {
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
            w::Array if n.length >= 0 => {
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
    fn check(&mut self, c: &w::InstructionContract) -> Option<()> {
        self.text(&c.key);
        self.num(c.inputs.len());
        self.num(c.outputs.len());
        for t in c.inputs.iter().chain(c.outputs.iter()) {
            self.encode(t, 0)?;
        }
        (format!("{:x}", Sha256::digest(self.text.as_bytes())) == c.fingerprint).then_some(())
    }
}

#[test]
fn standard_instruction_keys_are_unique_across_bindings() {
    let binding = crate::standard::BINDINGS[0];
    let set = InstructionSet::new([binding]).unwrap();
    let err = set.check(&[]).unwrap_err();
    assert_eq!(err.code, "invalid_instruction");
    assert_eq!(err.path, binding.spec.key);
}
