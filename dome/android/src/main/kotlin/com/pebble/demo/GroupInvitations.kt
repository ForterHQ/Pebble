package com.pebble.demo

import com.pebble.sdk.rust.demoInviteCode

import android.content.ClipData
import android.content.ClipboardManager
import android.graphics.Bitmap
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.compose.foundation.Image
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.text.selection.SelectionContainer
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.*
import androidx.compose.runtime.*
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asImageBitmap
import androidx.compose.ui.platform.LocalContext
import androidx.compose.runtime.saveable.rememberSaveable
import com.pebble.sdk.DatabaseSyncStatus
import androidx.compose.ui.unit.dp
import com.google.zxing.BarcodeFormat
import com.google.zxing.qrcode.QRCodeWriter
import com.journeyapps.barcodescanner.ScanContract
import com.journeyapps.barcodescanner.ScanOptions
import com.pebble.sdk.UserProfile
import com.pebble.sdk.UsersClient
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.launch

@Composable
internal fun rememberInviteScanner(onUser: (String) -> Unit, onError: (String) -> Unit): () -> Unit {
    val scanner = rememberLauncherForActivityResult(ScanContract()) { result ->
        val code = result.contents
        if (code == null) {
            if (result.originalIntent?.getBooleanExtra("MISSING_CAMERA_PERMISSION", false) == true) {
                onError("请在系统设置中允许相机访问，或改用用户 ID。")
            }
        } else {
            val id = inviteUserID(code, scanned = true)
            if (id == null) onError("这不是有效的 WithDay 用户二维码，请重新扫描或输入用户 ID。") else onUser(id)
        }
    }
    return {
        try {
            scanner.launch(ScanOptions().apply {
                setDesiredBarcodeFormats(ScanOptions.QR_CODE)
                setPrompt("扫描对方的 WithDay 用户二维码")
                setBeepEnabled(false)
                setOrientationLocked(false)
            })
        } catch (_: Exception) { onError("相机不可用，请改用用户 ID。") }
    }
}

@Composable
internal fun PersonalInviteCode(uid: String, dismiss: () -> Unit) {
    val context = LocalContext.current
    val code = remember(uid) {
        val cells = QRCodeWriter().encode(demoInviteCode(uid), BarcodeFormat.QR_CODE, 480, 480)
        val pixels = IntArray(cells.width * cells.height) { if (cells[it % cells.width, it / cells.width]) android.graphics.Color.BLACK else android.graphics.Color.WHITE }
        Bitmap.createBitmap(pixels, cells.width, cells.height, Bitmap.Config.ARGB_8888).asImageBitmap()
    }
    AlertDialog(onDismissRequest = dismiss, title = { Text("我的二维码") }, text = {
        Column(horizontalAlignment = Alignment.CenterHorizontally, verticalArrangement = Arrangement.spacedBy(12.dp),
            modifier = Modifier.verticalScroll(rememberScrollState())) {
            Image(code, "个人邀请二维码", Modifier.size(224.dp))
            Text("请对方在分组管理中扫码。只有你同意邀请后才会加入分组。")
            SelectionContainer { Text(uid, style = MaterialTheme.typography.labelMedium) }
        }
    }, dismissButton = {
        TextButton({ context.getSystemService(ClipboardManager::class.java)?.setPrimaryClip(ClipData.newPlainText("用户 ID", uid)) }) {
            Text("复制用户 ID")
        }
    }, confirmButton = { TextButton(dismiss) { Text("完成") } })
}

@Composable
internal fun InvitationInbox(
    invites: List<WorkspaceInvite>,
    groups: List<Workspace>,
    repository: TodoRepository,
    users: UsersClient,
    sync: DatabaseSyncStatus?,
    rejected: Map<String, InviteRejection>,
    enableSync: suspend () -> Unit,
    openGroup: (String) -> Unit,
    dismiss: () -> Unit,
) {
    val scope = rememberCoroutineScope()
    var names by remember { mutableStateOf<Map<String, UserProfile>>(emptyMap()) }
    var error by remember { mutableStateOf<String?>(null) }
    var replied by rememberSaveable { mutableStateOf<String?>(null) }
    var baseline by rememberSaveable { mutableLongStateOf(0L) }
    var acceptedGroup by rememberSaveable { mutableStateOf<String?>(null) }
    var busy by remember { mutableStateOf(false) }
    val failure = replied?.let(rejected::get)?.takeIf { it.action == "PATCH" && it.txID > baseline }
    val joined = groups.firstOrNull { it.id == acceptedGroup }
    LaunchedEffect(invites) {
        val ids = invites.map { it.inviterID }.filter(String::isNotEmpty).distinct()
        names = try { ids.chunked(50).flatMap { users.getMany(it).entries }.associate { it.key to it.value } }
        catch (e: CancellationException) { throw e } catch (_: Exception) { emptyMap() }
    }
    fun respond(invite: WorkspaceInvite, accept: Boolean) {
        if (busy || (replied == invite.id && failure == null)) return
        busy = true
        error = null
        scope.launch {
            try {
                baseline = rejected[invite.id]?.txID ?: 0L
                repository.respond(invite.id, if (accept) "accepted" else "declined")
                replied = invite.id
                acceptedGroup = invite.groupID.takeIf { accept }
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                error = e.message ?: "操作失败，请重试。"
            } finally {
                busy = false
            }
        }
    }

    WorkspaceDialog("分组邀请", back = dismiss, close = dismiss) {
        ErrorText(error ?: failure?.displayMessage)
        InviteSyncNotice(sync, enableSync)
        if (joined != null) {
            Panel {
                Text("已加入「" + joined.name + "」", style = MaterialTheme.typography.titleMedium)
                TextButton({ openGroup(joined.id) }) { Text("进入分组") }
            }
        } else if (replied != null && failure == null) {
            Secondary(when {
                sync?.syncEnabled != true -> "操作已保存，开启同步后会提交。"
                acceptedGroup != null -> "已提交同意。同步成功后分组会自动出现。"
                else -> "已提交拒绝。"
            })
        }
        if (invites.isEmpty()) {
            Panel {
                Text("暂无待处理邀请", style = MaterialTheme.typography.titleMedium)
                Secondary("新的分组邀请会在同步后出现在这里。")
            }
        }
        invites.forEach { invite ->
            val sender = names[invite.inviterID]?.name?.ifBlank { invite.inviterID } ?: invite.inviterID
            val enabled = !busy && (replied != invite.id || failure != null)
            Panel {
                Text(invite.groupName, style = MaterialTheme.typography.titleMedium)
                Secondary(sender + " 邀请你加入分组。")
                if (invite.id != replied) ErrorText(rejected[invite.id]?.takeIf { it.action == "PATCH" }?.displayMessage)
                Spacer(Modifier.height(6.dp))
                Row(modifier = Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                    OutlinedButton({ respond(invite, false) }, modifier = Modifier.weight(1f), enabled = enabled) { Text("拒绝") }
                    Button({ respond(invite, true) }, modifier = Modifier.weight(1f), enabled = enabled) { Text("同意加入") }
                }
            }
        }
    }
}
