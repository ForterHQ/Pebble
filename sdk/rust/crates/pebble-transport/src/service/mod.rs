//! Shared authentication and HTTP services for Pebble mobile clients.

mod events;
pub use events::LiveProfiles;

mod operations;
mod signing;

pub use operations::Operation;
mod typed;
pub use typed::{CloudMethod, LoginInput};

use crate::CancellationToken;
use reqwest::{
    header::{HeaderMap, HeaderValue, ACCEPT, ACCEPT_LANGUAGE, CONTENT_TYPE, USER_AGENT},
    Method, Request, Response, Url,
};
use ring::hmac;
use serde::{Deserialize, Serialize};
use serde_json::{json, Map, Value};
use std::{
    sync::{Arc, Mutex, MutexGuard},
    time::{Duration, SystemTime, UNIX_EPOCH},
};

const MAX_REPLY: usize = 16 << 20;
const MAX_ERROR: usize = 64 << 10;
const MAX_REQUEST: usize = 2 << 20;
const REQUEST_TIMEOUT: Duration = Duration::from_secs(30);

pub type ApiResult<T> = Result<T, ApiError>;

#[derive(Clone, Debug, thiserror::Error)]
pub enum ApiError {
    #[error("{0}")]
    InvalidArgument(String),
    #[error("Unable to connect to the Pebble server")]
    Network,
    #[error("Pebble request timed out")]
    Timeout,
    #[error("Invalid Pebble server response")]
    Protocol,
    #[error("Pebble response exceeded the size limit")]
    ResponseTooLarge,
    #[error("Pebble account changed")]
    AccountMismatch,
    #[error("Pebble operation cancelled")]
    Cancelled,
    #[error("{message}")]
    Http {
        status: u16,
        code: String,
        message: String,
        fields_json: String,
        retry_after: Option<u64>,
        request_id: Option<String>,
    },
}

impl ApiError {
    fn requires_refresh(&self) -> bool {
        matches!(self, Self::Http { status: 401, code, .. } if
            matches!(code.as_str(), "ACCESS_EXPIRED" | "INVALID_TOKEN"))
    }

    fn ends_session(&self) -> bool {
        matches!(self, Self::Http { status: 401, code, .. } if
            matches!(code.as_str(), "SESSION_NOT_FOUND" | "SESSION_REVOKED" |
                "ACCOUNT_INACTIVE" | "SESSION_EXPIRED" | "SESSION_INACTIVE" |
                "REFRESH_INVALID" | "REFRESH_REPLAY"))
    }
}

impl From<reqwest::Error> for ApiError {
    fn from(error: reqwest::Error) -> Self {
        if error.is_timeout() {
            Self::Timeout
        } else {
            Self::Network
        }
    }
}

#[derive(Clone)]
pub struct Client {
    inner: Arc<Inner>,
}

pub struct Config {
    pub endpoint: String,
    pub environment: String,
    pub user_agent: String,
    pub accept_language: String,
    pub allow_insecure_http: bool,
}

type Fields = Map<String, Value>;

struct Inner {
    endpoint: Url,
    environment: String,
    http: reqwest::Client,
    device: Fields,
    state: Mutex<State>,
    refresh: tokio::sync::Mutex<()>,
}

pub trait SessionStore: Send + Sync {
    /// Called in credential order. The store must not call back into this client.
    fn changed(&self, credentials: Option<Vec<u8>>);
}

#[derive(Default)]
struct State {
    epoch: Epoch,
    session: Option<Arc<Session>>,
    last_sign_out: Option<String>,
    store: Option<Arc<dyn SessionStore>>,
    account_changes: tokio::sync::watch::Sender<u64>,
    closed: bool,
}

#[derive(Clone, Default)]
pub struct Epoch {
    pub number: u64,
    pub cancellation: CancellationToken,
}

impl State {
    fn terminate(&mut self, error: &ApiError) {
        self.replace(None);
        if let ApiError::Http { code, .. } = error {
            self.last_sign_out = Some(code.clone());
        }
    }
    fn replace(&mut self, session: Option<Arc<Session>>) {
        self.last_sign_out = None;
        self.epoch.cancellation.cancel();
        self.epoch = Epoch {
            number: self.epoch.number.wrapping_add(1),
            cancellation: CancellationToken::new(),
        };
        self.update(session);
        self.account_changes.send_replace(self.epoch.number);
    }

    fn update(&mut self, session: Option<Arc<Session>>) {
        self.session = session;
        if let Some(store) = &self.store {
            store.changed(
                self.session
                    .as_ref()
                    .and_then(|session| serialize(&session.credentials).ok()),
            );
        }
    }

