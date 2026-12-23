package com.pebble.demo

import androidx.compose.foundation.Canvas
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.filled.*
import androidx.compose.material.icons.outlined.Checklist
import androidx.compose.material.icons.automirrored.outlined.Label
import androidx.compose.material3.*
import androidx.compose.material3.pulltorefresh.PullToRefreshBox
import androidx.compose.runtime.*
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.saveable.rememberSaveableStateHolder
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import kotlinx.coroutines.Dispatchers
import androidx.compose.ui.draw.shadow
import androidx.compose.ui.geometry.Size
import androidx.compose.ui.graphics.Brush
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.graphics.StrokeCap
import androidx.compose.ui.graphics.drawscope.Stroke
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextDecoration
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import com.pebble.sdk.DatabaseEvent
import com.pebble.sdk.DatabaseSyncStatus
import com.pebble.sdk.PebbleException
import com.pebble.sdk.User
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import java.time.LocalDate
import java.time.format.DateTimeFormatter
import java.util.Locale

@Composable
internal fun SignedInScreen(model: SessionModel, user: User, appearance: String, theme: (String) -> Unit) {
    val pebble = model.client()
    val repository = remember(pebble, user) { TodoRepository(pebble.database) }
    var snapshot by remember { mutableStateOf<TodoSnapshot?>(null) }
    var sync by remember { mutableStateOf<DatabaseSyncStatus?>(null) }
    var error by remember { mutableStateOf<String?>(null) }
    val context = LocalContext.current
    val preferences = remember { DayNotifications.preferences(context) }
    var remindersEnabled by remember { mutableStateOf(preferences.getBoolean("enabled", true)) }
    var detailRoute by remember { mutableStateOf<DayRoute?>(null) }
    var tab by rememberSaveable { mutableIntStateOf(0) }
    val tabs = rememberSaveableStateHolder()
    var groupID by rememberSaveable { mutableStateOf("") }
    var manageGroups by rememberSaveable { mutableStateOf(false) }
    var inviteRejections by remember(repository) { mutableStateOf<Map<String, InviteRejection>>(emptyMap()) }
    LaunchedEffect(repository, sync?.failedTransactions) {
        if ((sync?.failedTransactions ?: 0) > 0) {
            try { inviteRejections = repository.inviteRejections() }
            catch (e: CancellationException) { throw e }
            catch (_: Exception) { /* Existing sync error is still displayed. */ }
        } else inviteRejections = emptyMap()
    }
    val state = snapshot
    val incoming = state?.invites.orEmpty().filter { it.userID == user.id && it.status == "pending" && it.isPublished }
    val groups = state?.groups.orEmpty()
    val group = groups.firstOrNull { it.id == groupID }
    val writable = state != null && (groupID.isEmpty() || group?.dissolved == false)
    LaunchedEffect(groups, state != null) { if (state != null && groupID.isNotEmpty() && group == null) groupID = "" }
    LaunchedEffect(state, remindersEnabled, user.id) {
        if (state != null) {
            val allowed = DayNotifications.permission(context)
            val alerts = withContext(Dispatchers.Default) { DayNotifications.plan(user.id, state, remindersEnabled && allowed) }
            DayNotifications.install(context, alerts)
        }
    }
    val pending = NotificationRoutes.current
    LaunchedEffect(pending, state) {
        if (pending != null && pending.account != user.id) NotificationRoutes.current = null
        else if (pending != null && state != null) {
            val task = state.todos.firstOrNull { pending.kind == "task" && it.id == pending.id }
            val event = state.countdowns.firstOrNull { pending.kind == "countdown" && it.id == pending.id }
            if (task != null || event != null) {
                groupID = task?.groupID ?: event?.groupID.orEmpty()
                tab = if (task != null) 0 else 1
                detailRoute = pending
                NotificationRoutes.current = null
            }
        }
    }
    val picker: @Composable () -> Unit = {
        WorkspacePicker(groups, groupID, { groupID = it }, { manageGroups = true })
    }
    LaunchedEffect(repository) {
        try {
            repository.database.replaceSchema(TodoSchema.schema)
            coroutineScope {
                launch { repository.database.syncStatuses().collect { sync = it } }
                launch { repository.database.events().collect { event -> if (event is DatabaseEvent.Failed) error = event.message } }
                repository.observe().collect { snapshot = it }
            }
        } catch (cancelled: CancellationException) { throw cancelled }
        catch (_: PebbleException.AccountMismatch) {}
        catch (failure: Exception) { error = failure.message }
    }

    Scaffold(containerColor = MaterialTheme.colorScheme.background,
        contentWindowInsets = WindowInsets(0, 0, 0, 0),
        bottomBar = {
            NavigationBar(containerColor = MaterialTheme.colorScheme.surface, windowInsets = WindowInsets(0, 0, 0, 0)) {
                NavigationBarItem(tab == 0, { tab = 0 }, icon = { Icon(Icons.Outlined.Checklist, null) }, label = { Text("清单") })
                NavigationBarItem(tab == 1, { tab = 1 }, icon = { Icon(Icons.Default.Star, null) }, label = { Text("倒数日") })
                NavigationBarItem(tab == 2, { tab = 2 }, icon = { BadgedBox(badge = { if (incoming.isNotEmpty()) Badge { Text(incoming.size.toString()) } }) {
                    Icon(Icons.Default.AccountCircle, null)
                } }, label = { Text("我的") })
            }
        }) { insets ->
        Box(Modifier.fillMaxSize().padding(insets)) {
            tabs.SaveableStateProvider(tab) {
                if (tab == 0) HomeScreen(repository, state, sync, error, { error = it }, groupID, user.id, writable, picker)
                else if (tab == 1) CountdownScreen(repository, state?.countdowns.orEmpty().filter { it.groupID == groupID }, state != null,
                    groupID, user.id, writable, state?.reminders.orEmpty(), picker)
                else ProfileScreen(model, user, sync, appearance, theme, remindersEnabled, incoming, groups,
                    repository, pebble.users, inviteRejections, openGroup = { joined -> groupID = joined; tab = 0 }) {
                    remindersEnabled = it
                    preferences.edit().putBoolean("enabled", it).apply()
                }
            }
        }
    }
    detailRoute?.let { route ->
        val task = state?.todos?.firstOrNull { route.kind == "task" && it.id == route.id }
        val event = state?.countdowns?.firstOrNull { route.kind == "countdown" && it.id == route.id }
        if (task != null || event != null) AlertDialog(onDismissRequest = { detailRoute = null },
            title = { Text(task?.title ?: event?.title.orEmpty()) },
            text = { Text(listOfNotNull(task?.schedule?.start, event?.targetDate, task?.note ?: event?.note).filter(String::isNotBlank).joinToString("\n")) },
            confirmButton = { TextButton({ detailRoute = null }) { Text("完成") } })
    }
    if (manageGroups && state != null) WorkspaceManager(groups, state.invites, user.id, user.accountType == "registered",
        groupID, sync, inviteRejections, repository, pebble.users,
        enableSync = { pebble.setSyncEnabled(true) }, select = { groupID = it }, dismiss = { manageGroups = false })
}

