use super::os_binding::*;
use crate::rpc::*;
use std::{collections::BTreeMap, sync::Arc};

pub struct Environment {
    values: BTreeMap<Vec<u8>, Vec<u8>>,
}
impl Environment {
    pub fn snapshot(entries: impl IntoIterator<Item = Vec<u8>>) -> Self {
        Self {
            values: entries
                .into_iter()
                .filter_map(|entry| {
                    let bytes = entry.as_slice();
                    let i = bytes.iter().position(|&b| b == b'=')?;
                    Some((bytes[..i].to_vec(), bytes[i + 1..].to_vec()))
                })
                .collect(),
        }
    }
    pub fn provider(self) -> Result<Arc<dyn Provider>> {
        os_environment_provider(Arc::new(self))
    }
}
impl OsEnvironmentHandler for Environment {
    fn environ(&self, context: CallContext) -> BoxFuture<'_, Result<(Option<Vec<Vec<u8>>>,)>> {
        Box::pin(async move {
            context.check()?;
            let mut entries: Vec<_> = self
                .values
                .iter()
                .map(|(key, value)| [key.as_slice(), b"=", value.as_slice()].concat())
                .collect();
            entries.sort_unstable();
            Ok((Some(entries),))
        })
    }

    fn lookup(&self, context: CallContext, key: Vec<u8>) -> BoxFuture<'_, Result<(Vec<u8>, bool)>> {
        Box::pin(async move {
            context.check()?;
            Ok(self
                .values
                .get(&key)
                .map(|value| (value.clone(), true))
                .unwrap_or_default())
        })
    }
}
