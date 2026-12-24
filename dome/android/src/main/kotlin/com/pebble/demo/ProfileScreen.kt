package com.pebble.demo

import android.content.ContentResolver
import android.graphics.Bitmap
import android.graphics.BitmapFactory
import android.graphics.Matrix
import android.media.ExifInterface
import android.net.Uri
import androidx.activity.compose.BackHandler
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.PickVisualMediaRequest
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.Image
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.filled.ArrowBack
import androidx.compose.material.icons.filled.ChevronRight
import androidx.compose.material.icons.filled.Language
import androidx.compose.material.icons.filled.Person
import androidx.compose.material.icons.filled.QrCode
import androidx.compose.material.icons.filled.MailOutline
import androidx.compose.material.icons.filled.Settings
import androidx.compose.material.icons.filled.Star
import androidx.compose.material3.*
import androidx.compose.runtime.*
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.asImageBitmap
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.dp
import com.pebble.sdk.DatabaseSyncStatus
import com.pebble.sdk.JSONValue
import com.pebble.sdk.User
import com.pebble.sdk.UsersClient
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import kotlinx.serialization.json.*
import java.io.ByteArrayOutputStream

private enum class ProfilePage { PROFILE, SETTINGS, EDIT }

@Composable
internal fun ProfileScreen(model: SessionModel, user: User, sync: DatabaseSyncStatus?, appearance: String, theme: (String) -> Unit,
    remindersEnabled: Boolean, invites: List<WorkspaceInvite>, groups: List<Workspace>, repository: TodoRepository, users: UsersClient,
    rejectedInvites: Map<String, InviteRejection>, openGroup: (String) -> Unit, updateReminders: (Boolean) -> Unit) {
    var route by rememberSaveable { mutableStateOf(ProfilePage.PROFILE) }
    var configuring by rememberSaveable { mutableStateOf(false) }
    var showsCode by remember { mutableStateOf(false) }
    var showsInvites by remember { mutableStateOf(false) }
    val profile by user.profile.collectAsState()
    val membershipPrompt = LocalMembershipPrompt.current
    fun back() {
        model.error = null
        route = if (route == ProfilePage.EDIT) ProfilePage.SETTINGS else ProfilePage.PROFILE
    }
    BackHandler(route != ProfilePage.PROFILE && !model.working, ::back)
    when (route) {
        ProfilePage.PROFILE -> Column(Modifier.fillMaxSize(), horizontalAlignment = Alignment.CenterHorizontally) {
            PageToolbar("我的", trailing = {
                IconButton({ route = ProfilePage.SETTINGS }) { Icon(Icons.Default.Settings, "设置") }
            })
            Column(Modifier.widthIn(max = 700.dp).fillMaxWidth().verticalScroll(rememberScrollState()).padding(horizontal = 18.dp, vertical = 14.dp),
                verticalArrangement = Arrangement.spacedBy(20.dp)) {
                Panel {
                    Row(Modifier.fillMaxWidth().padding(vertical = 12.dp), horizontalArrangement = Arrangement.spacedBy(16.dp),
                        verticalAlignment = Alignment.CenterVertically) {
                        Avatar(user, 70.dp)
                        Column {
                            Text(profile.name.ifEmpty { "未设置昵称" }, style = MaterialTheme.typography.headlineSmall, fontWeight = FontWeight.Bold)
                            val context = LocalContext.current
                            TextButton({
                                context.getSystemService(android.content.ClipboardManager::class.java)
                                    .setPrimaryClip(android.content.ClipData.newPlainText("用户 ID", user.id))
                            }) { Text("复制用户 ID") }
                        }
                    }
                }
                Panel {
                    ProfileLink("我的二维码", { showsCode = true }, enabled = user.accountType == "registered") {
                        Icon(Icons.Default.QrCode, null)
                    }
                    if (user.accountType != "registered") Secondary("游客账号不能通过二维码互邀，请先登录或注册。")
                    ProfileLink(if (invites.isEmpty()) "分组邀请" else "分组邀请（" + invites.size + "）", { showsInvites = true }) {
                        Icon(Icons.Default.MailOutline, null)
                    }
                }
                Panel { PlanningChoice("主题", appearance, linkedMapOf("system" to "跟随系统", "light" to "浅色", "dark" to "深色"), theme) }
                Panel { ProfileLink("会员订阅", membershipPrompt) { Icon(Icons.Default.Star, null) } }
                DayNotificationSettings(remindersEnabled, updateReminders)
                if (BuildConfig.DEBUG) Panel {
                    ProfileLink("开发连接", { configuring = true }, enabled = !model.working && !model.restoring) {
                        Icon(Icons.Default.Language, null)
                    }
                }
            }
        }
        ProfilePage.SETTINGS -> AccountSettings(model, sync, ::back) { model.error = null; route = ProfilePage.EDIT }
        ProfilePage.EDIT -> ProfileEditor(model, user, ::back)
    }
    if (showsCode) PersonalInviteCode(user.id) { showsCode = false }
    if (showsInvites) InvitationInbox(invites, groups, repository, users, sync, rejectedInvites,
        enableSync = { model.client().sync.setEnabled(true) },
        openGroup = { showsInvites = false; openGroup(it) }, dismiss = { showsInvites = false })
    if (configuring) ConfigurationSheet(model) { configuring = false }
}

