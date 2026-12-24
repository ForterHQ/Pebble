use super::{serialize, ApiError, ApiResult, Client, Operation};
use serde::{Deserialize, Serialize};
use serde_json::{json, Value};

#[derive(Deserialize, Serialize)]
pub struct LoginInput {
    pub channel: String,
    pub target: String,
    pub password: String,
}

#[derive(Deserialize, Serialize)]
pub struct CloudMethod {
    pub name: String,
    pub description: Option<String>,
    pub auth: String,
    pub module: String,
}

impl Client {
    pub async fn login(&self, input: LoginInput) -> ApiResult<()> {
        self.call(Operation::Login, &serialize(&input)?).await?;
        Ok(())
    }

    pub async fn login_anonymously(&self) -> ApiResult<()> {
        self.call(Operation::LoginAnonymously, &[]).await?;
        Ok(())
    }

    pub async fn list_functions(&self) -> ApiResult<Vec<CloudMethod>> {
        let data = self.call(Operation::ListFunctions, &[]).await?;
        serde_json::from_slice(&data).map_err(|_| ApiError::Protocol)
    }

    pub async fn invoke_function(&self, name: String, input: Value) -> ApiResult<Value> {
        let data = self
            .call(
                Operation::InvokeFunction,
                &serialize(&json!({
                    "name": name, "input": input,
                }))?,
            )
            .await?;
        serde_json::from_slice(&data).map_err(|_| ApiError::Protocol)
    }
}
