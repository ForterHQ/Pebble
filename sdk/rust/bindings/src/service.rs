use pebble::service::ApiError;
use pebble::sync::{Action, ProfileObservation, Publication, ReplicaError, Streams};
use pebble::ActiveReplica;
use std::sync::Arc;

pub(crate) struct SyncClient(pub(crate) Arc<ActiveReplica>);

impl std::ops::Deref for SyncClient {
    type Target = ActiveReplica;

    fn deref(&self) -> &Self::Target {
        &self.0
    }
}

impl SyncClient {
    pub(crate) fn watch_profiles(
        &self,
        ids: Vec<String>,
    ) -> Result<ProfileObservation, ReplicaError> {
        self.replica.watch_profiles(self.transport.clone(), ids)
    }

    pub(crate) async fn profiles(&self, input: &[u8]) -> Result<Vec<u8>, ReplicaError> {
        #[derive(serde::Deserialize)]
        struct Input {
            ids: Vec<String>,
            policy: pebble::sync::ProfilePolicy,
        }
        let request: Input = serde_json::from_slice(input)
            .map_err(|_| invalid_sync_input("Invalid profile lookup"))?;
        let response = self
            .replica
            .profiles(&self.transport, request.ids, request.policy)
            .await?;
        Ok(serde_json::to_vec(&response).map_err(|_| ApiError::Protocol)?)
    }

    pub(crate) async fn profile_avatar(
        &self,
        input: &[u8],
    ) -> Result<Option<Vec<u8>>, ReplicaError> {
        #[derive(serde::Deserialize)]
        struct Input {
            id: String,
            version: String,
            policy: pebble::sync::ProfilePolicy,
        }
        let request: Input = serde_json::from_slice(input)
            .map_err(|_| invalid_sync_input("Invalid avatar lookup"))?;
        self.replica
            .profile_avatar(&self.transport, request.id, request.version, request.policy)
            .await
    }

    pub(crate) async fn mutate(&self, input: &[u8]) -> Result<String, ReplicaError> {
        #[derive(serde::Deserialize)]
        struct Edit {
            action: Action,
            collection: String,
            row_id: Option<String>,
            values: Option<serde_json::Map<String, serde_json::Value>>,
        }
        let edit: Edit =
            serde_json::from_slice(input).map_err(|_| invalid_sync_input("Invalid mutation"))?;
        self.replica
            .mutate(edit.action, edit.collection, edit.row_id, edit.values)
            .await
    }

    pub(crate) async fn write(&self, input: &[u8]) -> Result<i64, ReplicaError> {
        let edits = serde_json::from_slice(input)
            .map_err(|_| invalid_sync_input("Expected a JSON array of mutations"))?;
        Ok(self.replica.write(edits).await?.0)
    }

    pub(crate) async fn rows(
        &self,
        collection: String,
        after: Option<String>,
        limit: u32,
    ) -> Result<Vec<SyncRow>, ReplicaError> {
        let rows = self.replica.rows(collection, after, limit).await?;
        Ok(rows
            .into_iter()
            .map(|row| SyncRow {
                id: row.id,
                values_json: row.values_json,
            })
            .collect())
    }

    pub(crate) async fn upload_failures(
        &self,
        limit: u32,
    ) -> Result<Vec<SyncFailure>, ReplicaError> {
        let failures = self.replica.upload_failures(limit).await?;
        failures
            .into_iter()
            .map(|failure| {
                let request_json =
                    String::from_utf8(failure.request_json).map_err(|_| ApiError::Protocol)?;
                Ok(SyncFailure {
                    transaction: failure.transaction.0.to_string(),
                    code: failure.code,
                    message: failure.message,
                    request_json,
                    fields_json: failure.fields_json,
                })
            })
            .collect()
    }
}

pub(crate) fn parse_streams(input: &[u8]) -> Result<Streams, ReplicaError> {
    if input.is_empty() {
        Ok(Streams::default())
    } else {
        serde_json::from_slice(input)
            .map_err(|_| invalid_sync_input("Invalid sync stream configuration"))
    }
}

fn invalid_sync_input(message: &str) -> ReplicaError {
    ApiError::InvalidArgument(message.to_owned()).into()
}

