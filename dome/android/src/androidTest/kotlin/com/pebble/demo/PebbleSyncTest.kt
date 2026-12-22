package com.pebble.demo

import android.content.Context
import androidx.test.ext.junit.runners.AndroidJUnit4
import androidx.test.platform.app.InstrumentationRegistry
import com.pebble.sdk.DatabaseMutation
import com.pebble.sdk.DatabaseSQL
import com.pebble.sdk.DatabaseSubscription
import com.pebble.sdk.Pebble
import com.pebble.sdk.PebbleEnvironment
import com.pebble.sdk.PebbleException
import kotlinx.coroutines.*
import kotlinx.coroutines.flow.*
import kotlinx.serialization.json.*
import org.junit.Assert.*
import org.junit.Assume.assumeTrue
import org.junit.Test
import org.junit.runner.RunWith
import java.io.File
import java.io.IOException
import java.security.MessageDigest
import java.util.Base64
import java.util.UUID
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger
import okhttp3.OkHttpClient
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.Protocol
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.Response
import okhttp3.ResponseBody.Companion.toResponseBody
import okio.Buffer
import kotlin.time.Duration.Companion.seconds

@RunWith(AndroidJUnit4::class)
class PebbleSyncTest {
    private val instrumentation get() = InstrumentationRegistry.getInstrumentation()
    private val context: Context get() = instrumentation.targetContext
    private val args get() = InstrumentationRegistry.getArguments()

    @Test fun appleCallbackResumesAfterClientRecreation() = runBlocking {
        val endpoint = "https://sync.example/${UUID.randomUUID()}"
        val now = java.time.Instant.now().epochSecond
        val proof = java.util.concurrent.atomic.AtomicReference<String>()
        val exchanges = AtomicInteger()
        val http = OkHttpClient.Builder().addInterceptor { chain ->
            val request = chain.request()
            val fields = Buffer().also { request.body!!.writeTo(it) }.readUtf8().let { Json.parseToJsonElement(it).jsonObject }
            val data = if (request.url.encodedPath.endsWith("/prepare")) {
                proof.set(fields.getValue("code_challenge").jsonPrimitive.content)
                """{"challenge_id":"test","provider":"apple","nonce":"nonce","state":"state","authorization_url":"https://appleid.apple.com/auth/authorize","redirect_uri":"https://sync.example/callback","client_id":"client","expires_at":${now + 300}}"""
            } else {
                exchanges.incrementAndGet()
                val verifier = fields.getValue("code_verifier").jsonPrimitive.content
                assertEquals(proof.get(), Base64.getUrlEncoder().withoutPadding()
                    .encodeToString(MessageDigest.getInstance("SHA-256").digest(verifier.encodeToByteArray())))
                """{"access_token":"access","refresh_token":"refresh","session_id":"session","key_id":"key","signing_key":"key","expires_at":${now + 300},"record":{"id":"apple-user","collectionId":"users","name":"","account_type":"registered","status":"active","extra":{}}}"""
            }
            Response.Builder().request(request).protocol(Protocol.HTTP_1_1).code(200).message("OK")
                .body(data.toResponseBody("application/json".toMediaType())).build()
        }.build()
        val first = Pebble(context, endpoint, http)
        try { first.auth.prepareOAuth("apple") } finally { first.close() }
        val second = Pebble(context, endpoint, http)
        try {
            assertNull(second.auth.resumeAppleLogin("wrong-state"))
            assertEquals(0, exchanges.get())
            assertEquals("apple-user", second.auth.resumeAppleLogin("state")?.user?.id)
            assertEquals(1, exchanges.get())
            assertNull(second.auth.resumeAppleLogin("state"))
        } finally {
            second.auth.clearLocalSession()
            second.close()
        }
    }

