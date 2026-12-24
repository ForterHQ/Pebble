use crate::service::{ServiceFailure, SyncClient, SyncPublication};
use pebble::{
    runtime,
    service::{ApiError, ApiResult, Config, Operation},
    CancellationToken, Database, Error, Observation, PebbleClient, ReplicaDirectory, Result,
    RowSet, SqlStatement, Value,
};
use std::{ffi::c_void, future::Future, path::PathBuf, ptr, slice, sync::Arc};

struct Handle(HandleValue);
enum HandleValue {
    Database(Arc<Database>),
    Observation(Arc<Observation>),
    Service(Arc<HarmonyService>),
    Replica(Arc<SyncClient>),
    Profiles(Arc<pebble::sync::ProfileObservation>),
    ReplicaObservation(Arc<Observation>, CancellationToken),
    SyncStatus(
        Arc<pebble::sync::StatusObserver>,
        Arc<SyncClient>,
        CancellationToken,
    ),
}

struct HarmonyService {
    client: Arc<PebbleClient>,
    changes: Arc<CredentialChanges>,
    closed: CancellationToken,
}

#[derive(Default)]
struct CredentialChange {
    version: u64,
    data: Option<Vec<u8>>,
}

struct CredentialChanges(tokio::sync::watch::Sender<Arc<CredentialChange>>);

impl pebble::service::SessionStore for CredentialChanges {
    fn changed(&self, data: Option<Vec<u8>>) {
        let version = self.0.borrow().version + 1;
        self.0
            .send_replace(Arc::new(CredentialChange { version, data }));
    }
}

#[repr(C)]
pub struct Reply {
    status: i32,
    data: *mut u8,
    len: usize,
    handle: *mut c_void,
}

type Callback = extern "C" fn(usize, Reply);

fn reply(result: Result<(Vec<u8>, Option<Handle>)>) -> Reply {
    let (status, data, handle) = match result {
        Ok((data, handle)) => (0, data, handle),
        Err(error) => {
            let status = match error {
                Error::InvalidArgument(_) => 1,
                Error::Database(_) => 2,
                Error::Cancelled => 3,
                Error::Closed => 4,
                Error::AccountMismatch => 5,
                Error::UnsupportedFormat => 6,
            };
            (status, error.to_string().into_bytes(), None)
        }
    };
    raw_reply(status, data, handle)
}

fn raw_reply(status: i32, data: Vec<u8>, handle: Option<Handle>) -> Reply {
    let len = data.len();
    Reply {
        status,
        data: if len == 0 {
            ptr::null_mut()
        } else {
            Box::into_raw(data.into_boxed_slice()).cast()
        },
        len,
        handle: handle.map_or(ptr::null_mut(), |handle| {
            Box::into_raw(Box::new(handle)).cast()
        }),
    }
}

fn spawn(
    task: impl Future<Output = Result<(Vec<u8>, Option<Handle>)>> + Send + 'static,
    context: usize,
    callback: Callback,
) {
    runtime().spawn(async move { callback(context, reply(task.await)) });
}

unsafe fn input<'a>(data: *const u8, len: usize) -> Result<Decoder<'a>> {
    if len == 0 {
        return Ok(Decoder(&[]));
    }
    if data.is_null() || len > isize::MAX as usize {
        return Err(invalid());
    }
    // The native adapter owns the input buffer for the duration of this call.
    Ok(Decoder(unsafe { slice::from_raw_parts(data, len) }))
}

unsafe fn handle<'a>(value: *mut c_void) -> Option<&'a Handle> {
    // The adapter holds a reference to the external object while entering Rust.
    unsafe { value.cast::<Handle>().as_ref() }
}

#[no_mangle]
pub unsafe extern "C" fn pebble_release_data(data: *mut u8, len: usize) {
    if !data.is_null() {
        drop(unsafe { Box::from_raw(ptr::slice_from_raw_parts_mut(data, len)) });
    }
}