private enum class TaskFilter(val title: String) { ACTIVE("待完成"), ALL("全部任务"), DONE("已完成"), CLOSED("已关闭"), ARCHIVE("归档") }
private data class TaskEditorRoute(val todo: Todo?)

@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun HomeScreen(
    repository: TodoRepository, snapshot: TodoSnapshot?, sync: DatabaseSyncStatus?, error: String?,
    errorChanged: (String?) -> Unit, groupID: String, uid: String, writable: Boolean, picker: @Composable () -> Unit,
) {
    val scope = rememberCoroutineScope()
    val tags = if (groupID.isEmpty()) snapshot?.tags.orEmpty() else emptyList()
    val todos = snapshot?.todos.orEmpty().filter { it.groupID == groupID }
    val ready = snapshot != null
    var search by rememberSaveable { mutableStateOf("") }
    var filter by rememberSaveable { mutableStateOf(TaskFilter.ACTIVE) }
    var selectedTag by rememberSaveable { mutableStateOf<String?>(null) }
    var editor by remember { mutableStateOf<TaskEditorRoute?>(null) }
    var managesTags by remember { mutableStateOf(false) }
    var deleting by remember { mutableStateOf<Todo?>(null) }
    var refreshing by remember { mutableStateOf(false) }
    val done = todos.count { !it.isArchived && it.isCompleted }
    val open = todos.count { !it.isArchived && it.status in setOf("open", "in_progress") }
    val visible = remember(todos, filter, search, selectedTag) {
        val query = search.trim()
        todos.asSequence().filter {
            (it.isArchived == (filter == TaskFilter.ARCHIVE)) &&
                (when (filter) { TaskFilter.ACTIVE -> it.status in setOf("open", "in_progress"); TaskFilter.DONE -> it.isCompleted; TaskFilter.CLOSED -> it.status == "closed"; else -> true }) &&
                (selectedTag == null || selectedTag in it.tagIDs) &&
                (query.isEmpty() || it.title.contains(query, ignoreCase = true) || it.note.contains(query, ignoreCase = true))
        }.sortedWith(compareByDescending<Todo> { it.pinnedAt }.thenBy { it.isCompleted }.thenByDescending { it.created }.thenBy { it.id }).toList()
    }
    LaunchedEffect(tags.map(Tag::id), ready) { if (ready && tags.none { it.id == selectedTag }) selectedTag = null }

    fun play(operation: suspend () -> Unit) = scope.launch {
        try { operation() }
        catch (cancelled: CancellationException) { throw cancelled }
        catch (_: PebbleException.AccountMismatch) {}
        catch (failure: Exception) { errorChanged(failure.message) }
    }
    val latestSync by rememberUpdatedState(sync)
    fun refresh() {
        if (!ready || sync?.syncEnabled != true || refreshing) return
        play {
            refreshing = true
            try {
                if (latestSync?.retrying == true) repository.database.syncInBackground()
                else repository.database.synchronize()
            } catch (_: PebbleException.SyncPaused) {
            } catch (failure: PebbleException.Database) {
                if (latestSync?.retrying != true) throw failure
            } finally { refreshing = false }
        }
    }

    Box(Modifier.fillMaxSize(), contentAlignment = Alignment.TopCenter) {
        PullToRefreshBox(refreshing, ::refresh, Modifier.widthIn(max = 700.dp).fillMaxSize()) {
            LazyColumn(Modifier.fillMaxSize(), contentPadding = PaddingValues(start = 20.dp, end = 20.dp, top = 18.dp, bottom = 100.dp)) {
                item {
                    Row(verticalAlignment = Alignment.Top, horizontalArrangement = Arrangement.spacedBy(10.dp)) {
                        Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(7.dp)) {
                            picker()
                            Text(LocalDate.now().format(DateTimeFormatter.ofPattern("M月d日 EEEE", Locale.SIMPLIFIED_CHINESE)),
                                color = MaterialTheme.colorScheme.onSurfaceVariant, style = MaterialTheme.typography.bodyMedium)
                            Text("把生活过得有序", style = MaterialTheme.typography.headlineLarge, fontWeight = FontWeight.Bold)
                            Secondary(if (open == 0) "留一点时间给自己。" else "一步一步，把想做的事完成。")
                        }
                        IconButton(::refresh, enabled = ready && sync?.syncEnabled == true && !refreshing,
                            modifier = Modifier.size(42.dp).background(MaterialTheme.colorScheme.surface, CircleShape)) {
                            Icon(if (refreshing) Icons.Default.Sync else Icons.Default.Refresh, "同步任务")
                        }
                    }
                    Spacer(Modifier.height(25.dp))
                    ProgressCard(todos.size, done, open)
                    Spacer(Modifier.height(25.dp))
                    Row(verticalAlignment = Alignment.CenterVertically) {
                        Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(3.dp)) {
                            Text("我的清单", style = MaterialTheme.typography.headlineSmall, fontWeight = FontWeight.Bold)
                            Secondary(if (sync?.retrying == true) "网络暂不可用，已保存的内容仍可查看" else "按自己的节奏，一件一件来")
                        }
                        IconButton({ managesTags = true }, enabled = ready && groupID.isEmpty(),
                            modifier = Modifier.size(40.dp).background(MaterialTheme.colorScheme.surface, CircleShape)) {
                            Icon(Icons.AutoMirrored.Outlined.Label, "管理标签", Modifier.size(20.dp))
                        }
                    }
                    if (error != null) Row(verticalAlignment = Alignment.CenterVertically) {
                        Box(Modifier.weight(1f)) { ErrorText(error) }
                        TextButton({ errorChanged(null) }) { Text("关闭") }
                    }
                    Spacer(Modifier.height(14.dp))
                    SearchField(search, { search = it })
                    Spacer(Modifier.height(12.dp))
                    Row(Modifier.horizontalScroll(rememberScrollState()), horizontalArrangement = Arrangement.spacedBy(8.dp),
                        verticalAlignment = Alignment.CenterVertically) {
                        TaskFilter.entries.forEach { item -> Chip(item.title, filter == item) { filter = item } }
                        VerticalDivider(Modifier.height(20.dp).padding(horizontal = 2.dp))
                        Chip("全部标签", selectedTag == null) { selectedTag = null }
                        for (tag in tags) Chip(tag.name, selectedTag == tag.id) { selectedTag = if (selectedTag == tag.id) null else tag.id }
                    }
                    Spacer(Modifier.height(18.dp))
                    Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                        Text(filter.title, style = MaterialTheme.typography.titleMedium, fontWeight = FontWeight.SemiBold)
                        Secondary(visible.size.toString())
                    }
                    Spacer(Modifier.height(12.dp))
                }
                if (!ready && error == null) item { Loading("正在载入清单…", Modifier.fillMaxWidth().padding(35.dp)) }
                else if (visible.isEmpty()) item {
                    EmptyTasks(search.isEmpty() && selectedTag == null, filter)
                } else items(visible, key = Todo::id) { todo ->
                    TaskCard(todo, tags, writable, todo.ownerID.isEmpty() || todo.ownerID == uid, onToggle = { play { repository.setState(if (todo.isCompleted) "open" else "completed", todo.id) } },
                        onEdit = { editor = TaskEditorRoute(todo) }, onDelete = { deleting = todo },
                        onState = { state -> play { repository.setState(state, todo.id) } },
                        onPin = { play { repository.stamp("todos", todo.id, "pinned_at", todo.pinnedAt.isEmpty()) } },
                        onArchive = { play { repository.stamp("todos", todo.id, "archived_at", !todo.isArchived) } })
                    Spacer(Modifier.height(10.dp))
                }
            }
        }
        Button({ editor = TaskEditorRoute(null) },
            Modifier.align(Alignment.BottomEnd).padding(end = 22.dp, bottom = 10.dp).shadow(8.dp, CircleShape),
            enabled = writable, contentPadding = PaddingValues(horizontal = 20.dp, vertical = 14.dp),
            colors = ButtonDefaults.buttonColors(containerColor = Accent, contentColor = Color.White)) {
            Icon(Icons.Default.Add, null, Modifier.size(18.dp))
            Spacer(Modifier.width(5.dp))
            Text("新建任务", fontWeight = FontWeight.SemiBold)
        }
    }

    editor?.let { route ->
        val todo = route.todo
        val owner = todo == null || todo.ownerID.isEmpty() || todo.ownerID == uid
        val existing = snapshot?.reminders.orEmpty().firstOrNull { it.kind == "task" && it.record == todo?.id }
        TaskEditor(todo, tags, writable && todo?.isArchived != true, owner, existing?.rule.orEmpty(), { editor = null }) { title, note, ids, schedule ->
            repository.saveTask(todo?.id, title, note, ids, schedule, groupID, owner)
            if (!owner) repository.setReminder("task", requireNotNull(todo).id, if (schedule.kind == "none") "" else schedule.reminder, existing)
            editor = null
        }
    }
    if (managesTags) TagManager(tags, { managesTags = false }, repository::saveTag, repository::deleteTag)
    deleting?.let { todo ->
        ConfirmDelete("删除任务？", "“${todo.title}”将从清单中移除。", "删除任务", { deleting = null }) {
            deleting = null
            play { repository.deleteTask(todo.id) }
        }
    }
}