    @Test fun localSnapshotsTransactionsAndOfflineRestore() = runBlocking {
        val root = File(context.cacheDir, UUID.randomUUID().toString())
        val db = File(root, "db")
        val endpoint = "http://127.0.0.1:19537"
        val network = OkHttpClient.Builder().addInterceptor { throw IOException("offline test") }.build()
        val first = Pebble(context, endpoint, network, databaseDirectory = db)
        val expired = com.pebble.sdk.AuthSession(
            "unused", "unused", "test-session", "key1", "MDEyMzQ1Njc4OTAxMjM0NTY3ODkwMTIzNDU2Nzg5MDE", 1,
            com.pebble.sdk.UserPayload(UUID.randomUUID().toString(), "users", "本地用户", null, "registered", "active", emptyMap()),
        )
        first.auth.restore(expired)
        assertFalse(first.syncEnabled())
        first.database.replaceSchema(TodoSchema.schema)
        val repository = TodoRepository(first.database)
        val snapshotCount = AtomicInteger()
        val observed = MutableStateFlow<TodoSnapshot?>(null)
        val watch = launch { repository.observe().collect { observed.value = it; snapshotCount.incrementAndGet() } }
        withTimeout(5_000) { observed.first { it != null } }
        assertEquals(1, snapshotCount.get())
        delay(700)
        assertEquals(1, snapshotCount.get())

        repository.saveTag(null, "工作", "blue")
        val tag = withTimeout(5_000) { observed.first { it?.tags?.size == 1 } }!!.tags.single()
        repository.saveTask(null, "离线任务", "备注", setOf(tag.id))
        val task = withTimeout(5_000) { observed.first { it?.todos?.size == 1 } }!!.todos.single()
        assertEquals(listOf(tag.id), task.tagIDs)
        val storage = first.database.query(DatabaseSQL("SELECT typeof(tag_ids) AS storage FROM todos"))
        assertEquals(JsonPrimitive("text"), storage.single()["storage"])

        val before = snapshotCount.get()
        try {
            first.database.writeTransaction(listOf(DatabaseSQL("UPDATE todos SET title='rollback'"), DatabaseSQL("invalid sql")))
            fail("Invalid transaction should roll back")
        } catch (_: com.pebble.sdk.PebbleException.Database) {}
        assertEquals(JsonPrimitive("离线任务"), first.database.query(DatabaseSQL("SELECT title FROM todos")).single()["title"])
        delay(200)
        assertEquals(before, snapshotCount.get())
        repository.deleteTag(tag.id)
        val unlinked = withTimeout(5_000) { observed.first { it?.tags?.isEmpty() == true && it.todos.singleOrNull()?.tagIDs?.isEmpty() == true } }
        assertEquals(task.id, unlinked!!.todos.single().id)
        assertEquals(3L, first.database.syncStatuses().first().queuedTransactions)
        assertEquals(JsonPrimitive("读取 🪴"), first.database.reader().read(DatabaseSQL("SELECT ? AS value", listOf(JsonPrimitive("读取 🪴")))).single()["value"])
        watch.cancelAndJoin()
        first.close()

        val second = Pebble(context, endpoint, network, databaseDirectory = db)
        try {
            second.auth.restoreSession()
            assertEquals(expired.user.principal, second.auth.currentUser?.principal)
            assertFalse(second.syncEnabled())
            assertEquals(task.id, second.database.query(DatabaseSQL("SELECT id FROM todos")).single()["id"]?.jsonPrimitive?.content)
            second.realtime.start()
            TodoRepository(second.database).setCompleted(true, task.id)
            assertEquals(4L, second.database.syncStatuses().first().queuedTransactions)
            second.auth.logout()
            second.auth.restore(expired)
            assertEquals(4L, second.database.syncStatuses().first().queuedTransactions)
            assertEquals(JsonPrimitive("completed"), second.database.query(DatabaseSQL("SELECT status FROM todos")).single()["status"])
        } finally {
            second.auth.clearLocalSession()
            second.close()
            root.deleteRecursively()
        }
    }