    fn ensure(&self, epoch: &Epoch) -> ApiResult<()> {
        if self.closed {
            return Err(ApiError::Cancelled);
        }
        if self.epoch.number == epoch.number {
            Ok(())
        } else {
            Err(ApiError::AccountMismatch)
        }
    }

    fn session(&self) -> ApiResult<Arc<Session>> {
        if self.closed {
            return Err(ApiError::Cancelled);
        }
        self.session.clone().ok_or(ApiError::Http {
            status: 401,
            code: "AUTH_REQUIRED".to_owned(),
            message: "请先登录".to_owned(),
            request_id: None,
            retry_after: None,
            fields_json: "[]".to_owned(),
        })
    }
}

struct Session {
    credentials: Credentials,
    key: hmac::Key,
}

#[derive(Clone, Deserialize, Serialize)]
struct Credentials {
    access_token: String,
    refresh_token: String,
    signing_key: String,
    key_id: String,
    session_id: String,
    expires_at: i64,
    record: UserRecord,
}

#[derive(Clone, Deserialize, Serialize)]
struct UserRecord {
    id: String,
    #[serde(rename = "collectionId")]
    collection_id: String,
    #[serde(default)]
    updated: Option<String>,
    #[serde(flatten)]
    data: Fields,
}

impl UserRecord {
    fn same_owner(&self, other: &Self) -> bool {
        self.id == other.id && self.collection_id == other.collection_id
    }

    fn accepts(&self, previous: &Self, baseline: &Self) -> bool {
        match (&self.updated, &previous.updated) {
            (Some(new), Some(old)) if new != old => new > old,
            (None, Some(_)) => false,
            (Some(_), None) => true,
            _ => previous.data == baseline.data && previous.updated == baseline.updated,
        }
    }
}

impl Session {
    fn decode(input: &[u8]) -> ApiResult<Arc<Self>> {
        let credentials: Credentials =
            serde_json::from_slice(input).map_err(|_| ApiError::Protocol)?;
        let id = &credentials.key_id;
        if id.is_empty()
            || id.len() > 128
            || !id
                .bytes()
                .all(|byte| byte.is_ascii_alphanumeric() || byte == b'-' || byte == b'_')
            || credentials.access_token.is_empty()
            || credentials.refresh_token.is_empty()
            || credentials.session_id.is_empty()
            || credentials.record.id.is_empty()
            || credentials.record.collection_id.is_empty()
        {
            return Err(ApiError::Protocol);
        }
        HeaderValue::from_str(&credentials.access_token).map_err(|_| ApiError::Protocol)?;
        let key = signing::key(&credentials.signing_key)?;
        Ok(Arc::new(Self { credentials, key }))
    }
}

impl Client {
    pub fn account_changes(&self) -> tokio::sync::watch::Receiver<u64> {
        self.state().account_changes.subscribe()
    }

    pub fn detach(&self) {
        let mut state = self.state();
        state.store = None;
        state.closed = true;
        state.replace(None);
    }

    /// Device fields come from the host platform's persisted installation identity.
    pub fn new(config: Config, device_json: &[u8]) -> ApiResult<Self> {
        let mut endpoint =
            Url::parse(&config.endpoint).map_err(|_| invalid("Invalid server URL"))?;
        if endpoint.host().is_none()
            || !endpoint.username().is_empty()
            || endpoint.password().is_some()
            || endpoint.query().is_some()
            || endpoint.fragment().is_some()
            || !(endpoint.scheme() == "https"
                || (config.allow_insecure_http && endpoint.scheme() == "http"))
        {
            return Err(invalid("Expected a server HTTPS URL"));
        }
        endpoint
            .path_segments_mut()
            .map_err(|_| invalid("Invalid server URL"))?
            .pop_if_empty();
        let device = if device_json.is_empty() {
            Fields::new()
        } else {
            input_object(device_json)?
        };
        if device.keys().any(|key| {
            !matches!(
                key.as_str(),
                "device_id"
                    | "device_platform"
                    | "device_name"
                    | "device_model"
                    | "device_os_version"
                    | "app_version"
                    | "app_build"
            )
        }) {
            return Err(invalid("Unexpected device field"));
        }
        let mut headers = HeaderMap::new();
        headers.insert(
            USER_AGENT,
            config
                .user_agent
                .parse()
                .map_err(|_| invalid("Invalid user agent"))?,
        );
        headers.insert(
            ACCEPT_LANGUAGE,
            config
                .accept_language
                .parse()
                .map_err(|_| invalid("Invalid language"))?,
        );
        signing::set_header(
            &mut headers,
            "x-sync-environment",
            &config.environment,
            false,
        )
        .map_err(|_| invalid("Invalid environment"))?;
        let http = reqwest::Client::builder()
            .connect_timeout(Duration::from_secs(10))
            .read_timeout(Duration::from_secs(75))
            .pool_max_idle_per_host(4)
            .redirect(reqwest::redirect::Policy::none())
            .retry(reqwest::retry::never())
            .default_headers(headers)
            .build()?;
        Ok(Self {
            inner: Arc::new(Inner {
                endpoint,
                environment: config.environment,
                http,
                device,
                state: Mutex::new(State::default()),
                refresh: tokio::sync::Mutex::new(()),
            }),
        })
    }

