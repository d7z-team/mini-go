//! Deterministic writable filesystem with Go slash-relative path semantics.
use super::filesystem::*;
use std::{
    collections::BTreeMap,
    ops::Bound::{Excluded, Unbounded},
    sync::{Arc, Mutex},
};

const DIRECTORY: u32 = 1 << 31;
type NodeId = u64;

#[derive(Default)]
struct Node {
    children: BTreeMap<Vec<u8>, NodeId>,
    data: Vec<u8>,
    mode: u32,
    modified: (i64, i64),
    opens: usize,
    detached: bool,
}
impl Node {
    fn metadata(&self, name: &[u8]) -> Metadata {
        Metadata {
            name: name
                .rsplit(|&b| b == b'/')
                .find(|c| !c.is_empty())
                .unwrap_or(name)
                .into(),
            size: self.data.len() as i64,
            mode: self.mode,
            modified_seconds: self.modified.0,
            modified_nanoseconds: self.modified.1,
            directory: self.mode & DIRECTORY != 0,
            info_fault: None,
        }
    }
}

struct State {
    nodes: BTreeMap<NodeId, Node>,
    next: NodeId,
    bytes: usize,
    max_entries: usize,
}
struct Entry<'a> {
    parent: NodeId,
    key: &'a [u8],
    id: Option<NodeId>,
}
impl Entry<'_> {
    fn existing(&self) -> FsResult<NodeId> {
        self.id.ok_or_else(|| fault("not_exist"))
    }
}

impl State {
    fn create(&mut self, parent: NodeId, key: &[u8], mode: u32) -> FsResult<NodeId> {
        if self.nodes.len() >= self.max_entries {
            return Err(fault("io"));
        }
        let id = self.next;
        self.next = id.checked_add(1).ok_or_else(|| fault("io"))?;
        self.nodes.insert(
            id,
            Node {
                mode,
                ..Default::default()
            },
        );
        self.nodes
            .get_mut(&parent)
            .unwrap()
            .children
            .insert(key.to_vec(), id);
        Ok(id)
    }

    // Resolve segments before "..". A missing leaf is available for creation.
    fn walk<'a>(
        &mut self,
        name: &'a [u8],
        mkdir: Option<u32>,
        exclude: Option<NodeId>,
    ) -> FsResult<Entry<'a>> {
        if name.is_empty() {
            return Err(fault("not_exist"));
        }
        if name.starts_with(b"/") || name.contains(&0) {
            return Err(fault("invalid"));
        }
        let mut stack = vec![Entry {
            parent: 0,
            key: b".",
            id: Some(0),
        }];
        let mut start = 0;
        for segment in name.split_inclusive(|&b| b == b'/') {
            let offset = start;
            start += segment.len();
            let part = segment.strip_suffix(b"/").unwrap_or(segment);
            if part.is_empty() {
                continue;
            }
            let parent = stack.last().unwrap().existing()?;
            match part {
                b"." => continue,
                b".." => {
                    if stack.len() == 1 {
                        return Err(fault("permission"));
                    }
                    stack.pop();
                }
                key => {
                    let mut id = self.nodes[&parent].children.get(key).copied();
                    if id.is_none()
                        && let Some(mode) = mkdir
                    {
                        id = Some(self.create(parent, key, DIRECTORY | (mode & 0o777))?)
                    }
                    if let Some(id) = id
                        && (mkdir.is_some() || segment.ends_with(b"/"))
                        && self.nodes[&id].mode & DIRECTORY == 0
                    {
                        let mut error = fault("io");
                        error.message = b"not a directory".to_vec();
                        if mkdir.is_some() {
                            error.op = "mkdir".into();
                            error.path = name[..offset + key.len()].to_vec()
                        }
                        return Err(error);
                    }
                    stack.push(Entry { parent, key, id })
                }
            }
        }
        let leaf = stack.pop().unwrap();
        if exclude.is_some() && stack.iter().any(|entry| entry.id == exclude) {
            return Err(fault("invalid"));
        }
        Ok(leaf)
    }
    fn entries(&self, id: NodeId, after: &[u8], limit: usize) -> FsResult<Vec<Metadata>> {
        let node = &self.nodes[&id];
        if node.mode & DIRECTORY == 0 {
            return Err(fault("io"));
        }
        Ok(node
            .children
            .range::<[u8], _>((Excluded(after), Unbounded))
            .take(limit)
            .map(|(key, id)| self.nodes[id].metadata(key))
            .collect())
    }
    // Detached files stay charged until their last handle closes.
    fn detach(&mut self, id: NodeId) {
        let mut pending = vec![id];
        while let Some(id) = pending.pop() {
            let node = self.nodes.get_mut(&id).unwrap();
            pending.extend(std::mem::take(&mut node.children).into_values());
            node.detached = true;
            if node.opens == 0 {
                self.bytes -= self.nodes.remove(&id).unwrap().data.len()
            }
        }
    }
}

