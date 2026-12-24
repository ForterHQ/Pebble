//! 组装设备信息与平台存储，隔离不同安装、服务和账号。
use crate::{
    query::LocalSchema,
    service::{ApiError, SessionStore},
    sync::{ReplicaError, Schema, Streams},
    Client, Config, Database, ReplicaDirectory,
};
use pebble_core::installation::{Installation, Storage};
use serde_json::{Map, Value};
use std::{path::PathBuf, sync::Arc};

/// 服务端、同步声明及当前应用的数据根目录。
pub struct Options {
    pub config: Config,
    pub directory: PathBuf,
    pub schema: Schema,
    pub enabled_by_default: bool,
    pub streams: Streams,
}

/// 宿主提供的设备信息和受保护的存储。存储按服务地址和环境隔离。
pub struct Platform {
    pub information: Map<String, Value>,
    pub storage: Arc<dyn Storage>,
    pub listener: Option<Arc<dyn SessionStore>>,
}

fn storage_error(message: String) -> ApiError {
    ApiError::Http {
        status: 0,
        code: "SECURE_STORAGE_UNAVAILABLE".into(),
        message,
        request_id: None,
        retry_after: None,
        fields_json: "[]".into(),
    }
}

enum Command {
    Save(Option<Vec<u8>>),
    Flush(tokio::sync::oneshot::Sender<Result<(), String>>),
}

pub(crate) struct SessionWriter {
    queue: tokio::sync::mpsc::UnboundedSender<Command>,
    listener: std::sync::Mutex<Option<Arc<dyn SessionStore>>>,
}

impl SessionWriter {
    fn start(
        store: Arc<dyn Storage>,
        installation: Installation,
        listener: Option<Arc<dyn SessionStore>>,
    ) -> Self {
        let (queue, mut commands) = tokio::sync::mpsc::unbounded_channel();
        crate::runtime().spawn(async move {
            let mut result = Ok(());
            let installation = Arc::new(installation);
            while let Some(command) = commands.recv().await {
                match command {
                    Command::Flush(reply) => {
                        let _ = reply.send(result.clone());
                    }
                    Command::Save(credentials) => {
                        let storage = store.clone();
                        let identity = installation.clone();
                        result = tokio::task::spawn_blocking(move || {
                            let bytes = credentials.map(|data| identity.encode(data));
                            let expected = Some(identity.id.as_bytes());
                            let saved = storage.read("installation").and_then(|current| {
                                if current.as_deref() != expected {
                                    return Err("安装标识已变化".into());
                                }
                                storage.write("session", bytes.as_deref())
                            });
                            // 写入或退出失败时，只使当前安装残留的登录信息失效。
                            if saved.is_err() && storage.read("preferences")?.as_deref() == expected
                            {
                                storage.write("preferences", None)?;
                            }
                            saved
                        })
                        .await
                        .unwrap_or_else(|_| Err("安全存储任务中断".into()));
                    }
                }
            }
        });
        Self {
            queue,
            listener: std::sync::Mutex::new(listener),
        }
    }
}

impl SessionStore for SessionWriter {
    fn changed(&self, credentials: Option<Vec<u8>>) {
        let _ = self.queue.send(Command::Save(credentials));
        if let Some(listener) = self.listener.lock().unwrap().as_ref() {
            listener.changed(None);
        }
    }
}

impl Client {
    /// 按安装代次恢复会话，建立账号隔离的数据空间。
    pub async fn open(
        mut options: Options,
        mut platform: Platform,
    ) -> Result<Arc<Self>, ReplicaError> {
        options.schema.prepare()?;
        let store = platform.storage.clone();
        let mut installation = crate::runtime()
            .spawn_blocking(move || Installation::open(store.as_ref()))
            .await
            .map_err(|_| ApiError::Cancelled)?
            .map_err(storage_error)?;
        platform
            .information
            .insert("device_id".into(), installation.device_id.clone().into());
        let device = serde_json::to_vec(&platform.information).map_err(|_| ApiError::Protocol)?;
        let directory = ReplicaDirectory::Configured {
            root: options.directory.join(&installation.id),
            schema: Arc::new(options.schema),
            enabled_by_default: options.enabled_by_default,
        };
        let client = Self::from_parts(options.config, &device, directory, options.streams)?;
        if let Some(credentials) = installation.credentials.take() {
            if let Err(err) = client.service().restore_session(&credentials) {
                if !matches!(err, ApiError::Protocol | ApiError::InvalidArgument(_)) {
                    return Err(err.into());
                }
                let storage = platform.storage.clone();
                crate::runtime()
                    .spawn_blocking(move || storage.write("session", None))
                    .await
                    .map_err(|_| ApiError::Cancelled)?
                    .map_err(storage_error)?;
            }
        }
        let writer = Arc::new(SessionWriter::start(
            platform.storage,
            installation,
            platform.listener,
        ));
        client.service().set_session_store(writer.clone());
        let _ = client.writer.set(writer);
        Ok(client)
    }

    /// 更新会话变更监听器，凭证只通过安全存储接口传递。
    pub fn observe_session(&self, listener: Arc<dyn SessionStore>) {
        if let Some(writer) = self.writer.get() {
            *writer.listener.lock().unwrap() = Some(listener);
        } else {
            self.service().set_session_store(listener);
        }
    }

    /// 等待已排队的凭证写入完成并检查存储错误。
    pub async fn flush_session(&self) -> Result<(), ApiError> {
        if let Some(writer) = self.writer.get() {
            let (tx, rx) = tokio::sync::oneshot::channel();
            writer
                .queue
                .send(Command::Flush(tx))
                .map_err(|_| ApiError::Cancelled)?;
            rx.await
                .map_err(|_| ApiError::Cancelled)?
                .map_err(storage_error)?;
        }
        Ok(())
    }

    /// 按账号和安装代次选择本地存储。
    pub fn local_store(&self) -> LocalStore<'_> {
        LocalStore(self)
    }
}

pub struct LocalStore<'a>(&'a Client);
impl LocalStore<'_> {
    fn root(&self) -> PathBuf {
        match &self.0.directory {
            ReplicaDirectory::Configured { root, .. }
            | ReplicaDirectory::Mobile(root)
            | ReplicaDirectory::Flat(root) => root.join("local"),
        }
    }

    /// 打开当前安装的共享数据库。
    pub async fn device(&self, schema: LocalSchema) -> Result<Database, ReplicaError> {
        let db = Database::open_bound(
            self.root().join("device.sqlite"),
            "device".into(),
            self.0.closed.child_token(),
        )
        .await?;
        db.configure_local(schema).await?;
        Ok(db)
    }

    /// 打开当前账号的私有本地数据库。会话结束后自动失效。
    pub async fn account(
        &self,
        generation: u64,
        schema: LocalSchema,
    ) -> Result<Database, ReplicaError> {
        let (owner, cancel) = self.0.service().account_store_identity(generation)?;
        let hash = ring::digest::digest(&ring::digest::SHA256, owner.as_bytes());
        let key = hash
            .as_ref()
            .iter()
            .map(|b| format!("{b:02x}"))
            .collect::<String>();
        let db = Database::open_bound(
            self.root().join(format!("account-{key}.sqlite")),
            owner,
            cancel,
        )
        .await?;
        db.configure_local(schema).await?;
        Ok(db)
    }
}
