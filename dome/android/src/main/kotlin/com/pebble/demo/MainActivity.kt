package com.pebble.demo

import android.content.Context
import android.content.Intent
import android.net.ConnectivityManager
import android.net.Network
import android.os.Bundle
import androidx.activity.ComponentActivity
import androidx.activity.compose.setContent
import androidx.activity.enableEdgeToEdge
import androidx.activity.viewModels
import androidx.compose.foundation.isSystemInDarkTheme
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.safeDrawingPadding
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
import androidx.compose.material3.darkColorScheme
import androidx.compose.material3.lightColorScheme
import androidx.compose.runtime.key
import androidx.compose.runtime.getValue
import androidx.compose.runtime.setValue
import androidx.compose.runtime.remember
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.DisposableEffect
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color

internal val Accent = Color(0xff456357)

class MainActivity : ComponentActivity() {
    private val model by viewModels<SessionModel>()
    private val network by lazy { getSystemService(Context.CONNECTIVITY_SERVICE) as ConnectivityManager }
    private val connectivity = object : ConnectivityManager.NetworkCallback() {
        override fun onAvailable(network: Network) { runOnUiThread { model.networkAvailable() } }
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        enableEdgeToEdge()
        NotificationRoutes.accept(intent)
        model.finishApple(intent.data)
        network.registerDefaultNetworkCallback(connectivity)
        setContent {
            val membership = remember { DayMembership(this) }
            var paywall by remember { mutableStateOf(false) }
            DisposableEffect(membership) { onDispose { membership.close() } }
            LaunchedEffect(membership) { membership.refresh() }
            val preferences = remember { DayNotifications.preferences(this) }
            var appearance by remember { mutableStateOf(preferences.getString("appearance", "system") ?: "system") }
            val dark = appearance == "dark" || (appearance == "system" && isSystemInDarkTheme())
            val colors = if (dark) darkColorScheme(primary = Color(0xffa2cbb8), background = Color(0xff101112), surface = Color(0xff222325))
                else lightColorScheme(primary = Accent, background = Color(0xfff2f2f7), surface = Color.White)
            CompositionLocalProvider(LocalDayMembership provides membership, LocalMembershipPrompt provides { paywall = true }) {
            MaterialTheme(colorScheme = colors) {
                Surface(Modifier.fillMaxSize(), color = colors.background) {
                    Box(Modifier.fillMaxSize().safeDrawingPadding(), contentAlignment = Alignment.Center) {
                        val user = model.user
                        LaunchedEffect(user == null, model.restoring) {
                            if (!model.restoring && user == null) DayNotifications.install(this@MainActivity, emptyList())
                        }
                        when {
                            model.restoring -> Loading("正在恢复登录")
                            user != null -> key(model.pebble, user) { SignedInScreen(model, user, appearance) { appearance = it; preferences.edit().putString("appearance", it).apply() } }
                            else -> key(model.endpoint) { AuthenticationScreen(model) { startActivity(Intent(Intent.ACTION_VIEW, it)) } }
                        }
                    }
                }
                if (paywall) MembershipDialog(membership) { paywall = false }
            }
            }
        }
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        setIntent(intent)
        NotificationRoutes.accept(intent)
        model.finishApple(intent.data)
    }

    override fun onResume() { super.onResume(); model.setForeground(true) }
    override fun onPause() { model.setForeground(false); super.onPause() }
    override fun onDestroy() { network.unregisterNetworkCallback(connectivity); super.onDestroy() }
}
