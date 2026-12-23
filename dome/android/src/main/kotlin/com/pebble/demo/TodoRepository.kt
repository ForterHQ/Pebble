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
    val schedule: TaskSchedule, val pinnedAt: String, val archivedAt: String, val groupID: String, val ownerID: String,
) {
    val isArchived get() = archivedAt.isNotEmpty()
    val isCompleted get() = status == "completed"

    constructor(row: DatabaseRow) : this(
        row.requiredID(), row.text("title").orEmpty(), row.text("note").orEmpty(), row.text("status") ?: "open",
        row.text("completed_at").orEmpty(), row.text("created").orEmpty(),
        row.text("tag_ids")?.takeIf(String::isNotEmpty)?.let { Json.decodeFromString<List<String>>(it) }.orEmpty(),
        TaskSchedule.read(row.text("schedule_kind") ?: "none", row.text("starts_at").orEmpty(), row.text("ends_at").orEmpty(), row.text("time_zone").orEmpty(), row.text("reminder").orEmpty()),
        row.text("pinned_at").orEmpty(), row.text("archived_at").orEmpty(), row.text("group_id").orEmpty(), row.text("owner_id").orEmpty(),
    )
}
data class Tag(val id: String, val name: String, val color: String) {
    constructor(row: DatabaseRow) : this(row.requiredID(), row.text("name").orEmpty(), row.text("color") ?: "blue")
}
data class Countdown(val id: String, val title: String, val note: String, val targetDate: String, val category: String, val color: String,
    val calendar: String, val repeat: String, val reminder: String, val pinnedAt: String, val archivedAt: String, val groupID: String, val ownerID: String, val created: String) {
    constructor(row: DatabaseRow) : this(row.requiredID(), row.text("title").orEmpty(), row.text("note").orEmpty(), row.text("target_date").orEmpty(), row.text("category") ?: "生活", row.text("color") ?: "blue",
        row.text("calendar_type") ?: "gregorian", row.text("repeat_rule") ?: "none", row.text("reminder").orEmpty(), row.text("pinned_at").orEmpty(),
        row.text("archived_at").orEmpty(), row.text("group_id").orEmpty(), row.text("owner_id").orEmpty(), row.text("created").orEmpty())
}
data class TodoSnapshot(
    val todos: List<Todo>, val tags: List<Tag>, val countdowns: List<Countdown>,
    val groups: List<Workspace>, val invites: List<WorkspaceInvite>, val reminders: List<ReminderOverride>,
)

internal object TodoSchema {
    val schema = mapOf("tables" to JsonArray(listOf(
        table("withday_groups", listOf("name", "detail", "dissolved_at", "owner_id")),
        table(InvitesTable, listOf("group_id", "invited_user_id", "inviter_id", "group_name", "status")),
        table("withday_reminders", listOf("record_id", "kind", "rule")),
        table("todos", listOf("title", "note", "status", "completed_at", "created", "tag_ids", "schedule_kind", "starts_at", "ends_at", "time_zone", "reminder", "status_at", "pinned_at", "archived_at", "group_id", "owner_id")),
        table("tags", listOf("name", "color")),
        table("countdowns", listOf("title", "note", "target_date", "category", "color", "created", "calendar_type", "repeat_rule", "reminder", "pinned_at", "archived_at", "group_id", "owner_id")),
    )))
    private fun table(name: String, columns: List<String>) = JsonObject(mapOf(
        "name" to JsonPrimitive(name), "ignore_empty_update" to JsonPrimitive(true),
        "columns" to JsonArray(columns.map { JsonObject(mapOf("name" to JsonPrimitive(it), "type" to JsonPrimitive("text"))) }),
    ))
}

internal class TodoRepository(val database: DatabaseClient) {
    suspend fun observe() = database.reader().observe(
        listOf(DatabaseSQL("SELECT * FROM todos ORDER BY id"), DatabaseSQL("SELECT * FROM tags"), DatabaseSQL("SELECT * FROM countdowns ORDER BY target_date, id"),
            DatabaseSQL("SELECT * FROM withday_groups ORDER BY name, id"),
            DatabaseSQL("SELECT * FROM $InvitesTable ORDER BY id"),
            DatabaseSQL("SELECT * FROM withday_reminders ORDER BY id")),
    ) { rows ->
        val collation = Collator.getInstance(Locale.getDefault()).apply { strength = Collator.SECONDARY }
        TodoSnapshot(rows[0].map(::Todo), rows[1].map(::Tag).sortedWith { first, second ->
            collation.compare(first.name, second.name).takeUnless { it == 0 } ?: first.id.compareTo(second.id)
        }, rows[2].map(::Countdown),
            rows[3].map { Workspace(it.requiredID(), it.text("name").orEmpty(), it.text("detail").orEmpty(), it.text("owner_id").orEmpty(), it.text("dissolved_at").orEmpty()) },
            rows[4].map { WorkspaceInvite(it.requiredID(), it.text("group_id").orEmpty(), it.text("invited_user_id").orEmpty(), it.text("inviter_id").orEmpty(), it.text("group_name").orEmpty(), it.text("status").orEmpty()) },
            rows[5].map { ReminderOverride(it.requiredID(), it.text("record_id").orEmpty(), it.text("kind").orEmpty(), it.text("rule").orEmpty()) },
        )
    }

