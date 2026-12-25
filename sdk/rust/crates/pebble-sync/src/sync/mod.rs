//! Signed Pebble synchronization transport and wire types.

mod assets;
pub use assets::AssetInput;
mod driver;
mod import;
mod outbox;
mod profiles;
mod projection;
mod replica;
mod wire;

pub use driver::{ConnectionStatus, ReplicaStatus, StatusObserver, SyncDriver};
pub use outbox::UploadFailure;
pub use profiles::{ProfileObservation, ProfilePolicy};
pub use projection::{Column, ColumnType, Schema, Table};
pub use replica::{Publication, Replica, ReplicaConnection, ReplicaError, ReplicatedRow};
pub use wire::*;

use crate::{
    service::{scoped_reply, ApiError, ApiResult, Client, Epoch},
    CancellationToken,
};
use bytes::{Buf, Bytes};
use reqwest::{header::CONTENT_TYPE, Response, StatusCode};

const NDJSON: &str = "application/x-ndjson";
const MAX_FRAME: usize = 32 << 20;

/// A signed sync transport scoped to the client account and environment.
#[derive(Clone)]
pub struct Transport {
    client: Client,
    epoch: Epoch,
    owner: String,
    pub principal: String,
    schema: Option<std::sync::Arc<Schema>>,
}

impl Transport {
    pub fn new(client: Client) -> ApiResult<Self> {
        let (epoch, owner, principal) = client.sync_identity()?;
        Ok(Self {
            client,
            epoch,
            owner,
            principal,
            schema: None,
        })
    }

    pub fn generation(&self) -> u64 {
        self.epoch.number
    }

    pub fn with_schema(mut self, schema: std::sync::Arc<Schema>) -> Self {
        self.schema = Some(schema);
        self
    }

    /// 关联投影只使用客户端已声明并通过校验的关联。
    pub fn bind_query(&self, query: &mut crate::query::Query) {
        if let Some(schema) = &self.schema {
            query.relations = schema.relations.clone();
        }
    }

    /// 为同一笔事务的查询使用相同的关联声明。
    pub fn bind_steps(&self, steps: &mut [crate::query::Step]) {
        for step in steps {
            if let crate::query::Step::Query(query) = step {
                self.bind_query(query);
            }
        }
    }

    pub async fn connect(&self, request: &StreamRequest) -> ApiResult<Stream> {
        #[derive(serde::Serialize)]
        struct WithSchema<'a> {
            #[serde(flatten)]
            request: &'a StreamRequest,
            #[serde(skip_serializing_if = "Option::is_none")]
            client_schema: Option<&'a Schema>,
        }
        let body = serde_json::to_vec(&WithSchema {
            request,
            client_schema: self.schema.as_deref(),
        })
        .map_err(|_| ApiError::Protocol)?;
        let (response, cancellation) = self
            .client
            .sync_request(&self.epoch, "stream", body, Some(NDJSON))
            .await?;
        let content_type = response
            .headers()
            .get(CONTENT_TYPE)
            .and_then(|value| value.to_str().ok())
            .and_then(|value| value.split(';').next());
        if response.status() != StatusCode::OK || content_type != Some(NDJSON) {
            return Err(ApiError::Protocol);
        }
        Ok(Stream {
            response,
            cancellation,
            chunk: Bytes::new(),
            partial: Vec::new(),
            eof: false,
        })
    }

    /// Submits a stored transaction. The transaction and client IDs form its deduplication key.
    pub async fn upload(&self, upload: &Upload) -> ApiResult<()> {
        if upload.transaction.0 <= 0 || upload.mutations.is_empty() {
            return Err(ApiError::InvalidArgument("Invalid sync transaction".into()));
        }
        let body = serde_json::to_vec(upload).map_err(|_| ApiError::Protocol)?;
        self.upload_bytes(body).await
    }

    async fn upload_bytes(&self, body: Vec<u8>) -> ApiResult<()> {
        let (response, cancellation) = self
            .client
            .sync_request(&self.epoch, "upload", body, None)
            .await?;
        if !matches!(response.status(), StatusCode::OK | StatusCode::NO_CONTENT) {
            return Err(ApiError::Protocol);
        }
        scoped_reply(response, &cancellation).await?;
        Ok(())
    }

    pub async fn request_checkpoint(
        &self,
        client_id: &str,
        requested: Counter,
    ) -> ApiResult<Counter> {
        if requested.0 <= 0 {
            return Err(ApiError::InvalidArgument(
                "Invalid checkpoint request number".into(),
            ));
        }
        let request = CheckpointRequest {
            client_id,
            request_number: requested,
        };
        let body = serde_json::to_vec(&request).map_err(|_| ApiError::Protocol)?;
        let (response, cancellation) = self
            .client
            .sync_request(&self.epoch, "checkpoint-request", body, None)
            .await?;
        if response.status() != StatusCode::OK {
            return Err(ApiError::Protocol);
        }
        let bytes = scoped_reply(response, &cancellation).await?;
        let accepted: CheckpointResponse =
            serde_json::from_slice(&bytes).map_err(|_| ApiError::Protocol)?;
        if accepted.data.request_number < requested {
            return Err(ApiError::Protocol);
        }
        Ok(accepted.data.request_number)
    }
}

/// A pull-based stream holds a partial frame and the unread portion of one HTTP chunk.
pub struct Stream {
    response: Response,
    cancellation: CancellationToken,
    chunk: Bytes,
    partial: Vec<u8>,
    eof: bool,
}

impl Stream {
    pub async fn next_frame(&mut self) -> ApiResult<Option<Frame>> {
        if self.cancellation.is_cancelled() {
            return Err(ApiError::AccountMismatch);
        }
        if self.eof {
            return Ok(None);
        }

        loop {
            if let Some(end) = memchr::memchr(b'\n', &self.chunk) {
                if end > MAX_FRAME - self.partial.len() {
                    return Err(ApiError::ResponseTooLarge);
                }
                let frame = if self.partial.is_empty() {
                    decode(&self.chunk[..end])
                } else {
                    self.partial.extend_from_slice(&self.chunk[..end]);
                    let frame = decode(&self.partial);
                    self.partial.clear();
                    frame
                };
                self.chunk.advance(end + 1);
                return frame.map(Some);
            }
            if self.chunk.len() > MAX_FRAME - self.partial.len() {
                return Err(ApiError::ResponseTooLarge);
            }
            self.partial.extend_from_slice(&self.chunk);
            self.chunk = Bytes::new();

            let next = tokio::select! {
                biased;
                _ = self.cancellation.cancelled() => return Err(ApiError::AccountMismatch),
                next = self.response.chunk() => next?,
            };
            match next {
                Some(chunk) => self.chunk = chunk,
                None => {
                    self.eof = true;
                    return if self.partial.is_empty() {
                        Ok(None)
                    } else {
                        decode(&self.partial).map(Some)
                    };
                }
            }
        }
    }
}

fn decode(bytes: &[u8]) -> ApiResult<Frame> {
    let frame: Frame = serde_json::from_slice(bytes).map_err(|_| ApiError::Protocol)?;
    if frame.valid() {
        Ok(frame)
    } else {
        Err(ApiError::Protocol)
    }
}
