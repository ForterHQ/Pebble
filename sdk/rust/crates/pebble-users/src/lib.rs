//! 用户资料与会话范围内的持续观察。
use pebble_transport::{ApiResult, Client, LiveProfiles, Operation};
pub struct Users<'a>(pub &'a Client);
impl Users<'_> {
    /// 读取单个用户的公开资料。
    pub async fn get(&self, id: &str) -> ApiResult<Vec<u8>> {
        self.0
            .call(
                Operation::User,
                serde_json::json!({"id":id}).to_string().as_bytes(),
            )
            .await
    }
    /// 观察用户资料，切换账号后终止。
    pub fn watch(&self, ids: Vec<String>, generation: u64) -> ApiResult<LiveProfiles> {
        self.0.live_profiles(ids, generation)
    }
}
