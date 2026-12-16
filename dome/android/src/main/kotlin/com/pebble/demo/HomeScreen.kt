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
import com.pebble.sdk.DatabaseSubscriptionHandle
import com.pebble.sdk.DatabaseSyncStatus
import com.pebble.sdk.PebbleException
import com.pebble.sdk.User
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import java.time.LocalDate
import java.time.format.DateTimeFormatter
import java.util.Locale

@Composable
internal fun SignedInScreen(model: SessionModel, user: User) {
    val pebble = model.client()
    val repository = remember(pebble, user) { TodoRepository(pebble.database) }
    var snapshot by remember { mutableStateOf<TodoSnapshot?>(null) }
    var sync by remember { mutableStateOf<DatabaseSyncStatus?>(null) }
    var error by remember { mutableStateOf<String?>(null) }
    var tab by rememberSaveable { mutableIntStateOf(0) }
    val tabs = rememberSaveableStateHolder()
    LaunchedEffect(repository) {
        val handles = mutableListOf<DatabaseSubscriptionHandle>()
        try {
            repository.database.replaceSchema(TodoSchema.schema)
            coroutineScope {
                launch { repository.database.syncStatuses().collect { sync = it } }
                launch { repository.database.events().collect { event -> if (event is DatabaseEvent.Failed) error = event.message } }
                for (stream in TodoSchema.streams) handles += pebble.subscribe(stream)
                repository.observe().collect { snapshot = it }
            }
        } catch (cancelled: CancellationException) { throw cancelled }
        catch (_: PebbleException.AccountMismatch) {}
        catch (failure: Exception) { error = failure.message }
        finally {
            withContext(NonCancellable) {
                for (handle in handles) {
                    try { handle.unsubscribe() } catch (_: PebbleException.AccountMismatch) {}
                }
            }
        }
    }

    Scaffold(containerColor = MaterialTheme.colorScheme.background,
        contentWindowInsets = WindowInsets(0, 0, 0, 0),
        bottomBar = {
            NavigationBar(containerColor = MaterialTheme.colorScheme.surface, windowInsets = WindowInsets(0, 0, 0, 0)) {
                NavigationBarItem(tab == 0, { tab = 0 }, icon = { Icon(Icons.Outlined.Checklist, null) }, label = { Text("清单") })
                NavigationBarItem(tab == 1, { tab = 1 }, icon = { Icon(Icons.Default.AccountCircle, null) }, label = { Text("我的") })
            }
        }) { insets ->
        Box(Modifier.fillMaxSize().padding(insets)) {
            tabs.SaveableStateProvider(tab) {
                if (tab == 0) HomeScreen(repository, snapshot, sync, error, { error = it })
                else ProfileScreen(model, user, sync)
            }
        }
    }
}

private enum class TaskFilter(val title: String) { ACTIVE("待完成"), ALL("全部任务"), DONE("已完成") }
private data class TaskEditorRoute(val todo: Todo?)

