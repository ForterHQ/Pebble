package com.pebble.demo

import com.pebble.sdk.DatabaseClient
import com.pebble.sdk.rust.DemoCommand
import com.pebble.sdk.rust.DemoSchedule
import com.pebble.sdk.rust.DemoStore
import com.pebble.sdk.rust.Snapshot
import kotlinx.coroutines.flow.flow

data class Todo(
    val id: String, val title: String, val note: String, val status: String, val completedAt: String,
    val created: String, val tagIDs: List<String>,
    val schedule: TaskSchedule, val pinnedAt: String, val archivedAt: String, val groupID: String, val ownerID: String,
) {
    val isArchived get() = archivedAt.isNotEmpty()
    val isCompleted get() = status == "completed"
}

data class Tag(val id: String, val name: String, val color: String)

data class Countdown(
    val id: String, val title: String, val note: String, val targetDate: String, val category: String,
    val color: String, val calendar: String, val repeat: String, val reminder: String, val pinnedAt: String,
    val archivedAt: String, val groupID: String, val ownerID: String, val created: String,
)

data class TodoSnapshot(
    val todos: List<Todo>, val tags: List<Tag>, val countdowns: List<Countdown>,
    val groups: List<Workspace>, val invites: List<WorkspaceInvite>, val reminders: List<ReminderOverride>,
)

internal class TodoRepository(val database: DatabaseClient) {
    private var demo: DemoStore? = null

    fun observe() = flow {
        database.openDemo().use { store ->
            demo = store
            try {
                store.observe().use { observation ->
                    try {
                        while (true) emit((observation.next() ?: break).toViewState())
                    } finally {
                        observation.cancel()
                    }
                }
            } finally {
                demo = null
            }
        }
    }

    suspend fun saveTask(id: String?, title: String, note: String, tagIDs: Set<String>, schedule: TaskSchedule, groupID: String, defaultReminder: Boolean) {
        val fields = schedule.fields()
        val input = DemoSchedule(schedule.kind, fields.getValue("starts_at"), fields.getValue("ends_at"),
            fields.getValue("time_zone"), fields.getValue("reminder"))
        run(DemoCommand.SaveTask(id, title, note, tagIDs.toList(), input, groupID, defaultReminder))
    }

    suspend fun setState(state: String, id: String) {
        run(DemoCommand.SetTaskStatus(id, state))
    }

    suspend fun stamp(collection: String, id: String, field: String, enabled: Boolean) {
        run(DemoCommand.Stamp(collection, id, field, enabled))
    }

    suspend fun deleteTask(id: String) = remove("todos", id)

    suspend fun saveCountdown(id: String?, title: String, note: String, date: String, category: String, color: String, calendar: String, repeat: String, reminder: String, groupID: String, defaultReminder: Boolean) {
        run(DemoCommand.SaveCountdown(id, title, note, date, category, color, calendar, repeat, reminder, groupID, defaultReminder))
    }

    suspend fun deleteCountdown(id: String) = remove("countdowns", id)

    suspend fun saveTag(id: String?, name: String, color: String) {
        run(DemoCommand.SaveTag(id, name, color))
    }

    suspend fun invite(group: Workspace, uid: String): String =
        checkNotNull(run(DemoCommand.Invite(group.id, group.name, uid)))

    suspend fun respond(invite: String, status: String) {
        run(DemoCommand.RespondToInvite(invite, status))
    }

    suspend fun inviteRejections() = demo?.inviteRejections()?.mapValues { InviteRejection(it.value) }.orEmpty()

    suspend fun saveGroup(id: String?, name: String, detail: String): String =
        checkNotNull(run(DemoCommand.SaveGroup(id, name, detail)))

    suspend fun remove(collection: String, id: String) {
        run(DemoCommand.Delete(collection, id))
    }

    suspend fun deleteTag(id: String) {
        run(DemoCommand.DeleteTag(id))
    }

    suspend fun planReminders(account: String): List<DayAlert> =
        demo?.planReminders(java.time.Instant.now().epochSecond, java.time.ZoneId.systemDefault().id)
            ?.map { DayAlert(account, it.kind, it.recordId, it.title, it.note, it.epochSeconds * 1000) }.orEmpty()

    private suspend fun run(command: DemoCommand): String? =
        checkNotNull(demo) { "清单正在准备中，请稍后再试。" }.execute(command)
}

private fun Snapshot.toViewState() = TodoSnapshot(
    todos.map { Todo(it.id, it.title, it.note, it.status, it.completedAt, it.created, it.tagIds,
        TaskSchedule.read(it.scheduleKind, it.startsAt, it.endsAt, it.timeZone, it.reminder),
        it.pinnedAt, it.archivedAt, it.groupId, it.ownerId) },
    tags.map { Tag(it.id, it.name, it.color) },
    countdowns.map { Countdown(it.id, it.title, it.note, it.targetDate, it.category, it.color,
        it.calendarType, it.repeatRule, it.reminder, it.pinnedAt, it.archivedAt, it.groupId, it.ownerId, it.created) },
    groups.map { Workspace(it.id, it.name, it.detail, it.ownerId, it.dissolvedAt) },
    invites.map { WorkspaceInvite(it.id, it.groupId, it.userId, it.inviterId, it.groupName, it.status) },
    reminders.map { ReminderOverride(it.id, it.recordId, it.kind, it.rule) },
)
