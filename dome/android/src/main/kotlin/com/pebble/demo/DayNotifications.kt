package com.pebble.demo

import android.Manifest
import android.app.AlarmManager
import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.net.Uri
import android.os.Build
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.layout.*
import androidx.compose.material3.*
import androidx.compose.runtime.*
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.unit.dp
import org.json.JSONArray
import org.json.JSONObject

internal data class DayRoute(val account: String, val kind: String, val id: String)
internal object NotificationRoutes {
    var current by mutableStateOf<DayRoute?>(null)

    fun accept(intent: Intent) {
        if (intent.action != "com.pebble.demo.OPEN_REMINDER") return
        val account = intent.getStringExtra("account") ?: return
        val kind = intent.getStringExtra("kind") ?: return
        val id = intent.getStringExtra("record") ?: return
        current = DayRoute(account, kind, id)
    }
}

internal data class DayAlert(val account: String, val kind: String, val record: String, val title: String, val text: String, val at: Long) {
    val key get() = "$account/$kind/$record/$at"
    fun encode() = JSONObject().put("account", account).put("kind", kind).put("id", record)
        .put("title", title).put("text", text).put("at", at)
    companion object {
        fun decode(json: JSONObject) = DayAlert(json.getString("account"), json.getString("kind"), json.getString("id"),
            json.getString("title"), json.getString("text"), json.getLong("at"))
    }
}

internal object DayNotifications {
    const val CHANNEL = "withday-reminders"
    private const val STORAGE = "withday-reminders"
    const val ALARM = "com.pebble.demo.REMINDER_ALARM"

    fun permission(context: Context): Boolean = context.getSystemService(NotificationManager::class.java).areNotificationsEnabled()
    fun preferences(context: Context) = context.getSharedPreferences(STORAGE, Context.MODE_PRIVATE)

    private fun alarmIntent(context: Context, key: String) = Intent(context, DayAlarmReceiver::class.java)
        .setAction(ALARM).setData(Uri.Builder().scheme("withday-demo").authority("reminder").appendPath(key).build())

    private fun set(context: Context, alarm: DayAlert) {
        val pending = PendingIntent.getBroadcast(context, 0, alarmIntent(context, alarm.key), PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE)
        val manager = context.getSystemService(AlarmManager::class.java)
        manager.setAndAllowWhileIdle(AlarmManager.RTC_WAKEUP, alarm.at, pending)
    }

    private fun cancel(context: Context, key: String) {
        PendingIntent.getBroadcast(context, 0, alarmIntent(context, key), PendingIntent.FLAG_NO_CREATE or PendingIntent.FLAG_IMMUTABLE)?.let {
            context.getSystemService(AlarmManager::class.java).cancel(it)
            it.cancel()
        }
        context.getSystemService(NotificationManager::class.java).cancel(key, 0)
    }

    private fun stored(context: Context): Map<String, DayAlert> = runCatching {
        val data = JSONArray(preferences(context).getString("scheduled", "[]"))
        List(data.length()) { DayAlert.decode(data.getJSONObject(it)) }.associateBy(DayAlert::key)
    }.getOrDefault(emptyMap())

    fun install(context: Context, alerts: List<DayAlert>) {
        val old = stored(context)
        val target = alerts.associateBy(DayAlert::key)
        preferences(context).edit().putString("scheduled", JSONArray(alerts.map { it.encode() }).toString()).apply()
        old.keys.filterNot(target::containsKey).forEach { cancel(context, it) }
        target.values.filter { old[it.key] != it }.forEach { set(context, it) }
    }

    fun restore(context: Context) {
        if (permission(context)) stored(context).values.filter { it.at > System.currentTimeMillis() }.forEach { set(context, it) }
    }

    fun fire(context: Context, key: String) {
        if (!permission(context)) return
        val item = stored(context)[key] ?: return
        val manager = context.getSystemService(NotificationManager::class.java)
        manager.createNotificationChannel(NotificationChannel(CHANNEL, "任务与倒数日", NotificationManager.IMPORTANCE_DEFAULT))
        val open = Intent(context, MainActivity::class.java).setAction("com.pebble.demo.OPEN_REMINDER")
            .setData(Uri.Builder().scheme("withday-demo").authority("open").appendPath(key).build())
            .putExtra("account", item.account).putExtra("kind", item.kind).putExtra("record", item.record)
        val action = PendingIntent.getActivity(context, 0, open, PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE)
        manager.notify(key, 0, Notification.Builder(context, CHANNEL)
            .setContentTitle(item.title).setContentText(item.text).setSmallIcon(android.R.drawable.ic_dialog_info)
            .setAutoCancel(true).setVisibility(Notification.VISIBILITY_PRIVATE).setContentIntent(action).build())
    }
}

class DayAlarmReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        if (intent.action == Intent.ACTION_BOOT_COMPLETED || intent.action == Intent.ACTION_MY_PACKAGE_REPLACED) DayNotifications.restore(context)
        else if (intent.action == DayNotifications.ALARM) intent.data?.lastPathSegment?.let { DayNotifications.fire(context, it) }
    }
}

@Composable
internal fun DayNotificationSettings(enabled: Boolean, onEnabled: (Boolean) -> Unit) {
    val context = LocalContext.current
    var permission by remember { mutableStateOf(DayNotifications.permission(context)) }
    val requester = rememberLauncherForActivityResult(ActivityResultContracts.RequestPermission()) { permission = DayNotifications.permission(context) }
    Panel {
        Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.SpaceBetween) {
            Text("任务与倒数日通知", Modifier.padding(vertical = 10.dp))
            Switch(enabled, onCheckedChange = onEnabled)
        }
        if (!permission) TextButton({
            if (Build.VERSION.SDK_INT >= 33 &&
                context.checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) != PackageManager.PERMISSION_GRANTED) {
                requester.launch(Manifest.permission.POST_NOTIFICATIONS)
            } else context.startActivity(Intent(android.provider.Settings.ACTION_APP_NOTIFICATION_SETTINGS)
                .putExtra(android.provider.Settings.EXTRA_APP_PACKAGE, context.packageName))
        }) { Text("开启系统通知权限") }
        Secondary("提醒只在本机发送。系统省电策略可能延迟通知。")
    }
}
