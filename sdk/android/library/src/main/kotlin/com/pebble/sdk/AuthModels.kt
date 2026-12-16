package com.pebble.sdk

import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable
import java.io.IOException

@Serializable
data class UserPayload(
    val id: String,
    val collectionId: String,
    val name: String,
    val avatar: String? = null,
    @SerialName("account_type") val accountType: String,
    val status: String,
    val extra: Map<String, JSONValue>,
    val updated: String? = null,
) {
    val principal get() = "$collectionId:$id"
    internal fun sameProfile(other: UserPayload) = copy(updated = null) == other.copy(updated = null)
}

@Serializable
data class AuthSession(
    @SerialName("access_token") val accessToken: String,
    @SerialName("refresh_token") val refreshToken: String,
    @SerialName("session_id") val sessionID: String,
    @SerialName("key_id") val keyID: String,
    @SerialName("signing_key") val signingKey: String,
    @SerialName("expires_at") val expiresAt: Long,
    @SerialName("record") val user: UserPayload,
) {
    override fun toString() = "AuthSession(expiresAt=$expiresAt)"
}

@Serializable
data class LoginMethod(val key: String, val enabled: Boolean, val ready: Boolean, val config: Map<String, JSONValue>) {
    val id get() = key
    val passwordEnabled get() = config["password"] == kotlinx.serialization.json.JsonPrimitive(true)
    val codeEnabled get() = config["code"] == kotlinx.serialization.json.JsonPrimitive(true)
}

@Serializable
data class AuthCapabilities(
    val methods: List<LoginMethod>,
    @SerialName("registration_enabled") val registrationEnabled: Boolean,
    @SerialName("product_name") val productName: String,
    val mode: String,
) {
    fun available(key: String) = methods.any { it.key == key && it.enabled && it.ready }
}

@Serializable
data class VerificationChallenge(
    @SerialName("challenge_id") val challengeID: String,
    @SerialName("expires_at") val expiresAt: Long,
    @SerialName("retry_after") val retryAfter: Int,
    val locale: String? = null,
)

@Serializable
data class BoundIdentity(val id: String, val provider: String, val subject: String, @SerialName("verified_at") val verifiedAt: Long? = null)

@Serializable
data class AuthDevice(
    val id: String, val platform: String, val name: String? = null, val model: String,
    @SerialName("os_version") val osVersion: String,
    @SerialName("app_version") val appVersion: String,
    @SerialName("app_build") val appBuild: String,
    @SerialName("first_seen_at") val firstSeenAt: Long,
    @SerialName("last_seen_at") val lastSeenAt: Long,
    @SerialName("last_ip") val lastIP: String,
    @SerialName("user_agent") val userAgent: String,
    @SerialName("session_count") val sessionCount: Int,
)

@Serializable
data class DeviceSession(
    val id: String, @SerialName("device_id") val deviceID: String,
    @SerialName("created_at") val createdAt: Long, @SerialName("last_seen_at") val lastSeenAt: Long,
    @SerialName("refreshed_at") val refreshedAt: Long, @SerialName("revoked_at") val revokedAt: Long? = null,
)

@Serializable
data class OAuthChallenge(
    @SerialName("challenge_id") val challengeID: String,
    val provider: String,
    val nonce: String,
    val state: String,
    @SerialName("authorization_url") val authorizationURL: String,
    @SerialName("redirect_uri") val redirectURI: String,
    @SerialName("client_id") val clientID: String,
    @SerialName("expires_at") val expiresAt: Long,
    internal val browserVerifier: String? = null,
) {
    override fun toString() = "OAuthChallenge(provider=$provider)"
}

class AuthAPIError @JvmOverloads constructor(
    val code: String, override val message: String, val status: Int, internal val responseBody: String = "",
) : PebbleException(message) {
    internal val requiresAccessRefresh get() = status == 401 && code in setOf("ACCESS_EXPIRED", "INVALID_TOKEN")
    internal val endsSession get() = status == 401 && code in setOf(
        "SESSION_NOT_FOUND", "SESSION_REVOKED", "ACCOUNT_INACTIVE", "SESSION_EXPIRED", "SESSION_INACTIVE",
        "REFRESH_INVALID", "REFRESH_REPLAY",
    )
}

enum class AuthEvent { INITIAL_SESSION, SIGNED_IN, TOKEN_REFRESHED, USER_UPDATED, SIGNED_OUT }
enum class UserChange { UPDATED, SIGNED_OUT }

internal fun Throwable.isRetryableConnection() = this is IOException ||
    (this is AuthAPIError && (status == 408 || status == 429 || status in 500..599))