@Composable
private fun ProgressCard(total: Int, done: Int, open: Int) {
    Row(Modifier.fillMaxWidth().background(Brush.linearGradient(listOf(Accent, Color(0xff334f47))), RoundedCornerShape(24.dp))
        .padding(20.dp), horizontalArrangement = Arrangement.spacedBy(18.dp), verticalAlignment = Alignment.CenterVertically) {
        Box(Modifier.size(62.dp), contentAlignment = Alignment.Center) {
            Canvas(Modifier.fillMaxSize().padding(3.5.dp)) {
                val stroke = Stroke(width = 7.dp.toPx(), cap = StrokeCap.Round)
                drawCircle(Color.White.copy(alpha = 0.18f), radius = size.minDimension / 2, style = stroke)
                if (total > 0 && done > 0) drawArc(Color.White, -90f, 360f * done / total, false,
                    size = Size(size.minDimension, size.minDimension), style = stroke)
            }
            Icon(Icons.Default.Check, null, tint = Color.White)
        }
        Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(5.dp)) {
            Text("你的进度", color = Color.White.copy(alpha = 0.75f), fontSize = 14.sp)
            Text(if (total == 0) "从一件小事开始" else "已完成 $done 件", color = Color.White, fontSize = 19.sp, fontWeight = FontWeight.Bold)
            Text(if (total == 0) "记录下来，就有了方向" else "还有 $open 件待完成", color = Color.White.copy(alpha = 0.78f), fontSize = 12.sp)
        }
        Icon(Icons.Default.AutoAwesome, null, Modifier.size(20.dp), tint = Color.White.copy(alpha = 0.55f))
    }
}