@Composable
private fun ProfileLink(label: String, click: () -> Unit, enabled: Boolean = true, icon: @Composable () -> Unit) {
    Row(Modifier.fillMaxWidth().clickable(enabled = enabled, onClick = click).padding(vertical = 12.dp),
        verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(10.dp)) {
        icon()
        Text(label, Modifier.weight(1f))
        Icon(Icons.Default.ChevronRight, null, tint = MaterialTheme.colorScheme.onSurfaceVariant)
    }
}

@Composable
private fun AccountSettings(
    model: SessionModel, sync: DatabaseSyncStatus?, back: () -> Unit, edit: () -> Unit,
) {
    val scope = rememberCoroutineScope()
    var saving by remember { mutableStateOf(false) }
    var error by remember { mutableStateOf<String?>(null) }
    Column(Modifier.fillMaxSize(), horizontalAlignment = Alignment.CenterHorizontally) {
        PageToolbar("设置", leading = { IconButton(back) { Icon(Icons.AutoMirrored.Filled.ArrowBack, "返回") } })
        Column(Modifier.weight(1f).widthIn(max = 700.dp).fillMaxWidth().verticalScroll(rememberScrollState())
            .padding(horizontal = 18.dp, vertical = 12.dp), verticalArrangement = Arrangement.spacedBy(16.dp)) {
            Panel { ProfileLink("个人信息", edit) { Icon(Icons.Default.Person, null) } }
            Panel {
                Row(Modifier.fillMaxWidth(), verticalAlignment = Alignment.CenterVertically) {
                    Text("同步数据", Modifier.weight(1f))
                    Switch(sync?.syncEnabled == true, enabled = sync != null && !saving, onCheckedChange = { value ->
                        if (!saving) scope.launch {
                            saving = true
                            error = null
                            try { model.client().sync.setEnabled(value) }
                            catch (cancelled: CancellationException) { throw cancelled }
                            catch (failure: Exception) { error = failure.message }
                            finally { saving = false }
                        }
                    })
                }
                if ((sync?.queuedTransactions ?: 0) > 0) Secondary("待上传事务：${sync?.queuedTransactions}", Modifier.padding(bottom = 6.dp))
                ErrorText(error)
            }
            Secondary("此设置只影响本机。关闭后仍可编辑，开启后自动上传待同步的修改。", Modifier.padding(horizontal = 10.dp))
        }
        OutlinedButton({ scope.launch { model.logout() } }, Modifier.padding(12.dp), enabled = !model.working,
            colors = ButtonDefaults.outlinedButtonColors(contentColor = MaterialTheme.colorScheme.error)) {
            Text("退出登录")
        }
    }
}

