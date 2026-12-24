use crate::{
    database::{Access, Engine},
    runtime, CancellationToken, Error, Result, Snapshot, SqlStatement, WatchKey,
};
use std::{
    collections::HashMap,
    sync::{Arc, Mutex as SyncMutex, Weak},
    time::Duration,
};
use tokio::sync::{watch, Mutex};

type Update = Option<Result<Arc<Snapshot>>>;

#[derive(Clone, Default)]
pub struct Revision {
    version: u64,
    schema: u64,
    tables: HashMap<String, u64>,
}

impl Revision {
    pub(crate) fn apply(&mut self, access: Access) {
        self.version += 1;
        if access.schema {
            self.schema = self.version;
            self.tables.clear();
        }
        for table in access.tables {
            self.tables.insert(table, self.version);
        }
    }

    pub fn table(&self, name: &str) -> u64 {
        self.tables.get(name).copied().unwrap_or_default()
    }

    fn affects(&self, previous: &Self, access: &Access) -> bool {
        self.schema != previous.schema
            || access
                .tables
                .iter()
                .any(|table| self.tables.get(table) != previous.tables.get(table))
    }
}

pub(crate) struct SharedObservation {
    updates: watch::Receiver<Update>,
    stop: CancellationToken,
}

impl Drop for SharedObservation {
    fn drop(&mut self) {
        self.stop.cancel();
    }
}

pub(crate) struct ObservationLease {
    shared: SyncMutex<Option<Arc<SharedObservation>>>,
    stop: CancellationToken,
}

impl ObservationLease {
    pub(crate) fn cancel(&self) {
        self.stop.cancel();
        self.shared.lock().unwrap().take();
    }
}

pub struct Observation {
    lease: Arc<ObservationLease>,
    receiver: Mutex<watch::Receiver<Update>>,
}

impl Observation {
    pub(crate) fn new(
        engine: Arc<Engine>,
        statements: Vec<SqlStatement>,
        stop: CancellationToken,
    ) -> Self {
        let key = WatchKey(statements);
        let shared = {
            let mut observations = engine.observations.lock().unwrap();
            if let Some(existing) = observations
                .get(&key)
                .and_then(Weak::upgrade)
                .filter(|observation| observation.updates.has_changed().is_ok())
            {
                existing
            } else {
                observations.retain(|_, observation| observation.strong_count() > 0);
                let statements: Arc<[SqlStatement]> = key.0.clone().into();
                let (updates, receiver) = watch::channel(None);
                let stop = CancellationToken::new();
                let shared = Arc::new(SharedObservation {
                    updates: receiver,
                    stop: stop.clone(),
                });
                let revisions = engine.revisions.subscribe();
                runtime().spawn(run(engine.clone(), statements, revisions, updates, stop));
                observations.insert(key, Arc::downgrade(&shared));
                shared
            }
        };
        let mut receiver = shared.updates.clone();
        receiver.mark_changed();
        Self {
            lease: Arc::new(ObservationLease {
                shared: SyncMutex::new(Some(shared)),
                stop,
            }),
            receiver: Mutex::new(receiver),
        }
    }

    pub(crate) fn lease(&self) -> Weak<ObservationLease> {
        Arc::downgrade(&self.lease)
    }

    pub fn cancel(&self) {
        self.lease.cancel();
    }

    /// Delivers the initial snapshot and the latest committed changes.
    /// Returns None after this observation or its database has been closed.
    pub async fn next(&self) -> Result<Option<Arc<Snapshot>>> {
        let event = async {
            let mut receiver = self.receiver.lock().await;
            loop {
                if receiver.changed().await.is_err() {
                    return Ok(None);
                }
                let update = receiver.borrow_and_update().clone();
                match update {
                    Some(Ok(snapshot)) => return Ok(Some(snapshot)),
                    Some(Err(error)) => return Err(error),
                    None => {}
                }
            }
        };
        tokio::select! {
            biased;
            _ = self.lease.stop.cancelled() => { self.lease.cancel(); Ok(None) },
            result = event => result,
        }
    }
}

async fn run(
    engine: Arc<Engine>,
    statements: Arc<[SqlStatement]>,
    mut revisions: watch::Receiver<Arc<Revision>>,
    updates: watch::Sender<Update>,
    stop: CancellationToken,
) {
    let mut previous: Option<(Arc<Revision>, Access)> = None;
    loop {
        let revision = revisions.borrow_and_update().clone();
        if previous
            .as_ref()
            .is_none_or(|(version, access)| revision.affects(version, access))
        {
            match engine
                .read(statements.clone(), true, stop.clone(), stop.clone())
                .await
            {
                Ok((snapshot, access)) => {
                    previous = Some((revision, access));
                    updates.send_if_modified(|current| {
                        if matches!(current, Some(Ok(old)) if old.as_ref() == &snapshot) {
                            return false;
                        }
                        *current = Some(Ok(Arc::new(snapshot)));
                        true
                    });
                }
                Err(Error::Closed | Error::Cancelled) => break,
                Err(error) => {
                    let _ = updates.send(Some(Err(error)));
                    break;
                }
            }
        }
        tokio::select! {
            biased;
            _ = stop.cancelled() => break,
            changed = revisions.changed() => {
                if changed.is_err() { break; }
            }
        }
        tokio::select! {
            biased;
            _ = stop.cancelled() => break,
            _ = tokio::time::sleep(Duration::from_millis(16)) => {}
        }
    }
}
