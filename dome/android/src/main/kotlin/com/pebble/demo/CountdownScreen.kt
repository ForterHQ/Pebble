package com.pebble.demo

import android.app.DatePickerDialog
import androidx.compose.foundation.clickable
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.ui.graphics.Color
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.filled.Add
import androidx.compose.material.icons.filled.Delete
import androidx.compose.material3.*
import androidx.compose.runtime.*
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.unit.dp
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.launch
import java.time.LocalDate
import java.time.temporal.ChronoUnit
import kotlin.math.abs

private data class CountdownRoute(val item: Countdown?)

@OptIn(ExperimentalMaterial3Api::class)
@Composable
internal fun CountdownScreen(repository: TodoRepository, items: List<Countdown>, ready: Boolean, groupID: String, uid: String, writable: Boolean, overrides: List<ReminderOverride>, picker: @Composable () -> Unit) {
    var route by remember { mutableStateOf<CountdownRoute?>(null) }
    var deleting by remember { mutableStateOf<Countdown?>(null) }
    var error by remember { mutableStateOf<String?>(null) }
    val scope = rememberCoroutineScope()
    val membership = LocalDayMembership.current
    val promptMembership = LocalMembershipPrompt.current
    var filter by remember { mutableStateOf("all") }
    var sort by remember { mutableStateOf("near") }
    val today = LocalDate.now()
    val visible = remember(items, filter, sort, today) {
        items.map { item -> item to runCatching {
            nextOccurrence(LocalDate.parse(item.targetDate), today, item.repeat, item.calendar == "lunar")
        }.getOrNull() }.filter { (item, next) ->
            (item.archivedAt.isNotEmpty() == (filter == "archive")) && when (filter) {
                "future" -> next != null && next > today
                "today" -> next == today
                "past" -> next != null && next < today
                else -> true
            }
        }.sortedWith(compareByDescending<Pair<Countdown, LocalDate?>> { it.first.pinnedAt }.thenComparator { x, y ->
            val lhs = x.second?.let { abs(ChronoUnit.DAYS.between(today, it)) } ?: Long.MAX_VALUE
            val rhs = y.second?.let { abs(ChronoUnit.DAYS.between(today, it)) } ?: Long.MAX_VALUE
            when (sort) { "new" -> y.first.created.compareTo(x.first.created); "far" -> rhs.compareTo(lhs); else -> lhs.compareTo(rhs) }
        }.thenBy { it.first.id })
    }
    fun patch(action: suspend () -> Unit) = scope.launch {
        try { action() } catch (e: CancellationException) { throw e } catch (e: Exception) { error = e.message ?: "操作失败" }
    }
    Scaffold(topBar = { TopAppBar(title = { Text("倒数日") }, actions = {
        PlanningChoice("排序", sort, linkedMapOf("near" to "最近", "far" to "最远", "new" to "最新创建")) { sort = it }
    }) }, floatingActionButton = {
        FloatingActionButton(onClick = { if (writable) route = CountdownRoute(null) }) { Icon(Icons.Default.Add, "新建倒数日") }
    }) { padding ->
        LazyColumn(Modifier.padding(padding), contentPadding = PaddingValues(16.dp), verticalArrangement = Arrangement.spacedBy(10.dp)) {
            item {
                picker()
                Row(Modifier.horizontalScroll(rememberScrollState()), horizontalArrangement = Arrangement.spacedBy(6.dp)) {
                    linkedMapOf("all" to "全部", "future" to "未来", "today" to "今天", "past" to "过去", "archive" to "归档").forEach { (key, label) ->
                        FilterChip(filter == key, { filter = key }, label = { Text(label) })
                    }
                }
            }
            if (visible.isEmpty()) item { Text(if (ready) "没有匹配的倒数日" else "正在载入…") }
            items(visible, key = { it.first.id }) { (item, next) ->
                var menu by remember { mutableStateOf(false) }
                val days = next?.let { ChronoUnit.DAYS.between(today, it) }
                val custom = if (item.color.matches(Regex("#[0-9A-Fa-f]{6}"))) Color(0xff000000L or item.color.drop(1).toLong(16)) else tagColor(item.color)
                ElevatedCard(Modifier.fillMaxWidth().clickable { route = CountdownRoute(item) }) {
                    Row(Modifier.fillMaxWidth().padding(16.dp), horizontalArrangement = Arrangement.spacedBy(14.dp)) {
                        Column(Modifier.weight(1f)) {
                            Text(item.title, style = MaterialTheme.typography.titleMedium, color = custom)
                            Text(listOfNotNull(item.category, next?.toString() ?: item.targetDate, next?.takeIf { item.calendar == "lunar" }?.let(::lunarLabel),
                                repeats[item.repeat]?.takeIf { item.repeat != "none" }).joinToString(" · "))
                            if (item.note.isNotEmpty()) Secondary(item.note)
                            val created = runCatching { LocalDate.parse(item.created.take(10)) }.getOrNull()
                            if (days != null && days >= 0 && created != null) {
                                val elapsed = ChronoUnit.DAYS.between(created, today).coerceAtLeast(0)
                                LinearProgressIndicator(progress = { if (days == 0L) 1f else elapsed.toFloat() / (elapsed + days) },
                                    modifier = Modifier.fillMaxWidth().padding(top = 6.dp), color = custom)
                            }
                        }
                        if (days != null) Text(if (days == 0L) "今天" else "${if (days < 0) "已过去" else "还有"} ${abs(days)} 天")
                        if (writable) Box {
                            TextButton({ menu = true }) { Text("操作") }
                            DropdownMenu(menu, { menu = false }) {
                                if (item.archivedAt.isEmpty()) DropdownMenuItem({ Text(if (item.pinnedAt.isEmpty()) "置顶" else "取消置顶") }, {
                                    menu = false
                                    if (item.pinnedAt.isNotEmpty() || membership?.active == true) patch { repository.stamp("countdowns", item.id, "pinned_at", item.pinnedAt.isEmpty()) }
                                    else promptMembership()
                                })
                                DropdownMenuItem({ Text(if (item.archivedAt.isEmpty()) "归档" else "恢复") }, {
                                    menu = false; patch { repository.stamp("countdowns", item.id, "archived_at", item.archivedAt.isEmpty()) }
                                })
                                DropdownMenuItem({ Text("删除") }, { menu = false; deleting = item })
                            }
                        }
                    }
                }
            }
        }
    }
    route?.let { editor ->
        val item = editor.item
        val owner = item == null || item.ownerID.isEmpty() || item.ownerID == uid
        val existing = overrides.firstOrNull { it.kind == "countdown" && it.record == item?.id }
        CountdownEditor(item, writable && item?.archivedAt.isNullOrEmpty(), owner, existing?.rule.orEmpty(), onDismiss = { route = null }) { title, note, date, category, color, calendar, repeat, reminder ->
            repository.saveCountdown(item?.id, title, note, date, category, color, calendar, repeat, reminder, groupID, owner)
            if (!owner) repository.setReminder("countdown", requireNotNull(item).id, reminder, existing)
            route = null
        }
    }
    deleting?.let { item -> AlertDialog(onDismissRequest = { deleting = null }, title = { Text("删除倒数日？") }, text = { Text(item.title) },
        confirmButton = { TextButton(onClick = { deleting = null; scope.launch { try { repository.deleteCountdown(item.id) } catch (e: CancellationException) { throw e } catch (e: Exception) { error = e.message ?: "删除失败" } } }) { Text("删除") } },
        dismissButton = { TextButton(onClick = { deleting = null }) { Text("取消") } }) }
    error?.let { message -> AlertDialog(onDismissRequest = { error = null }, title = { Text("操作失败") }, text = { Text(message) }, confirmButton = { TextButton(onClick = { error = null }) { Text("确定") } }) }
}

