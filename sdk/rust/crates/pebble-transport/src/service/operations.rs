use super::{
    input_object, invalid, serialize, ApiError, ApiResult, Client, Epoch, Fields, Session,
    UserRecord,
};
use base64::{engine::general_purpose::STANDARD, Engine};
use serde::Deserialize;
use serde_json::{json, value::RawValue, Value};
use std::sync::Arc;

const AUTH: &[&str] = &["api", "auth", "v1"];
const CLOUD: &[&str] = &["api", "cloud", "v1"];

#[derive(Clone, Copy, Deserialize)]
#[serde(rename_all = "camelCase")]
pub enum Operation {
    Methods,
    RequestCode,
    VerifyCode,
    SignUp,
    Login,
    LoginAnonymously,
    ResetPassword,
    Reverify,
    Identities,
    Devices,
    Sessions,
    RevokeSession,
    RevokeDevice,
    Bind,
    Unbind,
    ChangePassword,
    PrepareOAuth,
    CompleteOAuth,
    Me,
    UpdateProfile,
    MyAvatar,
    User,
    Users,
    UserAvatar,
    ListFunctions,
    InvokeFunction,
}

#[derive(Clone, Copy)]
enum ResultKind {
    Raw,
    Session,
    Profile,
    Unbind,
    Envelope(&'static str),
}

struct Route<'a> {
    prefix: &'static [&'static str],
    path: &'a str,
    post: bool,
    signed: bool,
    device: bool,
    result: ResultKind,
}

impl Operation {
    pub fn named(name: &str) -> ApiResult<Self> {
        let input = serde::de::value::StrDeserializer::<serde::de::value::Error>::new(name);
        Self::deserialize(input).map_err(|_| invalid("Unknown Pebble service operation"))
    }

    fn route(self, fields: &Fields) -> ApiResult<Route<'static>> {
        use Operation::*;
        let (path, post, signed, device, result) = match self {
            Methods => ("methods", false, false, false, ResultKind::Raw),
            RequestCode
                if matches!(
                    fields.get("purpose").and_then(Value::as_str),
                    Some("bind" | "reverify")
                ) =>
            {
                ("otp/send", true, true, false, ResultKind::Raw)
            }
            RequestCode => ("otp/send", true, false, false, ResultKind::Raw),
            VerifyCode => ("otp/verify", true, false, true, ResultKind::Session),
            SignUp => ("signup", true, false, true, ResultKind::Session),
            Login => ("signin/password", true, false, true, ResultKind::Session),
            LoginAnonymously => ("signin/anonymous", true, false, true, ResultKind::Session),
            ResetPassword => ("password/reset", true, false, false, ResultKind::Raw),
            Reverify => ("reauthenticate", true, true, false, ResultKind::Raw),
            Identities => ("identities", false, true, false, ResultKind::Raw),
            Devices => ("devices", false, true, false, ResultKind::Raw),
            Sessions => ("sessions", false, true, false, ResultKind::Raw),
            RevokeSession => ("sessions", true, true, false, ResultKind::Raw),
            RevokeDevice => ("devices", true, true, false, ResultKind::Raw),
            Bind => ("identities", true, true, false, ResultKind::Session),
            Unbind => ("identities", true, true, false, ResultKind::Unbind),
            ChangePassword => ("user/password", true, true, false, ResultKind::Session),
            PrepareOAuth | CompleteOAuth => {
                let binding = fields
                    .get("binding")
                    .and_then(Value::as_bool)
                    .unwrap_or(false);
                match (self, binding) {
                    (PrepareOAuth, true) => (
                        "identities/oauth/authorize",
                        true,
                        true,
                        false,
                        ResultKind::Raw,
                    ),
                    (PrepareOAuth, false) => {
                        ("oauth/authorize", true, false, false, ResultKind::Raw)
                    }
                    (_, true) => (
                        "identities/oauth/exchange",
                        true,
                        true,
                        true,
                        ResultKind::Session,
                    ),
                    (_, false) => ("oauth/exchange", true, false, true, ResultKind::Session),
                }
            }
            Me => ("user", false, true, false, ResultKind::Profile),
            UpdateProfile => ("user", true, true, false, ResultKind::Profile),
            MyAvatar => ("user/avatar", false, true, false, ResultKind::Raw),
            User => ("users", false, true, false, ResultKind::Envelope("profile")),
            Users => ("users/lookup", true, true, false, ResultKind::Raw),
            UserAvatar => ("users", false, true, false, ResultKind::Raw),
            ListFunctions => (
                "methods",
                false,
                true,
                false,
                ResultKind::Envelope("methods"),
            ),
            InvokeFunction => ("call", true, true, false, ResultKind::Envelope("result")),
        };
        let prefix = if matches!(self, ListFunctions | InvokeFunction) {
            CLOUD
        } else {
            AUTH
        };
        Ok(Route {
            prefix,
            path,
            post,
            signed,
            device,
            result,
        })
    }
}

