use crate::{
    runtime,
    service::{ApiError, Client, Config},
    sync::{Publication, Replica, ReplicaError, Streams, SyncDriver, Transport},
    CancellationToken,
};
use std::{fmt::Write, path::PathBuf, sync::Arc, time::Duration};
use tokio::sync::Mutex;
use tokio_util::task::AbortOnDropHandle;

type Result<T> = std::result::Result<T, ReplicaError>;
const CHECKPOINT_TIMEOUT: Duration = Duration::from_secs(60);

/// Existing mobile data locations, including the one-time local queue import.
pub enum ReplicaDirectory {
    Mobile(PathBuf),
    Configured {
        root: PathBuf,
        schema: Arc<crate::sync::Schema>,
        enabled_by_default: bool,
    },
    Flat(PathBuf),
}

pub struct PebbleClient {
    client: Client,
    namespace: String,
    pub(crate) directory: ReplicaDirectory,
    pub(crate) writer: std::sync::OnceLock<Arc<crate::platform::SessionWriter>>,
    state: Mutex<State>,
    pub(crate) closed: CancellationToken,
}

struct State {
    foreground: bool,
    streams: Streams,
    current: Option<Account>,
}

struct Account {
    generation: u64,
    replica: Arc<ActiveReplica>,
    events: Option<AbortOnDropHandle<()>>,
    syncing: bool,
}

pub struct ActiveReplica {
    pub replica: Arc<Replica>,
    pub transport: Transport,
    pub driver: SyncDriver,
}

impl ActiveReplica {
    pub async fn open(
        transport: Transport,
        path: PathBuf,
        source: Option<PathBuf>,
    ) -> Result<Self> {
        let replica = Arc::new(Replica::open_importing(path, source, &transport).await?);
        let driver = SyncDriver::new(replica.clone(), transport.clone());
        Ok(Self {
            replica,
            transport,
            driver,
        })
    }
}

impl PebbleClient {
    #[doc(hidden)]
    pub fn from_parts(
        config: Config,
        device: &[u8],
        directory: ReplicaDirectory,
        streams: Streams,
    ) -> Result<Arc<Self>> {
        let root = match &directory {
            ReplicaDirectory::Mobile(path)
            | ReplicaDirectory::Flat(path)
            | ReplicaDirectory::Configured { root: path, .. } => path,
        };
        if !root.is_absolute() {
            return Err(ApiError::InvalidArgument(
                "Expected an absolute database directory".into(),
            )
            .into());
        }
        let namespace = format!("{}|{}", config.endpoint.trim(), config.environment);
        let client = Client::new(config, device)?;
        let mut changes = client.account_changes();
        let closed = CancellationToken::new();
        let this = Arc::new(Self {
            client,
            namespace,
            directory,
            writer: std::sync::OnceLock::new(),
            state: Mutex::new(State {
                foreground: false,
                streams,
                current: None,
            }),
            closed: closed.clone(),
        });
        let weak = Arc::downgrade(&this);
        runtime().spawn(async move {
            loop {
                tokio::select! {
                    biased;
                    _ = closed.cancelled() => break,
                    change = changes.changed() => if change.is_err() { break; },
                }
                let Some(client) = weak.upgrade() else { break };
                let mut state = client.state.lock().await;
                let _ = client.reconcile(&mut state, false).await;
            }
        });
        Ok(this)
    }