#[cfg_attr(feature = "mobile", derive(uniffi::Record))]
#[cfg_attr(
    feature = "harmony",
    derive(serde::Serialize),
    serde(rename_all = "camelCase")
)]
pub struct SyncRow {
    pub id: String,
    pub values_json: String,
}

#[cfg_attr(feature = "mobile", derive(uniffi::Record))]
#[cfg_attr(
    feature = "harmony",
    derive(serde::Serialize),
    serde(rename_all = "camelCase")
)]
pub struct SyncFailure {
    pub transaction: String,
    pub code: String,
    pub message: String,
    pub request_json: String,
    pub fields_json: String,
}

#[cfg_attr(feature = "mobile", derive(uniffi::Record))]
#[cfg_attr(
    feature = "harmony",
    derive(serde::Serialize),
    serde(rename_all = "camelCase")
)]
pub struct SyncPublication {
    pub revision: String,
    pub accepted_write: Option<String>,
}

impl From<Publication> for SyncPublication {
    fn from(value: Publication) -> Self {
        Self {
            revision: value.revision.0.to_string(),
            accepted_write: value.accepted_write.map(|counter| counter.0.to_string()),
        }
    }
}

#[cfg_attr(feature = "mobile", derive(uniffi::Record))]
#[cfg_attr(feature = "harmony", derive(serde::Serialize))]
#[derive(Debug)]
pub struct ServiceFailure {
    pub code: String,
    pub message: String,
    pub status: u16,
    pub retry_after: Option<u64>,
    pub request_id: Option<String>,
    pub fields_json: String,
}

impl From<ApiError> for ServiceFailure {
    fn from(error: ApiError) -> Self {
        if let ApiError::Http {
            code,
            message,
            status,
            retry_after,
            request_id,
            fields_json,
        } = error
        {
            return Self {
                code,
                message,
                status,
                retry_after,
                request_id,
                fields_json,
            };
        }
        let code = match error {
            ApiError::InvalidArgument(_) => "INVALID_ARGUMENT",
            ApiError::Network => "NETWORK",
            ApiError::Timeout => "TIMEOUT",
            ApiError::Protocol => "INVALID_RESPONSE",
            ApiError::ResponseTooLarge => "RESPONSE_TOO_LARGE",
            ApiError::AccountMismatch => "ACCOUNT_MISMATCH",
            ApiError::Cancelled => "CANCELLED",
            ApiError::Http { .. } => unreachable!(),
        };
        Self {
            code: code.to_owned(),
            message: error.to_string(),
            status: 0,
            retry_after: None,
            request_id: None,
            fields_json: "[]".to_owned(),
        }
    }
}

impl From<ReplicaError> for ServiceFailure {
    fn from(error: ReplicaError) -> Self {
        let code = match error {
            ReplicaError::Service(error) => return error.into(),
            ReplicaError::Store(pebble::Error::AccountMismatch) => "ACCOUNT_MISMATCH",
            ReplicaError::Store(pebble::Error::UnsupportedFormat) => "UNSUPPORTED_FORMAT",
            ReplicaError::Store(pebble::Error::InvalidArgument(_)) => "INVALID_ARGUMENT",
            ReplicaError::Store(_) => "DATABASE",
            ReplicaError::Busy => "BUSY",
            ReplicaError::Checksum => "CHECKSUM",
            ReplicaError::Disconnected => "DISCONNECTED",
        };
        Self {
            code: code.to_owned(),
            message: error.to_string(),
            status: 0,
            retry_after: None,
            request_id: None,
            fields_json: "[]".to_owned(),
        }
    }
}

#[cfg(feature = "mobile")]
pub mod mobile {
    use pebble::{
        runtime,
        service::{ApiError, ApiResult, Config, Operation},
        PebbleClient, ReplicaDirectory,
    };
    use std::{future::Future, sync::Arc};
    use tokio_util::task::AbortOnDropHandle;

    use super::SyncClient;
    use crate::mobile::{lift, lower, SqlObservation, SqlRowSet, SqlStatement};

    use pebble::service::{CloudMethod, LoginInput};

    #[uniffi::remote(Record)]
    pub struct LoginInput {
        pub channel: String,
        pub target: String,
        pub password: String,
    }

    #[uniffi::remote(Record)]
    pub struct CloudMethod {
        pub name: String,
        pub description: Option<String>,
        pub auth: String,
        pub module: String,
    }