    pub fn set_session_store(&self, store: Arc<dyn SessionStore>) {
        let mut state = self.state();
        if !state.closed {
            state.store = Some(store);
        }
    }

    /// Credentials represent an authenticated response previously saved by the host.
    pub fn restore_session(&self, session_json: &[u8]) -> ApiResult<()> {
        let session = Session::decode(session_json)?;
        let mut state = self.state();
        if state.closed {
            return Err(ApiError::Cancelled);
        }
        state.replace(Some(session));
        Ok(())
    }

    /// Save this only in the application's platform-protected credential store.
    pub fn export_session(&self) -> ApiResult<Option<Vec<u8>>> {
        let Some(session) = self.state().session.clone() else {
            return Ok(None);
        };
        Ok(Some(serialize(&session.credentials)?))
    }

    /// 读取服务端终止最近一次会话的原因。
    pub fn sign_out_reason(&self) -> Option<String> {
        self.state().last_sign_out.clone()
    }

    /// 本地操作只需检查当前账号代次，无须序列化个人资料。
    pub fn current_generation(&self) -> Option<u64> {
        let state = self.state();
        state.session.as_ref().map(|_| state.epoch.number)
    }

    pub fn current_user_json(&self) -> ApiResult<Option<Vec<u8>>> {
        let state = self.state();
        let Some(session) = &state.session else {
            return Ok(None);
        };
        let mut view =
            serde_json::to_value(&session.credentials.record).map_err(|_| ApiError::Protocol)?;
        view["sessionID"] = session.credentials.session_id.clone().into();
        view["expiresAt"] = session.credentials.expires_at.into();
        view["accountGeneration"] = state.epoch.number.to_string().into();
        Ok(Some(serialize(&view)?))
    }

    pub fn account_store_identity(
        &self,
        generation: u64,
    ) -> ApiResult<(String, CancellationToken)> {
        let (epoch, session) = self.active()?;
        if epoch.number != generation {
            return Err(ApiError::AccountMismatch);
        }
        let record = &session.credentials.record;
        Ok((
            format!("{}:{}", record.collection_id, record.id),
            epoch.cancellation.child_token(),
        ))
    }

    pub fn clear_session(&self) {
        self.state().replace(None);
    }

    pub async fn refresh_session(&self) -> ApiResult<()> {
        let (epoch, session) = self.active()?;
        self.refresh_for(epoch, session).await.map(|_| ())
    }

    pub async fn logout(&self) -> ApiResult<()> {
        let previous = {
            let mut state = self.state();
            let previous = state.session.clone();
            state.replace(None);
            previous
        };
        if let Some(previous) = previous {
            let request = self.refresh_request("logout", &previous)?;
            self.exchange(request).await?;
        }
        Ok(())
    }