#[no_mangle]
pub unsafe extern "C" fn pebble_release_handle(value: *mut c_void) {
    if !value.is_null() {
        drop(unsafe { Box::from_raw(value.cast::<Handle>()) });
    }
}

#[no_mangle]
pub unsafe extern "C" fn pebble_close_handle(value: *mut c_void) {
    match unsafe { handle(value) }.map(|value| &value.0) {
        Some(HandleValue::Database(db)) => db.close(),
        Some(HandleValue::Observation(observation)) => observation.cancel(),
        Some(HandleValue::Service(client)) => {
            client.closed.cancel();
            client.client.close();
        }
        Some(HandleValue::ReplicaObservation(observation, _)) => observation.cancel(),
        Some(HandleValue::SyncStatus(_, _, stop)) => stop.cancel(),
        Some(HandleValue::Profiles(observation)) => observation.cancel(),
        Some(HandleValue::Replica(_)) => {}
        None => {}
    }
}

#[no_mangle]
pub unsafe extern "C" fn pebble_call(
    operation: i32,
    value: *mut c_void,
    data: *const u8,
    len: usize,
    context: usize,
    callback: Callback,
) {
    let payload = unsafe { input(data, len) };
    if (6..=49).contains(&operation) {
        let source = unsafe { handle(value) }.map(|handle| &handle.0);
        service_call(operation, source, payload, context, callback);
        return;
    }
    if operation == 0 {
        let config = payload.and_then(|mut input| {
            let path = input.string()?;
            let owner = input.string()?;
            input.finish()?;
            Ok((path, owner))
        });
        spawn(
            async move {
                let (path, owner) = config?;
                let db = Database::open(PathBuf::from(path), owner).await?;
                Ok((vec![], Some(Handle(HandleValue::Database(Arc::new(db))))))
            },
            context,
            callback,
        );
        return;
    }

    let source = unsafe { handle(value) }.map(|handle| &handle.0);
    if operation == 5 {
        let observation = match source {
            Some(HandleValue::Observation(value)) => Ok((value.clone(), CancellationToken::new())),
            Some(HandleValue::ReplicaObservation(value, account)) => {
                Ok((value.clone(), account.clone()))
            }
            _ => Err(invalid()),
        };
        spawn(
            async move {
                let (observation, account) = observation?;
                let next = tokio::select! {
                    _ = account.cancelled() => None,
                    next = observation.next() => next?,
                };
                let Some(snapshot) = next else {
                    return Ok((vec![], None));
                };
                let mut output = Encoder(vec![]);
                output.snapshot(&snapshot)?;
                Ok((output.0, None))
            },
            context,
            callback,
        );
        return;
    }

    let db = match source {
        Some(HandleValue::Database(value)) => Ok(value.clone()),
        _ => Err(invalid()),
    };
    let statements = payload.and_then(|mut input| {
        let statements = input.statements()?;
        input.finish()?;
        Ok(statements)
    });
    spawn(
        async move {
            let db = db?;
            let statements = statements?;
            let cancel = CancellationToken::new();
            let mut output = Encoder(vec![]);
            match operation {
                1 if statements.len() == 1 => {
                    let rows = db
                        .query(statements.into_iter().next().unwrap(), cancel)
                        .await?;
                    output.snapshot(&[rows])?;
                }
                2 => output.snapshot(&db.read_snapshot(statements, cancel).await?)?,
                3 => {
                    let result = db.write_transaction(statements, cancel).await?;
                    output.0.extend(result.changed_rows.to_le_bytes());
                    output.snapshot(&result.results)?;
                }
                4 => {
                    let observation = db.watch(statements)?;
                    return Ok((
                        vec![],
                        Some(Handle(HandleValue::Observation(Arc::new(observation)))),
                    ));
                }
                _ => return Err(invalid()),
            }
            Ok((output.0, None))
        },
        context,
        callback,
    );
}