    #[uniffi::export(with_foreign)]
    pub trait SessionListener: Send + Sync {
        fn credentials_changed(&self, credentials: Option<Vec<u8>>);
    }

    use pebble::core::installation::Storage;

    #[derive(uniffi::Enum)]
    pub enum StorageRead {
        Missing,
        Data { bytes: Vec<u8> },
        Failed { reason: String },
    }

    #[uniffi::export(with_foreign)]
    pub trait PlatformStorage: Send + Sync {
        fn read(&self, key: String) -> StorageRead;
        fn write(&self, key: String, bytes: Option<Vec<u8>>) -> Option<String>;
    }

    struct StorageAdapter(Arc<dyn PlatformStorage>);
    impl Storage for StorageAdapter {
        fn read(&self, key: &str) -> Result<Option<Vec<u8>>, String> {
            match self.0.read(key.into()) {
                StorageRead::Missing => Ok(None),
                StorageRead::Data { bytes } => Ok(Some(bytes)),
                StorageRead::Failed { reason } => Err(reason),
            }
        }
        fn write(&self, key: &str, bytes: Option<&[u8]>) -> Result<(), String> {
            match self.0.write(key.into(), bytes.map(Vec::from)) {
                None => Ok(()),
                Some(error) => Err(error),
            }
        }
    }
    struct HostStore(Arc<dyn SessionListener>);
    impl pebble::service::SessionStore for HostStore {
        fn changed(&self, credentials: Option<Vec<u8>>) {
            self.0.credentials_changed(credentials);
        }
    }

    #[derive(uniffi::Record)]
    pub struct ReplicaStatus {
        pub sync_enabled: bool,
        pub running: bool,
        pub connected: bool,
        pub retrying: bool,
        pub error: Option<String>,
        pub queued_transactions: i64,
        pub failed_transactions: i64,
        pub latest_rejection: Option<String>,
        pub synced_at: Option<u64>,
    }

    #[derive(uniffi::Object)]
    pub struct ReplicaStatusObservation {
        observation: Arc<pebble::sync::StatusObserver>,
    }

    #[uniffi::export]
    impl ReplicaStatusObservation {
        pub async fn next(&self) -> Result<ReplicaStatus, ServiceError> {
            let observation = self.observation.clone();
            run_sync(async move {
                let state = observation.next().await?;
                Ok(ReplicaStatus {
                    sync_enabled: state.enabled,
                    running: state.connection.running,
                    connected: state.connection.connected,
                    retrying: state.connection.retrying,
                    error: state.connection.error,
                    queued_transactions: state.queued,
                    failed_transactions: state.rejected,
                    latest_rejection: state.latest_rejection,
                    synced_at: state.connection.synced_at,
                })
            })
            .await
        }
    }
    pub use super::{ServiceFailure, SyncFailure, SyncPublication, SyncRow};

    #[derive(uniffi::Object)]
    pub struct UserProfileObservation(Arc<pebble::sync::ProfileObservation>);

    #[uniffi::export]
    impl UserProfileObservation {
        pub async fn next(&self) -> Result<Option<Vec<u8>>, ServiceError> {
            let observation = self.0.clone();
            run_sync(async move {
                observation
                    .next()
                    .await?
                    .as_ref()
                    .map(|items| serde_json::to_vec(items).map_err(|_| ApiError::Protocol.into()))
                    .transpose()
            })
            .await
        }

        pub fn cancel(&self) {
            self.0.cancel();
        }
    }

    #[derive(Debug, uniffi::Error, thiserror::Error)]
    pub enum ServiceError {
        #[error("{}", failure.message)]
        Request { failure: ServiceFailure },
    }

    impl From<ApiError> for ServiceError {
        fn from(error: ApiError) -> Self {
            Self::Request {
                failure: error.into(),
            }
        }
    }

    #[derive(uniffi::Object)]
    pub struct LiveProfileObservation(pebble::service::LiveProfiles);

    #[uniffi::export]
    impl LiveProfileObservation {
        pub async fn next(&self) -> Option<Vec<u8>> {
            self.0.next().await
        }

        pub fn cancel(&self) {
            self.0.cancel();
        }
    }

    use pebble::auth::{Destination, OtpChallenge, OtpPurpose};