@Composable
private fun ProfileEditor(model: SessionModel, user: User, back: () -> Unit) {
    val scope = rememberCoroutineScope()
    val context = LocalContext.current
    val live by user.profile.collectAsState()
    var originalName by remember { mutableStateOf(live.name) }
    var name by rememberSaveable { mutableStateOf(live.name) }
    var originalExtra by remember { mutableStateOf(live.extra) }
    var edits by remember { mutableStateOf<Map<String, String>>(emptyMap()) }
    var photo by remember { mutableStateOf<Uri?>(null) }
    var avatar by remember { mutableStateOf<ByteArray?>(null) }
    var loading by remember { mutableStateOf(false) }
    var validation by remember { mutableStateOf<String?>(null) }
    val picker = rememberLauncherForActivityResult(ActivityResultContracts.PickVisualMedia()) { if (it != null) photo = it }

    LaunchedEffect(live.name) {
        if (name == originalName) {
            originalName = live.name
            name = live.name
        }
    }
    LaunchedEffect(live.extra) { if (edits.isEmpty()) originalExtra = live.extra }
    LaunchedEffect(photo) {
        val selected = photo ?: return@LaunchedEffect
        loading = true
        try {
            avatar = withContext(Dispatchers.IO) { avatarJPEG(context.contentResolver, selected) }
            validation = null
        } catch (cancelled: CancellationException) { throw cancelled }
        catch (failure: Exception) { validation = failure.message }
        finally { loading = false }
    }

    val hasChanges = name != originalName || avatar != null || edits.isNotEmpty()
    fun save() {
        validation = null
        val updatedName = name.trim().takeUnless { it == originalName }
        if (updatedName != null && (updatedName.isEmpty() || updatedName.codePointCount(0, updatedName.length) > 255)) {
            validation = "昵称需为 1 至 255 个字符。"
            return
        }
        val extra = mutableMapOf<String, JSONValue>()
        for ((key, input) in edits) {
            val previous = originalExtra[key] ?: continue
            val updated = try { extraValue(previous, input) }
            catch (_: IllegalArgumentException) {
                validation = if (previous is JsonPrimitive && previous !is JsonNull && !previous.isString)
                    "$key 需要填写有效数字。" else "$key 的 JSON 格式有误。"
                return
            }
            if (previous != updated) extra[key] = updated
        }
        if (updatedName == null && avatar == null && extra.isEmpty()) { back(); return }
        scope.launch {
            model.perform {
                user.update(updatedName, avatar, extra.takeIf { it.isNotEmpty() })
                true
            }?.let { back() }
        }
    }
    Column(Modifier.fillMaxSize().imePadding(), horizontalAlignment = Alignment.CenterHorizontally) {
        PageToolbar("个人信息", leading = {
            IconButton(back, enabled = !model.working) { Icon(Icons.AutoMirrored.Filled.ArrowBack, "返回") }
        }, trailing = {
            TextButton(::save, enabled = hasChanges && !model.working && !loading) { Text("保存") }
        })
        Column(Modifier.widthIn(max = 700.dp).fillMaxWidth().verticalScroll(rememberScrollState())
            .padding(horizontal = 18.dp, vertical = 12.dp), verticalArrangement = Arrangement.spacedBy(12.dp)) {
            Panel {
                Row(Modifier.fillMaxWidth().clickable(enabled = !model.working) {
                    picker.launch(PickVisualMediaRequest(ActivityResultContracts.PickVisualMedia.ImageOnly))
                }.padding(vertical = 4.dp), verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(14.dp)) {
                    Avatar(user, 56.dp, avatar)
                    Text("更换头像", Modifier.weight(1f))
                    if (loading) CircularProgressIndicator(Modifier.size(20.dp), strokeWidth = 2.dp)
                }
                HorizontalDivider(Modifier.padding(top = 5.dp))
                TextField(name, { name = it; validation = null }, Modifier.fillMaxWidth(), enabled = !model.working,
                    label = { Text("昵称") }, singleLine = true, colors = sheetTextColors())
            }
            if (originalExtra.isNotEmpty()) {
                SectionLabel("扩展信息")
                Panel {
                    originalExtra.toSortedMap().forEach { (key, value) ->
                        val baseline = if (value is JsonPrimitive && value.isString) value.content else value.toString()
                        val input = edits[key] ?: baseline
                        fun change(updated: String) {
                            edits = if (updated == baseline) edits - key else edits + (key to updated)
                            validation = null
                        }
                        if (value is JsonPrimitive && !value.isString && value.booleanOrNull != null) {
                            Row(verticalAlignment = Alignment.CenterVertically) {
                                Text(key, Modifier.weight(1f))
                                Switch(input == "true", { change(it.toString()) }, enabled = !model.working)
                            }
                        } else {
                            val primitive = value is JsonPrimitive && value !is JsonNull
                            TextField(input, ::change, Modifier.fillMaxWidth(), enabled = !model.working,
                                label = { Text(key) }, singleLine = primitive, maxLines = if (primitive) 1 else 6,
                                placeholder = { Text(if (!primitive) "JSON 值" else if ((value as JsonPrimitive).isString) "输入内容" else "输入数字") },
                                textStyle = MaterialTheme.typography.bodyMedium.copy(fontFamily = if (primitive) FontFamily.Default else FontFamily.Monospace),
                                colors = sheetTextColors())
                        }
                        HorizontalDivider()
                    }
                }
            }
            ErrorText(validation ?: model.error)
        }
    }
}