fn service_call(
    operation: i32,
    handle: Option<&HandleValue>,
    payload: Result<Decoder<'_>>,
    context: usize,
    callback: Callback,
) {
    let inputs = payload.and_then(|mut payload| {
        let mut fields = Vec::new();
        let count = match operation {
            6 => 8,
            7 | 46 | 47 => 2,
            8 | 9 | 15 | 18 | 22..=26 | 29 | 30 | 33 | 36 | 38 | 41 | 43 | 48 => 1,
            17 => 3,
            _ => 0,
        };
        for _ in 0..count {
            fields.push(payload.bytes()?.to_vec());
        }
        payload.finish()?;
        Ok(fields)
    });
    let client = match handle {
        Some(HandleValue::Service(client)) => Some(client.clone()),
        _ => None,
    };
    let replica = match handle {
        Some(HandleValue::Replica(value)) => Some(value.clone()),
        _ => None,
    };
    let watcher = match handle {
        Some(HandleValue::SyncStatus(observer, replica, stop)) => {
            Some((observer.clone(), replica.clone(), stop.clone()))
        }
        _ => None,
    };
    let profiles = match handle {
        Some(HandleValue::Profiles(value)) => Some(value.clone()),
        _ => None,
    };
    runtime().spawn(async move {
        let response = match inputs {
            Ok(_) if operation == 32 => read_status(watcher).await,
            Ok(fields) if matches!(operation, 14 | 16 | 26 | 34 | 35 | 41) => {
                run_managed(operation, client, &fields).await
            }
            Ok(_) if operation == 49 => next_profiles(profiles).await,
            Ok(fields) if matches!(operation, 15..=31 | 36 | 48) => {
                run_replica(operation, replica, &fields).await
            }
            Ok(fields) => run_service(operation, client, &fields).await,
            Err(error) => Err(ApiError::InvalidArgument(error.to_string()).into()),
        };
        let reply = match response {
            Ok((data, handle)) => raw_reply(0, data, handle),
            Err(failure) => raw_reply(
                7,
                serde_json::to_vec(&failure).expect("serializable error"),
                None,
            ),
        };
        callback(context, reply);
    });
}

async fn next_profiles(
    profiles: Option<Arc<pebble::sync::ProfileObservation>>,
) -> std::result::Result<(Vec<u8>, Option<Handle>), ServiceFailure> {
    let profiles = profiles
        .ok_or_else(|| ApiError::InvalidArgument("Expected a profile observation".into()))?;
    let snapshot = profiles.next().await?;
    let result = snapshot
        .as_ref()
        .map(serde_json::to_vec)
        .transpose()
        .map_err(|_| ApiError::Protocol)?
        .unwrap_or_default();
    Ok((result, None))
}

fn service_text(value: &[u8]) -> ApiResult<&str> {
    std::str::from_utf8(value).map_err(|_| ApiError::InvalidArgument("Expected UTF-8 input".into()))
}

async fn read_status(
    watcher: Option<(
        Arc<pebble::sync::StatusObserver>,
        Arc<SyncClient>,
        CancellationToken,
    )>,
) -> std::result::Result<(Vec<u8>, Option<Handle>), ServiceFailure> {
    let (observer, _replica, stop) =
        watcher.ok_or_else(|| ApiError::InvalidArgument("Expected a sync status handle".into()))?;
    let state = tokio::select! {
        _ = stop.cancelled() => return Ok((vec![], None)),
        result = observer.next() => result?,
    };
    let result = serde_json::json!({
        "syncEnabled": state.enabled,
        "connected": state.connection.connected, "retrying": state.connection.retrying,
        "error": state.connection.error, "running": state.connection.running,
        "queuedTransactions": state.queued.to_string(),
        "failedTransactions": state.rejected.to_string(), "latestRejection": state.latest_rejection,
    });
    Ok((
        serde_json::to_vec(&result).map_err(|_| ApiError::Protocol)?,
        None,
    ))
}