@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun HomeScreen(
    repository: TodoRepository, snapshot: TodoSnapshot?, sync: DatabaseSyncStatus?, error: String?,
    errorChanged: (String?) -> Unit,
) {
    val scope = rememberCoroutineScope()
    val tags = snapshot?.tags.orEmpty()
    val todos = snapshot?.todos.orEmpty()
    val ready = snapshot != null
    var search by rememberSaveable { mutableStateOf("") }
    var filter by rememberSaveable { mutableStateOf(TaskFilter.ACTIVE) }
    var selectedTag by rememberSaveable { mutableStateOf<String?>(null) }
    var editor by remember { mutableStateOf<TaskEditorRoute?>(null) }
    var managesTags by remember { mutableStateOf(false) }
    var deleting by remember { mutableStateOf<Todo?>(null) }
    var refreshing by remember { mutableStateOf(false) }
    val done = todos.count(Todo::isCompleted)
    val open = todos.size - done
    val visible = remember(todos, filter, search, selectedTag) {
        val query = search.trim()
        todos.asSequence().filter {
            (filter == TaskFilter.ALL || (filter == TaskFilter.DONE) == it.isCompleted) &&
                (selectedTag == null || selectedTag in it.tagIDs) &&
                (query.isEmpty() || it.title.contains(query, ignoreCase = true) || it.note.contains(query, ignoreCase = true))
        }.sortedWith(compareBy<Todo> { it.isCompleted }.thenByDescending { it.created }.thenBy { it.id }).toList()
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
                        IconButton({ managesTags = true }, enabled = ready,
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
                    TaskCard(todo, tags, onToggle = { play { repository.setCompleted(!todo.isCompleted, todo.id) } },
                        onEdit = { editor = TaskEditorRoute(todo) }, onDelete = { deleting = todo })
                    Spacer(Modifier.height(10.dp))
                }
            }
        }
        Button({ editor = TaskEditorRoute(null) },
            Modifier.align(Alignment.BottomEnd).padding(end = 22.dp, bottom = 10.dp).shadow(8.dp, CircleShape),
            enabled = ready, contentPadding = PaddingValues(horizontal = 20.dp, vertical = 14.dp),
            colors = ButtonDefaults.buttonColors(containerColor = Accent, contentColor = Color.White)) {
            Icon(Icons.Default.Add, null, Modifier.size(18.dp))
            Spacer(Modifier.width(5.dp))
            Text("新建任务", fontWeight = FontWeight.SemiBold)
        }
    }

    editor?.let { route -> TaskEditor(route.todo, tags, { editor = null }) { title, note, ids ->
        repository.saveTask(route.todo?.id, title, note, ids)
        editor = null
    } }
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
private fun TaskCard(todo: Todo, tags: List<Tag>, onToggle: () -> Unit, onEdit: () -> Unit, onDelete: () -> Unit) {
    var menu by remember { mutableStateOf(false) }
    val colors = MaterialTheme.colorScheme
    Row(Modifier.fillMaxWidth().background(colors.surface, RoundedCornerShape(18.dp)).padding(12.dp),
        horizontalArrangement = Arrangement.spacedBy(8.dp), verticalAlignment = Alignment.Top) {
        IconButton(onToggle, Modifier.size(36.dp)) {
            Icon(if (todo.isCompleted) Icons.Default.CheckCircle else Icons.Default.RadioButtonUnchecked,
                if (todo.isCompleted) "恢复任务" else "完成任务",
                tint = if (todo.isCompleted) colors.primary else colors.onSurfaceVariant.copy(alpha = 0.5f))
        }
        Column(Modifier.weight(1f).clickable(onClick = onEdit).padding(vertical = 4.dp), verticalArrangement = Arrangement.spacedBy(7.dp)) {
            Text(todo.title, fontWeight = FontWeight.SemiBold,
                textDecoration = if (todo.isCompleted) TextDecoration.LineThrough else TextDecoration.None,
                color = if (todo.isCompleted) colors.onSurfaceVariant else colors.onSurface)
            if (todo.note.isNotEmpty()) Text(todo.note, maxLines = 2, style = MaterialTheme.typography.bodyMedium, color = colors.onSurfaceVariant)
            val linked = tags.filter { it.id in todo.tagIDs }
            if (linked.isNotEmpty()) Row(Modifier.horizontalScroll(rememberScrollState()), horizontalArrangement = Arrangement.spacedBy(5.dp)) {
                linked.forEach { TagPill(it) }
            }
        }
        Box {
            IconButton({ menu = true }, Modifier.size(36.dp)) { Icon(Icons.Default.MoreHoriz, "任务操作", tint = colors.onSurfaceVariant) }
            DropdownMenu(menu, { menu = false }) {
                DropdownMenuItem({ Text("编辑任务") }, { menu = false; onEdit() }, leadingIcon = { Icon(Icons.Default.Edit, null) })
                DropdownMenuItem({ Text("删除任务", color = colors.error) }, { menu = false; onDelete() }, leadingIcon = { Icon(Icons.Default.Delete, null) })
            }
        }
    }
}
