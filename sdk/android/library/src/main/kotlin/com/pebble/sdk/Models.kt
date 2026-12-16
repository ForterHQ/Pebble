package com.pebble.sdk

import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.jsonObject
import java.util.Locale

enum class PebbleEnvironment(val wireName: String) {
    DEVELOPMENT("development"), PRODUCTION("production");

    companion object {
        val current: PebbleEnvironment get() = if (BuildConfig.DEBUG) DEVELOPMENT else PRODUCTION
    }
}

typealias JSONValue = JsonElement
typealias DatabaseRow = Map<String, JSONValue>

fun sqliteJSON(document: JSONValue): JSONValue = JsonPrimitive(canonicalJSON(document).toString())

internal val wire = Json { ignoreUnknownKeys = true; encodeDefaults = true }
internal val emptyObject = JsonObject(emptyMap())
internal fun canonicalJSON(value: JsonElement): JsonElement = when (value) {
    is JsonObject -> JsonObject(value.toSortedMap().mapValues { canonicalJSON(it.value) })
    is JsonArray -> JsonArray(value.map(::canonicalJSON))
    else -> value
}
internal fun JsonObject.text(key: String): String? = (get(key) as? JsonPrimitive)?.contentOrNull
internal fun JsonObject.number(key: String): Long = text(key)?.toLongOrNull() ?: 0
internal fun JsonObject.flag(key: String) = text(key) == "true"
internal fun JsonObject.entriesArray(key: String) = (get(key) as? JsonArray).orEmpty()
internal fun stringBody(vararg fields: Pair<String, String>) = JsonObject(fields.toMap().mapValues { JsonPrimitive(it.value) })
internal fun parseObject(value: String) = wire.parseToJsonElement(value).jsonObject

@Serializable
data class APIFieldIssue(
    val path: String,
    val code: String,
    val message: String,
    val expected: String? = null,
    val actual: String? = null,
    val limit: Int? = null,
)

open class PebbleException(message: String, cause: Throwable? = null) : Exception(message, cause) {
    class InvalidResponse : PebbleException("服务端返回了无法识别的数据。")
    class AccountMismatch : PebbleException("本地缓存属于其他账号。")
    class Unauthenticated : PebbleException("登录后才能打开同步数据库。")
    class SyncPaused : PebbleException("同步已关闭。")
    class Database(message: String, cause: Throwable? = null) : PebbleException("本地数据库错误：$message", cause)
    class Server @JvmOverloads constructor(
        val status: Int,
        val body: ByteArray,
        val code: String? = null,
        val fields: List<APIFieldIssue> = emptyList(),
        message: String = body.decodeToString().ifEmpty { "服务端请求失败（$status）。" },
    ) : PebbleException(message)
}

data class NotificationLanguage(val languages: List<String>, val region: String) {
    val locale: String get() = languages.firstOrNull().orEmpty()
    val acceptLanguage: String get() = languages.take(10).mapIndexed { index, language ->
        if (index == 0) language else "$language;q=0.${10-index}"
    }.joinToString(", ")

    companion object {
        fun current() = NotificationLanguage(
            Locale.getDefault().toLanguageTag().let(::listOf),
            Locale.getDefault().country,
        )
    }
}

@Serializable
data class DatabaseSQL(val sql: String, val args: List<JSONValue> = emptyList()) {
    init { require(args.all { it is JsonPrimitive }) { "SQLite arguments must be scalar values" } }
}

@Serializable
data class DatabaseSubscription(
    val stream: String,
    val parameters: Map<String, JSONValue>? = null,
    @SerialName("override_priority") val priority: Int? = null,
    val ttl: Long? = null,
)

data class DatabaseMutation(
    val collection: String,
    val operation: String,
    val id: String? = null,
    val data: Map<String, JSONValue>? = null,
    val requestID: String = java.util.UUID.randomUUID().toString(),
)

data class MutationResult(
    val id: String,
    val collection: String,
    val operation: String,
    val replayed: Boolean,
    val payload: Map<String, JSONValue>? = null,
)

data class DatabaseRawTable(
    val name: String,
    val tableName: String? = null,
    val syncedColumns: List<String>? = null,
    val put: PendingStatement? = null,
    val delete: PendingStatement? = null,
    val clear: String? = null,
) {
    data class PendingStatement(val sql: String, val params: List<Parameter>) {
        sealed interface Parameter {
            data object Id : Parameter
            data object Row : Parameter
            data object Rest : Parameter
            data class Column(val name: String) : Parameter
        }

        internal fun encode() = JsonObject(mapOf("sql" to JsonPrimitive(sql), "bindings" to JsonArray(params.map {
            when (it) {
                Parameter.Id -> JsonObject(mapOf("source" to JsonPrimitive("id")))
                Parameter.Row -> JsonObject(mapOf("source" to JsonPrimitive("record")))
                Parameter.Rest -> JsonObject(mapOf("source" to JsonPrimitive("remaining")))
                is Parameter.Column -> JsonObject(mapOf("source" to JsonPrimitive("field"), "field" to JsonPrimitive(it.name)))
            }
        })))
    }

    internal fun encode() = JsonObject(buildMap {
        put("name", JsonPrimitive(name))
        tableName?.let { put("table_name", JsonPrimitive(it)) }
        syncedColumns?.let { put("synced_columns", JsonArray(it.map(::JsonPrimitive))) }
        this@DatabaseRawTable.put?.let { put("put", it.encode()) }
        delete?.let { put("delete", it.encode()) }
        clear?.let { put("clear", JsonPrimitive(it)) }
    })
}

data class DatabaseSyncSummary(val upserts: Int, val deletes: Int)
sealed interface DatabaseEvent {
    data class TablesChanged(val tables: Set<String>) : DatabaseEvent
    data class ConnectionRetrying(val retrying: Boolean) : DatabaseEvent
    data class Applied(val summary: DatabaseSyncSummary) : DatabaseEvent
    data class Failed(val message: String) : DatabaseEvent
}

@Serializable
data class DatabaseSyncError(val status: Int, val message: String, val retryable: Boolean)
@Serializable
data class DatabaseSyncPriority(val priority: Int, @SerialName("published_at") val publishedAt: Long)
@Serializable
data class DatabaseSyncStreamStatus(
    val name: String,
    val parameters: Map<String, JSONValue>? = null,
    val priority: Int? = null,
    val active: Boolean,
    @SerialName("automatic") val isDefault: Boolean,
    @SerialName("requested") val hasExplicitSubscription: Boolean,
    @SerialName("deadline_at") val expiresAt: Long? = null,
    @SerialName("last_publication_at") val lastSyncedAt: Long? = null,
)
@Serializable
data class DatabaseSyncDownloadProgress(val buckets: Map<String, PriorityProgress>) {
    @Serializable data class PriorityProgress(val priority: Int, @SerialName("since_last") val downloaded: Long, @SerialName("target_count") val total: Long)
}

data class DatabaseSyncStatus(
    val syncEnabled: Boolean = false,
    val connected: Boolean = false,
    val connecting: Boolean = false,
    val retrying: Boolean = false,
    val uploading: Boolean = false,
    val queuedTransactions: Long = 0,
    val failedTransactions: Long = 0,
    val uploadError: DatabaseSyncError? = null,
    val downloadError: DatabaseSyncError? = null,
    val downloadProgress: DatabaseSyncDownloadProgress? = null,
    val priorities: List<DatabaseSyncPriority> = emptyList(),
    val streams: List<DatabaseSyncStreamStatus> = emptyList(),
)