    @Test fun realServerSyncCloudRetryAndRevocation() = runBlocking {
        val url = args.getString("server")
        val email = args.getString("email")
        val password = args.getString("password")
        assumeTrue("Provide the isolated server parameters", url != null && email != null && password != null)
        val root = File(context.cacheDir, UUID.randomUUID().toString())
        val dropResponse = AtomicBoolean(true)
        val http = OkHttpClient.Builder().addInterceptor { chain ->
            val response = chain.proceed(chain.request())
            if (chain.request().url.encodedPath == "/api/cloud/v1/call" && response.isSuccessful && dropResponse.getAndSet(false)) {
                response.close()
                throw IOException("successful response dropped for retry test")
            }
            response
        }.build()
        val a = Pebble(context, checkNotNull(url), http, persistSession = false, databaseDirectory = File(root, "a"), environment = PebbleEnvironment.DEVELOPMENT)
        // Simulate separate installations. The server replaces a prior session for the same device.
        val device = UUID.randomUUID().toString()
        val peerHttp = OkHttpClient.Builder().addInterceptor { chain ->
            val request = chain.request()
            val body = request.body
            if (body != null && request.url.encodedPath == "/api/auth/v1/password/login") {
                val fields = Buffer().also { body.writeTo(it) }.readUtf8().let { Json.parseToJsonElement(it).jsonObject }
                val separate = JsonObject(fields + ("device_id" to JsonPrimitive(device)))
                chain.proceed(request.newBuilder().post(separate.toString().toRequestBody(body.contentType())).build())
            } else {
                chain.proceed(request)
            }
        }.build()
        val b = Pebble(context, url, peerHttp, persistSession = false, databaseDirectory = File(root, "b"), environment = PebbleEnvironment.DEVELOPMENT)
        val title = "Android " + UUID.randomUUID()
        val schema = TodoSchema.schema
        try {
            a.auth.login(checkNotNull(email), checkNotNull(password))
            val bSession = b.auth.login(email, password)
            val user = b.auth.user()
            a.database.replaceSchema(schema)
            b.database.replaceSchema(schema)
            a.database.subscribe(DatabaseSubscription("todos"))
            b.database.subscribe(DatabaseSubscription("todos"))
            assertFalse(a.syncEnabled())
            val write = a.database.execute(DatabaseMutation("todos", "create", data = mapOf(
                "title" to JsonPrimitive(title), "status" to JsonPrimitive("open"), "tag_ids" to JsonArray(listOf(JsonPrimitive("tag-test"))),
            )))
            assertEquals(1, a.database.rows("todos").size)
            val watch = b.database.watch(DatabaseSQL("SELECT id,title FROM todos WHERE id=?", listOf(JsonPrimitive(write.id))))
            a.realtime.start()
            b.realtime.start()
            a.setSyncEnabled(true)
            b.setSyncEnabled(true)
            val received = withTimeoutOrNull(15_000) { watch.first { it.singleOrNull()?.get("title") == JsonPrimitive(title) } }
            if (received == null) fail("A=${a.database.syncStatuses().first()} B=${b.database.syncStatuses().first()} A failures=${a.database.syncFailures()}")
            assertEquals(JsonPrimitive("[\"tag-test\"]"), b.database.query(DatabaseSQL("SELECT tag_ids FROM todos WHERE id=?", listOf(JsonPrimitive(write.id)))).single()["tag_ids"])
            b.database.execute(DatabaseMutation("todos", "update", write.id, mapOf("title" to JsonPrimitive("from peer"))))
            val localWatch = a.database.watch(DatabaseSQL("SELECT title FROM todos WHERE id=?", listOf(JsonPrimitive(write.id))))
            val patch = withTimeoutOrNull(20_000) { localWatch.first { it.singleOrNull()?.get("title") == JsonPrimitive("from peer") } }
            assertNotNull("Android B patch A=${a.database.syncStatuses().first()} B=${b.database.syncStatuses().first()} B failures=${b.database.syncFailures()}", patch)

            val cloud = JsonObject(mapOf("title" to JsonPrimitive("cloud " + UUID.randomUUID()), "requestId" to JsonPrimitive(UUID.randomUUID().toString())))
            assertTrue(a.functions.list().any { it.name == "todos.create" })
            try {
                a.functions.invoke("todos.create", JsonObject(cloud + ("title" to JsonPrimitive(false))))
                fail("Invalid cloud input should return a structured error")
            } catch (error: PebbleException.Server) {
                assertEquals(400, error.status)
                assertEquals("INVALID_INPUT", error.code)
                assertEquals("title", error.fields.single().path)
                assertEquals("string", error.fields.single().expected)
                assertTrue(error.body.isNotEmpty())
            }
            try { a.functions.invoke("todos.create", cloud); fail("Response should have been dropped") }
            catch (_: IOException) {}
            val result = a.functions.invoke("todos.create", cloud).jsonObject
            assertEquals(result, a.functions.invoke("todos.create", cloud))
            val cloudWatch = b.database.watch(DatabaseSQL("SELECT id FROM todos WHERE title=?", listOf(cloud.getValue("title"))))
            val synced = withTimeoutOrNull(25_000) { cloudWatch.first { it.isNotEmpty() } }
            assertNotNull("Cloud write reached B: ${b.database.syncStatuses().first()}", synced)
            assertEquals(listOf(mapOf("id" to result.getValue("id"))), synced)

            val profileName = "同步资料 " + UUID.randomUUID().toString().take(6)
            a.auth.user().update(name = profileName)
            withTimeout(20_000) { user.profile.first { it.name == profileName } }

            val checkpoint = a.database.requestCheckpoint()
            checkpoint.waitForSync(20.seconds)
            assertTrue(checkpoint.hasSynced())
            b.database.execute(DatabaseMutation("todos", "delete", write.id))
            withTimeout(25_000) { localWatch.first { it.isEmpty() } }

            a.auth.revokeSession(bSession.sessionID)
            withTimeout(25_000) { b.auth.users.first { it == null } }
            assertNull(b.auth.currentSession)
        } finally {
            a.close()
            b.close()
            root.deleteRecursively()
        }
    }
    @Test fun interoperatesWithAppleSdk() = runBlocking {
        val url = args.getString("server")
        val email = args.getString("email")
        val password = args.getString("password")
        val marker = args.getString("interop")
        assumeTrue("Start the Swift interop test on the same Development server", url != null && email != null && password != null && marker != null)
        val root = File(context.cacheDir, UUID.randomUUID().toString())
        val pebble = Pebble(context, checkNotNull(url), persistSession = false, databaseDirectory = root, environment = PebbleEnvironment.DEVELOPMENT)
        try {
            pebble.auth.login(checkNotNull(email), checkNotNull(password))
            pebble.database.replaceSchema(TodoSchema.schema)
            pebble.subscribe("todos")
            val write = pebble.database.execute(DatabaseMutation("todos", "create", data = mapOf(
                "title" to JsonPrimitive("$marker-android"),
                "status" to JsonPrimitive("open"),
                "tag_ids" to JsonArray(listOf(JsonPrimitive("android"))),
            )))
            pebble.setSyncEnabled(true)
            val rows = pebble.database.watch(DatabaseSQL("SELECT title FROM todos WHERE id=?", listOf(JsonPrimitive(write.id))))
            val fromApple = withTimeoutOrNull(45_000) { rows.first { it.singleOrNull()?.get("title") == JsonPrimitive("$marker-apple") } }
            assertNotNull("Apple patch was not received: ${pebble.database.syncStatuses().first()}", fromApple)
            pebble.database.execute(DatabaseMutation("todos", "update", write.id, mapOf("title" to JsonPrimitive("$marker-complete"))))
            withTimeout(30_000) { pebble.database.syncStatuses().first { it.queuedTransactions == 0L } }
            assertTrue(pebble.database.syncFailures().isEmpty())
        } finally {
            pebble.close()
            root.deleteRecursively()
        }
    }

