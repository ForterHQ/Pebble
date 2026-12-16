package com.pebble.demo

import com.pebble.sdk.DatabaseClient
import com.pebble.sdk.DatabaseMutation
import com.pebble.sdk.DatabaseRow
import com.pebble.sdk.DatabaseSQL
import com.pebble.sdk.JSONValue
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.contentOrNull
import java.text.Collator
import java.time.Instant
import java.time.temporal.ChronoUnit
import java.util.Locale

data class Todo(
    val id: String, val title: String, val note: String, val status: String, val completedAt: String,
    val created: String, val tagIDs: List<String>,
) {
    val isCompleted get() = status == "completed"

    constructor(row: DatabaseRow) : this(
        row.requiredID(), row.text("title").orEmpty(), row.text("note").orEmpty(), row.text("status") ?: "open",
        row.text("completed_at").orEmpty(), row.text("created").orEmpty(),
        row.text("tag_ids")?.takeIf(String::isNotEmpty)?.let { Json.decodeFromString<List<String>>(it) }.orEmpty(),
    )
}
data class Tag(val id: String, val name: String, val color: String) {
    constructor(row: DatabaseRow) : this(row.requiredID(), row.text("name").orEmpty(), row.text("color") ?: "blue")
}
data class TodoSnapshot(val todos: List<Todo>, val tags: List<Tag>)

internal object TodoSchema {
    val streams = listOf("todos", "tags")
    val schema = mapOf("tables" to JsonArray(listOf(
        table("todos", listOf("title", "note", "status", "completed_at", "created", "tag_ids")),
        table("tags", listOf("name", "color")),
    )))
    private fun table(name: String, columns: List<String>) = JsonObject(mapOf(
        "name" to JsonPrimitive(name), "ignore_empty_update" to JsonPrimitive(true),
        "columns" to JsonArray(columns.map { JsonObject(mapOf("name" to JsonPrimitive(it), "type" to JsonPrimitive("text"))) }),
    ))
}

internal class TodoRepository(val database: DatabaseClient) {
    suspend fun observe() = database.reader().observe(
        listOf(DatabaseSQL("SELECT * FROM todos ORDER BY id"), DatabaseSQL("SELECT * FROM tags")),
    ) { rows ->
        val collation = Collator.getInstance(Locale.getDefault()).apply { strength = Collator.SECONDARY }
        TodoSnapshot(rows[0].map(::Todo), rows[1].map(::Tag).sortedWith { first, second ->
            collation.compare(first.name, second.name).takeUnless { it == 0 } ?: first.id.compareTo(second.id)
        })
    }

    suspend fun saveTask(id: String?, title: String, note: String, tagIDs: Set<String>) {
        val fields = mutableMapOf<String, JSONValue>(
            "title" to JsonPrimitive(title.trim()), "note" to JsonPrimitive(note.trim()),
            "tag_ids" to JsonArray(tagIDs.sorted().map(::JsonPrimitive)),
        )
        if (id == null) fields["status"] = JsonPrimitive("open")
        database.execute(DatabaseMutation("todos", if (id == null) "create" else "update", id, fields))
    }

    suspend fun setCompleted(completed: Boolean, id: String) {
        database.execute(DatabaseMutation("todos", "update", id, mapOf(
            "status" to JsonPrimitive(if (completed) "completed" else "open"),
            "completed_at" to JsonPrimitive(if (completed) Instant.now().truncatedTo(ChronoUnit.SECONDS).toString() else ""),
        )))
    }

    suspend fun deleteTask(id: String) { database.execute(DatabaseMutation("todos", "delete", id)) }

    suspend fun saveTag(id: String?, name: String, color: String) {
        database.execute(DatabaseMutation("tags", if (id == null) "create" else "update", id,
            mapOf("name" to JsonPrimitive(name.trim()), "color" to JsonPrimitive(color))))
    }

    suspend fun deleteTag(id: String) {
        database.writeTransaction(listOf(
            DatabaseSQL("""
                UPDATE todos
                SET tag_ids=(SELECT json_group_array(value) FROM json_each(todos.tag_ids) WHERE value != ?)
                WHERE CASE WHEN json_valid(tag_ids) THEN
                    json_type(tag_ids) = 'array' AND EXISTS (SELECT 1 FROM json_each(todos.tag_ids) WHERE value = ?)
                ELSE 0 END
            """.trimIndent(), listOf(JsonPrimitive(id), JsonPrimitive(id))),
            DatabaseSQL("DELETE FROM tags WHERE id=?", listOf(JsonPrimitive(id))),
        ))
    }
}

private fun DatabaseRow.text(key: String) = (get(key) as? JsonPrimitive)?.contentOrNull
private fun DatabaseRow.requiredID() = checkNotNull(text("id"))