pub struct MemoryFilesystem {
    state: Arc<Mutex<State>>,
    max_bytes: usize,
}
impl MemoryFilesystem {
    pub fn new(files: BTreeMap<Vec<u8>, Vec<u8>>) -> FsResult<Arc<Self>> {
        Self::with_limits(files, 64 << 20, 4096)
    }
    pub fn with_limits(
        files: BTreeMap<Vec<u8>, Vec<u8>>,
        max_bytes: usize,
        max_entries: usize,
    ) -> FsResult<Arc<Self>> {
        if max_entries == 0 {
            return Err(fault("io"));
        }
        let mut state = State {
            nodes: BTreeMap::from([(
                0,
                Node {
                    mode: DIRECTORY | 0o777,
                    ..Default::default()
                },
            )]),
            next: 1,
            bytes: 0,
            max_entries,
        };
        for (name, data) in files {
            if let Some(i) = name.iter().rposition(|&b| b == b'/') {
                state.walk(&name[..=i], Some(0o777), None)?;
            }
            let entry = state.walk(&name, None, None)?;
            if entry.id.is_some() || name.ends_with(b"/") {
                return Err(fault("exist"));
            }
            state.bytes = state
                .bytes
                .checked_add(data.len())
                .filter(|n| *n <= max_bytes)
                .ok_or_else(|| fault("io"))?;
            let id = state.create(entry.parent, entry.key, 0o666)?;
            state.nodes.get_mut(&id).unwrap().data = data;
        }
        Ok(Arc::new(Self {
            state: Arc::new(Mutex::new(state)),
            max_bytes,
        }))
    }

