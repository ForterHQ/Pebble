//! 认证、一次性验证码和账号操作。
use pebble_transport::{ApiError, ApiResult, Client, LoginInput, Operation};
use serde::{Deserialize, Serialize};
use serde_json::{json, Value};

/// 用户选择的认证渠道。
pub enum Destination {
    Email(String),
    Phone(String),
}
impl Destination {
    fn parts(self) -> (&'static str, String) {
        match self {
            Self::Email(v) => ("email", v),
            Self::Phone(v) => ("phone", v),
        }
    }
}

/// 验证码用途。服务端在消费时再次校验。
#[derive(Clone, Copy, Debug, PartialEq, Serialize, Deserialize)]
pub enum OtpPurpose {
    #[serde(rename = "login")]
    SignIn,
    #[serde(rename = "register")]
    SignUp,
    #[serde(rename = "reset")]
    Recovery,
    #[serde(rename = "bind")]
    LinkIdentity,
    #[serde(rename = "reverify")]
    Reauthentication,
}

#[derive(Deserialize)]
pub struct Challenge {
    pub expires_at: i64,
    pub retry_after: u32,
    pub masked_destination: String,
    challenge_id: String,
}

/// 仅在发起认证的客户端和会话中有效。
pub struct OtpChallenge {
    pub info: Challenge,
    purpose: OtpPurpose,
    channel: &'static str,
    target: String,
    owner: Client,
    generation: u64,
}

/// 更新资料可提交的内容。扩展字段由服务端按用户表定义检查。
pub enum UserUpdate {
    Profile {
        name: Option<String>,
        extra: serde_json::Map<String, Value>,
    },
    Avatar(Vec<u8>),
    RemoveAvatar,
}

pub struct Auth<'a>(pub &'a Client);

impl Auth<'_> {
    /// 请求邮箱或手机验证码。
    pub async fn send_otp(&self, to: Destination, purpose: OtpPurpose) -> ApiResult<OtpChallenge> {
        self.send_localized_otp(to, purpose, "", "").await
    }
    /// 指定通知语言，验证码目标仅保存在本次挑战中。
    pub async fn send_localized_otp(
        &self,
        to: Destination,
        purpose: OtpPurpose,
        locale: &str,
        region: &str,
    ) -> ApiResult<OtpChallenge> {
        let (channel, target) = to.parts();
        let generation = *self.0.account_changes().borrow();
        let request = json!({
            "target": target,
            "channel": channel,
            "purpose": purpose,
            "locale": locale,
            "region": region,
        });
        let data = self
            .0
            .call(Operation::RequestCode, request.to_string().as_bytes())
            .await?;
        let info = serde_json::from_slice(&data).map_err(|_| ApiError::Protocol)?;
        Ok(OtpChallenge {
            info,
            purpose,
            channel,
            target,
            owner: self.0.clone(),
            generation,
        })
    }

    async fn consume(
        &self,
        c: &OtpChallenge,
        purpose: OtpPurpose,
        code: &str,
        mut body: Value,
    ) -> ApiResult<Vec<u8>> {
        if purpose != c.purpose
            || !self
                .0
                .account_changes()
                .same_channel(&c.owner.account_changes())
            || *self.0.account_changes().borrow() != c.generation
        {
            return Err(ApiError::InvalidArgument(
                "验证码用途或所属会话不匹配".into(),
            ));
        }
        body["challenge_id"] = json!(c.info.challenge_id);
        body["channel"] = json!(c.channel);
        body["target"] = json!(c.target);
        body["code"] = json!(code);
        if purpose != OtpPurpose::Reauthentication {
            body["purpose"] = json!(purpose);
        }
        let operation = match purpose {
            OtpPurpose::SignIn => Operation::VerifyCode,
            OtpPurpose::SignUp => Operation::SignUp,
            OtpPurpose::Recovery => Operation::ResetPassword,
            OtpPurpose::LinkIdentity => Operation::Bind,
            OtpPurpose::Reauthentication => Operation::Reverify,
        };
        self.0.call(operation, body.to_string().as_bytes()).await
    }

    /// 登录已存在的账号。
    pub async fn verify_otp(&self, c: &OtpChallenge, code: &str) -> ApiResult<Vec<u8>> {
        self.consume(c, OtpPurpose::SignIn, code, json!({})).await
    }
    /// 验证注册验证码、创建账号并登录。
    pub async fn sign_up(
        &self,
        c: &OtpChallenge,
        code: &str,
        password: Option<&str>,
        name: Option<&str>,
    ) -> ApiResult<Vec<u8>> {
        self.consume(
            c,
            OtpPurpose::SignUp,
            code,
            json!({"password":password,"name":name}),
        )
        .await
    }
    /// 验证找回密码凭证并重置密码。
    pub async fn reset_password(
        &self,
        c: &OtpChallenge,
        code: &str,
        password: &str,
    ) -> ApiResult<Vec<u8>> {
        self.consume(c, OtpPurpose::Recovery, code, json!({"password":password}))
            .await
    }
    /// 关联已验证的联系方式。
    pub async fn link_identity(&self, c: &OtpChallenge, code: &str) -> ApiResult<Vec<u8>> {
        self.consume(c, OtpPurpose::LinkIdentity, code, json!({}))
            .await
    }
    /// 重新验证当前账号。
    pub async fn reauthenticate(&self, c: &OtpChallenge, code: &str) -> ApiResult<Vec<u8>> {
        self.consume(c, OtpPurpose::Reauthentication, code, json!({}))
            .await
    }
    /// 使用账号和密码登录。
    pub async fn sign_in_with_password(&self, to: Destination, password: String) -> ApiResult<()> {
        let (channel, target) = to.parts();
        self.0
            .login(LoginInput {
                channel: channel.into(),
                target,
                password,
            })
            .await
    }
    /// 仅更新资料，凭证通过单独的接口修改。
    pub async fn update_user(&self, update: UserUpdate) -> ApiResult<Vec<u8>> {
        let fields = match update {
            UserUpdate::Profile { name, extra } => json!({"name": name, "extra": extra}),
            UserUpdate::Avatar(jpeg) => return self.0.upload_avatar(&jpeg).await,
            UserUpdate::RemoveAvatar => json!({"remove_avatar": true}),
        };
        self.0
            .call(Operation::UpdateProfile, fields.to_string().as_bytes())
            .await
    }

    /// 通过当前密码重新验证，返回本次验证的截止时间。
    pub async fn reauthenticate_with_password(&self, password: &str) -> ApiResult<i64> {
        let request = json!({"password": password});
        let data = self
            .0
            .call(Operation::Reverify, request.to_string().as_bytes())
            .await?;
        let result: Value = serde_json::from_slice(&data).map_err(|_| ApiError::Protocol)?;
        result["valid_until"].as_i64().ok_or(ApiError::Protocol)
    }
    /// 重新验证成功后修改密码。
    pub async fn change_password(&self, password: &str) -> ApiResult<()> {
        self.0
            .call(
                Operation::ChangePassword,
                json!({"password":password}).to_string().as_bytes(),
            )
            .await?;
        Ok(())
    }
    /// 退出当前会话。
    pub async fn sign_out(&self) -> ApiResult<()> {
        self.0.logout().await
    }
}