    fn state(&self) -> MutexGuard<'_, State> {
        self.inner.state.lock().unwrap()
    }

    fn active(&self) -> ApiResult<(Epoch, Arc<Session>)> {
        let state = self.state();
        Ok((state.epoch.clone(), state.session()?))
    }

    fn request(&self, path: &[&str], body: Option<Vec<u8>>) -> ApiResult<Request> {
        let mut endpoint = self.inner.endpoint.clone();
        endpoint
            .path_segments_mut()
            .map_err(|_| ApiError::Protocol)?
            .pop_if_empty()
            .extend(path);
        let mut request = Request::new(
            if body.is_some() {
                Method::POST
            } else {
                Method::GET
            },
            endpoint,
        );
        *request.timeout_mut() = Some(REQUEST_TIMEOUT);
        if let Some(body) = body {
            if body.len() > MAX_REQUEST {
                return Err(invalid("Request exceeded 2 MiB"));
            }
            request
                .headers_mut()
                .insert(CONTENT_TYPE, HeaderValue::from_static("application/json"));
            *request.body_mut() = Some(body.into());
        }
        Ok(request)
    }

    fn authorize(
        &self,
        mut request: Request,
        session: &Session,
        bearer: bool,
    ) -> ApiResult<Request> {
        if bearer {
            signing::set_header(
                request.headers_mut(),
                "authorization",
                &format!("Bearer {}", session.credentials.access_token),
                true,
            )?;
        }
        signing::sign(
            &mut request,
            &session.credentials.key_id,
            &session.key,
            now()?,
            &signing::nonce(24)?,
        )?;
        Ok(request)
    }

    fn refresh_request(&self, action: &str, session: &Session) -> ApiResult<Request> {
        let payload = json!({"refresh_token": session.credentials.refresh_token});
        let path: &[&str] = match action {
            "refresh" => &["api", "auth", "v1", "session", "refresh"],
            _ => &["api", "auth", "v1", "signout"],
        };
        let request = self.request(path, Some(serialize(&payload)?))?;
        self.authorize(request, session, false)
    }

    async fn send(&self, request: Request, epoch: &Epoch) -> ApiResult<Vec<u8>> {
        let response = self.authenticated(request, epoch).await?;
        let bytes = scoped_reply(response, &epoch.cancellation).await?;
        self.state().ensure(epoch)?;
        Ok(bytes)
    }

    pub async fn sync_request(
        &self,
        epoch: &Epoch,
        route: &'static str,
        body: Vec<u8>,
        stream_content_type: Option<&'static str>,
    ) -> ApiResult<(Response, CancellationToken)> {
        let mut request = self.request(&["sync", route], Some(body))?;
        if route == "asset" {
            request.headers_mut().insert(
                CONTENT_TYPE,
                HeaderValue::from_static("application/octet-stream"),
            );
        }
        if let Some(content_type) = stream_content_type {
            *request.timeout_mut() = None;
            request
                .headers_mut()
                .insert(ACCEPT, HeaderValue::from_static(content_type));
        }
        let response = self.authenticated(request, epoch).await?;
        Ok((response, epoch.cancellation.clone()))
    }

    pub fn asset_url(&self, id: &str, query: &str) -> ApiResult<String> {
        let mut endpoint = self.inner.endpoint.clone();
        endpoint
            .path_segments_mut()
            .map_err(|_| ApiError::Protocol)?
            .pop_if_empty()
            .extend(["api", "assets", "v1", id]);
        if !query.is_empty() {
            endpoint.set_query(Some(query));
        }
        endpoint
            .query_pairs_mut()
            .append_pair("syncEnvironment", &self.inner.environment);
        Ok(endpoint.to_string())
    }

    pub fn sync_identity(&self) -> ApiResult<(Epoch, String, String)> {
        let (epoch, session) = self.active()?;
        let record = &session.credentials.record;
        let identity = json!([
            self.inner.endpoint.as_str(),
            self.inner.environment,
            record.collection_id,
            record.id
        ]);
        Ok((
            epoch,
            identity.to_string(),
            format!("{}:{}", record.collection_id, record.id),
        ))
    }

    async fn authenticated(&self, request: Request, epoch: &Epoch) -> ApiResult<Response> {
        let session = {
            let state = self.state();
            state.ensure(epoch)?;
            state.session()?
        };
        let session = if session.credentials.expires_at <= now()? {
            self.refresh_for(epoch.clone(), session).await?
        } else {
            session
        };

        let duplicated = request.try_clone().ok_or(ApiError::Protocol)?;
        let signed = self.authorize(request, &session, true)?;
        match self.authenticated_response(signed, epoch).await {
            Err(error) if error.requires_refresh() => {
                let renewed = self.refresh_for(epoch.clone(), session).await?;
                let signed = self.authorize(duplicated, &renewed, true)?;
                self.authenticated_response(signed, epoch).await
            }
            result => result,
        }
    }

    async fn refresh_for(&self, epoch: Epoch, rejected: Arc<Session>) -> ApiResult<Arc<Session>> {
        let client = self.clone();
        // A caller dropping its request must not interrupt an in-flight credential rotation.
        crate::runtime()
            .spawn(async move { client.rotate(&epoch, rejected).await })
            .await
            .map_err(|_| ApiError::Cancelled)?
    }

    async fn rotate(&self, epoch: &Epoch, rejected: Arc<Session>) -> ApiResult<Arc<Session>> {
        let _gate = self.inner.refresh.lock().await;
        let current = {
            let state = self.state();
            state.ensure(epoch)?;
            state.session()?
        };
        if rejected.credentials.refresh_token != current.credentials.refresh_token
            || rejected.credentials.access_token != current.credentials.access_token
        {
            return Ok(current);
        }
        let request = self.refresh_request("refresh", &current)?;
        let response = self.authenticated_response(request, epoch).await?;
        let mut updated = Session::decode(&scoped_reply(response, &epoch.cancellation).await?)?;
        let mut state = self.state();
        state.ensure(epoch)?;
        let latest = state.session()?;
        let record = &mut Arc::get_mut(&mut updated)
            .expect("new session")
            .credentials
            .record;
        if !record.same_owner(&latest.credentials.record) {
            return Err(ApiError::AccountMismatch);
        }
        if !record.accepts(&latest.credentials.record, &current.credentials.record) {
            *record = latest.credentials.record.clone();
        }
        state.update(Some(updated.clone()));
        Ok(updated)
    }

    async fn exchange(&self, request: Request) -> ApiResult<Vec<u8>> {
        read_reply(self.checked_response(request).await?, MAX_REPLY).await
    }

    async fn authenticated_response(&self, request: Request, epoch: &Epoch) -> ApiResult<Response> {
        let result = tokio::select! {
            biased;
            _ = epoch.cancellation.cancelled() => return Err(ApiError::AccountMismatch),
            result = self.checked_response(request) => result,
        };
        let mut state = self.state();
        state.ensure(epoch)?;
        if let Err(error) = &result {
            if error.ends_session() {
                state.terminate(error);
            }
        }
        result
    }

    async fn checked_response(&self, request: Request) -> ApiResult<Response> {
        let response = self.inner.http.execute(request).await?;
        let status = response.status();
        if status.is_success() {
            return Ok(response);
        }
        let header = |key: &str| response.headers().get(key)?.to_str().ok();
        let request_id = header("x-request-id").map(str::to_owned);
        let retry_after = header("retry-after").and_then(|raw| raw.parse::<u64>().ok());
        let body = read_reply(response, MAX_ERROR).await.unwrap_or_default();
        let error: Option<Fields> = serde_json::from_slice(&body).ok();
        let string = |key: &str| error.as_ref()?.get(key)?.as_str().map(str::to_owned);
        Err(ApiError::Http {
            status: status.as_u16(),
            code: string("code").unwrap_or_else(|| "HTTP_ERROR".to_owned()),
            message: string("message").unwrap_or_else(|| format!("服务请求失败（{status}）")),
            request_id: request_id.or_else(|| string("request_id")),
            retry_after: retry_after.or_else(|| error.as_ref()?.get("retry_after")?.as_u64()),
            fields_json: error
                .and_then(|mut object| object.remove("fields"))
                .filter(Value::is_array)
                .map_or_else(|| "[]".to_owned(), |fields| fields.to_string()),
        })
    }
}