    fn unlink(&self, name: &[u8], all: bool) -> FsResult<()> {
        if all && name.is_empty() {
            return Ok(());
        }
        if !removable(name) {
            return Err(fault("invalid"));
        }
        let mut state = self.state.lock().unwrap();
        let entry = match state.walk(name, None, None) {
            Err(e) if all && e.code == "not_exist" => return Ok(()),
            other => other?,
        };
        if all && entry.id.is_none() {
            return Ok(());
        }
        let id = entry.existing()?;
        if id == 0 || !all && !state.nodes[&id].children.is_empty() {
            return Err(fault("invalid"));
        }
        state
            .nodes
            .get_mut(&entry.parent)
            .unwrap()
            .children
            .remove(entry.key);
        state.detach(id);
        Ok(())
    }
}
impl Filesystem for MemoryFilesystem {
    fn open(&self, name: &[u8], flags: i64, mode: u32) -> FsResult<Arc<dyn File>> {
        let mut state = self.state.lock().unwrap();
        let entry = state.walk(name, None, None)?;
        let id = match entry.id {
            None if flags & 64 != 0 && !name.ends_with(b"/") => {
                state.create(entry.parent, entry.key, mode & 0o777)?
            }
            None => return Err(fault("not_exist")),
            Some(_) if flags & 64 != 0 && flags & 128 != 0 => return Err(fault("exist")),
            Some(id) => id,
        };
        let node = state.nodes.get_mut(&id).unwrap();
        if node.mode & DIRECTORY != 0 && flags & 3 != 0 {
            return Err(fault("permission"));
        }
        node.opens += 1;
        if flags & 512 != 0 && flags & 3 != 0 {
            let size = std::mem::take(&mut node.data).len();
            state.bytes -= size;
        }
        Ok(Arc::new(MemoryFile {
            filesystem: self.state.clone(),
            name: name.to_vec(),
            id,
            flags,
            max_bytes: self.max_bytes,
            cursor: Mutex::new(Cursor::default()),
        }))
    }
    fn stat(&self, name: &[u8], _: bool) -> FsResult<Metadata> {
        let mut state = self.state.lock().unwrap();
        let id = state.walk(name, None, None)?.existing()?;
        Ok(state.nodes[&id].metadata(name))
    }
    fn read_dir(&self, name: &[u8]) -> (Option<Vec<Metadata>>, Fault) {
        let mut state = self.state.lock().unwrap();
        match state
            .walk(name, None, None)
            .and_then(|entry| entry.existing())
        {
            Err(mut error) => {
                error.op = "open".into();
                (None, error)
            }
            Ok(id) => match state.entries(id, &[], usize::MAX) {
                Ok(values) => (Some(values), fault("")),
                Err(error) => (Some(Vec::new()), error),
            },
        }
    }
    fn mkdir(&self, name: &[u8], mode: u32) -> FsResult<()> {
        let mut state = self.state.lock().unwrap();
        let entry = state.walk(name, None, None)?;
        if entry.id.is_some() {
            return Err(fault("exist"));
        }
        state.create(entry.parent, entry.key, DIRECTORY | (mode & 0o777))?;
        Ok(())
    }
    fn mkdir_all(&self, name: &[u8], mode: u32) -> FsResult<()> {
        self.state.lock().unwrap().walk(name, Some(mode), None)?;
        Ok(())
    }
    fn remove(&self, name: &[u8]) -> FsResult<()> {
        self.unlink(name, false)
    }
    fn remove_all(&self, name: &[u8]) -> FsResult<()> {
        self.unlink(name, true)
    }
    fn rename(&self, old: &[u8], new: &[u8]) -> FsResult<()> {
        if !removable(old) || !removable(new) {
            return Err(fault("invalid"));
        }
        let mut state = self.state.lock().unwrap();
        let source = state.walk(old, None, None)?;
        let id = source.existing()?;
        let target = state.walk(new, None, Some(id))?;
        if target.id == Some(id) {
            return Ok(());
        }
        if target.id.is_none() && new.ends_with(b"/") {
            return Err(fault("invalid"));
        }
        if let Some(previous) = target.id {
            if (state.nodes[&id].mode | state.nodes[&previous].mode) & DIRECTORY != 0 {
                return Err(fault("exist"));
            }
            state.detach(previous);
        }
        state
            .nodes
            .get_mut(&source.parent)
            .unwrap()
            .children
            .remove(source.key);
        state
            .nodes
            .get_mut(&target.parent)
            .unwrap()
            .children
            .insert(target.key.to_vec(), id);
        Ok(())
    }
    fn read_link(&self, name: &[u8]) -> FsResult<Vec<u8>> {
        self.stat(name, false)?;
        Err(fault("invalid"))
    }
    fn chtimes(&self, name: &[u8], _: (i64, i64), mtime: (i64, i64)) -> FsResult<()> {
        let mut state = self.state.lock().unwrap();
        let id = state.walk(name, None, None)?.existing()?;
        if mtime != (-62135596800, 0) {
            state.nodes.get_mut(&id).unwrap().modified = mtime
        }
        Ok(())
    }
    fn working_directory(&self) -> FsResult<Vec<u8>> {
        Ok(b".".to_vec())
    }
    fn cache_directory(&self) -> FsResult<Vec<u8>> {
        Ok(b".cache".to_vec())
    }
}

