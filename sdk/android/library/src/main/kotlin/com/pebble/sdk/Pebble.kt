package com.pebble.sdk

import android.content.Context
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.decodeFromJsonElement
import okhttp3.HttpUrl.Companion.toHttpUrl
import okhttp3.OkHttpClient
import java.io.File
import java.util.concurrent.TimeUnit

class Pebble(
    context: Context,
    url: String,
    httpClient: OkHttpClient = OkHttpClient.Builder().callTimeout(30, TimeUnit.SECONDS).build(),
    persistSession: Boolean = true,
    syncParameters: Map<String, JSONValue> = emptyMap(),
    includeDefaultStreams: Boolean = true,
    databaseDirectory: File? = null,
    syncOnWrite: Boolean = true,
    environment: PebbleEnvironment = PebbleEnvironment.current,
    notificationLanguage: () -> NotificationLanguage = {
        val locales = context.applicationContext.resources.configuration.locales
        NotificationLanguage(List(locales.size()) { locales[it].toLanguageTag() }, java.util.Locale.getDefault().country)
    },
) {
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
    private val base = url.trim().toHttpUrl().also {
        require(it.username.isEmpty() && it.password.isEmpty() && it.query == null && it.fragment == null) {
            "请输入完整的 HTTP 或 HTTPS 服务地址，不含账号、查询参数或片段。"
        }
    }
    val auth = AuthClient(context.applicationContext, base, environment, httpClient, scope, persistSession, notificationLanguage)
    val database = DatabaseClient(base, context.applicationContext, auth, environment, scope, syncParameters,
        includeDefaultStreams, databaseDirectory, syncOnWrite)
    val realtime = RealtimeClient(database, auth)
    val functions = FunctionsClient(auth)
    val storage = StorageClient(auth)
    val users = UsersClient(auth, database)

    suspend fun syncEnabled() = database.syncEnabled()
    suspend fun setSyncEnabled(enabled: Boolean) = database.setSyncEnabled(enabled)
    suspend fun subscribe(stream: String, parameters: Map<String, JSONValue>? = null, priority: Int? = null, ttl: Long? = null) =
        database.subscribe(DatabaseSubscription(stream, parameters, priority, ttl))
    suspend fun close() {
        realtime.stop()
        try { database.close() } finally { scope.cancel() }
    }

    companion object { val environment get() = PebbleEnvironment.current }
}

class RealtimeClient internal constructor(private val database: DatabaseClient, private val auth: AuthClient) {
    private val mutex = Mutex()
    suspend fun start() = mutex.withLock { auth.startEvents(); database.start() }
    suspend fun stop() = mutex.withLock { auth.stopEvents(); database.stop() }
}

@Serializable data class CloudMethod(val name: String, val description: String? = null, val auth: String, val module: String)
@Serializable private data class CloudMethodList(val methods: List<CloudMethod>)
@Serializable private data class CloudMethodResult(val result: JSONValue)

class FunctionsClient internal constructor(private val auth: AuthClient) {
    suspend fun list(): List<CloudMethod> = cloudError {
        wire.decodeFromString<CloudMethodList>(auth.send(auth.request("api/cloud/v1/methods")).decodeToString()).methods
    }

    suspend fun invoke(name: String, input: JSONValue = emptyObject): JSONValue = cloudError {
        val request = auth.request("api/cloud/v1/call", JsonObject(mapOf("name" to JsonPrimitive(name), "input" to input)))
        wire.decodeFromString<CloudMethodResult>(auth.send(request).decodeToString()).result
    }

    private inline fun <T> cloudError(block: () -> T): T = try { block() }
    catch (error: AuthAPIError) {
        val fields = runCatching { parseObject(error.responseBody).entriesArray("fields") }.getOrNull()
            .orEmpty().mapNotNull { runCatching { wire.decodeFromJsonElement<APIFieldIssue>(it) }.getOrNull() }
        throw PebbleException.Server(error.status, error.responseBody.encodeToByteArray(), error.code, fields, error.message)
    }
}

class StorageClient internal constructor(private val auth: AuthClient) {
    suspend fun uploadAvatar(jpeg: ByteArray, user: User) {
        if (user !== auth.currentUser) throw PebbleException.AccountMismatch()
        user.update(avatarJPEG = jpeg)
    }
    suspend fun downloadAvatar(user: User): ByteArray {
        if (user !== auth.currentUser) throw PebbleException.AccountMismatch()
        return user.downloadAvatar()
    }
}
