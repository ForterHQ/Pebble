package com.pebble.demo

import androidx.activity.compose.BackHandler
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.filled.ArrowBack
import androidx.compose.material.icons.filled.Add
import androidx.compose.material.icons.filled.Close
import androidx.compose.material.icons.filled.Group
import androidx.compose.material.icons.filled.PersonAdd
import androidx.compose.material3.*
import androidx.compose.runtime.*
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.ui.Modifier
import androidx.compose.ui.unit.dp
import androidx.compose.ui.window.Dialog
import androidx.compose.ui.window.DialogProperties
import com.pebble.sdk.DatabaseSyncStatus
import com.pebble.sdk.UsersClient
import com.pebble.sdk.UserProfile
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.launch

data class Workspace(val id: String, val name: String, val detail: String, val ownerID: String, val dissolvedAt: String) {
    val dissolved get() = dissolvedAt.isNotEmpty()
}
data class ReminderOverride(val id: String, val record: String, val kind: String, val rule: String)

@Composable
internal fun WorkspacePicker(groups: List<Workspace>, current: String, change: (String) -> Unit, manage: () -> Unit) {
    var menu by remember { mutableStateOf(false) }
    Box {
        OutlinedButton({ menu = true }) { Text(groups.firstOrNull { it.id == current }?.name ?: "个人空间") }
        DropdownMenu(menu, { menu = false }) {
            DropdownMenuItem({ Text("个人空间") }, { menu = false; change("") })
            groups.forEach { group ->
                DropdownMenuItem({ Text(if (group.dissolved) group.name + "（已解散）" else group.name) }, { menu = false; change(group.id) })
            }
            HorizontalDivider()
            DropdownMenuItem({ Text("管理分组") }, { menu = false; manage() })
        }
    }
}

private data class GroupEditor(val group: Workspace?)
private data class GroupConfirmation(val title: String, val detail: String, val proceed: suspend () -> Unit)

