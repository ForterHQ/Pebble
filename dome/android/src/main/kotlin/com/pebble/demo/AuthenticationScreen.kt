package com.pebble.demo

import android.net.Uri
import androidx.activity.compose.BackHandler
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.filled.CheckCircle
import androidx.compose.material.icons.filled.Settings
import androidx.compose.material3.*
import androidx.compose.runtime.*
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.LocalFocusManager
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.input.PasswordVisualTransformation
import androidx.compose.ui.unit.dp
import com.pebble.sdk.VerificationChallenge
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import java.time.Instant

@Composable
internal fun AuthenticationScreen(model: SessionModel, browser: (Uri) -> Unit) {
    val scope = rememberCoroutineScope()
    val focus = LocalFocusManager.current
    val working = model.working
    var email by rememberSaveable { mutableStateOf("") }
    var password by remember { mutableStateOf("") }
    var purpose by rememberSaveable { mutableStateOf<String?>(null) }
    var configuring by rememberSaveable { mutableStateOf(false) }
    fun signIn() {
        if (!working && validEmail(email) && password.isNotEmpty()) {
            focus.clearFocus()
            scope.launch { model.perform { it.auth.login(email.trim(), password) } }
        }
    }
    fun open(flow: String?) {
        focus.clearFocus()
        password = ""
        model.error = null
        purpose = flow
    }

    BackHandler(purpose != null && !working) { open(null) }
    Box(Modifier.fillMaxSize().imePadding(), contentAlignment = Alignment.TopCenter) {
        Column(Modifier.widthIn(max = 420.dp).fillMaxWidth().verticalScroll(rememberScrollState())
            .padding(horizontal = 24.dp, vertical = 12.dp), verticalArrangement = Arrangement.spacedBy(18.dp)) {
            val flow = purpose
            if (flow == null) {
                if (BuildConfig.DEBUG) Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.End) {
                    IconButton({ configuring = true }, enabled = !working) { Icon(Icons.Default.Settings, "开发连接") }
                } else Spacer(Modifier.height(38.dp))
                Column(Modifier.padding(top = 10.dp, bottom = 18.dp), verticalArrangement = Arrangement.spacedBy(12.dp)) {
                    Icon(Icons.Default.CheckCircle, null, Modifier.size(42.dp), tint = Accent)
                    Spacer(Modifier.height(4.dp))
                    Text("把生活过得有序", style = MaterialTheme.typography.headlineLarge, fontWeight = FontWeight.Bold)
                    Secondary("记下想做的事，留出更多时间给生活。")
                }
                EmailField(email, { email = it }, !working)
                AuthField("密码", password, { password = it }, "输入密码", !working, secret = true,
                    keyboard = KeyboardOptions(keyboardType = KeyboardType.Password, imeAction = ImeAction.Go),
                    onSubmit = ::signIn)
                Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.SpaceBetween) {
                    TextButton({ open("login") }, enabled = !working) { Text("改用验证码") }
                    TextButton({ open("register") }, enabled = !working) { Text("注册") }
                }
                Button(::signIn, Modifier.fillMaxWidth().height(48.dp), enabled = validEmail(email) && password.isNotEmpty() && !working) {
                    Text("登录")
                }
                Button({ focus.clearFocus(); scope.launch { model.startApple(browser) } },
                    Modifier.fillMaxWidth().height(48.dp), enabled = !working,
                    shape = androidx.compose.foundation.shape.RoundedCornerShape(10.dp),
                    colors = ButtonDefaults.buttonColors(containerColor = Color.Black, contentColor = Color.White)) {
                    Text("通过 Apple 登录", fontWeight = FontWeight.SemiBold)
                }
            } else {
                PageToolbar(if (flow == "login") "验证码登录" else "注册",
                    leading = { TextButton({ open(null) }, enabled = !working) { Text("返回登录") } })
                key(flow) { VerificationScreen(model, flow, email) }
            }
            ErrorText(model.error)
            if (working) Loading("正在处理", Modifier.fillMaxWidth().padding(bottom = 8.dp))
        }
    }
    if (configuring) ConfigurationSheet(model) { configuring = false }
}

