package com.pebble.demo

import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.filled.*
import androidx.compose.material.icons.outlined.MoreHoriz
import androidx.compose.material3.*
import androidx.compose.runtime.*
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.selected
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.launch

@Composable
internal fun TaskEditor(todo: Todo?, tags: List<Tag>, writable: Boolean, owner: Boolean, override: String, dismiss: () -> Unit, save: suspend (String, String, Set<String>, TaskSchedule) -> Unit) {
    val scope = rememberCoroutineScope()
    var title by rememberSaveable { mutableStateOf(todo?.title.orEmpty()) }
    var note by rememberSaveable { mutableStateOf(todo?.note.orEmpty()) }
    var schedule by remember { mutableStateOf((todo?.schedule ?: TaskSchedule()).let { if (owner) it else it.copy(reminder = override) }) }
    var chosen by rememberSaveable { mutableStateOf(ArrayList(todo?.tagIDs.orEmpty())) }
    var saving by remember { mutableStateOf(false) }
    var error by remember { mutableStateOf<String?>(null) }
    EditorSheet(if (todo == null) "新建任务" else if (writable) "编辑任务" else "任务详情", saving, writable && title.isNotBlank() && schedule.valid, dismiss, {
        if (!saving) scope.launch {
            saving = true
            try { save(title, note, chosen.toSet(), schedule) }
            catch (cancelled: CancellationException) { throw cancelled }
            catch (failure: Exception) { error = failure.message }
            finally { saving = false }
        }
    }) {
        SectionLabel("任务内容")
        Panel {
            TextField(title, { title = it; error = null }, Modifier.fillMaxWidth(), enabled = !saving, readOnly = !writable, singleLine = true,
                placeholder = { Text("想做什么？", fontWeight = FontWeight.SemiBold) }, colors = sheetTextColors())
            HorizontalDivider()
            TextField(note, { note = it }, Modifier.fillMaxWidth(), enabled = !saving, readOnly = !writable, minLines = 3, maxLines = 6,
                placeholder = { Text("添加备注（可选）") }, colors = sheetTextColors())
        }
        SectionLabel("日期与提醒")
        if (writable) TaskScheduleEditor(schedule, owner) { schedule = it }
        else if (schedule.kind != "none") Secondary(listOf(schedule.start, schedule.end.takeIf { schedule.kind == "range" }.orEmpty(), schedule.zone).filter { it.isNotBlank() }.joinToString(" · "))
        SectionLabel("标签 · 可多选")
        Panel {
            if (tags.isEmpty()) Secondary("还没有标签，可以先在清单中创建。", Modifier.padding(vertical = 8.dp))
            for (tag in tags) Row(
                Modifier.fillMaxWidth().clickable(enabled = !saving && writable) {
                    chosen = ArrayList(chosen).apply { if (!remove(tag.id)) add(tag.id) }
                }.padding(vertical = 9.dp).semantics { selected = tag.id in chosen },
                verticalAlignment = Alignment.CenterVertically,
            ) {
                TagPill(tag)
                Spacer(Modifier.weight(1f))
                if (tag.id in chosen) Icon(Icons.Default.CheckCircle, null, tint = MaterialTheme.colorScheme.primary)
            }
        }
        ErrorText(error)
    }
}

private data class TagEditorRoute(val tag: Tag?)