    #[uniffi::remote(Enum)]
    pub enum OtpPurpose {
        SignIn,
        SignUp,
        Recovery,
        LinkIdentity,
        Reauthentication,
    }

    #[derive(uniffi::Object)]
    pub struct Verification(OtpChallenge);

    #[derive(uniffi::Object)]
    pub struct Authorization(pebble::auth::OAuthChallenge);

    #[uniffi::export]
    impl Authorization {
        pub fn request(&self) -> Vec<u8> {
            self.0.request.clone()
        }
    }

    #[uniffi::export]
    impl Verification {
        pub fn expires_at(&self) -> i64 {
            self.0.info.expires_at
        }
        pub fn retry_after(&self) -> u32 {
            self.0.info.retry_after
        }
        pub fn masked_destination(&self) -> String {
            self.0.info.masked_destination.clone()
        }
    }

    #[derive(uniffi::Object)]
    pub struct PebbleService {
        client: Arc<PebbleClient>,
    }

    #[uniffi::export]
    impl PebbleService {
        #[uniffi::constructor]
        pub async fn open(
            endpoint: String,
            environment: String,
            user_agent: String,
            accept_language: String,
            allow_insecure_http: bool,
            device_json: Vec<u8>,
            database_directory: String,
            streams_json: Vec<u8>,
        ) -> Result<Arc<Self>, ServiceError> {
            run_sync(async move {
                let config = Config {
                    endpoint,
                    environment,
                    user_agent,
                    accept_language,
                    allow_insecure_http,
                };
                let client = PebbleClient::from_parts(
                    config,
                    &device_json,
                    ReplicaDirectory::Mobile(database_directory.into()),
                    super::parse_streams(&streams_json)?,
                )?;
                Ok(Arc::new(Self { client }))
            })
            .await
        }

        #[uniffi::constructor]
        pub async fn open_configured(
            endpoint: String,
            environment: String,
            accept_language: String,
            device_json: Vec<u8>,
            database_directory: String,
            streams_json: Vec<u8>,
            schema: Vec<u8>,
            enabled_by_default: bool,
            storage: Arc<dyn PlatformStorage>,
        ) -> Result<Arc<Self>, ServiceError> {
            run_sync(async move {
                let config = Config {
                    endpoint,
                    allow_insecure_http: environment == "development",
                    environment,
                    user_agent: "Pebble/3".into(),
                    accept_language,
                };
                let schema: pebble::sync::Schema =
                    serde_json::from_slice(&schema).map_err(|error| {
                        ApiError::InvalidArgument(format!("同步 Schema 无效：{error}"))
                    })?;
                let options = pebble::Options {
                    config,
                    directory: database_directory.into(),
                    schema,
                    enabled_by_default,
                    streams: super::parse_streams(&streams_json)?,
                };
                let platform = pebble::Platform {
                    information: serde_json::from_slice(&device_json)
                        .map_err(|_| ApiError::Protocol)?,
                    storage: Arc::new(StorageAdapter(storage)),
                    listener: None,
                };
                let client = PebbleClient::open(options, platform).await?;
                Ok(Arc::new(Self { client }))
            })
            .await
        }

        pub async fn flush_session(&self) -> Result<(), ServiceError> {
            let client = self.client.clone();
            run(async move { client.flush_session().await }).await
        }

        pub async fn begin_oauth(
            &self,
            provider: String,
            binding: bool,
        ) -> Result<Arc<Authorization>, ServiceError> {
            let client = self.client.clone();
            run(async move {
                Ok(Arc::new(Authorization(
                    client.auth().begin_oauth(&provider, binding).await?,
                )))
            })
            .await
        }

        pub async fn finish_oauth(
            &self,
            authorization: Arc<Authorization>,
            code: String,
            state: String,
        ) -> Result<Vec<u8>, ServiceError> {
            let client = self.client.clone();
            run(async move {
                client
                    .auth()
                    .finish_oauth(&authorization.0, pebble::auth::OAuthResult { code, state })
                    .await
            })
            .await
        }