#[derive(Default)]
struct Cursor {
    offset: i64,
    last_name: Vec<u8>,
    closed: bool,
}
struct MemoryFile {
    filesystem: Arc<Mutex<State>>,
    name: Vec<u8>,
    id: NodeId,
    flags: i64,
    max_bytes: usize,
    cursor: Mutex<Cursor>,
}
impl File for MemoryFile {
    fn read(&self, size: i64, offset: Option<i64>) -> (Option<Vec<u8>>, Fault) {
        let mut cursor = self.cursor.lock().unwrap();
        if cursor.closed {
            return (None, fault("closed"));
        }
        let position = offset.unwrap_or(cursor.offset);
        if !(0..=64 << 20).contains(&size) || position < 0 {
            return (None, fault("invalid"));
        }
        let state = self.filesystem.lock().unwrap();
        let Some(node) = state.nodes.get(&self.id) else {
            return (Some(Vec::new()), fault("not_exist"));
        };
        if node.mode & DIRECTORY != 0 || self.flags & 3 == 1 {
            return (Some(Vec::new()), fault("permission"));
        }
        let start = usize::try_from(position)
            .unwrap_or(usize::MAX)
            .min(node.data.len());
        let end = start.saturating_add(size as usize).min(node.data.len());
        let data = node.data[start..end].to_vec();
        let incomplete = data.len() < size as usize;
        if offset.is_none() {
            cursor.offset += data.len() as i64;
        }
        let code = if incomplete && (offset.is_some() || data.is_empty()) {
            "eof"
        } else {
            ""
        };
        (Some(data), fault(code))
    }
    fn write(&self, data: &[u8], offset: Option<i64>) -> (i64, Fault) {
        let mut cursor = self.cursor.lock().unwrap();
        if offset.is_some() && self.flags & 1024 != 0 {
            return (0, fault("io"));
        }
        if cursor.closed {
            return (0, fault("closed"));
        }
        let mut state = self.filesystem.lock().unwrap();
        let Some(node) = state.nodes.get(&self.id) else {
            return (0, fault("not_exist"));
        };
        if node.mode & DIRECTORY != 0 || self.flags & 3 == 0 {
            return (0, fault("permission"));
        }
        let position = offset.unwrap_or(if self.flags & 1024 != 0 {
            node.data.len() as i64
        } else {
            cursor.offset
        });
        let Ok(position) = usize::try_from(position) else {
            return (0, fault("invalid"));
        };
        let Some(end) = position
            .checked_add(data.len())
            .filter(|end| *end <= i64::MAX as usize)
        else {
            return (0, fault("invalid"));
        };
        if data.is_empty() {
            return (0, fault(""));
        }
        let extra = end.saturating_sub(node.data.len());
        if extra > self.max_bytes - state.bytes {
            return (0, fault("io"));
        }
        state.bytes += extra;
        let node = state.nodes.get_mut(&self.id).unwrap();
        if end > node.data.len() {
            node.data.resize(end, 0);
        }
        node.data[position..end].copy_from_slice(data);
        if offset.is_none() {
            cursor.offset = end as i64;
        }
        (data.len() as i64, fault(""))
    }
    fn seek(&self, offset: i64, whence: i64) -> FsResult<i64> {
        let mut cursor = self.cursor.lock().unwrap();
        if cursor.closed {
            return Err(fault("closed"));
        }
        let state = self.filesystem.lock().unwrap();
        let node = state.nodes.get(&self.id).ok_or_else(|| fault("invalid"))?;
        if node.mode & DIRECTORY != 0 {
            return Err(fault("invalid"));
        }
        let base = match whence {
            0 => 0,
            1 => cursor.offset,
            2 => node.data.len() as i64,
            _ => return Err(fault("invalid")),
        };
        let position = base
            .checked_add(offset)
            .filter(|value| *value >= 0)
            .ok_or_else(|| fault("invalid"))?;
        cursor.offset = position;
        Ok(position)
    }
    fn stat(&self) -> FsResult<Metadata> {
        let cursor = self.cursor.lock().unwrap();
        if cursor.closed {
            return Err(fault("closed"));
        }
        self.filesystem
            .lock()
            .unwrap()
            .nodes
            .get(&self.id)
            .map(|node| node.metadata(&self.name))
            .ok_or_else(|| fault("not_exist"))
    }
    fn read_dir(&self, count: i64) -> (Option<Vec<Metadata>>, Fault) {
        let mut cursor = self.cursor.lock().unwrap();
        if cursor.closed {
            return (None, fault("closed"));
        }
        let state = self.filesystem.lock().unwrap();
        let limit = if count > 0 {
            count as usize
        } else {
            usize::MAX
        };
        let Ok(values) = state.entries(self.id, &cursor.last_name, limit) else {
            return (None, fault("invalid"));
        };
        if let Some(last) = values.last() {
            cursor.last_name.clone_from(&last.name);
        } else if count > 0 {
            return (Some(values), fault("eof"));
        }
        (Some(values), fault(""))
    }
    fn close(&self) -> FsResult<()> {
        let mut cursor = self.cursor.lock().unwrap();
        if cursor.closed {
            return Err(fault("closed"));
        }
        cursor.closed = true;
        cursor.last_name = Vec::new();
        let mut state = self.filesystem.lock().unwrap();
        let node = state.nodes.get_mut(&self.id).unwrap();
        node.opens -= 1;
        if node.opens == 0 && node.detached {
            state.detach(self.id);
        }
        Ok(())
    }
}
impl Drop for MemoryFile {
    fn drop(&mut self) {
        let _ = self.close();
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    #[test]
    fn detached_nodes_retain_quota_until_last_close() {
        let fs = MemoryFilesystem::with_limits(
            BTreeMap::from([(b"d/x\xff".to_vec(), b"old".to_vec())]),
            6,
            4,
        )
        .unwrap();
        let dir = fs.open(b"d", 0, 0).unwrap();
        let old = fs.open(b"d/x\xff", 2, 0).unwrap();
        let second = fs.open(b"d/x\xff", 2, 0).unwrap();
        for name in [b".".as_slice(), b"./", b"d/.//", b"d/.."] {
            assert!(fs.remove_all(name).is_err());
        }
        fs.remove_all(b"").unwrap();
        assert!(fs.mkdir_all(b"d/x\xff/../bad", 0).is_err());
        fs.rename(b"d", b"moved").unwrap();
        assert_eq!(dir.read_dir(1).0.unwrap()[0].name, b"x\xff");
        assert_eq!(dir.read_dir(1).1.code, "eof");
        fs.remove_all(b"moved").unwrap();
        let replacement = fs.open(b"new", 66, 0o600).unwrap();
        assert_eq!(replacement.write(b"new", None).0, 3);
        assert_eq!(old.write(b"X", Some(0)).0, 1);
        assert_eq!(second.read(3, None).0.unwrap(), b"Xld");
        assert_eq!(replacement.read(3, Some(0)).0.unwrap(), b"new");
        old.close().unwrap();
        assert!(old.close().is_err());
        drop(old);
        assert_eq!(replacement.write(b"!", None).1.code, "io");
        assert!(fs.open(b"more", 66, 0).is_err());
        drop(second);
        assert_eq!(replacement.write(b"!", None).0, 1);
        let extra = fs.open(b"more", 66, 0).unwrap();
        fs.rename(b"new", b"more").unwrap();
        assert_eq!(extra.read(1, None).1.code, "eof");
        assert_eq!(fs.stat(b"more", true).unwrap().size, 4);
    }
}
