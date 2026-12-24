use super::{Publication, Replica, ReplicaError, StreamRequest, Streams, Transport};
use crate::{runtime, service::ApiError, CancellationToken, Error};
use std::{sync::Arc, time::Duration};
use tokio::sync::{watch, Mutex};
use tokio_util::task::AbortOnDropHandle;

type Result<T> = std::result::Result<T, ReplicaError>;

#[derive(Clone, Default)]
pub struct ConnectionStatus {
    pub running: bool,
    pub connected: bool,
    pub retrying: bool,
    pub error: Option<String>,
    pub publication: Option<Publication>,
    pub synced_at: Option<u64>,
}

pub struct SyncDriver {
    replica: Arc<Replica>,
    transport: Transport,
    state: watch::Sender<ConnectionStatus>,
    task: Mutex<Option<AbortOnDropHandle<()>>>,
}

impl SyncDriver {
    pub fn new(replica: Arc<Replica>, transport: Transport) -> Self {
        Self {
            replica,
            transport,
            state: watch::channel(ConnectionStatus::default()).0,
            task: Mutex::new(None),
        }
    }

    pub async fn start(&self, streams: Streams) -> Result<()> {
        self.replica.ensure_account()?;
        let mut task = self.task.lock().await;
        if let Some(previous) = task.take() {
            previous.abort();
            let _ = previous.await;
        }
        self.state.send_replace(ConnectionStatus {
            running: true,
            ..ConnectionStatus::default()
        });
        let replica = self.replica.clone();
        let transport = self.transport.clone();
        let state = self.state.clone();
        *task = Some(AbortOnDropHandle::new(runtime().spawn(async move {
            let account = replica.account.clone();
            tokio::select! {
                biased;
                _ = account.cancelled() => { state.send_replace(ConnectionStatus::default()); }
                _ = run(replica, transport, streams, &state) => {}
            }
        })));
        Ok(())
    }

    pub async fn stop(&self) {
        let mut task = self.task.lock().await;
        if let Some(previous) = task.take() {
            previous.abort();
            let _ = previous.await;
        }
        self.state.send_replace(ConnectionStatus::default());
    }

    pub fn status(&self) -> Result<StatusObserver> {
        Ok(StatusObserver {
            replica: self.replica.clone(),
            status: Mutex::new(self.state.subscribe()),
            revisions: Mutex::new(self.replica.db.revisions()?),
            first: Mutex::new(true),
        })
    }

    pub async fn caught_up(&self) -> Result<Publication> {
        let observer = self.status()?;
        let mut status = observer.status.lock().await;
        let mut revisions = observer.revisions.lock().await;
        let mut queued_through = self
            .replica
            .db
            .sync_read(|db| {
                Ok(
                    db.query_row("SELECT MAX(id) FROM _pebble_replica_outbox", [], |row| {
                        row.get::<_, Option<i64>>(0)
                    })?,
                )
            })
            .await?;
        let mut checkpoint = None;
        loop {
            let state = status.borrow_and_update().clone();
            revisions.borrow_and_update();
            if !state.running {
                return Err(Error::Database(
                    state
                        .error
                        .unwrap_or_else(|| "Sync connection stopped".into()),
                )
                .into());
            }
            if let (true, Some(publication)) = (state.connected, state.publication) {
                if let Some(target) = queued_through {
                    let pending = self
                        .replica
                        .db
                        .sync_read(move |db| {
                            Ok(db.query_row(
                                "SELECT EXISTS (SELECT 1 FROM _pebble_replica_outbox WHERE id<=?)",
                                [target],
                                |row| row.get::<_, bool>(0),
                            )?)
                        })
                        .await?;
                    if !pending {
                        // The SQLite revision can reach this task before the download
                        // loop publishes the corresponding connection status.
                        queued_through = None;
                        continue;
                    }
                } else if let Some(marker) = checkpoint {
                    if publication
                        .accepted_write
                        .is_some_and(|accepted| accepted >= marker)
                    {
                        return Ok(publication);
                    }
                } else {
                    checkpoint = Some(
                        self.replica
                            .request_read_checkpoint(&self.transport)
                            .await?,
                    );
                    continue;
                }
            }
            wait(&self.replica.account, &mut status, &mut revisions).await?;
        }
    }
}

pub struct StatusObserver {
    replica: Arc<Replica>,
    status: Mutex<watch::Receiver<ConnectionStatus>>,
    revisions: Mutex<watch::Receiver<Arc<crate::observation::Revision>>>,
    first: Mutex<bool>,
}

