package com.pebble.sdk

import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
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

typealias DatabaseSQL = com.pebble.sdk.rust.SqlStatement
typealias DatabaseValue = com.pebble.sdk.rust.SqlValue
typealias DatabaseQueryResult = com.pebble.sdk.rust.SqlRowSet

fun DatabaseSQL(sql: String) = DatabaseSQL(sql, emptyList())

@Serializable
data class ReplicaColumn(
    val name: String,
    val type: ColumnType,
    @SerialName("logical_type") val logicalType: String? = null,
) {
    @Serializable
    enum class ColumnType {
        @SerialName("text") Text,
        @SerialName("integer") Integer,
        @SerialName("real") Real,
        @SerialName("json") Json,
    }
}

@Serializable
data class ReplicaTable(val name: String, val columns: List<ReplicaColumn>)

@Serializable
data class ReplicaSchema(val tables: List<ReplicaTable>)

@Serializable
data class ReplicaMutation(
    val action: Action,
    val collection: String,
    @SerialName("row_id") val id: String? = null,
    val values: Map<String, JSONValue>? = null,
) {
    @Serializable
    enum class Action { PUT, PATCH, DELETE }
}

@Serializable
data class DatabaseSubscription(
    val stream: String,
    val parameters: Map<String, JSONValue>? = null,
    @SerialName("override_priority") val priority: Int? = null,
)

sealed interface DatabaseEvent {
    data class Failed(val message: String) : DatabaseEvent
}

data class DatabaseSyncError(val status: Int, val message: String, val retryable: Boolean)

data class DatabaseSyncStatus(
    val syncEnabled: Boolean = false,
    val connected: Boolean = false,
    val connecting: Boolean = false,
    val retrying: Boolean = false,
    val queuedTransactions: Long = 0,
    val failedTransactions: Long = 0,
    val uploadError: DatabaseSyncError? = null,
    val downloadError: DatabaseSyncError? = null,
)
