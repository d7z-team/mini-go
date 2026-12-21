use super::{BlockingPool, os_binding::*};
use crate::rpc::*;
use std::sync::Arc;

pub type Fault = OsOperationFault;
pub type Metadata = OsFileMetadata;
pub type FsResult<T> = std::result::Result<T, Fault>;
pub fn fault(code: &str) -> Fault {
    Fault {
        code: code.into(),
        message: code.into(),
        op: String::new(),
        path: Vec::new(),
    }
}
pub fn empty_metadata() -> Metadata {
    Metadata {
        name: Vec::new(),
        size: 0,
        mode: 0,
        modified_seconds: 0,
        modified_nanoseconds: 0,
        directory: false,
        info_fault: None,
    }
}

pub(super) fn removable(name: &[u8]) -> bool {
    !name.starts_with(b"/")
        && !name.contains(&0)
        && !matches!(
            name.rsplit(|&b| b == b'/').find(|c| !c.is_empty()),
            None | Some(b"." | b"..")
        )
}
pub trait File: Send + Sync {
    fn read(&self, size: i64, offset: Option<i64>) -> (Option<Vec<u8>>, Fault);
    fn write(&self, data: &[u8], offset: Option<i64>) -> (i64, Fault);
    fn seek(&self, offset: i64, whence: i64) -> FsResult<i64>;
    fn stat(&self) -> FsResult<Metadata>;
    fn read_dir(&self, count: i64) -> (Option<Vec<Metadata>>, Fault);
    fn close(&self) -> FsResult<()>;
}
pub trait Filesystem: Send + Sync {
    fn open(&self, name: &[u8], flags: i64, mode: u32) -> FsResult<Arc<dyn File>>;
    fn stat(&self, name: &[u8], follow: bool) -> FsResult<Metadata>;
    fn read_dir(&self, name: &[u8]) -> (Option<Vec<Metadata>>, Fault);
    fn mkdir_all(&self, name: &[u8], mode: u32) -> FsResult<()>;
    fn remove_all(&self, name: &[u8]) -> FsResult<()>;
    fn mkdir(&self, name: &[u8], mode: u32) -> FsResult<()>;
    fn remove(&self, name: &[u8]) -> FsResult<()>;
    fn rename(&self, old: &[u8], new: &[u8]) -> FsResult<()>;
    fn read_link(&self, name: &[u8]) -> FsResult<Vec<u8>>;
    fn chtimes(&self, name: &[u8], atime: (i64, i64), mtime: (i64, i64)) -> FsResult<()>;
    fn working_directory(&self) -> FsResult<Vec<u8>>;
    fn cache_directory(&self) -> FsResult<Vec<u8>>;
}
pub struct FilesystemProvider {
    pub backend: Arc<dyn Filesystem>,
    pub pool: Arc<BlockingPool>,
}
impl FilesystemProvider {
    pub fn provider(self) -> Result<Arc<dyn Provider>> {
        os_filesystem_provider(Arc::new(self))
    }
}
impl OsFilesystemHandler for FilesystemProvider {
    fn open(
        &self,
        context: CallContext,
        name: Vec<u8>,
        flags: i64,
        mode: u32,
    ) -> BoxFuture<'_, Result<(Option<Arc<dyn OsFileHandleHandler>>, Fault)>> {
        Box::pin(async move {
            context.check()?;
            let backend = self.backend.clone();
            let pool = self.pool.clone();
            self.pool.run(move || match backend.open(&name, flags, mode) {
                Ok(file) => (Some(Arc::new(FileBinding::new(file, pool)) as Arc<dyn OsFileHandleHandler>), fault("")),
                Err(error) => (None, error),
            }).await
        })
    }
    fn stat(
        &self,
        context: CallContext,
        name: Vec<u8>,
        follow: bool,
    ) -> BoxFuture<'_, Result<(Metadata, Fault)>> {
        Box::pin(async move {
            context.check()?;
            let backend = self.backend.clone();
            self.pool
                .run(move || match backend.stat(&name, follow) {
                    Ok(value) => (value, fault("")),
                    Err(error) => (empty_metadata(), error),
                })
                .await
        })
    }
    fn read_dir(
        &self,
        context: CallContext,
        name: Vec<u8>,
    ) -> BoxFuture<'_, Result<(Option<Vec<Metadata>>, Fault)>> {
        Box::pin(async move {
            context.check()?;
            let backend = self.backend.clone();
            self.pool
                .run(move || {
                    let (mut entries, err) = backend.read_dir(&name);
                    if let Some(items) = &mut entries {
                        items.sort_by(|a, b| a.name.cmp(&b.name))
                    }
                    (entries, err)
                })
                .await
        })
    }
    fn mkdir(
        &self,
        context: CallContext,
        name: Vec<u8>,
        mode: u32,
    ) -> BoxFuture<'_, Result<(Fault,)>> {
        Box::pin(async move {
            context.check()?;
            let backend = self.backend.clone();
            self.pool
                .run(move || {
                    (backend
                        .mkdir(&name, mode)
                        .err()
                        .unwrap_or_else(|| fault("")),)
                })
                .await
        })
    }
    fn mkdir_all(
        &self,
        context: CallContext,
        name: Vec<u8>,
        mode: u32,
    ) -> BoxFuture<'_, Result<(Fault,)>> {
        Box::pin(async move {
            context.check()?;
            let backend = self.backend.clone();
            self.pool
                .run(move || {
                    context.check()?;
                    Ok((backend
                        .mkdir_all(&name, mode)
                        .err()
                        .unwrap_or_else(|| fault("")),))
                })
                .await?
        })
    }
    fn remove_all(&self, context: CallContext, name: Vec<u8>) -> BoxFuture<'_, Result<(Fault,)>> {
        Box::pin(async move {
            context.check()?;
            if name.is_empty() {
                return Ok((fault(""),));
            }
            if !removable(&name) {
                return Ok((fault("invalid"),));
            }
            let backend = self.backend.clone();
            self.pool
                .run(move || {
                    context.check()?;
                    Ok((backend.remove_all(&name).err().unwrap_or_else(|| fault("")),))
                })
                .await?
        })
    }
    fn remove(&self, context: CallContext, name: Vec<u8>) -> BoxFuture<'_, Result<(Fault,)>> {
        Box::pin(async move {
            context.check()?;
            let backend = self.backend.clone();
            self.pool
                .run(move || (backend.remove(&name).err().unwrap_or_else(|| fault("")),))
                .await
        })
    }
    fn rename(
        &self,
        context: CallContext,
        old: Vec<u8>,
        new: Vec<u8>,
    ) -> BoxFuture<'_, Result<(Fault,)>> {
        Box::pin(async move {
            context.check()?;
            let backend = self.backend.clone();
            self.pool
                .run(move || {
                    (backend
                        .rename(&old, &new)
                        .err()
                        .unwrap_or_else(|| fault("")),)
                })
                .await
        })
    }
    fn readlink(
        &self,
        context: CallContext,
        name: Vec<u8>,
    ) -> BoxFuture<'_, Result<(Vec<u8>, Fault)>> {
        Box::pin(async move {
            context.check()?;
            let backend = self.backend.clone();
            self.pool
                .run(move || match backend.read_link(&name) {
                    Ok(value) => (value, fault("")),
                    Err(error) => (Vec::new(), error),
                })
                .await
        })
    }
    fn chtimes(
        &self,
        context: CallContext,
        name: Vec<u8>,
        a: i64,
        an: i64,
        m: i64,
        mn: i64,
    ) -> BoxFuture<'_, Result<(Fault,)>> {
        Box::pin(async move {
            context.check()?;
            let backend = self.backend.clone();
            self.pool
                .run(move || {
                    (backend
                        .chtimes(&name, (a, an), (m, mn))
                        .err()
                        .unwrap_or_else(|| fault("")),)
                })
                .await
        })
    }
    fn getwd(&self, context: CallContext) -> BoxFuture<'_, Result<(Vec<u8>, Fault)>> {
        Box::pin(async move {
            context.check()?;
            let backend = self.backend.clone();
            self.pool
                .run(move || match backend.working_directory() {
                    Ok(value) => (value, fault("")),
                    Err(error) => (Vec::new(), error),
                })
                .await
        })
    }
    fn user_cache_dir(&self, context: CallContext) -> BoxFuture<'_, Result<(Vec<u8>, Fault)>> {
        Box::pin(async move {
            context.check()?;
            let backend = self.backend.clone();
            self.pool
                .run(move || match backend.cache_directory() {
                    Ok(value) => (value, fault("")),
                    Err(error) => (Vec::new(), error),
                })
                .await
        })
    }
}
fn budget_fault(w: &mut ValueEncoder) -> Result<()> {
    Fault {
        code: "unsupported".into(),
        message: vec![0; 64],
        op: "readdirent".into(),
        path: vec![0; 128],
    }
    .write(w)
}
fn stream_fault(mut f: Fault) -> Fault {
    f.message.truncate(64);
    if f.path.len() > 128 {
        f.path.clear()
    }
    if f.code.len() > 11 {
        f.code = "io".into()
    }
    if f.op.len() > 10 {
        f.op.clear()
    }
    f
}
fn checked_read(file: &dyn File, size: i64, offset: Option<i64>) -> (Option<Vec<u8>>, Fault) {
    if size < 0 || offset.is_some_and(|x| x < 0) {
        return (None, fault("invalid"));
    }
    if size == 0 {
        return (Some(Vec::new()), fault(""));
    }
    let (bytes, mut result) = file.read(size, offset);
    let n = bytes.as_ref().map_or(0, Vec::len);
    if n > size as usize {
        return (None, fault("invalid"));
    }
    if offset.is_some() && n < size as usize && result.code.is_empty() {
        result = fault("io")
    }
    (bytes, stream_fault(result))
}
fn checked_write(file: &dyn File, data: &[u8], offset: Option<i64>) -> (i64, Fault) {
    let (n, result) = file.write(data, offset);
    if n < 0 || n as usize > data.len() {
        return (0, fault("invalid"));
    }
    (n, stream_fault(result))
}
#[derive(Default)]
struct DirectoryPage {
    charge: Option<RetainedBytes>,
    too_large: bool,
    pending: Option<Metadata>,
    error: Option<Fault>,
}
struct FileBinding {
    directory: Arc<std::sync::Mutex<DirectoryPage>>,
    file: Arc<dyn File>,
    pool: Arc<BlockingPool>,
    closing: crate::ffi::Cancellation,
    done: tokio::sync::watch::Receiver<Option<Result<()>>>,
}
impl FileBinding {
    fn new(file: Arc<dyn File>, pool: Arc<BlockingPool>) -> Self {
        let closing = crate::ffi::Cancellation::default();
        let backend = file.clone();
        let done = pool.spawn_cleanup(closing.clone(), move || {
            backend
                .close()
                .map_err(|error| Status::new(error.code, String::from_utf8_lossy(&error.message)))
        });
        Self {
            directory: Default::default(),
            file,
            pool,
            closing,
            done,
        }
    }
}
impl Drop for FileBinding {
    fn drop(&mut self) {
        self.closing.cancel();
    }
}
impl OsFileHandleHandler for FileBinding {
    fn read(
        &self,
        context: CallContext,
        size: i64,
    ) -> BoxFuture<'_, Result<(Option<Vec<u8>>, Fault)>> {
        Box::pin(async move {
            context.check()?;
            let size = size.min(super::stream_capacity(&context, true, budget_fault)?);
            let file = self.file.clone();
            self.pool
                .run(move || checked_read(&*file, size, None))
                .await
        })
    }
    fn read_at(
        &self,
        context: CallContext,
        size: i64,
        offset: i64,
    ) -> BoxFuture<'_, Result<(Option<Vec<u8>>, Fault)>> {
        Box::pin(async move {
            context.check()?;
            let size = size.min(super::stream_capacity(&context, true, budget_fault)?);
            let file = self.file.clone();
            self.pool
                .run(move || checked_read(&*file, size, Some(offset)))
                .await
        })
    }
    fn write(
        &self,
        context: CallContext,
        data: Option<Vec<u8>>,
    ) -> BoxFuture<'_, Result<(i64, Fault)>> {
        Box::pin(async move {
            context.check()?;
            super::stream_capacity(&context, false, budget_fault)?;
            let file = self.file.clone();
            self.pool
                .run(move || checked_write(&*file, &data.unwrap_or_default(), None))
                .await
        })
    }
    fn write_at(
        &self,
        context: CallContext,
        data: Option<Vec<u8>>,
        offset: i64,
    ) -> BoxFuture<'_, Result<(i64, Fault)>> {
        Box::pin(async move {
            context.check()?;
            super::stream_capacity(&context, false, budget_fault)?;
            let file = self.file.clone();
            self.pool
                .run(move || checked_write(&*file, &data.unwrap_or_default(), Some(offset)))
                .await
        })
    }
    fn seek(
        &self,
        context: CallContext,
        offset: i64,
        whence: i64,
    ) -> BoxFuture<'_, Result<(i64, Fault)>> {
        Box::pin(async move {
            context.check()?;
            let file = self.file.clone();
            let directory = self.directory.clone();
            self.pool
                .run(move || {
                    let mut d = directory.lock().unwrap();
                    match file.seek(offset, whence) {
                        Ok(value) => {
                            *d = DirectoryPage::default();
                            (value, fault(""))
                        }
                        Err(error) => (0, error),
                    }
                })
                .await
        })
    }
    fn stat(&self, context: CallContext) -> BoxFuture<'_, Result<(Metadata, Fault)>> {
        Box::pin(async move {
            context.check()?;
            let file = self.file.clone();
            self.pool
                .run(move || match file.stat() {
                    Ok(value) => (value, fault("")),
                    Err(error) => (empty_metadata(), error),
                })
                .await
        })
    }
    fn read_dir(
        &self,
        context: CallContext,
        count: i64,
    ) -> BoxFuture<'_, Result<(Option<Vec<Metadata>>, Fault)>> {
        Box::pin(async move {
            context.check()?;
            let file = self.file.clone();
            if count <= 0 {
                return Err(Status::exhausted("RPC directory page must be bounded"));
            }
            let directory = self.directory.clone();
            let count = count.min(256) as usize;
            let mut w = super::reply_writer(&context)?;
            budget_fault(&mut w)?;
            w.begin("[]std.os.v1.fileMetadata", ValueKind::Slice)?;
            w.uint(count as u64)?;
            self.pool
                .run(move || {
                    let mut page = directory.lock().unwrap();
                    if page.too_large {
                        return Err(Status::exhausted("RPC directory entry exceeds page"));
                    }
                    let mut entries = Vec::new();
                    while entries.len() < count {
                        context.check()?;
                        if page.pending.is_none() && page.error.is_none() {
                            let (values, f) = file.read_dir(1);
                            page.pending =
                                values.and_then(|mut items| items.pop()).map(|mut item| {
                                    item.info_fault = item.info_fault.map(stream_fault);
                                    item
                                });
                            if !f.code.is_empty() {
                                page.error = Some(stream_fault(f))
                            } else if page.pending.is_none() {
                                page.error = Some(fault("eof"))
                            }
                        }
                        if let Some(item) = &page.pending {
                            if item.write(&mut w).is_err() {
                                if page.charge.is_none() {
                                    let charge = (|| {
                                        let (schema, limits) = context.reply_schema.as_ref()?;
                                        let mut pending = schema.encoder(2, limits).ok()?;
                                        item.write(&mut pending).ok()?;
                                        if let Some(error) = &page.error {
                                            error.write(&mut pending).ok()?;
                                        }
                                        if pending.encoded_size() > 256 << 10 {
                                            return None;
                                        }
                                        context.retain_bytes(pending.encoded_size()).ok()
                                    })();
                                    if charge.is_none() {
                                        *page = DirectoryPage {
                                            too_large: true,
                                            ..Default::default()
                                        };
                                    }
                                    page.charge = charge;
                                }
                                if entries.is_empty() {
                                    return Err(Status::exhausted(
                                        "RPC directory entry exceeds page",
                                    ));
                                }
                                break;
                            }
                            page.charge = None;
                            entries.push(page.pending.take().unwrap());
                        }
                        if let Some(f) = &page.error {
                            if f.code == "eof" && !entries.is_empty() {
                                page.error = Some(fault("eof"));
                                break;
                            }
                            return Ok((Some(entries), page.error.take().unwrap()));
                        }
                    }
                    Ok((Some(entries), fault("")))
                })
                .await?
        })
    }
    fn close(&self) -> BoxFuture<'_, Result<()>> {
        self.closing.cancel();
        Box::pin(async move {
            let mut done = self.done.clone();
            let result = done
                .wait_for(Option::is_some)
                .await
                .map_err(|_| Status::new("internal", "file cleanup owner failed"))?;
            result.as_ref().unwrap().clone()
        })
    }
}
