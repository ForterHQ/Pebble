use super::{ApiError, ApiResult};
use base64::{
    engine::general_purpose::{STANDARD, URL_SAFE_NO_PAD},
    Engine,
};
use reqwest::{
    header::{HeaderMap, HeaderValue, AUTHORIZATION, CONTENT_TYPE},
    Request,
};
use ring::{digest, hmac, rand};

pub(super) fn key(encoded: &str) -> ApiResult<hmac::Key> {
    let mut bytes = [0_u8; 32];
    let length = URL_SAFE_NO_PAD
        .decode_slice(encoded, &mut bytes)
        .map_err(|_| ApiError::Protocol)?;
    if length != bytes.len() {
        return Err(ApiError::Protocol);
    }
    Ok(hmac::Key::new(hmac::HMAC_SHA256, &bytes))
}

pub(super) fn nonce(length: usize) -> ApiResult<String> {
    use rand::SecureRandom;
    let mut bytes = vec![0; length];
    rand::SystemRandom::new()
        .fill(&mut bytes)
        .map_err(|_| ApiError::Protocol)?;
    Ok(URL_SAFE_NO_PAD.encode(bytes))
}

pub(super) fn sign(
    request: &mut Request,
    key_id: &str,
    key: &hmac::Key,
    now: i64,
    nonce: &str,
) -> ApiResult<()> {
    let body = match request.body() {
        Some(body) => body.as_bytes().ok_or(ApiError::Protocol)?,
        None => &[],
    };
    let digest = format!(
        "sha-256=:{}:",
        STANDARD.encode(digest::digest(&digest::SHA256, body))
    );
    let url = request.url();
    let authority = &url[url::Position::BeforeHost..url::Position::AfterPort];
    let mut components =
        String::from("\"@method\" \"@authority\" \"@path\" \"@query\" \"content-digest\"");
    let mut base = format!(
        "\"@method\": {}\n\"@authority\": {}\n\"@path\": {}\n\"@query\": ?{}\n\"content-digest\": {digest}",
        request.method(),
        authority,
        url.path(),
        url.query().unwrap_or_default(),
    );
    for header in [AUTHORIZATION, CONTENT_TYPE] {
        if let Some(value) = request.headers().get(&header) {
            components.push_str(&format!(" \"{header}\""));
            let value = value.to_str().map_err(|_| ApiError::Protocol)?;
            base.push_str(&format!("\n\"{header}\": {value}"));
        } else if header == CONTENT_TYPE && !body.is_empty() {
            return Err(ApiError::Protocol);
        }
    }
    let parameters = format!(
        "({components});created={now};nonce=\"{nonce}\";keyid=\"{key_id}\";alg=\"hmac-sha256\";tag=\"sync-auth-v1\""
    );
    base.push_str(&format!("\n\"@signature-params\": {parameters}"));
    let signature = STANDARD.encode(hmac::sign(key, base.as_bytes()));

    let headers = request.headers_mut();
    set_header(headers, "content-digest", &digest, false)?;
    set_header(
        headers,
        "signature-input",
        &format!("sig1={parameters}"),
        true,
    )?;
    set_header(headers, "signature", &format!("sig1=:{signature}:"), true)?;
    Ok(())
}

pub(super) fn set_header(
    headers: &mut HeaderMap,
    name: &'static str,
    value: &str,
    sensitive: bool,
) -> ApiResult<()> {
    let mut value = HeaderValue::from_str(value).map_err(|_| ApiError::Protocol)?;
    value.set_sensitive(sensitive);
    headers.insert(name, value);
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;
    use reqwest::Method;
    use serde::Deserialize;

    #[derive(Deserialize)]
    struct Vector {
        url: String,
        method: String,
        body: String,
        key: String,
        key_id: String,
        authorization: String,
        content_type: String,
        content_digest: String,
        created: i64,
        nonce: String,
        signature_input: String,
        signature: String,
    }

    #[test]
    fn matches_existing_go_swift_vector() {
        let vector: Vector = serde_json::from_str(include_str!(
            "../../../../../../testdata/request-signature-v1.json"
        ))
        .unwrap();
        let mut request = Request::new(
            Method::from_bytes(vector.method.as_bytes()).unwrap(),
            vector.url.parse().unwrap(),
        );
        *request.body_mut() = Some(vector.body.into());
        set_header(
            request.headers_mut(),
            "authorization",
            &vector.authorization,
            true,
        )
        .unwrap();
        set_header(
            request.headers_mut(),
            "content-type",
            &vector.content_type,
            false,
        )
        .unwrap();
        sign(
            &mut request,
            &vector.key_id,
            &key(&vector.key).unwrap(),
            vector.created,
            &vector.nonce,
        )
        .unwrap();
        assert_eq!(request.headers()["content-digest"], vector.content_digest);
        assert_eq!(request.headers()["signature-input"], vector.signature_input);
        assert_eq!(request.headers()["signature"], vector.signature);
    }
}