impl Client {
    /// Calls a Pebble service with the documented JSON request object.
    /// Replies are UTF-8 JSON, except avatar downloads which return the file bytes.
    pub async fn call(&self, operation: Operation, input: &[u8]) -> ApiResult<Vec<u8>> {
        use Operation::*;
        let mut fields = if input.is_empty() {
            Fields::new()
        } else {
            input_object(input)?
        };
        let route = operation.route(&fields)?;
        if matches!(operation, UpdateProfile) {
            if fields.keys().any(|k| {
                !matches!(
                    k.as_str(),
                    "name" | "extra" | "avatar_jpeg" | "remove_avatar"
                )
            }) {
                return Err(invalid("资料更新仅支持昵称、头像与扩展资料"));
            }
            if fields
                .get("extra")
                .and_then(Value::as_object)
                .is_some_and(|extra| {
                    extra.keys().any(|key| {
                        matches!(
                            key.trim().to_ascii_lowercase().as_str(),
                            "password" | "passwordconfirm" | "password_confirm"
                        )
                    })
                })
            {
                return Err(invalid("扩展资料不能包含密码字段"));
            }
        }
        let verifier = if matches!(operation, PrepareOAuth)
            && fields.remove("browser").and_then(|value| value.as_bool()) == Some(true)
        {
            use base64::engine::general_purpose::URL_SAFE_NO_PAD;
            use ring::rand::SecureRandom;
            let mut entropy = [0_u8; 32];
            ring::rand::SystemRandom::new()
                .fill(&mut entropy)
                .map_err(|_| ApiError::Protocol)?;
            let verifier = URL_SAFE_NO_PAD.encode(entropy);
            let digest = ring::digest::digest(&ring::digest::SHA256, verifier.as_bytes());
            fields.insert("platform".into(), json!("android"));
            fields.insert(
                "code_challenge".into(),
                json!(URL_SAFE_NO_PAD.encode(digest)),
            );
            Some(verifier)
        } else {
            None
        };
        if matches!(operation, PrepareOAuth | CompleteOAuth) {
            fields.remove("binding");
        }
        if matches!(operation, InvokeFunction) {
            if fields
                .get("name")
                .and_then(Value::as_str)
                .is_none_or(|name| name.trim().is_empty())
            {
                return Err(invalid("Expected a cloud method name"));
            }
            fields.entry("input").or_insert_with(|| json!({}));
        }
        if route.device {
            fields.extend(self.inner.device.clone());
        }
        let mut segments = route.prefix.to_vec();
        segments.extend(route.path.split('/'));
        if matches!(operation, User | UserAvatar) {
            let id = arg(&fields, "id", 1, 64, |b| {
                b.is_ascii_lowercase() || b.is_ascii_digit()
            })?;
            segments.push(id);
            if matches!(operation, UserAvatar) {
                segments.push("avatar");
                segments.push(arg(&fields, "version", 64, 64, |b| {
                    b.is_ascii_digit() || (b'a'..=b'f').contains(&b)
                })?);
            }
        }
        let resource = match operation {
            Unbind => Some("identity_id"),
            RevokeSession => Some("session_id"),
            RevokeDevice => Some("device_id"),
            _ => None,
        };
        if let Some(key) = resource {
            segments.push(arg(&fields, key, 1, 128, |b| {
                b.is_ascii_alphanumeric() || b == b'_' || b == b'-'
            })?);
        }
        let mut request = self.request(
            &segments,
            (route.post && resource.is_none())
                .then(|| serialize(&fields))
                .transpose()?,
        )?;
        if resource.is_some() {
            *request.method_mut() = reqwest::Method::DELETE;
        } else if matches!(operation, UpdateProfile) {
            *request.method_mut() = reqwest::Method::PATCH;
        }
        if matches!(operation, Methods) {
            let platform = self
                .inner
                .device
                .get("device_platform")
                .and_then(Value::as_str);
            if let Some(platform) = platform {
                request
                    .url_mut()
                    .query_pairs_mut()
                    .append_pair("platform", platform);
            }
        }
        let (epoch, before) = {
            let state = self.state();
            if state.closed {
                return Err(ApiError::Cancelled);
            }
            (state.epoch.clone(), state.session.clone())
        };
        let bytes = if route.signed {
            self.send(request, &epoch).await?
        } else {
            tokio::select! {
                biased;
                _ = epoch.cancellation.cancelled() => return Err(ApiError::AccountMismatch),
                result = self.exchange(request) => result?,
            }
        };

        match route.result {
            ResultKind::Session => {
                let profile = self.install_response(&bytes, &epoch, route.signed)?;
                if route.signed && matches!(operation, Bind | CompleteOAuth) {
                    let record: Value =
                        serde_json::from_slice(&bytes).map_err(|_| ApiError::Protocol)?;
                    return serialize(record.get("linked_identity").ok_or(ApiError::Protocol)?);
                }
                Ok(profile)
            }
            ResultKind::Profile => self.apply_profile(&bytes, &epoch, before),
            ResultKind::Unbind => {
                let mut state = self.state();
                state.ensure(&epoch)?;
                state.replace(None);
                Ok(bytes)
            }
            ResultKind::Envelope(name) => {
                let values: std::collections::HashMap<String, &RawValue> =
                    serde_json::from_slice(&bytes).map_err(|_| ApiError::Protocol)?;
                let value = values.get(name).ok_or(ApiError::Protocol)?;
                Ok(value.get().as_bytes().to_vec())
            }
            ResultKind::Raw if verifier.is_some() => {
                let mut output: Fields =
                    serde_json::from_slice(&bytes).map_err(|_| ApiError::Protocol)?;
                output.insert("browserVerifier".into(), json!(verifier));
                serialize(&output)
            }
            ResultKind::Raw => Ok(bytes),
        }
    }