@Composable
private fun SearchField(value: String, change: (String) -> Unit) {
    val colors = MaterialTheme.colorScheme
    Row(Modifier.fillMaxWidth().background(colors.surface, RoundedCornerShape(14.dp)).padding(10.dp),
        verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp)) {
        Icon(Icons.Default.Search, null, Modifier.size(21.dp), tint = colors.onSurfaceVariant)
        BasicTextField(value, change, Modifier.weight(1f), singleLine = true,
            textStyle = MaterialTheme.typography.bodyLarge.copy(color = colors.onSurface), cursorBrush = SolidColor(colors.primary),
            decorationBox = { inner -> if (value.isEmpty()) Secondary("搜索任务或备注"); inner() })
        if (value.isNotEmpty()) Icon(Icons.Default.Cancel, "清除搜索", Modifier.size(20.dp).clickable { change("") }, tint = colors.onSurfaceVariant)
    }
}

@Composable
private fun Chip(title: String, selected: Boolean, click: () -> Unit) {
    val colors = MaterialTheme.colorScheme
    Text(title, Modifier.background(if (selected) Accent else colors.surface, CircleShape)
        .clickable(onClick = click).padding(horizontal = 13.dp, vertical = 9.dp), maxLines = 1,
        style = MaterialTheme.typography.labelMedium, color = if (selected) Color.White else colors.onSurfaceVariant)
}