@Composable
private fun VerificationScreen(model: SessionModel, purpose: String, initialEmail: String) {
    val scope = rememberCoroutineScope()
    var email by rememberSaveable { mutableStateOf(initialEmail) }
    var code by rememberSaveable { mutableStateOf("") }
    var password by remember { mutableStateOf("") }
    var confirm by remember { mutableStateOf("") }
    var issue by remember { mutableStateOf<IssuedCode?>(null) }
    var now by remember { mutableLongStateOf(Instant.now().epochSecond) }
    val active = issue?.takeIf { it.email == email.trim() }
    val resend = ((active?.resendAt ?: 0) - now).coerceAtLeast(0)
    val valid = active != null && active.challenge.expiresAt > now
    val registering = purpose == "register"
    LaunchedEffect(active) {
        now = Instant.now().epochSecond
        while (active != null && now < maxOf(active.resendAt, active.challenge.expiresAt)) {
            delay(1_000)
            now = Instant.now().epochSecond
        }
    }
    EmailField(email, { email = it; code = "" }, !model.working)
    Column(verticalArrangement = Arrangement.spacedBy(6.dp)) {
        Secondary("验证码")
        Row(verticalAlignment = Alignment.CenterVertically) {
            OutlinedTextField(code, { code = it.filter { char -> char in '0'..'9' }.take(6) },
                Modifier.weight(1f), enabled = !model.working, singleLine = true,
                placeholder = { Text("输入 6 位验证码") }, keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Number))
            TextButton(enabled = !model.working && validEmail(email) && resend == 0L, onClick = {
                val address = email.trim()
                scope.launch {
                    model.perform { it.auth.requestCode(address, purpose = purpose) }?.let {
                        issue = IssuedCode(it, address, Instant.now().epochSecond + it.retryAfter)
                        code = ""
                    }
                }
            }) { Text(if (resend > 0) "$resend 秒后重发" else "发送验证码") }
        }
    }
    if (active != null) Secondary(if (valid) "验证码已发送，请查收邮件。" else "验证码已过期，请重新发送。")
    if (registering) {
        AuthField("设置密码", password, { password = it }, "输入新密码", !model.working, secret = true)
        AuthField("确认密码", confirm, { confirm = it }, "再次输入密码", !model.working, secret = true)
        if (confirm.isNotEmpty() && confirm != password) ErrorText("两次输入的密码不一致。")
    }
    Button(modifier = Modifier.fillMaxWidth().height(48.dp),
        enabled = !model.working && valid && code.length == 6 && (!registering || password.isNotEmpty() && password == confirm),
        onClick = {
            if (active != null) scope.launch {
                model.perform { it.auth.verifyCode(active.challenge, active.email, code, purpose = purpose, password = password) }
            }
        }) { Text(if (registering) "验证并注册" else "登录") }
}

private data class IssuedCode(val challenge: VerificationChallenge, val email: String, val resendAt: Long)

private fun validEmail(value: String) = value.trim().let { address ->
    val (local, domain) = address.split('@').takeIf { it.size == 2 } ?: return false
    local.isNotEmpty() && domain.isNotEmpty() && address.none(Char::isWhitespace)
}

@Composable
private fun EmailField(email: String, update: (String) -> Unit, enabled: Boolean) =
    AuthField("邮箱", email, update, "输入邮箱地址", enabled,
        keyboard = KeyboardOptions(keyboardType = KeyboardType.Email, imeAction = ImeAction.Next))

@Composable
private fun AuthField(
    label: String, value: String, update: (String) -> Unit, hint: String, enabled: Boolean,
    secret: Boolean = false, keyboard: KeyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Password),
    onSubmit: (() -> Unit)? = null,
) {
    Column(verticalArrangement = Arrangement.spacedBy(6.dp)) {
        Secondary(label)
        OutlinedTextField(value, update, Modifier.fillMaxWidth(),
            placeholder = { Text(hint) }, enabled = enabled, singleLine = true, keyboardOptions = keyboard,
            keyboardActions = KeyboardActions(onGo = { onSubmit?.invoke() }),
            visualTransformation = if (secret) PasswordVisualTransformation() else androidx.compose.ui.text.input.VisualTransformation.None)
    }
}

@Composable
internal fun ConfigurationSheet(model: SessionModel, dismiss: () -> Unit) {
    val scope = rememberCoroutineScope()
    var endpoint by rememberSaveable { mutableStateOf(model.endpoint) }
    var error by remember { mutableStateOf<String?>(null) }
    EditorSheet("开发配置", model.working, endpoint.isNotBlank(), dismiss, {
        scope.launch {
            try { model.changeEndpoint(endpoint); dismiss() }
            catch (cancelled: kotlinx.coroutines.CancellationException) { throw cancelled }
            catch (failure: Exception) { error = failure.message }
        }
    }) {
        SectionLabel("请求地址")
        OutlinedTextField(endpoint, { endpoint = it; error = null }, Modifier.fillMaxWidth(),
            enabled = !model.working, singleLine = true, placeholder = { Text("http://192.168.1.10:8090") },
            label = { Text("服务端请求地址") }, keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Uri))
        Secondary("真机请使用电脑的局域网 IP，模拟器可使用 10.0.2.2。切换地址会恢复该地址对应的登录状态。")
        ErrorText(error)
    }
}
