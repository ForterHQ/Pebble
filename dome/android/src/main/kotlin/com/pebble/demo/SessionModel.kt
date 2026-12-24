package com.pebble.demo

import android.app.Application
import android.net.Uri
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.lifecycle.AndroidViewModel
import androidx.lifecycle.viewModelScope
import com.pebble.sdk.Pebble
import com.pebble.sdk.User
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Job
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.async
import kotlinx.coroutines.launch
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import java.net.URI

internal class SessionModel(application: Application) : AndroidViewModel(application) {
    private val preferences = application.getSharedPreferences("sync.demo", Application.MODE_PRIVATE)
    var endpoint by mutableStateOf(if (BuildConfig.DEBUG) preferences.getString("sync.endpoint", null)
        ?: "http://10.0.2.2:8090" else BuildConfig.SERVER_URL)
        private set
    var pebble by mutableStateOf<Pebble?>(null)
        private set
    var user by mutableStateOf<User?>(null)
        private set
    var restoring by mutableStateOf(true)
        private set
    var working by mutableStateOf(false)
        private set
    var error by mutableStateOf<String?>(null)
    private var accountObserver: Job? = null
    private var foreground = false
    private val transition = Mutex()
    private val restoration = viewModelScope.launch { try { restore() } finally { restoring = false } }

    fun client(): Pebble = pebble ?: createClient()
    private fun createClient(): Pebble {
        val client = Pebble(getApplication(), checkedEndpoint(endpoint))
        pebble = client
        accountObserver?.cancel()
        accountObserver = viewModelScope.launch {
            client.auth.users.collect { current ->
                if (pebble !== client) return@collect
                if (user != null && current == null) error = null
                user = current
            }
        }
        viewModelScope.launch { deliverLifecycle() }
        return client
    }

    private suspend fun restore() {
        try {
            val client = client()
            client.auth.restoreSession()
            user = client.auth.currentUser
        } catch (cancelled: CancellationException) { throw cancelled }
        catch (failure: Exception) { android.util.Log.w("Session", "Session restore: ${failure.javaClass.simpleName}") }
    }

    fun setForeground(value: Boolean) {
        foreground = value
        viewModelScope.launch { deliverLifecycle() }
    }

    private suspend fun deliverLifecycle() = transition.withLock {
        try { pebble?.setForeground(foreground) }
        catch (cancelled: CancellationException) { throw cancelled }
        catch (failure: Exception) { android.util.Log.w("Session", "Lifecycle update: ${failure.javaClass.simpleName}") }
    }

    suspend fun <T> perform(operation: suspend (Pebble) -> T): T? {
        if (working || restoring) return null
        error = null
        val current = user
        working = true
        return try { operation(client()) }
        catch (cancelled: CancellationException) { throw cancelled }
        catch (failure: Exception) { if (user === current) error = failure.message; null }
        finally { working = false }
    }

    suspend fun startApple(open: (Uri) -> Unit) = perform { client ->
        val challenge = client.auth.prepareOAuth("apple")
        val url = Uri.parse(challenge.authorizationURL)
        require(url.scheme == "https" && url.host == "appleid.apple.com" && url.encodedPath == "/auth/authorize")
        open(url)
    }

    fun finishApple(uri: Uri?) {
        if (uri?.scheme != "com.pebble.demo" || uri.host != "oauth" || uri.path != "/apple") return
        val state = uri.getQueryParameter("state") ?: return
        val cancelled = uri.getQueryParameter("error") == "cancelled"
        viewModelScope.launch {
            restoration.join()
            if (user == null) perform { it.auth.resumeAppleLogin(state, cancelled) }
        }
    }

    suspend fun changeEndpoint(value: String) {
        check(BuildConfig.DEBUG)
        val address = checkedEndpoint(value)
        // Updating the endpoint replaces the screen that submitted the change.
        viewModelScope.async {
            if (working || restoring || address == endpoint) return@async
            working = true
            try {
                val previous = pebble
                accountObserver?.cancel()
                error = null
                user = null
                pebble = null
                previous?.close()
                endpoint = address
                preferences.edit().putString("sync.endpoint", endpoint).apply()
                restore()
            } finally {
                working = false
            }
        }.await()
    }

    suspend fun logout() {
        if (working || user == null) return
        working = true
        error = null
        try {
            pebble?.auth?.logout()
            user = null
        } catch (cancelled: CancellationException) { throw cancelled }
        catch (failure: Exception) { android.util.Log.w("Session", "Session removal: ${failure.javaClass.simpleName}") }
        finally { working = false }
    }

    override fun onCleared() {
        val client = pebble ?: return
        viewModelScope.launch(NonCancellable) { transition.withLock { client.close() } }
    }

    private fun checkedEndpoint(input: String): String {
        if (input.isBlank() && !BuildConfig.DEBUG) error("此版本尚未配置生产服务地址。")
        val url = runCatching { URI(input.trim()) }.getOrNull()
        require(url != null && url.scheme?.lowercase() in setOf("http", "https") && !url.host.isNullOrBlank() &&
            url.rawUserInfo == null && url.rawQuery == null && url.rawFragment == null && (url.port == -1 || url.port in 1..65535)) {
            "请输入完整的 HTTP 或 HTTPS 服务地址，不含账号、查询参数或片段。"
        }
        return url.toString().removeSuffix("/")
    }
}