async fn run_managed(
    operation: i32,
    service: Option<Arc<HarmonyService>>,
    fields: &[Vec<u8>],
) -> std::result::Result<(Vec<u8>, Option<Handle>), ServiceFailure> {
    let service =
        service.ok_or_else(|| ApiError::InvalidArgument("Expected a client handle".into()))?;
    let client = &service.client;
    let data = match operation {
        14 => {
            let replica = Arc::new(SyncClient(client.replica().await?));
            return Ok((vec![], Some(Handle(HandleValue::Replica(replica)))));
        }
        16 => serde_json::to_vec(&SyncPublication::from(client.synchronize().await?))
            .map_err(|_| ApiError::Protocol)?,
        26 => {
            client.set_sync_enabled(fields[0] == b"1").await?;
            vec![]
        }
        34 | 35 => {
            client.set_foreground(operation == 34).await?;
            vec![]
        }
        41 => {
            client
                .set_streams(crate::service::parse_streams(&fields[0])?)
                .await?;
            vec![]
        }
        _ => unreachable!("managed operation"),
    };
    Ok((data, None))
}

async fn run_replica(
    operation: i32,
    replica: Option<Arc<SyncClient>>,
    fields: &[Vec<u8>],
) -> std::result::Result<(Vec<u8>, Option<Handle>), ServiceFailure> {
    fn size(input: &[u8]) -> ApiResult<u32> {
        Ok(u32::from_le_bytes(input.try_into().map_err(|_| {
            ApiError::InvalidArgument("Expected an unsigned limit".into())
        })?))
    }
    let replica =
        replica.ok_or_else(|| ApiError::InvalidArgument("Expected a replica handle".into()))?;
    let response = match operation {
        15 => {
            return Ok((
                replica.write(&fields[0]).await?.to_string().into_bytes(),
                None,
            ))
        }
        17 => {
            let collection = service_text(&fields[0])?.to_owned();
            let after = service_text(&fields[1])?;
            let rows = replica
                .rows(
                    collection,
                    (!after.is_empty()).then(|| after.to_owned()),
                    size(&fields[2])?,
                )
                .await?;
            serde_json::to_vec(&rows)
        }
        18 => serde_json::to_vec(&replica.upload_failures(size(&fields[0])?).await?),
        22 => return Ok((replica.mutate(&fields[0]).await?.into_bytes(), None)),
        23 => {
            let schema = serde_json::from_slice(&fields[0])
                .map_err(|_| ApiError::InvalidArgument("Invalid replica schema".into()))?;
            replica.replica.configure_schema(schema).await?;
            return Ok((vec![], None));
        }
        24 | 25 | 36 => {
            let mut input = Decoder(&fields[0]);
            let statements = input
                .statements()
                .map_err(pebble::sync::ReplicaError::from)?;
            input.finish().map_err(pebble::sync::ReplicaError::from)?;
            if operation == 36 {
                let number = replica.replica.write_sql(statements).await?;
                return Ok((number.0.to_string().into_bytes(), None));
            }
            if operation == 25 {
                let observation = replica.replica.watch(statements)?;
                let account = replica.replica.account_cancellation();
                return Ok((
                    vec![],
                    Some(Handle(HandleValue::ReplicaObservation(
                        Arc::new(observation),
                        account,
                    ))),
                ));
            }
            let mut output = Encoder(vec![]);
            output
                .snapshot(&replica.replica.query(statements).await?)
                .map_err(pebble::sync::ReplicaError::from)?;
            return Ok((output.0, None));
        }
        27 => serde_json::to_vec(&replica.replica.sync_enabled().await?),
        28 => {
            let observer = Arc::new(replica.driver.status()?);
            return Ok((
                vec![],
                Some(Handle(HandleValue::SyncStatus(
                    observer,
                    replica,
                    CancellationToken::new(),
                ))),
            ));
        }
        29 => return Ok((replica.profiles(&fields[0]).await?, None)),
        30 => {
            return Ok((
                replica
                    .profile_avatar(&fields[0])
                    .await?
                    .unwrap_or_default(),
                None,
            ))
        }
        48 => {
            let ids = serde_json::from_slice(&fields[0])
                .map_err(|_| ApiError::InvalidArgument("Expected user IDs".into()))?;
            let observer = Arc::new(replica.watch_profiles(ids)?);
            return Ok((vec![], Some(Handle(HandleValue::Profiles(observer)))));
        }
        _ => return Err(ApiError::InvalidArgument("Unknown replica operation".into()).into()),
    };
    Ok((response.map_err(|_| ApiError::Protocol)?, None))
}

