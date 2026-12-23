package com.pebble.demo

import androidx.test.ext.junit.runners.AndroidJUnit4
import androidx.test.platform.app.InstrumentationRegistry
import com.pebble.sdk.AuthSession
import com.pebble.sdk.Pebble
import com.pebble.sdk.UserFetchPolicy
import com.pebble.sdk.UserPayload
import kotlinx.coroutines.cancelAndJoin
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import okhttp3.OkHttpClient
import okhttp3.Protocol
import okhttp3.Response
import okhttp3.ResponseBody.Companion.toResponseBody
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Test
import org.junit.runner.RunWith
import java.io.File
import java.time.Instant
import java.util.UUID
import java.util.concurrent.atomic.AtomicReference

@RunWith(AndroidJUnit4::class)
class UserProfilesTest {
    @Test fun profileCacheNotifiesAfterCommitAndEvictsUnavailableProfiles() = runBlocking {
        val context = InstrumentationRegistry.getInstrumentation().targetContext
        val directory = File(context.cacheDir, UUID.randomUUID().toString())
        val response = AtomicReference("""
            {"users":[{"id":"bob","status":"updated","profile":{"id":"bob","name":"Bob","version":"one"}}]}
        """.trimIndent())
        val client = OkHttpClient.Builder().addInterceptor { chain ->
            val request = chain.request()
            assertEquals("/api/auth/v1/users/lookup", request.url.encodedPath)
            assertEquals("POST", request.method)
            assertNotNull(request.header("Signature"))
            Response.Builder().request(request).protocol(Protocol.HTTP_1_1).code(200).message("OK")
                .body(response.get().toResponseBody()).build()
        }.build()
        val pebble = Pebble(context, "https://example.test", client, persistSession = false, databaseDirectory = directory)
        try {
            pebble.auth.restore(AuthSession(
                "token", "refresh", "session", "key",
                "MDEyMzQ1Njc4OTAxMjM0NTY3ODkwMTIzNDU2Nzg5MDE", Instant.now().epochSecond + 300,
                UserPayload("alice", "users", "", null, "registered", "active", emptyMap()),
            ))
            val profiles = Channel<String?>(Channel.UNLIMITED)
            val watch = launch { pebble.users.watch("bob").collect { profiles.send(it?.name) } }
            try {
                suspend fun next() = withTimeout(4_000) { profiles.receive() }
                assertNull(next())
                assertEquals("Bob", pebble.users.get("bob", UserFetchPolicy.RemoteOnly)?.name)
                assertNull(pebble.users.get("bob", UserFetchPolicy.LocalOnly))
                pebble.users.getMany(listOf("bob", "bob"), UserFetchPolicy.RemoteAndStore)
                assertEquals("Bob", next())
                assertEquals("Bob", pebble.users.get("bob")?.name)
                response.set("""{"users":[{"id":"bob","status":"unavailable"}]}""")
                assertNull(pebble.users.get("bob", UserFetchPolicy.RemoteAndStore))
                assertNull(next())
                assertNull(pebble.users.get("bob", UserFetchPolicy.LocalOnly))
            } finally {
                watch.cancelAndJoin()
            }
        } finally {
            pebble.close()
            directory.deleteRecursively()
        }
    }
}