@Composable
internal fun WorkspaceManager(
    groups: List<Workspace>,
    invites: List<WorkspaceInvite>,
    uid: String,
    registered: Boolean,
    initialGroup: String,
    sync: DatabaseSyncStatus?,
    rejected: Map<String, InviteRejection>,
    repo: TodoRepository,
    users: UsersClient,
    enableSync: suspend () -> Unit,
    select: (String) -> Unit,
    dismiss: () -> Unit,
) {
    val scope = rememberCoroutineScope()
    val membership = LocalDayMembership.current
    val promptMembership = LocalMembershipPrompt.current
    var active by rememberSaveable { mutableStateOf(initialGroup.ifEmpty { null }) }
    var inviting by rememberSaveable { mutableStateOf(false) }
    val group = groups.firstOrNull { it.id == active }
    val groupInvites = invites.filter { it.groupID == group?.id }
    val people = groupInvites.filter { it.status == "accepted" && it.isPublished }
    val pending = groupInvites.filter { it.status == "pending" && rejected[it.id]?.action != "PUT" }
    val owner = group?.ownerID == uid
    val canInvite = owner && group?.dissolved == false && registered
    val latestInviteFailure = rejected.values.filter { failure ->
        failure.action == "PUT" && failure.groupID == group?.id &&
            (people + pending).none { it.userID == failure.userID }
    }.maxByOrNull { it.txID }
    var hiddenInviteFailure by rememberSaveable(active) { mutableLongStateOf(0L) }
    var editor by remember { mutableStateOf<GroupEditor?>(null) }
    var confirm by remember { mutableStateOf<GroupConfirmation?>(null) }
    var error by remember { mutableStateOf<String?>(null) }
    var busy by remember { mutableStateOf(false) }
    var profiles by remember(active) { mutableStateOf<Map<String, UserProfile>>(emptyMap()) }

    LaunchedEffect(group?.ownerID, people, pending) {
        val keys = ((people + pending).map { it.userID } + listOfNotNull(group?.ownerID)).filter(String::isNotEmpty).distinct()
        profiles = try { keys.chunked(50).flatMap { users.getMany(it).entries }.associate { it.key to it.value } }
        catch (e: CancellationException) { throw e } catch (_: Exception) { emptyMap() }
    }
    LaunchedEffect(canInvite) { if (!canInvite) inviting = false }

    fun run(action: suspend () -> Unit) {
        if (busy) return
        busy = true
        error = null
        scope.launch {
            try { action() }
            catch (e: CancellationException) { throw e }
            catch (e: Exception) { error = e.message ?: "操作失败，请重试。" }
            finally { busy = false }
        }
    }
    fun back() {
        error = null
        when {
            inviting -> inviting = false
            group != null -> active = null
            else -> dismiss()
        }
    }
    fun name(id: String) = profiles[id]?.name?.ifBlank { id } ?: id

    WorkspaceDialog(
        title = when {
            inviting && canInvite -> "邀请成员"
            group != null -> "分组详情"
            else -> "分组管理"
        },
        back = ::back,
        close = dismiss,
        canGoBack = group != null,
    ) {
        ErrorText(error)
        if (group == null) {
            Card {
                ListItem(headlineContent = { Text("个人空间") }, supportingContent = { Text("只自己可见") },
                    modifier = Modifier.clickable { select(""); dismiss() })
            }
            Text("共享分组", style = MaterialTheme.typography.titleMedium)
            if (groups.isEmpty()) Secondary("还没有共享分组。创建分组，或在「我的 → 分组邀请」接受邀请。")
            groups.forEach { entry ->
                Card {
                    ListItem(
                        headlineContent = { Text(entry.name) },
                        supportingContent = {
                            Text(when {
                                entry.ownerID.isEmpty() -> "等待同步"
                                entry.dissolved -> "已解散 · 只读"
                                entry.ownerID == uid -> "我创建的分组"
                                else -> "我加入的分组"
                            })
                        },
                        leadingContent = { Icon(Icons.Default.Group, null) },
                        modifier = Modifier.clickable { active = entry.id; error = null },
                    )
                }
            }
            Button({
                if (membership?.active == true || groups.none { it.ownerID == uid || it.ownerID.isEmpty() }) editor = GroupEditor(null)
                else { dismiss(); promptMembership() }
            }, modifier = Modifier.fillMaxWidth(), enabled = !busy) {
                Icon(Icons.Default.Add, null)
                Spacer(Modifier.width(8.dp))
                Text("新建分组")
            }
        } else if (inviting && canInvite) {
            InviteMemberPane(group, uid, groupInvites.filter { rejected[it.id]?.action != "PUT" }, rejected,
                sync, repo, users, enableSync) { inviting = false }
        } else {
            Text(group.name, style = MaterialTheme.typography.headlineSmall)
            if (group.detail.isNotBlank()) Text(group.detail)
            if (group.dissolved) Secondary("此分组已解散，组内内容只读。")
            when {
                group.ownerID.isEmpty() -> {
                    Secondary("分组尚未同步到服务器。同步完成后可邀请成员。")
                    InviteSyncNotice(sync, enableSync)
                }
                owner && !group.dissolved && !registered -> Secondary("游客账号不能邀请其他账号，请先登录或注册。")
                canInvite -> Button({ inviting = true }, modifier = Modifier.fillMaxWidth(), enabled = !busy) {
                    Icon(Icons.Default.PersonAdd, null)
                    Spacer(Modifier.width(8.dp))
                    Text("邀请成员")
                }
            }
            OutlinedButton({ select(group.id); dismiss() }, modifier = Modifier.fillMaxWidth()) { Text("进入分组") }
            if (owner && latestInviteFailure != null && latestInviteFailure.txID > hiddenInviteFailure) {
                Panel {
                    Text("有一条邀请未发送", style = MaterialTheme.typography.titleMedium)
                    ErrorText(latestInviteFailure.displayMessage)
                    TextButton({ hiddenInviteFailure = latestInviteFailure.txID }) { Text("知道了") }
                }
            }

            Text("成员", style = MaterialTheme.typography.titleMedium)
            Panel {
                if (group.ownerID.isNotEmpty()) ListItem(headlineContent = { Text(name(group.ownerID)) },
                    supportingContent = { Text(if (owner) "创建者 · 我" else "创建者") })
                people.forEach { member ->
                    ListItem(headlineContent = { Text(name(member.userID)) },
                        supportingContent = { Text(if (member.userID == uid) "成员 · 我" else "成员") },
                        trailingContent = { if (owner) TextButton({
                            confirm = GroupConfirmation("移除成员？", "对方将失去对该分组的访问权。") { repo.respond(member.id, "revoked") }
                        }, enabled = !busy) { Text("移除") } })
                }
            }
            if (owner && pending.isNotEmpty()) {
                Text("发出的邀请", style = MaterialTheme.typography.titleMedium)
                Panel {
                    pending.forEach { invite ->
                        ListItem(headlineContent = { Text(name(invite.userID)) },
                            supportingContent = { Text(if (invite.isPublished) "等待对方同意" else "等待同步") },
                            trailingContent = {
                                TextButton({
                                    confirm = GroupConfirmation("撤回邀请？", "撤回后对方不能通过此邀请加入。") {
                                        repo.respond(invite.id, "cancelled")
                                    }
                                }, enabled = !busy) { Text("撤回") }
                            })
                    }
                }
            }
            if (owner) {
                HorizontalDivider()
                if (group.dissolved) {
                    TextButton({ run { repo.stamp("withday_groups", group.id, "dissolved_at", false) } }, enabled = !busy) { Text("恢复分组") }
                    TextButton({ confirm = GroupConfirmation("永久删除分组？", "组内任务与倒数日也将删除。") {
                        repo.remove("withday_groups", group.id); active = null
                    } }, enabled = !busy) { Text("永久删除分组", color = MaterialTheme.colorScheme.error) }
                } else {
                    TextButton({ editor = GroupEditor(group) }, enabled = !busy) { Text("编辑分组") }
                    TextButton({ confirm = GroupConfirmation("解散分组？", "解散后组内内容只读。") {
                        repo.stamp("withday_groups", group.id, "dissolved_at", true)
                    } }, enabled = !busy) { Text("解散分组", color = MaterialTheme.colorScheme.error) }
                }
            } else people.firstOrNull { it.userID == uid }?.let { mine ->
                TextButton({ confirm = GroupConfirmation("退出分组？", "退出后将失去对组内内容的访问权。") {
                    repo.respond(mine.id, "left"); select(""); active = null
                } }, enabled = !busy) { Text("退出分组", color = MaterialTheme.colorScheme.error) }
            }
        }
    }

    editor?.let { route ->
        var name by remember(route) { mutableStateOf(route.group?.name.orEmpty()) }
        var detail by remember(route) { mutableStateOf(route.group?.detail.orEmpty()) }
        AlertDialog(onDismissRequest = { if (!busy) editor = null }, title = { Text(if (route.group == null) "新建分组" else "编辑分组") }, text = {
            Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                OutlinedTextField(name, { name = it }, label = { Text("分组名称") }, singleLine = true, enabled = !busy)
                OutlinedTextField(detail, { detail = it }, label = { Text("分组说明") }, maxLines = 4, enabled = !busy)
                ErrorText(error)
            }
        }, confirmButton = {
            TextButton({
                run {
                    val id = repo.saveGroup(route.group?.id, name, detail)
                    editor = null
                    active = id
                }
            }, enabled = !busy && name.isNotBlank() && name.trim().length <= 80 && detail.length <= 2000) { Text("保存") }
        }, dismissButton = { TextButton({ editor = null }, enabled = !busy) { Text("取消") } })
    }
    confirm?.let { action ->
        ConfirmDelete(action.title, action.detail, "确认", { confirm = null }) {
            confirm = null
            run(action.proceed)
        }
    }
}

@Composable
internal fun WorkspaceDialog(
    title: String,
    back: () -> Unit,
    close: () -> Unit,
    canGoBack: Boolean = false,
    content: @Composable ColumnScope.() -> Unit,
) {
    Dialog(onDismissRequest = back, properties = DialogProperties(
        dismissOnClickOutside = false, usePlatformDefaultWidth = false,
    )) {
        BackHandler(enabled = canGoBack, onBack = back)
        Surface(Modifier.fillMaxSize(), color = MaterialTheme.colorScheme.background) {
            Column(Modifier.fillMaxSize().safeDrawingPadding().imePadding()) {
                PageToolbar(title, leading = {
                    if (canGoBack) IconButton(back) { Icon(Icons.AutoMirrored.Filled.ArrowBack, "返回") }
                }, trailing = { IconButton(close) { Icon(Icons.Default.Close, "关闭") } })
                HorizontalDivider()
                key(title) {
                    Column(
                        Modifier.weight(1f).fillMaxWidth().verticalScroll(rememberScrollState()).padding(20.dp),
                        verticalArrangement = Arrangement.spacedBy(12.dp),
                        content = content,
                    )
                }
            }
        }
    }
}