    @Test fun interoperatesWithFlutterSdk() = runBlocking {
        val url = args.getString("server")
        val email = args.getString("email")
        val password = args.getString("password")
        val marker = args.getString("flutterInterop")
        assumeTrue("Start the Flutter peer on the same Development server", url != null && email != null && password != null && marker != null)
        val root = File(context.cacheDir, UUID.randomUUID().toString())
        val pebble = Pebble(context, checkNotNull(url), persistSession = false, databaseDirectory = root, environment = PebbleEnvironment.DEVELOPMENT)
        try {
            pebble.auth.login(checkNotNull(email), checkNotNull(password))
            pebble.database.replaceSchema(Json.parseToJsonElement(
                """{"tables":[{"name":"notes","columns":[{"name":"title","type":"text"}]}]}"""
            ).jsonObject)
            pebble.subscribe("notes")
            pebble.realtime.start()
            pebble.setSyncEnabled(true)
            val records = pebble.database.watch(DatabaseSQL(
                "SELECT id, title FROM notes WHERE title IN (?, ?, ?)",
                listOf("from Flutter", "from Kotlin", "complete").map { JsonPrimitive("$marker $it") }
            ))
            val fromFlutter = withTimeout(60_000) {
                records.first { rows -> rows.any { it["title"] == JsonPrimitive("$marker from Flutter") } }
            }
            val id = fromFlutter.single { it["title"] == JsonPrimitive("$marker from Flutter") }
                .getValue("id").jsonPrimitive.content
            pebble.database.execute(DatabaseMutation("notes", "update", id, mapOf("title" to JsonPrimitive("$marker from Kotlin"))))
            withTimeout(60_000) {
                records.first { rows -> rows.any { it["id"] == JsonPrimitive(id) && it["title"] == JsonPrimitive("$marker complete") } }
            }
            assertTrue(pebble.database.syncFailures().isEmpty())
        } finally {
            pebble.close()
            root.deleteRecursively()
        }
    }

}
