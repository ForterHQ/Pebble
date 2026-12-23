package com.pebble.demo

import android.content.ClipboardManager
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.filled.PersonOutline
import androidx.compose.material.icons.filled.QrCodeScanner
import androidx.compose.material3.*
import androidx.compose.runtime.*
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalFocusManager
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.unit.dp
import com.pebble.sdk.DatabaseSyncStatus
import com.pebble.sdk.UserFetchPolicy
import com.pebble.sdk.UserProfile
import com.pebble.sdk.UsersClient
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.launch

@Composable
internal fun InviteMemberPane(
    group: Workspace,
    uid: String,
    invites: List<WorkspaceInvite>,
    rejected: Map<String, InviteRejection>,
    sync: DatabaseSyncStatus?,
    repo: TodoRepository,
    users: UsersClient,
    enableSync: suspend () -> Unit,
    back: () -> Unit,
) {
    val scope = rememberCoroutineScope()
    val focus = LocalFocusManager.current
    val context = LocalContext.current
    var entry by rememberSaveable(group.id) { mutableStateOf("") }
    var sentID by rememberSaveable(group.id) { mutableStateOf<String?>(null) }
    var profile by remember(group.id) { mutableStateOf<UserProfile?>(null) }
    var working by remember { mutableStateOf(false) }
    var problem by rememberSaveable(group.id) { mutableStateOf<String?>(null) }
    val failure = sentID?.let(rejected::get)?.takeIf { it.action == "PUT" }
    val submitted = invites.firstOrNull { it.id == sentID }
    val syncing = sync?.syncEnabled == true
    val isOffline = sync?.connected != true
    val targetIssue = profile?.let { inviteTargetError(it.id, uid, invites) }

    fun lookup(raw: String) {
        if (working || sentID != null) return
        focus.clearFocus()
        profile = null
        val id = inviteUserID(raw)
        if (id == null) {
            problem = "请输入对方在「我的」中复制的用户 ID，不是昵称或邮箱。"
            return
        }
        entry = id
        problem = inviteTargetError(id, uid, invites)
        if (problem != null) return

        working = true
        scope.launch {
            try {
                profile = users.get(id, UserFetchPolicy.RemoteAndStore)
                if (profile == null) problem = "找不到该用户。请核对 ID，并确认对方已注册且连接的是同一环境。"
            } catch (e: CancellationException) {
                throw e
            } catch (_: Exception) {
                problem = "暂时无法查找用户，请检查网络或开发连接后重试。"
            } finally {
                working = false
            }
        }
    }

    val scan = rememberInviteScanner(::lookup) { problem = it }
    Text("邀请加入「" + group.name + "」", style = MaterialTheme.typography.titleLarge)
    Secondary("扫码或输入用户 ID。只有对方本人同意，才会看到分组及组内内容。")

    if (sentID != null) {
        val published = submitted?.isPublished == true
        Panel {
            Text(when {
                failure != null -> "发送失败"
                published && submitted?.status == "accepted" -> "对方已加入"
                published && submitted?.status == "declined" -> "对方已拒绝"
                published && submitted?.status == "cancelled" -> "邀请已撤回"
                published && submitted?.status == "revoked" -> "对方已被移除"
                published && submitted?.status == "left" -> "对方已退出"
                published -> "已发送"
                else -> "已保存，等待同步"
            }, style = MaterialTheme.typography.titleMedium)
            if (failure != null) ErrorText(failure.displayMessage)
            else Secondary(when {
                published && submitted?.status == "pending" -> "请对方到「我的 → 分组邀请」查看。"
                published -> "邀请状态已从服务器更新。"
                !syncing -> "同步已暂停。请在「我的 → 设置」开启同步，届时会自动发送。"
                else -> "同步成功后会自动发送，无需再次提交。"
            })
        }
        if (failure != null) {
            Button({
                sentID = null
                problem = null
                lookup(entry)
            }, modifier = Modifier.fillMaxWidth()) { Text("重新查找用户") }
        }
        if (submitted != null) {
            Button({
                sentID = null
                entry = ""
                problem = null
            }, modifier = Modifier.fillMaxWidth()) { Text("继续邀请") }
        }
        if (!syncing) InviteSyncNotice(sync, enableSync)
        OutlinedButton(back, modifier = Modifier.fillMaxWidth()) { Text("返回分组") }
        return
    }

    if (!syncing) {
        InviteSyncNotice(sync, enableSync)
    } else if (isOffline) {
        Secondary("同步尚未连接。若查找失败，请检查网络后重试。")
    }
    OutlinedButton({
        focus.clearFocus()
        problem = null
        scan()
    }, modifier = Modifier.fillMaxWidth(), enabled = !working) {
        Icon(Icons.Default.QrCodeScanner, null)
        Spacer(Modifier.width(8.dp))
        Text("扫描对方的二维码")
    }
    OutlinedTextField(
        value = entry,
        onValueChange = { entry = it; profile = null; problem = null },
        modifier = Modifier.fillMaxWidth(),
        label = { Text("对方的用户 ID") },
        supportingText = { Text("请对方在「我的」中复制用户 ID 发给你") },
        trailingIcon = {
            TextButton({
                val pasted = context.getSystemService(ClipboardManager::class.java)
                    ?.primaryClip?.takeIf { it.itemCount > 0 }?.getItemAt(0)?.text?.toString()
                if (pasted.isNullOrBlank()) problem = "剪贴板没有文字，请输入对方的用户 ID。"
                else lookup(pasted)
            }, enabled = !working) { Text("粘贴查找") }
        },
        isError = problem != null || targetIssue != null,
        enabled = !working,
        singleLine = true,
        keyboardOptions = KeyboardOptions(autoCorrectEnabled = false, imeAction = ImeAction.Search),
        keyboardActions = KeyboardActions(onSearch = { lookup(entry) }),
    )
    ErrorText(problem ?: targetIssue)
    if (working) Loading(if (profile == null) "正在查找用户…" else "正在提交邀请…")
    val target = profile
    if (target == null) {
        Button({ lookup(entry) }, modifier = Modifier.fillMaxWidth(), enabled = !working && entry.isNotBlank()) {
            Text("查找用户")
        }
    } else {
        Card(colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.secondaryContainer)) {
            ListItem(
                headlineContent = { Text(target.name.ifBlank { "未设置昵称" }) },
                supportingContent = { Text("用户 ID：" + target.id) },
                leadingContent = { Icon(Icons.Default.PersonOutline, null) },
                colors = ListItemDefaults.colors(containerColor = MaterialTheme.colorScheme.secondaryContainer),
            )
        }
        Button({
            if (working) return@Button
            problem = inviteTargetError(target.id, uid, invites)
            if (problem != null) return@Button
            working = true
            scope.launch {
                try {
                    sentID = repo.invite(group, target.id)
                    profile = null
                } catch (e: CancellationException) {
                    throw e
                } catch (e: Exception) {
                    problem = e.message ?: "无法保存邀请，请重试。"
                } finally {
                    working = false
                }
            }
        }, modifier = Modifier.fillMaxWidth(), enabled = !working && targetIssue == null) { Text("发送邀请") }
    }
}

@Composable
internal fun InviteSyncNotice(sync: DatabaseSyncStatus?, enable: suspend () -> Unit) {
    if (sync?.syncEnabled == true) return
    val scope = rememberCoroutineScope()
    var working by remember { mutableStateOf(false) }
    var error by remember { mutableStateOf<String?>(null) }
    Panel {
        Secondary(if (sync == null) "正在读取同步状态…" else "本机同步已关闭。开启后才能收发分组邀请。")
        if (sync != null) TextButton({
            if (!working) {
                working = true
                error = null
                scope.launch {
                    try { enable() }
                    catch (e: CancellationException) { throw e }
                    catch (_: Exception) { error = "暂时无法开启同步，请重试。" }
                    finally { working = false }
                }
            }
        }, enabled = !working) { Text(if (working) "正在开启…" else "开启同步") }
        ErrorText(error)
    }
}