@Composable
private fun CountdownEditor(item: Countdown?, writable: Boolean, owner: Boolean, override: String, onDismiss: () -> Unit, save: suspend (String, String, String, String, String, String, String, String) -> Unit) {
    var title by remember { mutableStateOf(item?.title.orEmpty()) }
    var note by remember { mutableStateOf(item?.note.orEmpty()) }
    var date by remember { mutableStateOf(runCatching { LocalDate.parse(item?.targetDate) }.getOrDefault(LocalDate.now())) }
    var category by remember { mutableStateOf(item?.category ?: "生活") }
    var color by remember { mutableStateOf(item?.color ?: "blue") }
    var calendar by remember { mutableStateOf(item?.calendar ?: "gregorian") }
    var repeat by remember { mutableStateOf(item?.repeat ?: "none") }
    var reminder by remember { mutableStateOf(if (owner) item?.reminder.orEmpty() else override) }
    var saving by remember { mutableStateOf(false) }
    var error by remember { mutableStateOf<String?>(null) }
    val context = LocalContext.current
    val scope = rememberCoroutineScope()
    AlertDialog(onDismissRequest = { if (!saving) onDismiss() }, title = { Text(if (item == null) "新建倒数日" else if (writable) "编辑倒数日" else "倒数日详情") }, text = {
        Column(Modifier.verticalScroll(rememberScrollState()), verticalArrangement = Arrangement.spacedBy(8.dp)) {
            OutlinedTextField(title, { title = it }, readOnly = !writable, label = { Text("名称") }, singleLine = true)
            OutlinedTextField(note, { note = it }, readOnly = !writable, label = { Text("备注") })
            if (writable) { OutlinedButton(onClick = { DatePickerDialog(context, { _, year, month, day -> date = LocalDate.of(year, month + 1, day) }, date.year, date.monthValue - 1, date.dayOfMonth).show() }) { Text("日期：$date") }
            PlanningChoice("历法", calendar, calendars) { calendar = it }
            if (calendar == "lunar") Secondary(lunarLabel(date))
            PlanningChoice("重复", repeat, repeats) { repeat = it }
            PlanningChoice("提醒", reminder, if (owner) countdownReminders else countdownReminders + mapOf("" to "跟随事件默认", "off" to "本账号不提醒")) { reminder = it }
            OutlinedTextField(color, { color = it }, label = { Text("颜色（例如 #8855CC）") }, singleLine = true)
            Row(Modifier.horizontalScroll(rememberScrollState()), horizontalArrangement = Arrangement.spacedBy(4.dp)) { listOf("生活", "工作", "学习", "旅行", "纪念日", "生日", "其他").forEach { choice -> FilterChip(category == choice, { category = choice }, label = { Text(choice) }) } }
            Row(Modifier.horizontalScroll(rememberScrollState()), horizontalArrangement = Arrangement.spacedBy(4.dp)) { listOf("blue" to "蓝", "green" to "绿", "orange" to "橙", "pink" to "粉", "purple" to "紫", "red" to "红").forEach { (value, label) -> FilterChip(color == value, { color = value }, label = { Text(label) }) } }
            } else Text("${calendars[calendar]} · $date · ${repeats[repeat]}")
            error?.let { Text(it, color = MaterialTheme.colorScheme.error) }
        }
    }, confirmButton = { TextButton(enabled = !saving && writable && title.isNotBlank() && (color in tagColors || color.matches(Regex("#[0-9A-Fa-f]{6}"))), onClick = {
        scope.launch { saving = true; try { save(title, note, date.toString(), category, color, calendar, repeat, reminder) } catch (e: CancellationException) { throw e } catch (e: Exception) { error = e.message ?: "保存失败" } finally { saving = false } }
    }) { Text("保存") } }, dismissButton = { TextButton(enabled = !saving, onClick = onDismiss) { Text("取消") } })
}