@OptIn(ExperimentalMaterial3Api::class)
@Composable
internal fun TagManager(
    tags: List<Tag>, dismiss: () -> Unit, save: suspend (String?, String, String) -> Unit, delete: suspend (String) -> Unit,
) {
    val scope = rememberCoroutineScope()
    var editor by remember { mutableStateOf<TagEditorRoute?>(null) }
    var deleting by remember { mutableStateOf<Tag?>(null) }
    var busy by remember { mutableStateOf(false) }
    var error by remember { mutableStateOf<String?>(null) }
    ModalBottomSheet(onDismissRequest = { if (!busy) dismiss() },
        sheetState = rememberModalBottomSheetState(), containerColor = MaterialTheme.colorScheme.background) {
        PageToolbar("管理标签", trailing = { TextButton(dismiss, enabled = !busy) { Text("完成") } })
        LazyColumn(Modifier.heightIn(min = 240.dp, max = 520.dp), contentPadding = PaddingValues(horizontal = 18.dp, vertical = 10.dp)) {
            item { SectionLabel("你的标签"); Spacer(Modifier.height(6.dp)) }
            if (tags.isEmpty()) item {
                Panel {
                    Text("还没有标签", Modifier.padding(top = 8.dp), fontWeight = FontWeight.SemiBold)
                    Secondary("为任务添加标签，让清单更容易整理。", Modifier.padding(top = 5.dp, bottom = 8.dp))
                }
            }
            items(tags, key = Tag::id) { tag ->
                var menu by remember { mutableStateOf(false) }
                Panel {
                    Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(10.dp)) {
                        Spacer(Modifier.size(10.dp).background(tagColor(tag.color), CircleShape))
                        Text(tag.name, Modifier.weight(1f), fontWeight = FontWeight.Medium)
                        Box {
                            IconButton({ menu = true }, enabled = !busy) { Icon(Icons.Outlined.MoreHoriz, "${tag.name}的操作") }
                            DropdownMenu(menu, { menu = false }) {
                                DropdownMenuItem({ Text("编辑标签") }, { menu = false; editor = TagEditorRoute(tag) })
                                DropdownMenuItem({ Text("删除标签", color = MaterialTheme.colorScheme.error) }, { menu = false; deleting = tag })
                            }
                        }
                    }
                }
            }
            item {
                Secondary("标签可以同时关联多个任务。", Modifier.padding(10.dp))
                Panel {
                    TextButton({ editor = TagEditorRoute(null) }, enabled = !busy) {
                        Icon(Icons.Default.AddCircle, null)
                        Spacer(Modifier.width(8.dp))
                        Text("新建标签")
                    }
                }
                ErrorText(error)
            }
        }
    }
    editor?.let { route ->
        TagEditor(route.tag, { editor = null }) { name, color ->
            save(route.tag?.id, name, color)
            editor = null
        }
    }
    deleting?.let { tag ->
        ConfirmDelete("删除标签？", "“${tag.name}”将从关联任务中移除，任务不会被删除。", "删除标签", { deleting = null }) {
            deleting = null
            scope.launch {
                busy = true
                try { delete(tag.id) }
                catch (cancelled: CancellationException) { throw cancelled }
                catch (failure: Exception) { error = failure.message }
                finally { busy = false }
            }
        }
    }
}

@Composable
private fun TagEditor(tag: Tag?, dismiss: () -> Unit, save: suspend (String, String) -> Unit) {
    val scope = rememberCoroutineScope()
    var name by rememberSaveable { mutableStateOf(tag?.name.orEmpty()) }
    var color by rememberSaveable { mutableStateOf(tag?.color ?: "blue") }
    var saving by remember { mutableStateOf(false) }
    var error by remember { mutableStateOf<String?>(null) }
    EditorSheet(if (tag == null) "新建标签" else "编辑标签", saving, name.isNotBlank(), dismiss, {
        if (!saving) scope.launch {
            saving = true
            try { save(name, color) }
            catch (cancelled: CancellationException) { throw cancelled }
            catch (failure: Exception) { error = failure.message }
            finally { saving = false }
        }
    }) {
        SectionLabel("标签名称")
        Panel {
            TextField(name, { name = it; error = null }, Modifier.fillMaxWidth(), enabled = !saving, singleLine = true,
                placeholder = { Text("例如：工作、生活") }, colors = sheetTextColors())
        }
        SectionLabel("颜色")
        Panel {
            Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.SpaceBetween) {
                tagColors.forEachIndexed { index, option ->
                    IconButton({ color = option }, enabled = !saving, modifier = Modifier.semantics {
                        contentDescription = tagColorNames[index]
                        selected = color == option
                    }) {
                        Box(Modifier.size(32.dp).background(tagColor(option), CircleShape), contentAlignment = Alignment.Center) {
                            if (color == option) Icon(Icons.Default.Check, null, Modifier.size(16.dp), tint = Color.White)
                        }
                    }
                }
            }
        }
        ErrorText(error)
    }
}

@Composable
internal fun sheetTextColors() = TextFieldDefaults.colors(
    focusedContainerColor = Color.Transparent, unfocusedContainerColor = Color.Transparent,
    disabledContainerColor = Color.Transparent, focusedIndicatorColor = Color.Transparent,
    unfocusedIndicatorColor = Color.Transparent, disabledIndicatorColor = Color.Transparent,
)