async fn run_service(
    operation: i32,
    client: Option<Arc<HarmonyService>>,
    fields: &[Vec<u8>],
) -> std::result::Result<(Vec<u8>, Option<Handle>), ServiceFailure> {
    if operation == 6 {
        let config = Config {
            endpoint: service_text(&fields[0])?.to_owned(),
            environment: service_text(&fields[1])?.to_owned(),
            user_agent: service_text(&fields[2])?.to_owned(),
            accept_language: service_text(&fields[3])?.to_owned(),
            allow_insecure_http: fields[4] == b"1",
        };
        let client = PebbleClient::from_parts(
            config,
            &fields[5],
            ReplicaDirectory::Flat(service_text(&fields[6])?.into()),
            crate::service::parse_streams(&fields[7])?,
        )?;
        let changes = Arc::new(CredentialChanges(
            tokio::sync::watch::channel(Arc::new(CredentialChange::default())).0,
        ));
        client.service().set_session_store(changes.clone());
        return Ok((
            vec![],
            Some(Handle(HandleValue::Service(Arc::new(HarmonyService {
                client,
                changes,
                closed: CancellationToken::new(),
            })))),
        ));
    }
    let service =
        client.ok_or_else(|| ApiError::InvalidArgument("Expected a service handle".into()))?;
    let client = service.client.service();
    let data = match operation {
        7 => {
            client
                .call(Operation::named(service_text(&fields[0])?)?, &fields[1])
                .await?
        }
        8 => client.upload_avatar(&fields[0]).await?,
        9 => {
            client.restore_session(&fields[0])?;
            vec![]
        }
        10 => client.export_session()?.unwrap_or_default(),
        11 => {
            client.refresh_session().await?;
            vec![]
        }
        12 => {
            client.logout().await?;
            vec![]
        }
        13 => {
            client.clear_session();
            vec![]
        }
        33 => {
            let version: u64 = service_text(&fields[0])?
                .parse()
                .map_err(|_| ApiError::Protocol)?;
            let mut changes = service.changes.0.subscribe();
            let current = tokio::select! {
                _ = service.closed.cancelled() => return Ok((vec![], None)),
                result = changes.wait_for(|value| value.version > version) => result.map_err(|_| ApiError::Cancelled)?.clone(),
            };
            let mut output = current.version.to_le_bytes().to_vec();
            if let Some(data) = &current.data {
                output.extend_from_slice(data);
            }
            output
        }
        42 => client.current_user_json()?.unwrap_or_default(),
        43 => {
            let input = serde_json::from_slice(&fields[0])
                .map_err(|error| ApiError::InvalidArgument(error.to_string()))?;
            client.login(input).await?;
            vec![]
        }
        44 => {
            client.login_anonymously().await?;
            vec![]
        }
        45 => {
            serde_json::to_vec(&client.list_functions().await?).map_err(|_| ApiError::Protocol)?
        }
        46 => {
            let input = serde_json::from_slice(&fields[1])
                .map_err(|error| ApiError::InvalidArgument(error.to_string()))?;
            let result = client
                .invoke_function(service_text(&fields[0])?.into(), input)
                .await?;
            serde_json::to_vec(&result).map_err(|_| ApiError::Protocol)?
        }
        _ => return Err(ApiError::InvalidArgument("Unknown service operation".into()).into()),
    };
    Ok((data, None))
}