    /// 账号认证与身份管理。
    pub fn auth(&self) -> pebble_auth::Auth<'_> {
        pebble_auth::Auth(&self.client)
    }
    /// 读取和观察用户资料。
    pub fn users(&self) -> pebble_users::Users<'_> {
        pebble_users::Users(&self.client)
    }
    /// 调用服务端云方法。
    pub fn functions(&self) -> pebble_functions::Functions<'_> {
        pebble_functions::Functions(&self.client)
    }
    pub fn service(&self) -> &Client {
        &self.client
    }

    pub fn close(&self) {
        if !self.closed.is_cancelled() {
            self.closed.cancel();
            self.client.detach();
        }
    }

    pub async fn replica(&self) -> Result<Arc<ActiveReplica>> {
        let mut state = self.state.lock().await;
        if !self.closed.is_cancelled() {
            if let Some(current) = &state.current {
                if !current
                    .replica
                    .replica
                    .account_cancellation()
                    .is_cancelled()
                {
                    return Ok(current.replica.clone());
                }
            }
        }
        self.reconcile(&mut state, true).await?;
        Ok(state
            .current
            .as_ref()
            .ok_or(ApiError::AccountMismatch)?
            .replica
            .clone())
    }

    pub async fn replica_for(&self, generation: u64) -> Result<Arc<ActiveReplica>> {
        let replica = self.replica().await?;
        if replica.transport.generation() != generation
            || replica.replica.account_cancellation().is_cancelled()
        {
            return Err(ApiError::AccountMismatch.into());
        }
        Ok(replica)
    }

    pub async fn set_foreground(&self, foreground: bool) -> Result<()> {
        let mut state = self.state.lock().await;
        state.foreground = foreground;
        self.reconcile(&mut state, false).await
    }

    /// 重新连接并上传队列中的待重试事务。已被服务端明确拒绝的记录需要修改后重新提交。
    pub async fn retry_failed_writes(&self) -> Result<Publication> {
        {
            let mut state = self.state.lock().await;
            if let Some(current) = &mut state.current {
                current.stop_sync().await;
            }
            self.reconcile(&mut state, true).await?;
        }
        self.synchronize().await
    }

    /// 读取当前同步配置。
    pub async fn subscriptions(&self) -> Streams {
        self.state.lock().await.streams.clone()
    }

    pub async fn set_streams(&self, streams: Streams) -> Result<()> {
        let mut state = self.state.lock().await;
        if let Some(current) = &mut state.current {
            current.stop_sync().await;
        }
        state.streams = streams;
        self.reconcile(&mut state, false).await
    }

    pub async fn set_sync_enabled(&self, enabled: bool) -> Result<()> {
        let mut state = self.state.lock().await;
        self.reconcile(&mut state, true).await?;
        let current = state.current.as_ref().ok_or(ApiError::AccountMismatch)?;
        current.replica.replica.set_sync_enabled(enabled).await?;
        self.reconcile(&mut state, false).await
    }

    pub async fn synchronize(&self) -> Result<Publication> {
        self.synchronize_for(None).await
    }

    async fn synchronize_for(&self, generation: Option<u64>) -> Result<Publication> {
        let (replica, active, streams) = {
            let mut state = self.state.lock().await;
            self.reconcile(&mut state, true).await?;
            let current = state.current.as_ref().ok_or(ApiError::AccountMismatch)?;
            if generation.is_some_and(|generation| current.generation != generation) {
                return Err(ApiError::AccountMismatch.into());
            }
            let replica = current.replica.clone();
            if !replica.replica.sync_enabled().await? {
                return Err(ApiError::Http {
                    status: 409,
                    code: "SYNC_PAUSED".into(),
                    message: "同步已暂停".into(),
                    request_id: None,
                    retry_after: None,
                    fields_json: "[]".into(),
                }
                .into());
            }
            (replica, current.syncing, state.streams.clone())
        };
        tokio::time::timeout(CHECKPOINT_TIMEOUT, async {
            if active {
                replica.driver.caught_up().await
            } else {
                replica
                    .replica
                    .synchronize(&replica.transport, streams)
                    .await
            }
        })
        .await
        .map_err(|_| ApiError::Timeout)?
    }

    pub async fn synchronize_with_report(&self) -> Result<(Publication, Vec<i64>, Vec<i64>)> {
        let replica = self.replica().await?;
        let pending = replica.replica.pending_transactions().await?;
        let checkpoint = self
            .synchronize_for(Some(replica.transport.generation()))
            .await?;
        let (confirmed, rejected) = replica.replica.confirmed_transactions(pending).await?;
        Ok((checkpoint, confirmed, rejected))
    }

    async fn reconcile(&self, state: &mut State, open: bool) -> Result<()> {
        if self.closed.is_cancelled() {
            return Err(crate::Error::Closed.into());
        }
        let transport = Transport::new(self.client.clone());
        let generation = transport.as_ref().ok().map(Transport::generation);
        if state
            .current
            .as_ref()
            .is_some_and(|account| Some(account.generation) != generation)
        {
            if let Some(mut current) = state.current.take() {
                current.stop().await;
            }
        }
        let transport = match transport {
            Ok(transport) => transport,
            Err(error) if open => return Err(error.into()),
            Err(_) => return Ok(()),
        };
        if (open || state.foreground) && state.current.is_none() {
            let generation = transport.generation();
            let transport = if let ReplicaDirectory::Configured { schema, .. } = &self.directory {
                transport.with_schema(schema.clone())
            } else {
                transport
            };
            let (path, source) = self.paths(&transport.principal);
            let replica = Arc::new(ActiveReplica::open(transport, path, source).await?);
            if let ReplicaDirectory::Configured {
                schema,
                enabled_by_default,
                ..
            } = &self.directory
            {
                replica.replica.configure_schema((**schema).clone()).await?;
                replica
                    .replica
                    .initialize_sync_enabled(*enabled_by_default)
                    .await?;
            }
            if self.closed.is_cancelled() || replica.replica.account_cancellation().is_cancelled() {
                return Err(ApiError::AccountMismatch.into());
            }
            state.current = Some(Account {
                generation,
                replica,
                events: None,
                syncing: false,
            });
        }
        if let Some(current) = &mut state.current {
            if state.foreground {
                if current.events.is_none() {
                    let client = self.client.clone();
                    let account = current.replica.replica.account_cancellation();
                    current.events = Some(AbortOnDropHandle::new(runtime().spawn(async move {
                        tokio::select! {
                            biased;
                            _ = account.cancelled() => {},
                            _ = client.observe_account() => {},
                        }
                    })));
                }
                if current.replica.replica.sync_enabled().await? {
                    if !current.syncing {
                        current.replica.driver.start(state.streams.clone()).await?;
                        current.syncing = true;
                    }
                } else {
                    current.stop_sync().await;
                }
            } else {
                current.stop().await;
            }
        }
        Ok(())
    }

    fn paths(&self, principal: &str) -> (PathBuf, Option<PathBuf>) {
        let input = format!("{}|{principal}", self.namespace);
        let mut key = String::with_capacity(64);
        for byte in ring::digest::digest(&ring::digest::SHA256, input.as_bytes()).as_ref() {
            write!(&mut key, "{byte:02x}").expect("write to String");
        }
        match &self.directory {
            ReplicaDirectory::Mobile(root) => (
                root.join("Replicas").join(format!("{key}.sqlite")),
                Some(root.join(format!("{key}.pebble.sqlite"))),
            ),
            ReplicaDirectory::Flat(root) => (root.join(format!("pebble-{key}.sqlite")), None),
            ReplicaDirectory::Configured { root, .. } => {
                (root.join("Synced").join(format!("{key}.sqlite")), None)
            }
        }
    }
}

impl Drop for PebbleClient {
    fn drop(&mut self) {
        self.close();
    }
}

impl Account {
    async fn stop_sync(&mut self) {
        if self.syncing {
            self.replica.driver.stop().await;
            self.syncing = false;
        }
    }

    async fn stop(&mut self) {
        self.events.take();
        self.stop_sync().await;
    }
}