    pub async fn upload_avatar(&self, jpeg: &[u8]) -> ApiResult<Vec<u8>> {
        if jpeg.is_empty() || jpeg.len() > 1 << 20 {
            return Err(invalid("Expected a JPEG image of at most 1 MiB"));
        }
        let body = serialize(&json!({"avatar_jpeg": STANDARD.encode(jpeg)}))?;
        self.call(Operation::UpdateProfile, &body).await
    }

    fn install_response(&self, bytes: &[u8], epoch: &Epoch, signed: bool) -> ApiResult<Vec<u8>> {
        let session = Session::decode(bytes)?;
        let profile = serialize(&session.credentials.record)?;
        let mut state = self.state();
        state.ensure(epoch)?;
        if signed
            && !state
                .session()?
                .credentials
                .record
                .same_owner(&session.credentials.record)
        {
            return Err(ApiError::AccountMismatch);
        }
        if signed {
            state.update(Some(session));
        } else {
            state.replace(Some(session));
        }
        Ok(profile)
    }

    fn apply_profile(
        &self,
        bytes: &[u8],
        epoch: &Epoch,
        before: Option<Arc<Session>>,
    ) -> ApiResult<Vec<u8>> {
        let record: UserRecord = serde_json::from_slice(bytes).map_err(|_| ApiError::Protocol)?;
        let mut state = self.state();
        state.ensure(epoch)?;
        let current = state.session.as_mut().ok_or(ApiError::AccountMismatch)?;
        if !record.same_owner(&current.credentials.record) {
            return Err(ApiError::AccountMismatch);
        }
        let previous = before.as_ref().ok_or(ApiError::AccountMismatch)?;
        if record.accepts(&current.credentials.record, &previous.credentials.record) {
            let mut credentials = current.credentials.clone();
            credentials.record = record;
            let updated = Arc::new(Session {
                credentials,
                key: current.key.clone(),
            });
            let result = serialize(&updated.credentials.record);
            state.update(Some(updated));
            return result;
        }
        serialize(&current.credentials.record)
    }
}

fn arg<'a>(
    fields: &'a Fields,
    name: &str,
    min: usize,
    max: usize,
    valid: impl Fn(u8) -> bool,
) -> ApiResult<&'a str> {
    fields
        .get(name)
        .and_then(Value::as_str)
        .filter(|value| (min..=max).contains(&value.len()) && value.bytes().all(valid))
        .ok_or_else(|| invalid(&format!("Invalid {name}")))
}