private fun extraValue(previous: JSONValue, text: String): JSONValue = when {
    previous is JsonPrimitive && previous.isString -> JsonPrimitive(text)
    previous is JsonPrimitive && previous.booleanOrNull != null -> JsonPrimitive(text == "true")
    previous is JsonPrimitive && previous !is JsonNull ->
        text.trim().toLongOrNull()?.let(::JsonPrimitive) ?: JsonPrimitive(requireNotNull(text.trim().toDoubleOrNull()?.takeIf { it.isFinite() }))
    else -> Json.decodeFromString<JsonElement>(text)
}

@Composable
private fun Avatar(user: User, size: Dp, chosen: ByteArray? = null) {
    val record by user.profile.collectAsState()
    var downloaded by remember(user) { mutableStateOf<Bitmap?>(null) }
    val current = remember(chosen) { chosen?.let { BitmapFactory.decodeByteArray(it, 0, it.size) } }
    val colors = MaterialTheme.colorScheme
    LaunchedEffect(user, record.avatar) {
        downloaded = null
        if (!record.avatar.isNullOrEmpty()) {
            try {
                val bytes = user.downloadAvatar()
                downloaded = withContext(Dispatchers.Default) { BitmapFactory.decodeByteArray(bytes, 0, bytes.size) }
            } catch (cancelled: CancellationException) { throw cancelled }
            catch (_: Exception) {}
        }
    }
    Box(Modifier.size(size).clip(CircleShape).background(colors.primary.copy(alpha = 0.12f)), contentAlignment = Alignment.Center) {
        val image = current ?: downloaded
        if (image == null) Icon(Icons.Default.Person, "头像", Modifier.size(size * 0.55f), tint = colors.primary)
        else Image(image.asImageBitmap(), "头像", Modifier.fillMaxSize(), contentScale = ContentScale.Crop)
    }
}

private fun avatarJPEG(resolver: ContentResolver, photo: Uri): ByteArray {
    val bounds = BitmapFactory.Options().apply { inJustDecodeBounds = true }
    resolver.openInputStream(photo)?.use { BitmapFactory.decodeStream(it, null, bounds) }
    val largest = maxOf(bounds.outWidth, bounds.outHeight)
    require(largest > 0) { "无法读取照片。" }
    var sample = 1
    while (largest / sample > 1536) sample *= 2
    val source = resolver.openInputStream(photo)?.use {
        BitmapFactory.decodeStream(it, null, BitmapFactory.Options().apply { inSampleSize = sample })
    } ?: error("无法处理头像，请选择另一张照片。")
    val orientation = resolver.openInputStream(photo)?.use {
        runCatching { ExifInterface(it).getAttributeInt(ExifInterface.TAG_ORIENTATION, ExifInterface.ORIENTATION_NORMAL) }.getOrNull()
    }
    val transform = Matrix()
    when (orientation) {
        ExifInterface.ORIENTATION_FLIP_HORIZONTAL -> transform.setScale(-1f, 1f)
        ExifInterface.ORIENTATION_ROTATE_180 -> transform.setRotate(180f)
        ExifInterface.ORIENTATION_FLIP_VERTICAL -> transform.setScale(1f, -1f)
        ExifInterface.ORIENTATION_TRANSPOSE -> { transform.setRotate(90f); transform.postScale(-1f, 1f) }
        ExifInterface.ORIENTATION_ROTATE_90 -> transform.setRotate(90f)
        ExifInterface.ORIENTATION_TRANSVERSE -> { transform.setRotate(-90f); transform.postScale(-1f, 1f) }
        ExifInterface.ORIENTATION_ROTATE_270 -> transform.setRotate(-90f)
    }
    val scale = minOf(1f, 768f / maxOf(source.width, source.height))
    transform.postScale(scale, scale)
    val thumbnail = Bitmap.createBitmap(source, 0, 0, source.width, source.height, transform, true)
    return ByteArrayOutputStream().use {
        check(thumbnail.compress(Bitmap.CompressFormat.JPEG, 85, it) && it.size() <= 1_048_576) {
            "无法处理头像，请选择另一张照片。"
        }
        it.toByteArray()
    }
}