pub struct ReplicaStatus {
    pub connection: ConnectionStatus,
    pub enabled: bool,
    pub queued: i64,
    pub rejected: i64,
    pub latest_rejection: Option<String>,
}

impl StatusObserver {
    pub async fn next(&self) -> Result<ReplicaStatus> {
        let mut status = self.status.lock().await;
        let mut revisions = self.revisions.lock().await;
        if !std::mem::take(&mut *self.first.lock().await) {
            wait(&self.replica.account, &mut status, &mut revisions).await?;
        }
        self.replica.ensure_account()?;
        let connection = status.borrow_and_update().clone();
        revisions.borrow_and_update();
        Ok(self.replica.db.sync_read(move |db| {
            Ok(db.query_row(
                "SELECT COALESCE((SELECT value FROM _pebble_replica_options WHERE key='sync_enabled'),0),
                 (SELECT COUNT(*) FROM _pebble_replica_outbox),
                 (SELECT COUNT(*) FROM _pebble_replica_upload_failures),
                 (SELECT message FROM _pebble_replica_upload_failures ORDER BY tx DESC LIMIT 1)",
                [], |row| Ok(ReplicaStatus {
                    connection,
                    enabled: row.get(0)?, queued: row.get(1)?, rejected: row.get(2)?,
                    latest_rejection: row.get(3)?,
                })
            )?)
        }).await?)
    }
}

async fn wait(
    account: &CancellationToken,
    status: &mut watch::Receiver<ConnectionStatus>,
    revisions: &mut watch::Receiver<Arc<crate::observation::Revision>>,
) -> Result<()> {
    tokio::select! {
        biased;
        _ = account.cancelled() => Err(ApiError::AccountMismatch.into()),
        result = status.changed() => result.map_err(|_| Error::Closed.into()),
        result = revisions.changed() => result.map_err(|_| Error::Closed.into()),
    }
}

async fn run(
    replica: Arc<Replica>,
    transport: Transport,
    streams: Streams,
    state: &watch::Sender<ConnectionStatus>,
) {
    let mut backoff = Duration::from_millis(250);
    loop {
        let result = connection(&replica, &transport, &streams, state).await;
        if state.borrow().publication.is_some() {
            backoff = Duration::from_millis(250);
        }
        let error = result.expect_err("sync only exits with a failure");
        let retrying = match &error {
            ReplicaError::Service(ApiError::Http { status, .. }) => {
                *status == 408 || *status == 429 || *status >= 500
            }
            ReplicaError::Service(ApiError::AccountMismatch | ApiError::InvalidArgument(_)) => {
                false
            }
            ReplicaError::Store(_) => false,
            _ => true,
        };
        state.send_replace(ConnectionStatus {
            running: retrying,
            retrying,
            error: Some(error.to_string()),
            ..ConnectionStatus::default()
        });
        if !retrying {
            break;
        }
        tokio::time::sleep(backoff).await;
        backoff = (backoff * 2).min(Duration::from_secs(30));
    }
}

async fn connection(
    replica: &Replica,
    transport: &Transport,
    streams: &Streams,
    state: &watch::Sender<ConnectionStatus>,
) -> Result<()> {
    let mut revisions = replica.db.revisions()?;
    let mut connection = replica
        .connect(
            transport,
            StreamRequest {
                streams: streams.clone(),
                ..Default::default()
            },
        )
        .await?;
    let download = async {
        loop {
            let publication = connection.update().await?;
            state.send_replace(ConnectionStatus {
                running: true,
                connected: true,
                publication: Some(publication),
                synced_at: std::time::SystemTime::now()
                    .duration_since(std::time::UNIX_EPOCH)
                    .ok()
                    .map(|d| d.as_millis() as u64),
                ..ConnectionStatus::default()
            });
        }
        #[allow(unreachable_code)]
        Ok::<(), ReplicaError>(())
    };
    let upload = async {
        let outbox = "_pebble_replica_outbox";
        loop {
            let watermark = revisions.borrow_and_update().table(outbox);
            replica.flush(transport).await?;
            while revisions.borrow_and_update().table(outbox) == watermark {
                revisions.changed().await.map_err(|_| Error::Closed)?;
            }
        }
        #[allow(unreachable_code)]
        Ok::<(), ReplicaError>(())
    };
    tokio::try_join!(download, upload)?;
    Ok(())
}