        pub async fn send_otp(
            &self,
            email: Option<String>,
            phone: Option<String>,
            purpose: OtpPurpose,
            locale: String,
            region: String,
        ) -> Result<Arc<Verification>, ServiceError> {
            let client = self.client.clone();
            run(async move {
                let target = match (email, phone) {
                    (Some(value), None) => Destination::Email(value),
                    (None, Some(value)) => Destination::Phone(value),
                    _ => return Err(ApiError::InvalidArgument("请选择一个验证码接收方式".into())),
                };
                let challenge = client
                    .auth()
                    .send_localized_otp(target, purpose, &locale, &region)
                    .await?;
                Ok(Arc::new(Verification(challenge)))
            })
            .await
        }

        pub async fn finish_otp(
            &self,
            challenge: Arc<Verification>,
            purpose: OtpPurpose,
            code: String,
            password: Option<String>,
            name: Option<String>,
        ) -> Result<Vec<u8>, ServiceError> {
            let client = self.client.clone();
            run(async move {
                let auth = client.auth();
                let c = &challenge.0;
                match purpose {
                    OtpPurpose::SignIn => auth.verify_otp(c, &code).await,
                    OtpPurpose::SignUp => {
                        auth.sign_up(c, &code, password.as_deref(), name.as_deref())
                            .await
                    }
                    OtpPurpose::Recovery => {
                        auth.reset_password(c, &code, password.as_deref().unwrap_or_default())
                            .await
                    }
                    OtpPurpose::LinkIdentity => auth.link_identity(c, &code).await,
                    OtpPurpose::Reauthentication => auth.reauthenticate(c, &code).await,
                }
            })
            .await
        }

        pub async fn login(&self, input: LoginInput) -> Result<(), ServiceError> {
            let client = self.client.clone();
            run(async move { client.service().login(input).await }).await
        }

        pub async fn login_anonymously(&self) -> Result<(), ServiceError> {
            let client = self.client.clone();
            run(async move { client.service().login_anonymously().await }).await
        }

        pub async fn list_functions(&self) -> Result<Vec<CloudMethod>, ServiceError> {
            let client = self.client.clone();
            run(async move { client.functions().list().await }).await
        }

        pub async fn invoke_function(
            &self,
            name: String,
            input: Vec<u8>,
        ) -> Result<Vec<u8>, ServiceError> {
            let client = self.client.clone();
            run(async move {
                let input = serde_json::from_slice(&input)
                    .map_err(|error| ApiError::InvalidArgument(error.to_string()))?;
                let result = client.functions().invoke(&name, input).await?;
                serde_json::to_vec(&result).map_err(|_| ApiError::Protocol)
            })
            .await
        }

        pub async fn call(
            &self,
            operation: String,
            input: Vec<u8>,
        ) -> Result<Vec<u8>, ServiceError> {
            let client = self.client.clone();
            run(async move {
                client
                    .service()
                    .call(Operation::named(&operation)?, &input)
                    .await
            })
            .await
        }

        pub async fn update_profile(
            &self,
            name: Option<String>,
            extra: Vec<u8>,
        ) -> Result<(), ServiceError> {
            let client = self.client.clone();
            run(async move {
                let extra = serde_json::from_slice(&extra)
                    .map_err(|_| ApiError::InvalidArgument("扩展资料必须是对象".into()))?;
                client
                    .auth()
                    .update_user(pebble::auth::UserUpdate::Profile { name, extra })
                    .await?;
                Ok(())
            })
            .await
        }

        pub async fn upload_avatar(&self, jpeg: Vec<u8>) -> Result<Vec<u8>, ServiceError> {
            let client = self.client.clone();
            run(async move {
                client
                    .auth()
                    .update_user(pebble::auth::UserUpdate::Avatar(jpeg))
                    .await
            })
            .await
        }

        pub fn set_session_listener(&self, listener: Arc<dyn SessionListener>) {
            self.client.observe_session(Arc::new(HostStore(listener)));
        }

        pub fn restore_session(&self, credentials: Vec<u8>) -> Result<(), ServiceError> {
            Ok(self.client.service().restore_session(&credentials)?)
        }

        pub fn sign_out_reason(&self) -> Option<String> {
            self.client.service().sign_out_reason()
        }
        pub fn current_generation(&self) -> Option<u64> {
            self.client.service().current_generation()
        }
        pub fn current_user(&self) -> Result<Option<Vec<u8>>, ServiceError> {
            Ok(self.client.service().current_user_json()?)
        }

