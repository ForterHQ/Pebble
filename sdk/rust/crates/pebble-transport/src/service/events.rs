use super::super::CancellationToken;
use super::{serialize, ApiError, ApiResult, Client, Epoch, Session, UserRecord};
use serde::Deserialize;
use std::{sync::Arc, time::Duration};
use tokio::sync::{mpsc, Mutex};

impl Client {
    /// Observe account changes while the app is active.
    pub async fn observe_account(&self) -> ApiResult<()> {
        let (epoch, _) = self.active()?;
        let mut delay = Duration::from_millis(250);
        loop {
            match self.account_events(&epoch).await {
                Err(error)
                    if error.ends_session() || matches!(error, ApiError::AccountMismatch) =>
                {
                    return Ok(())
                }
                Err(ApiError::Http { status: 404, .. }) => return Ok(()),
                _ => {}
            }
            tokio::select! {
                _ = epoch.cancellation.cancelled() => return Ok(()),
                _ = tokio::time::sleep(delay) => {}
            }
            delay = (delay * 2).min(Duration::from_secs(30));
        }
    }

    async fn account_events(&self, epoch: &Epoch) -> ApiResult<()> {
        let request = self.request(&["api", "auth", "v1", "events"], None)?;
        self.consume_events(epoch, request, |event, data| {
            self.apply_event(epoch, event, data)
        })
        .await
    }

    async fn consume_events(
        &self,
        epoch: &Epoch,
        mut request: reqwest::Request,
        mut apply: impl FnMut(&[u8], &[u8]) -> ApiResult<()>,
    ) -> ApiResult<()> {
        use reqwest::header::{HeaderValue, ACCEPT, CONTENT_TYPE};
        request
            .headers_mut()
            .insert(ACCEPT, HeaderValue::from_static("text/event-stream"));
        *request.timeout_mut() = None;
        let mut response = self.authenticated(request, epoch).await?;
        if response
            .headers()
            .get(CONTENT_TYPE)
            .and_then(|value| value.to_str().ok())
            .is_none_or(|value| value.split(';').next() != Some("text/event-stream"))
        {
            return Err(ApiError::Protocol);
        }
        let mut line = Vec::new();
        let mut event = Vec::new();
        let mut data = Vec::new();
        loop {
            let chunk = tokio::select! {
                biased;
                _ = epoch.cancellation.cancelled() => return Err(ApiError::AccountMismatch),
                result = response.chunk() => result?,
            };
            let Some(chunk) = chunk else { return Ok(()) };
            for piece in chunk.split_inclusive(|byte| *byte == b'\n') {
                if line.len() + piece.len() > 1 << 20 {
                    return Err(ApiError::ResponseTooLarge);
                }
                line.extend_from_slice(piece);
                if line.last() != Some(&b'\n') {
                    continue;
                }
                line.pop();
                if line.last() == Some(&b'\r') {
                    line.pop();
                }
                match line.as_slice() {
                    [] => {
                        apply(&event, &data)?;
                        event.clear();
                        data.clear();
                    }
                    bytes if bytes.starts_with(b"event:") => {
                        event.clear();
                        let value = &bytes[6..];
                        event.extend_from_slice(value.strip_prefix(b" ").unwrap_or(value));
                    }
                    bytes if bytes.starts_with(b"data:") => {
                        if data.len() + bytes.len() > 1 << 20 {
                            return Err(ApiError::ResponseTooLarge);
                        }
                        if !data.is_empty() {
                            data.push(b'\n');
                        }
                        let value = &bytes[5..];
                        data.extend_from_slice(value.strip_prefix(b" ").unwrap_or(value));
                    }
                    _ => {}
                }
                line.clear();
            }
        }
    }

