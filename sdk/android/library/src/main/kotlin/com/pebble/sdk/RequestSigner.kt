package com.pebble.sdk

import okhttp3.Request
import okio.Buffer
import java.security.MessageDigest
import java.security.SecureRandom
import java.time.Instant
import java.util.Base64
import java.util.Locale
import javax.crypto.Mac
import javax.crypto.spec.SecretKeySpec

object RequestSigner {
    private val random = SecureRandom()
    private val base64 = Base64.getEncoder()
    private val urlBase64 = Base64.getUrlEncoder().withoutPadding()

    fun sign(request: Request, credentials: AuthSession, now: Instant = Instant.now(), nonce: String? = null): Request {
        val key = Base64.getUrlDecoder().decode(credentials.signingKey)
        if (key.size != 32 || request.body?.isOneShot() == true || request.body?.isDuplex() == true) {
            throw PebbleException.InvalidResponse()
        }
        val body = Buffer().also { request.body?.writeTo(it) }.readByteArray()
        val digest = "sha-256=:${base64.encodeToString(MessageDigest.getInstance("SHA-256").digest(body))}:"
        val url = request.url
        val defaultPort = if (url.isHttps) 443 else 80
        val host = if (':' in url.host) "[${url.host}]" else url.host
        val authority = if (url.port == defaultPort) host else "$host:${url.port}"
        val components = linkedMapOf(
            "@method" to request.method.uppercase(Locale.ROOT),
            "@authority" to authority.lowercase(Locale.ROOT),
            "@path" to url.encodedPath,
            "@query" to "?${url.encodedQuery.orEmpty()}",
            "content-digest" to digest,
        )
        request.header("Authorization")?.let { components["authorization"] = it }
        val type = request.header("Content-Type") ?: request.body?.contentType()?.toString()
        if (type != null) components["content-type"] = type
        else if (body.isNotEmpty()) throw PebbleException.InvalidResponse()
        val actualNonce = nonce ?: urlBase64.encodeToString(ByteArray(24).also(random::nextBytes))
        val parameters = components.keys.joinToString(" ", "(", ")") { "\""+it+"\"" } +
            ";created=${now.epochSecond};nonce=\"$actualNonce\";keyid=\"${credentials.keyID}\";alg=\"hmac-sha256\";tag=\"sync-auth-v1\""
        val message = components.entries.joinToString("\n") { "\""+it.key+"\": "+it.value } + "\n\"@signature-params\": $parameters"
        val signature = Mac.getInstance("HmacSHA256").apply { init(SecretKeySpec(key, "HmacSHA256")) }
            .doFinal(message.encodeToByteArray())
        return request.newBuilder().apply { if (type != null) header("Content-Type", type) }
            .header("Content-Digest", digest)
            .header("Signature-Input", "sig1=$parameters")
            .header("Signature", "sig1=:${base64.encodeToString(signature)}:")
            .build()
    }
}