        pub async fn open_local(
            &self,
            generation: Option<u64>,
            schema: Vec<u8>,
        ) -> Result<Arc<crate::mobile::LocalDatabaseHandle>, ServiceError> {
            let client = self.client.clone();
            run_sync(async move {
                let schema = serde_json::from_slice(&schema)
                    .map_err(|e| ApiError::InvalidArgument(format!("本地表定义无效：{e}")))?;
                let local = client.local_store();
                let database = match generation {
                    Some(generation) => local.account(generation, schema).await?,
                    None => local.device(schema).await?,
                };
                Ok(Arc::new(crate::mobile::LocalDatabaseHandle { database }))
            })
            .await
        }

        pub fn live_profiles(
            &self,
            ids: Vec<String>,
            generation: u64,
        ) -> Result<Arc<LiveProfileObservation>, ServiceError> {
            Ok(Arc::new(LiveProfileObservation(
                self.client.users().watch(ids, generation)?,
            )))
        }

        pub fn export_session(&self) -> Result<Option<Vec<u8>>, ServiceError> {
            Ok(self.client.service().export_session()?)
        }

        pub fn clear_session(&self) {
            self.client.service().clear_session();
        }

        pub async fn refresh_session(&self) -> Result<(), ServiceError> {
            let client = self.client.clone();
            run(async move { client.service().refresh_session().await }).await
        }

        pub async fn logout(&self) -> Result<(), ServiceError> {
            let client = self.client.clone();
            run(async move { client.service().logout().await }).await
        }

        pub async fn active_replica(&self) -> Result<Arc<PebbleReplica>, ServiceError> {
            let client = self.client.clone();
            run_sync(async move {
                Ok(Arc::new(PebbleReplica {
                    sync: Arc::new(SyncClient(client.replica().await?)),
                }))
            })
            .await
        }

        pub async fn replica_for(
            &self,
            generation: u64,
        ) -> Result<Arc<PebbleReplica>, ServiceError> {
            let client = self.client.clone();
            run_sync(async move {
                Ok(Arc::new(PebbleReplica {
                    sync: Arc::new(SyncClient(client.replica_for(generation).await?)),
                }))
            })
            .await
        }

        pub async fn set_foreground(&self, active: bool) -> Result<(), ServiceError> {
            let client = self.client.clone();
            run_sync(async move { client.set_foreground(active).await }).await
        }

        pub async fn set_sync_enabled(&self, enabled: bool) -> Result<(), ServiceError> {
            let client = self.client.clone();
            run_sync(async move { client.set_sync_enabled(enabled).await }).await
        }

        pub async fn subscriptions(&self) -> Result<Vec<u8>, ServiceError> {
            let client = self.client.clone();
            run(async move {
                serde_json::to_vec(&client.subscriptions().await).map_err(|_| ApiError::Protocol)
            })
            .await
        }
        pub async fn set_subscriptions(&self, streams: Vec<u8>) -> Result<(), ServiceError> {
            let client = self.client.clone();
            run_sync(async move { client.set_streams(super::parse_streams(&streams)?).await }).await
        }

        pub async fn retry_failed_writes(&self) -> Result<(), ServiceError> {
            let client = self.client.clone();
            run_sync(async move {
                client.retry_failed_writes().await?;
                Ok(())
            })
            .await
        }
        pub async fn synchronize(&self) -> Result<SyncPublication, ServiceError> {
            let client = self.client.clone();
            run_sync(async move { Ok(client.synchronize().await?.into()) }).await
        }

        pub async fn synchronize_with_report(&self) -> Result<SyncCheckpoint, ServiceError> {
            let client = self.client.clone();
            run_sync(async move {
                let (checkpoint, confirmed, rejected) = client.synchronize_with_report().await?;
                Ok(SyncCheckpoint {
                    checkpoint: checkpoint.into(),
                    confirmed,
                    rejected,
                })
            })
            .await
        }

        pub fn shutdown(&self) {
            self.client.close();
        }
    }

    #[derive(uniffi::Record)]
    pub struct SyncCheckpoint {
        pub checkpoint: SyncPublication,
        pub confirmed: Vec<i64>,
        pub rejected: Vec<i64>,
    }

    #[derive(uniffi::Enum)]
    pub enum DataStep {
        Sql { statement: SqlStatement },
        Query { plan: Vec<u8> },
    }