    fn apply_event(&self, epoch: &Epoch, event: &[u8], data: &[u8]) -> ApiResult<()> {
        match event {
            b"user.updated" => {
                let record: UserRecord =
                    serde_json::from_slice(data).map_err(|_| ApiError::Protocol)?;
                let mut state = self.state();
                state.ensure(epoch)?;
                let session = state.session()?;
                let current = &session.credentials.record;
                if !record.same_owner(current) {
                    return Err(ApiError::AccountMismatch);
                }
                if record.accepts(current, current) && serialize(&record)? != serialize(current)? {
                    let mut credentials = session.credentials.clone();
                    credentials.record = record;
                    state.update(Some(Arc::new(Session {
                        credentials,
                        key: session.key.clone(),
                    })));
                }
            }
            b"session.ended" => {
                #[derive(Deserialize)]
                struct SessionEnd {
                    code: String,
                }
                let body: SessionEnd =
                    serde_json::from_slice(data).map_err(|_| ApiError::Protocol)?;
                let error = ApiError::Http {
                    status: 401,
                    code: body.code,
                    message: String::new(),
                    request_id: None,
                    retry_after: None,
                    fields_json: "[]".into(),
                };
                if error.ends_session() {
                    let mut state = self.state();
                    state.ensure(epoch)?;
                    state.terminate(&error);
                    return Err(error);
                }
            }
            _ => {}
        }
        Ok(())
    }
}

/// A live batch of profile snapshots, bound to the account that opened it.
pub struct LiveProfiles {
    receiver: Mutex<mpsc::Receiver<Vec<u8>>>,
    stop: CancellationToken,
}

impl LiveProfiles {
    pub async fn next(&self) -> Option<Vec<u8>> {
        self.receiver.lock().await.recv().await
    }

    pub fn cancel(&self) {
        self.stop.cancel();
    }
}

impl Drop for LiveProfiles {
    fn drop(&mut self) {
        self.cancel();
    }
}

impl Client {
    pub fn live_profiles(&self, ids: Vec<String>, generation: u64) -> ApiResult<LiveProfiles> {
        let (epoch, _) = self.active()?;
        if epoch.number != generation {
            return Err(ApiError::AccountMismatch);
        }
        if ids.is_empty()
            || ids.len() > 50
            || ids.iter().any(|id| {
                id.is_empty()
                    || id.len() > 64
                    || !id
                        .bytes()
                        .all(|b| b.is_ascii_lowercase() || b.is_ascii_digit())
            })
        {
            return Err(super::invalid("用户资料订阅需要 1 至 50 个有效 ID"));
        }
        let mut request = self.request(&["api", "auth", "v1", "profiles", "events"], None)?;
        request
            .url_mut()
            .query_pairs_mut()
            .append_pair("ids", &ids.join(","));
        let (tx, receiver) = mpsc::channel(4);
        let stop = CancellationToken::new();
        let cancel = stop.clone();
        let client = self.clone();
        crate::runtime().spawn(async move {
            let mut delay = Duration::from_millis(500);
            loop {
                let mut received = false;
                let outcome = tokio::select! {
                    biased;
                    _ = cancel.cancelled() => return,
                    _ = epoch.cancellation.cancelled() => return,
                    outcome = client.consume_events(&epoch, request.try_clone().expect("request has no body"), |event, bytes| {
                        if event == b"profiles.snapshot" {
                            let data: serde_json::Value = serde_json::from_slice(bytes).map_err(|_| ApiError::Protocol)?;
                            if !data.is_object() {
                                return Err(ApiError::Protocol);
                            }
                            tx.try_send(bytes.to_vec()).map_err(|_| ApiError::Cancelled)?;
                            received = true;
                        }
                        Ok(())
                    }) => outcome,
                };
                if matches!(&outcome, Err(error) if error.ends_session() || matches!(error, ApiError::AccountMismatch | ApiError::Http { status: 400 | 404, .. })) {
                    return;
                }
                tokio::select! {
                    biased;
                    _ = cancel.cancelled() => return,
                    _ = epoch.cancellation.cancelled() => return,
                    sent = tx.send(b"null".to_vec()) => if sent.is_err() { return; },
                }
                if received { delay = Duration::from_millis(500); }
                tokio::select! {
                    _ = cancel.cancelled() => return,
                    _ = epoch.cancellation.cancelled() => return,
                    _ = tokio::time::sleep(delay) => {}
                }
                delay = (delay * 2).min(Duration::from_secs(30));
            }
        });
        Ok(LiveProfiles {
            receiver: Mutex::new(receiver),
            stop,
        })
    }
}
