package com.pebble.sdk

import okhttp3.MediaType.Companion.toMediaType
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import org.junit.Assert.assertEquals
import org.junit.Test
import java.io.File
import java.time.Instant

class RequestSignerTest {
    @Test fun matchesSharedRequestSignatureVector() {
        val path = File("../../../testdata/request-signature-v1.json")
        val vector = parseObject(path.readText())
        fun field(name: String) = checkNotNull(vector.text(name))
        val request = Request.Builder().url(field("url"))
            .method(field("method"), field("body").encodeToByteArray().toRequestBody(field("content_type").toMediaType()))
            .header("Authorization", field("authorization")).build()
        val credentials = AuthSession("", "", "", field("key_id"), field("key"), 0,
            UserPayload("", "", "", null, "", "", emptyMap()))
        val signed = RequestSigner.sign(request, credentials, Instant.ofEpochSecond(vector.number("created")), field("nonce"))
        assertEquals(field("content_digest"), signed.header("Content-Digest"))
        assertEquals(field("signature_input"), signed.header("Signature-Input"))
        assertEquals(field("signature"), signed.header("Signature"))
    }
}