    pub(crate) fn lower_steps(steps: Vec<DataStep>) -> pebble::Result<Vec<pebble::query::Step>> {
        steps
            .into_iter()
            .map(|step| match step {
                DataStep::Sql { statement } => Ok(pebble::query::Step::Sql(statement.into())),
                DataStep::Query { plan } => serde_json::from_slice(&plan)
                    .map(pebble::query::Step::Query)
                    .map_err(|error| pebble::Error::InvalidArgument(error.to_string())),
            })
            .collect()
    }

    #[derive(uniffi::Record)]
    pub struct WriteReceipt {
        pub transaction: i64,
        pub changed_rows: u64,
        pub results: Vec<SqlRowSet>,
    }

    #[derive(uniffi::Record)]
    pub struct AssetSource {
        pub name: String,
        pub data: Option<Vec<u8>>,
        pub path: Option<String>,
    }

    #[derive(uniffi::Object)]
    pub struct PebbleReplica {
        pub(crate) sync: Arc<SyncClient>,
    }

    #[uniffi::export]
    impl PebbleReplica {
        pub async fn write_steps(
            &self,
            steps: Vec<DataStep>,
            cancel: Arc<crate::mobile::SqlCancellation>,
        ) -> Result<WriteReceipt, ServiceError> {
            self.write_asset_steps(steps, cancel, Vec::new()).await
        }

        pub async fn asset_transfers(&self) -> Result<Vec<u8>, ServiceError> {
            let sync = self.sync.clone();
            run_sync(async move { sync.replica.asset_transfers().await }).await
        }

        pub async fn resolve_model_conflict(
            &self,
            transaction: i64,
            keep_local: bool,
        ) -> Result<i64, ServiceError> {
            let sync = self.sync.clone();
            run_sync(async move {
                sync.replica
                    .resolve_model_conflict(transaction, keep_local)
                    .await
            })
            .await
        }

        pub async fn resolve_failed_assets(
            &self,
            transaction: i64,
            retry: bool,
        ) -> Result<i64, ServiceError> {
            let sync = self.sync.clone();
            run_sync(async move { sync.replica.resolve_failed_assets(transaction, retry).await })
                .await
        }

        pub async fn asset_info(&self, ids: Vec<String>) -> Result<Vec<u8>, ServiceError> {
            let sync = self.sync.clone();
            run_sync(async move { sync.replica.asset_info(&sync.transport, ids).await }).await
        }

        pub async fn write_asset_steps(
            &self,
            steps: Vec<DataStep>,
            cancel: Arc<crate::mobile::SqlCancellation>,
            assets: Vec<AssetSource>,
        ) -> Result<WriteReceipt, ServiceError> {
            let sync = self.sync.clone();
            run_sync(async move {
                let inputs = assets
                    .into_iter()
                    .map(|a| pebble::sync::AssetInput {
                        name: a.name,
                        data: a.data,
                        path: a.path,
                    })
                    .collect();
                let mut steps = lower_steps(steps)?;
                sync.transport.bind_steps(&mut steps);
                let (transaction, write) = sync
                    .replica
                    .write_asset_rows(steps, cancel.token.clone(), inputs)
                    .await?;
                Ok(WriteReceipt {
                    transaction: transaction.0,
                    changed_rows: write.changed_rows,
                    results: lift(write.results),
                })
            })
            .await
        }

        pub fn watch_profiles(
            &self,
            ids: Vec<String>,
        ) -> Result<Arc<UserProfileObservation>, ServiceError> {
            let observation =
                self.sync
                    .watch_profiles(ids)
                    .map_err(|error| ServiceError::Request {
                        failure: error.into(),
                    })?;
            Ok(Arc::new(UserProfileObservation(Arc::new(observation))))
        }

        pub async fn profiles(&self, input: Vec<u8>) -> Result<Vec<u8>, ServiceError> {
            let sync = self.sync.clone();
            run_sync(async move { sync.profiles(&input).await }).await
        }

        pub async fn profile_avatar(
            &self,
            input: Vec<u8>,
        ) -> Result<Option<Vec<u8>>, ServiceError> {
            let sync = self.sync.clone();
            run_sync(async move { sync.profile_avatar(&input).await }).await
        }

        pub async fn sync_enabled(&self) -> Result<bool, ServiceError> {
            let sync = self.sync.clone();
            run_sync(async move { sync.replica.sync_enabled().await }).await
        }