fn invalid() -> Error {
    Error::InvalidArgument("invalid native database request".into())
}

struct Decoder<'a>(&'a [u8]);

impl<'a> Decoder<'a> {
    fn take(&mut self, size: usize) -> Result<&'a [u8]> {
        let (value, remaining) = self.0.split_at_checked(size).ok_or_else(invalid)?;
        self.0 = remaining;
        Ok(value)
    }

    fn number<const N: usize>(&mut self) -> Result<[u8; N]> {
        self.take(N)?.try_into().map_err(|_| invalid())
    }

    fn count(&mut self) -> Result<usize> {
        let count = u32::from_le_bytes(self.number()?) as usize;
        if count > self.0.len() {
            return Err(invalid());
        }
        Ok(count)
    }

    fn bytes(&mut self) -> Result<&'a [u8]> {
        let len = self.count()?;
        self.take(len)
    }

    fn string(&mut self) -> Result<String> {
        String::from_utf8(self.bytes()?.to_vec()).map_err(|_| invalid())
    }

    fn statements(&mut self) -> Result<Vec<SqlStatement>> {
        (0..self.count()?)
            .map(|_| {
                let sql = self.string()?;
                let arguments = (0..self.count()?)
                    .map(|_| self.value())
                    .collect::<Result<_>>()?;
                Ok(SqlStatement { sql, arguments })
            })
            .collect()
    }

    fn value(&mut self) -> Result<Value> {
        match self.number::<1>()?[0] {
            0 => Ok(Value::Null),
            1 => Ok(Value::Integer(i64::from_le_bytes(self.number()?))),
            2 => Ok(Value::Real(f64::from_le_bytes(self.number()?))),
            3 => Ok(Value::Text(self.string()?)),
            4 => Ok(Value::Blob(self.bytes()?.to_vec())),
            _ => Err(invalid()),
        }
    }

    fn finish(self) -> Result<()> {
        if self.0.is_empty() {
            Ok(())
        } else {
            Err(invalid())
        }
    }
}

struct Encoder(Vec<u8>);

impl Encoder {
    fn count(&mut self, count: usize) -> Result<()> {
        let count = u32::try_from(count)
            .map_err(|_| Error::Database("native result is too large".into()))?;
        self.0.extend(count.to_le_bytes());
        Ok(())
    }

    fn bytes(&mut self, data: &[u8]) -> Result<()> {
        self.count(data.len())?;
        self.0.extend_from_slice(data);
        Ok(())
    }

    fn value(&mut self, value: &Value) -> Result<()> {
        match value {
            Value::Null => self.0.push(0),
            Value::Integer(value) => {
                self.0.push(1);
                self.0.extend(value.to_le_bytes());
            }
            Value::Real(value) => {
                self.0.push(2);
                self.0.extend(value.to_le_bytes());
            }
            Value::Text(value) => {
                self.0.push(3);
                self.bytes(value.as_bytes())?;
            }
            Value::Blob(value) => {
                self.0.push(4);
                self.bytes(value)?;
            }
        }
        Ok(())
    }

