package com.pebble.sdk

import android.content.Context
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.encodeToJsonElement
import java.io.File

class Pebble(
    context: Context,
    url: String,
    persistSession: Boolean = true,
    includeDefaultStreams: Boolean = true,
    subscriptions: List<DatabaseSubscription> = emptyList(),
    databaseDirectory: File? = null,
    environment: PebbleEnvironment = PebbleEnvironment.current,
    notificationLanguage: () -> NotificationLanguage = { NotificationLanguage.current() },
) {
    private val app = context.applicationContext
    private val endpoint = url.trim().trimEnd('/')
    private val streams = JsonObject(mapOf(
        "include_defaults" to JsonPrimitive(includeDefaultStreams),
        "subscriptions" to wire.encodeToJsonElement(subscriptions),
    )).toString().encodeToByteArray()
    val auth = AuthClient(app, endpoint, environment, persistSession, notificationLanguage,
        (databaseDirectory ?: File(app.noBackupFilesDir, "Pebble")).absolutePath, streams)
    val database = DatabaseClient(auth)
    val sync = SyncClient(auth, database)
    val functions = FunctionsClient(auth)
    val users = UsersClient(database)

    suspend fun setForeground(active: Boolean) = auth.setForeground(active)

    suspend fun close() = auth.close()
}

class SyncClient internal constructor(private val auth: AuthClient, private val database: DatabaseClient) {
    suspend fun enabled() = database.syncEnabled()
    suspend fun setEnabled(enabled: Boolean) = database.setSyncEnabled(enabled)
    suspend fun synchronize() = database.synchronize()
    fun observeStatus() = database.syncStatuses()
    suspend fun listUploadFailures(limit: UInt = 1000u) = database.syncFailures(limit)

    suspend fun setSubscriptions(subscriptions: List<DatabaseSubscription>, includeDefaults: Boolean = true) {
        val streams = JsonObject(mapOf(
            "include_defaults" to JsonPrimitive(includeDefaults),
            "subscriptions" to wire.encodeToJsonElement(subscriptions),
        )).toString().encodeToByteArray()
        rust { auth.service().setSubscriptions(streams) }
    }
}

typealias CloudMethod = com.pebble.sdk.rust.CloudMethod

class FunctionsClient internal constructor(private val auth: AuthClient) {
    suspend fun list(): List<CloudMethod> = rust { auth.service().listFunctions() }

    suspend fun invoke(name: String, input: JSONValue = emptyObject): JSONValue = try {
        val result = rust { auth.service().invokeFunction(name, input.toString().encodeToByteArray()) }
        wire.decodeFromString(result.decodeToString())
    } catch (error: AuthAPIError) {
        val fields = runCatching { wire.decodeFromString<List<APIFieldIssue>>(error.responseBody) }.getOrDefault(emptyList())
        throw PebbleException.Server(error.status, ByteArray(0), error.code, fields, error.message)
    }
}