        pub fn status_observation(&self) -> Result<Arc<ReplicaStatusObservation>, ServiceError> {
            let observation = self
                .sync
                .driver
                .status()
                .map_err(|error| ServiceError::Request {
                    failure: error.into(),
                })?;
            Ok(Arc::new(ReplicaStatusObservation {
                observation: Arc::new(observation),
            }))
        }

        pub async fn configure_schema(&self, schema_json: Vec<u8>) -> Result<(), ServiceError> {
            let sync = self.sync.clone();
            run_sync(async move {
                let schema = serde_json::from_slice(&schema_json)
                    .map_err(|_| super::invalid_sync_input("Invalid replica schema"))?;
                sync.replica.configure_schema(schema).await
            })
            .await
        }

        pub async fn write_transaction(
            &self,
            statements: Vec<SqlStatement>,
        ) -> Result<String, ServiceError> {
            let sync = self.sync.clone();
            run_sync(async move {
                Ok(sync
                    .replica
                    .write_sql(lower(statements))
                    .await?
                    .0
                    .to_string())
            })
            .await
        }

        pub async fn query_snapshot(
            &self,
            statements: Vec<SqlStatement>,
        ) -> Result<Vec<SqlRowSet>, ServiceError> {
            let sync = self.sync.clone();
            run_sync(async move { Ok(lift(sync.replica.query(lower(statements)).await?)) }).await
        }

        pub fn watch_snapshot(
            &self,
            statements: Vec<SqlStatement>,
        ) -> Result<Arc<SqlObservation>, ServiceError> {
            let observation = self
                .sync
                .replica
                .watch(lower(statements))
                .map_err(|error| ServiceError::Request {
                    failure: error.into(),
                })?;
            Ok(Arc::new(SqlObservation {
                observation,
                account: self.sync.replica.account_cancellation(),
            }))
        }

        pub async fn mutate(&self, mutation_json: Vec<u8>) -> Result<String, ServiceError> {
            let sync = self.sync.clone();
            run_sync(async move { sync.mutate(&mutation_json).await }).await
        }

        pub async fn delete_with_array_cleanup(
            &self,
            collection: String,
            id: String,
            referring_collection: String,
            field: String,
        ) -> Result<(), ServiceError> {
            let sync = self.sync.clone();
            run_sync(async move {
                sync.replica
                    .delete_with_array_cleanup(collection, id, referring_collection, field)
                    .await?;
                Ok(())
            })
            .await
        }

        pub async fn write(&self, mutations_json: Vec<u8>) -> Result<String, ServiceError> {
            let sync = self.sync.clone();
            run_sync(async move { Ok(sync.write(&mutations_json).await?.to_string()) }).await
        }

        pub async fn rows(
            &self,
            collection: String,
            after: Option<String>,
            limit: u32,
        ) -> Result<Vec<SyncRow>, ServiceError> {
            let sync = self.sync.clone();
            run_sync(async move { sync.rows(collection, after, limit).await }).await
        }

        pub async fn model_status(
            &self,
            transaction: Option<i64>,
        ) -> Result<Vec<u8>, ServiceError> {
            let sync = self.sync.clone();
            run_sync(async move { sync.replica.model_status(transaction).await }).await
        }

        pub async fn upload_failures(&self, limit: u32) -> Result<Vec<SyncFailure>, ServiceError> {
            let sync = self.sync.clone();
            run_sync(async move { sync.upload_failures(limit).await }).await
        }
    }

    pub(crate) async fn run_sync<T: Send + 'static>(
        task: impl Future<Output = Result<T, pebble::sync::ReplicaError>> + Send + 'static,
    ) -> Result<T, ServiceError> {
        AbortOnDropHandle::new(runtime().spawn(task))
            .await
            .map_err(|_| ApiError::Cancelled)?
            .map_err(|error| ServiceError::Request {
                failure: error.into(),
            })
    }

    async fn run<T: Send + 'static>(
        task: impl Future<Output = ApiResult<T>> + Send + 'static,
    ) -> Result<T, ServiceError> {
        Ok(AbortOnDropHandle::new(runtime().spawn(task))
            .await
            .map_err(|_| ApiError::Cancelled)??)
    }
}