@Composable
private fun EmptyTasks(noQuery: Boolean, filter: TaskFilter) {
    Column(Modifier.fillMaxWidth().background(MaterialTheme.colorScheme.surface, RoundedCornerShape(20.dp)).padding(vertical = 38.dp),
        horizontalAlignment = Alignment.CenterHorizontally, verticalArrangement = Arrangement.spacedBy(10.dp)) {
        Icon(if (noQuery) Icons.Outlined.Checklist else Icons.Default.Search, null, Modifier.size(30.dp), tint = Accent)
        Text(if (!noQuery) "没有找到匹配的任务" else if (filter == TaskFilter.DONE) "还没有完成的任务" else "这里暂时很安静",
            fontWeight = FontWeight.SemiBold)
        Secondary(if (noQuery) "给自己留个小目标吧。" else "试试其他关键词或标签。")
    }
}

@Composable
private fun TaskCard(todo: Todo, tags: List<Tag>, writable: Boolean, canDelete: Boolean, onToggle: () -> Unit, onEdit: () -> Unit, onDelete: () -> Unit, onState: (String) -> Unit, onPin: () -> Unit, onArchive: () -> Unit) {
    var menu by remember { mutableStateOf(false) }
    val colors = MaterialTheme.colorScheme
    Row(Modifier.fillMaxWidth().background(colors.surface, RoundedCornerShape(18.dp)).padding(12.dp),
        horizontalArrangement = Arrangement.spacedBy(8.dp), verticalAlignment = Alignment.Top) {
        IconButton(onToggle, Modifier.size(36.dp), enabled = writable && !todo.isArchived) {
            Icon(if (todo.isCompleted) Icons.Default.CheckCircle else Icons.Default.RadioButtonUnchecked,
                if (todo.isCompleted) "恢复任务" else "完成任务",
                tint = if (todo.isCompleted) colors.primary else colors.onSurfaceVariant.copy(alpha = 0.5f))
        }
        Column(Modifier.weight(1f).clickable(onClick = onEdit).padding(vertical = 4.dp), verticalArrangement = Arrangement.spacedBy(7.dp)) {
            Text(todo.title, fontWeight = FontWeight.SemiBold,
                textDecoration = if (todo.isCompleted) TextDecoration.LineThrough else TextDecoration.None,
                color = if (todo.isCompleted) colors.onSurfaceVariant else colors.onSurface)
            Secondary(listOfNotNull("置顶".takeIf { todo.pinnedAt.isNotEmpty() }, taskStates[todo.status], todo.schedule.start.takeIf { it.isNotBlank() }).joinToString(" · "))
            if (todo.note.isNotEmpty()) Text(todo.note, maxLines = 2, style = MaterialTheme.typography.bodyMedium, color = colors.onSurfaceVariant)
            val linked = tags.filter { it.id in todo.tagIDs }
            if (linked.isNotEmpty()) Row(Modifier.horizontalScroll(rememberScrollState()), horizontalArrangement = Arrangement.spacedBy(5.dp)) {
                linked.forEach { TagPill(it) }
            }
        }
        if (writable) Box {
            IconButton({ menu = true }, Modifier.size(36.dp)) { Icon(Icons.Default.MoreHoriz, "任务操作", tint = colors.onSurfaceVariant) }
            DropdownMenu(menu, { menu = false }) {
                if (!todo.isArchived) {
                    DropdownMenuItem({ Text("编辑任务") }, { menu = false; onEdit() }, leadingIcon = { Icon(Icons.Default.Edit, null) })
                    taskStates.filterKeys { it != todo.status }.forEach { (value, title) ->
                        DropdownMenuItem({ Text("设为$title") }, { menu = false; onState(value) })
                    }
                    DropdownMenuItem({ Text(if (todo.pinnedAt.isEmpty()) "置顶" else "取消置顶") }, { menu = false; onPin() })
                }
                DropdownMenuItem({ Text(if (todo.isArchived) "恢复" else "归档") }, { menu = false; onArchive() })
                if (canDelete) DropdownMenuItem({ Text("删除任务", color = colors.error) }, { menu = false; onDelete() }, leadingIcon = { Icon(Icons.Default.Delete, null) })
            }
        }
    }
}