/// 第三方授权请求。原生界面需要的参数保存在 request 中。
pub struct OAuthChallenge {
    pub request: Vec<u8>,
    owner: Client,
    generation: u64,
    binding: bool,
}

/// 原生界面返回的授权结果。
pub struct OAuthResult {
    pub code: String,
    pub state: String,
}

impl Auth<'_> {
    /// 请求第三方授权参数并记录发起会话。
    pub async fn begin_oauth(&self, provider: &str, binding: bool) -> ApiResult<OAuthChallenge> {
        let generation = *self.0.account_changes().borrow();
        let request = self
            .0
            .call(
                Operation::PrepareOAuth,
                json!({"provider":provider,"binding":binding})
                    .to_string()
                    .as_bytes(),
            )
            .await?;
        Ok(OAuthChallenge {
            request,
            owner: self.0.clone(),
            generation,
            binding,
        })
    }

    /// 核对原生回调并在发起会话内交换授权码。
    pub async fn finish_oauth(
        &self,
        challenge: &OAuthChallenge,
        response: OAuthResult,
    ) -> ApiResult<Vec<u8>> {
        if !self
            .0
            .account_changes()
            .same_channel(&challenge.owner.account_changes())
            || *self.0.account_changes().borrow() != challenge.generation
        {
            return Err(ApiError::AccountMismatch);
        }
        let request: Value =
            serde_json::from_slice(&challenge.request).map_err(|_| ApiError::Protocol)?;
        if request["state"] != response.state || response.code.is_empty() {
            return Err(ApiError::InvalidArgument("第三方授权回调状态不匹配".into()));
        }
        let body = json!({"challenge_id":request["challenge_id"],"state":response.state,"code":response.code,"binding":challenge.binding});
        self.0
            .call(Operation::CompleteOAuth, body.to_string().as_bytes())
            .await
    }

    /// 由宿主展示原生授权界面，SDK 完成登录。
    pub async fn sign_in_with_oauth<F, Fut>(&self, provider: &str, present: F) -> ApiResult<Vec<u8>>
    where
        F: FnOnce(Vec<u8>) -> Fut,
        Fut: std::future::Future<Output = ApiResult<OAuthResult>>,
    {
        let challenge = self.begin_oauth(provider, false).await?;
        let result = present(challenge.request.clone()).await?;
        self.finish_oauth(&challenge, result).await
    }
    /// 匿名登录。
    pub async fn sign_in_anonymously(&self) -> ApiResult<()> {
        self.0.login_anonymously().await
    }
    /// 主动刷新登录会话。
    pub async fn refresh_session(&self) -> ApiResult<()> {
        self.0.refresh_session().await
    }
    /// 获取最新账号资料。
    pub async fn get_user(&self) -> ApiResult<Value> {
        let data = self.0.call(Operation::Me, &[]).await?;
        serde_json::from_slice(&data).map_err(|_| ApiError::Protocol)
    }
}