    suspend fun saveTask(id: String?, title: String, note: String, tagIDs: Set<String>, schedule: TaskSchedule, groupID: String, defaultReminder: Boolean) {
        val fields = mutableMapOf<String, JSONValue>(
            "title" to JsonPrimitive(title.trim()), "note" to JsonPrimitive(note.trim()),
            "tag_ids" to JsonArray(tagIDs.sorted().map(::JsonPrimitive)),
        )
        fields.putAll(schedule.fields().mapValues { JsonPrimitive(it.value) })
        if (!defaultReminder) fields.remove("reminder")
        if (id != null && groupID.isNotEmpty()) fields.remove("tag_ids")
        if (id == null) {
            fields["status"] = JsonPrimitive("open")
            fields["status_at"] = JsonPrimitive(Instant.now().toString())
            fields["group_id"] = JsonPrimitive(groupID)
        }
        database.execute(DatabaseMutation("todos", if (id == null) "create" else "update", id, fields))
    }

    suspend fun setState(state: String, id: String) {
        val now = Instant.now().truncatedTo(ChronoUnit.SECONDS).toString()
        patch("todos", id, mapOf("status" to state, "status_at" to now, "completed_at" to if (state == "completed") now else ""))
    }

    suspend fun patch(collection: String, id: String, fields: Map<String, String>) {
        database.execute(DatabaseMutation(collection, "update", id, fields.mapValues { JsonPrimitive(it.value) }))
    }

    suspend fun stamp(collection: String, id: String, field: String, enabled: Boolean) {
        patch(collection, id, mapOf(field to if (enabled) Instant.now().toString() else ""))
    }

    suspend fun deleteTask(id: String) { database.execute(DatabaseMutation("todos", "delete", id)) }

    suspend fun saveCountdown(id: String?, title: String, note: String, date: String, category: String, color: String, calendar: String, repeat: String, reminder: String, groupID: String, defaultReminder: Boolean) {
        database.execute(DatabaseMutation("countdowns", if (id == null) "create" else "update", id, mapOf(
            "title" to JsonPrimitive(title.trim()), "note" to JsonPrimitive(note.trim()), "target_date" to JsonPrimitive(date),
            "category" to JsonPrimitive(category), "color" to JsonPrimitive(color),
            "calendar_type" to JsonPrimitive(calendar), "repeat_rule" to JsonPrimitive(repeat),
        ) + (if (id == null) mapOf("group_id" to JsonPrimitive(groupID)) else emptyMap())
            + (if (defaultReminder) mapOf("reminder" to JsonPrimitive(reminder)) else emptyMap())))
    }
    suspend fun deleteCountdown(id: String) { database.execute(DatabaseMutation("countdowns", "delete", id)) }

    suspend fun saveTag(id: String?, name: String, color: String) {
        database.execute(DatabaseMutation("tags", if (id == null) "create" else "update", id,
            mapOf("name" to JsonPrimitive(name.trim()), "color" to JsonPrimitive(color))))
    }

    suspend fun save(collection: String, id: String?, values: Map<String, String>) {
        database.execute(DatabaseMutation(collection, if (id == null) "create" else "update", id, values.mapValues { JsonPrimitive(it.value) }))
    }

    suspend fun invite(group: Workspace, uid: String): String = database.execute(
        DatabaseMutation(InvitesTable, "create", data = mapOf(
            "group_id" to JsonPrimitive(group.id),
            "group_name" to JsonPrimitive(group.name),
            "invited_user_id" to JsonPrimitive(uid),
            "status" to JsonPrimitive("pending"),
        )),
    ).id

    suspend fun respond(invite: String, status: String) = patch(InvitesTable, invite, mapOf("status" to status))

    suspend fun inviteRejections() = readInviteRejections(database.syncFailures())

    suspend fun saveGroup(id: String?, name: String, detail: String): String = database.execute(
        DatabaseMutation("withday_groups", if (id == null) "create" else "update", id, mapOf(
            "name" to JsonPrimitive(name.trim()), "detail" to JsonPrimitive(detail.trim()),
        )),
    ).id

    suspend fun remove(collection: String, id: String) {
        database.execute(DatabaseMutation(collection, "delete", id))
    }

    suspend fun setReminder(kind: String, record: String, rule: String, existing: ReminderOverride?) {
        if (rule.isEmpty()) {
            existing?.let { remove("withday_reminders", it.id) }
            return
        }
        save("withday_reminders", existing?.id, if (existing == null) mapOf("kind" to kind, "record_id" to record, "rule" to rule) else mapOf("rule" to rule))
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