pub async fn scoped_reply(
    response: Response,
    cancellation: &CancellationToken,
) -> ApiResult<Vec<u8>> {
    tokio::select! {
        biased;
        _ = cancellation.cancelled() => Err(ApiError::AccountMismatch),
        result = read_reply(response, MAX_REPLY) => result,
    }
}

async fn read_reply(mut response: Response, limit: usize) -> ApiResult<Vec<u8>> {
    let advertised = response.content_length().unwrap_or(0);
    if advertised > limit as u64 {
        return Err(ApiError::ResponseTooLarge);
    }
    let mut bytes = Vec::with_capacity((advertised as usize).min(64 << 10));
    while let Some(chunk) = response.chunk().await? {
        if chunk.len() > limit - bytes.len() {
            return Err(ApiError::ResponseTooLarge);
        }
        bytes.extend_from_slice(&chunk);
    }
    Ok(bytes)
}

fn serialize(value: &impl Serialize) -> ApiResult<Vec<u8>> {
    serde_json::to_vec(value).map_err(|_| ApiError::Protocol)
}

fn input_object(value: &[u8]) -> ApiResult<Fields> {
    if value.len() > MAX_REQUEST {
        return Err(invalid("Request exceeded 2 MiB"));
    }
    serde_json::from_slice(value).map_err(|_| invalid("Expected a JSON object"))
}

fn invalid(message: &str) -> ApiError {
    ApiError::InvalidArgument(message.to_owned())
}

fn now() -> ApiResult<i64> {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map(|time| time.as_secs() as i64)
        .map_err(|_| ApiError::Protocol)
}
