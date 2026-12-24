//! 已登录账号可调用的云方法。
use pebble_transport::{ApiResult, Client, CloudMethod};
use serde_json::Value;
pub struct Functions<'a>(pub &'a Client);
impl Functions<'_> {
    /// 列出可用方法及其描述。
    pub async fn list(&self) -> ApiResult<Vec<CloudMethod>> {
        self.0.list_functions().await
    }
    /// 提交一次云方法请求并读取 JSON 结果。
    pub async fn invoke(&self, name: &str, body: Value) -> ApiResult<Value> {
        self.0.invoke_function(name.to_owned(), body).await
    }
}