    fn snapshot(&mut self, snapshot: &[RowSet]) -> Result<()> {
        self.count(snapshot.len())?;
        for result in snapshot {
            self.count(result.columns.len())?;
            for column in &result.columns {
                self.bytes(column.as_bytes())?;
            }
            self.count(result.rows.len())?;
            for row in &result.rows {
                for value in row {
                    self.value(value)?;
                }
            }
        }
        Ok(())
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::sync::mpsc::{self, SyncSender};
    use std::time::Duration;

    type Response = (i32, Vec<u8>, usize);

    extern "C" fn receive(context: usize, reply: Reply) {
        let receiver = unsafe { Box::from_raw(context as *mut SyncSender<Response>) };
        let data = if reply.len == 0 {
            Vec::new()
        } else {
            unsafe { Box::from_raw(ptr::slice_from_raw_parts_mut(reply.data, reply.len)) }
                .into_vec()
        };
        receiver
            .send((reply.status, data, reply.handle as usize))
            .unwrap();
    }

    fn call(operation: i32, value: usize, input: Encoder) -> Response {
        let (send, receive_rx) = mpsc::sync_channel::<Response>(1);
        unsafe {
            pebble_call(
                operation,
                value as *mut c_void,
                input.0.as_ptr(),
                input.0.len(),
                Box::into_raw(Box::new(send)) as usize,
                receive,
            );
        }
        receive_rx.recv_timeout(Duration::from_secs(3)).unwrap()
    }

    fn fields(values: &[&[u8]]) -> Encoder {
        let mut input = Encoder(vec![]);
        for value in values {
            input.bytes(value).unwrap();
        }
        input
    }

    #[test]
    fn managed_profile_observers_are_scoped_to_the_session() {
        let directory = tempfile::tempdir().unwrap();
        let open = fields(&[
            b"https://example.test",
            b"development",
            b"Pebble Test",
            b"en",
            b"0",
            b"",
            directory.path().to_str().unwrap().as_bytes(),
            b"",
        ]);
        let (status, _, service) = call(6, 0, open);
        assert_eq!(status, 0);
        assert_ne!(service, 0);

        let credentials = serde_json::to_vec(&serde_json::json!({
            "access_token": "test", "refresh_token": "test", "session_id": "demo-session",
            "key_id": "test", "signing_key": "MDEyMzQ1Njc4OTAxMjM0NTY3ODkwMTIzNDU2Nzg5MDE",
            "expires_at": 1, "record": { "id": "alice", "collectionId": "users", "name": "Alice" },
        }))
        .unwrap();
        assert_eq!(call(9, service, fields(&[&credentials])).0, 0);
        let (status, _, replica) = call(14, service, fields(&[]));
        assert_eq!(status, 0);
        let (status, _, profile_observer) = call(48, replica, fields(&[br#"["alice"]"#]));
        assert_eq!(status, 0);
        assert_eq!(
            call(49, profile_observer, fields(&[])),
            (0, b"{}".to_vec(), 0)
        );
        unsafe {
            pebble_close_handle(service as *mut c_void);
        }
        assert_eq!(call(49, profile_observer, fields(&[])), (0, vec![], 0));
        for handle in [profile_observer, replica, service] {
            unsafe {
                pebble_release_handle(handle as *mut c_void);
            }
        }
    }

    #[test]
    fn native_library_preserves_wide_values_and_closes_handles() {
        let directory = tempfile::tempdir().unwrap();
        let path = directory.path().join("test.sqlite");
        let mut config = Encoder(vec![]);
        config.bytes(path.to_str().unwrap().as_bytes()).unwrap();
        config.bytes(b"test").unwrap();
        let (status, _, db) = call(0, 0, config);
        assert_eq!(status, 0);
        assert_ne!(db, 0);

        let mut query = Encoder(vec![]);
        query.count(1).unwrap();
        query.bytes(b"SELECT ? AS large, ? AS bytes").unwrap();
        query.count(2).unwrap();
        query.value(&Value::Integer(i64::MAX)).unwrap();
        query.value(&Value::Blob(vec![0, 255])).unwrap();
        let (status, result, _) = call(1, db, query);
        assert_eq!(status, 0);
        let mut decoder = Decoder(&result);
        assert_eq!(decoder.count().unwrap(), 1);
        assert_eq!(decoder.count().unwrap(), 2);
        assert_eq!(decoder.string().unwrap(), "large");
        assert_eq!(decoder.string().unwrap(), "bytes");
        assert_eq!(decoder.count().unwrap(), 1);
        assert_eq!(decoder.value().unwrap(), Value::Integer(i64::MAX));
        assert_eq!(decoder.value().unwrap(), Value::Blob(vec![0, 255]));
        decoder.finish().unwrap();

        unsafe {
            pebble_close_handle(db as *mut c_void);
            pebble_release_handle(db as *mut c_void);
        }
    }
}
