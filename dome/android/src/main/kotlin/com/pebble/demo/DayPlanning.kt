package com.pebble.demo

import android.app.DatePickerDialog
import android.app.TimePickerDialog
import android.icu.util.ChineseCalendar
import android.icu.util.Calendar as LunarCalendar
import android.icu.util.TimeZone as LunarZone
import androidx.compose.foundation.layout.*
import androidx.compose.material3.*
import androidx.compose.runtime.*
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.unit.dp
import java.time.*
import java.time.temporal.ChronoUnit

internal val taskStates = linkedMapOf("open" to "待办", "in_progress" to "进行中", "completed" to "已完成", "closed" to "已关闭")
internal val scheduleKinds = linkedMapOf("none" to "无日期", "all_day" to "全天", "scheduled" to "指定时间", "range" to "时间段")
internal val repeats = linkedMapOf("none" to "不重复", "weekly" to "每周", "monthly" to "每月", "yearly" to "每年")
internal val calendars = linkedMapOf("gregorian" to "公历", "lunar" to "农历")
internal val countdownReminders = linkedMapOf("" to "不提醒", "1" to "提前 1 天", "2" to "提前 2 天", "3" to "提前 3 天", "7" to "提前 7 天")

internal fun reminders(kind: String) = if (kind == "all_day")
    linkedMapOf("" to "不提醒", "morning:540" to "当天 09:00", "morning:1980" to "提前 1 天 09:00",
        "morning:3420" to "提前 2 天 09:00", "morning:4860" to "提前 3 天 09:00", "morning:10620" to "提前 7 天 09:00") else
    linkedMapOf("" to "不提醒", "before:0" to "准时", "before:5" to "提前 5 分钟", "before:15" to "提前 15 分钟",
        "before:30" to "提前 30 分钟", "before:60" to "提前 1 小时", "before:1440" to "提前 1 天")

data class TaskSchedule(
    val kind: String = "none",
    val start: String = "",
    val end: String = "",
    val zone: String = ZoneId.systemDefault().id,
    val reminder: String = "",
) {
    val valid: Boolean get() = runCatching {
        val timezone = ZoneId.of(zone)
        when (kind) {
            "none" -> true
            "all_day" -> { LocalDate.parse(start); true }
            "scheduled" -> timezone.rules.getValidOffsets(LocalDateTime.parse(start)).isNotEmpty()
            "range" -> {
                val from = LocalDateTime.parse(start)
                val to = LocalDateTime.parse(end)
                timezone.rules.getValidOffsets(from).isNotEmpty() && timezone.rules.getValidOffsets(to).isNotEmpty() && to.atZone(timezone).isAfter(from.atZone(timezone))
            }
            else -> false
        }
    }.getOrDefault(false)

    fun fields(): Map<String, String> {
        val timezone = ZoneId.of(zone)
        fun instant(value: String) = LocalDateTime.parse(value).atZone(timezone).toInstant().toString()
        return mapOf("schedule_kind" to kind, "starts_at" to when (kind) {
            "none" -> ""
            "all_day" -> start
            else -> instant(start)
        }, "ends_at" to if (kind == "range") instant(end) else "", "time_zone" to zone, "reminder" to if (kind == "none") "" else reminder)
    }

    companion object {
        fun read(kind: String, start: String, end: String, zone: String, reminder: String): TaskSchedule {
            val tz = runCatching { ZoneId.of(zone) }.getOrElse { ZoneId.systemDefault() }
            fun local(value: String) = runCatching { Instant.parse(value).atZone(tz).toLocalDateTime().toString() }.getOrDefault("")
            return TaskSchedule(kind, if (kind == "all_day") start else local(start), local(end), tz.id, reminder)
        }
    }
}

internal fun nextOccurrence(start: LocalDate, today: LocalDate, repeat: String, lunar: Boolean): LocalDate? {
    if (start >= today || repeat == "none") return start
    return when (repeat) {
        "weekly" -> start.plusWeeks((ChronoUnit.DAYS.between(start, today) + 6) / 7)
        "monthly" -> (0L..1).firstNotNullOfOrNull { offset ->
            YearMonth.from(today).plusMonths(offset).let { it.atDay(minOf(start.dayOfMonth, it.lengthOfMonth())) }.takeIf { it >= today }
        }
        "yearly" -> if (lunar) {
            val calendar = ChineseCalendar(LunarZone.getTimeZone("Asia/Shanghai"))
            fun parts(day: LocalDate): Triple<Int, Int, Int> {
                calendar.timeInMillis = day.atTime(12, 0).toInstant(ZoneOffset.UTC).toEpochMilli()
                return Triple(calendar.get(LunarCalendar.MONTH), calendar.get(LunarCalendar.DAY_OF_MONTH), calendar.get(LunarCalendar.IS_LEAP_MONTH))
            }
            val wanted = parts(start)
            (0L..36525).asSequence().map(today::plusDays).firstOrNull { parts(it) == wanted }
        } else (0..8).firstNotNullOfOrNull { offset ->
            runCatching { LocalDate.of(today.year + offset, start.month, start.dayOfMonth) }.getOrNull()?.takeIf { it >= today }
        }
        else -> start
    }
}

@Composable
internal fun PlanningChoice(label: String, selected: String, choices: Map<String, String>, onChange: (String) -> Unit) {
    var menu by remember { mutableStateOf(false) }
    Box {
        OutlinedButton({ menu = true }) { Text("$label：${choices[selected] ?: selected}") }
        DropdownMenu(menu, { menu = false }) {
            choices.forEach { (value, title) -> DropdownMenuItem({ Text(title) }, { menu = false; onChange(value) }) }
        }
    }
}

@Composable
internal fun TaskScheduleEditor(schedule: TaskSchedule, owner: Boolean, onChange: (TaskSchedule) -> Unit) {
    Panel {
        PlanningChoice("日期", schedule.kind, scheduleKinds) { next ->
            val now = LocalDateTime.now().withSecond(0).withNano(0)
            onChange(schedule.copy(kind = next, start = if (next == "all_day") now.toLocalDate().toString() else now.toString(),
                end = now.plusHours(1).toString(), reminder = ""))
        }
        if (schedule.kind != "none") {
            val allDay = schedule.kind == "all_day"
            PlanningDateButton(if (allDay) "日期" else "开始", schedule.start, allDay) { onChange(schedule.copy(start = it)) }
            if (schedule.kind == "range") PlanningDateButton("结束", schedule.end, false) { onChange(schedule.copy(end = it)) }
            OutlinedTextField(schedule.zone, { onChange(schedule.copy(zone = it)) }, Modifier.fillMaxWidth(),
                label = { Text("时区 · 例如 Asia/Shanghai") }, singleLine = true)
            if (!schedule.valid) Text("请检查日期、结束时间和时区。", Modifier.padding(vertical = 5.dp), color = MaterialTheme.colorScheme.error)
            val zone = runCatching { ZoneId.of(schedule.zone) }.getOrNull()
            val custom = schedule.reminder.startsWith("at:")
            val options = reminders(schedule.kind) + (if (owner) emptyMap() else mapOf("" to "跟随任务默认", "off" to "本账号不提醒")) + ("at" to "自定义时间")
            PlanningChoice("提醒", if (custom) "at" else schedule.reminder, options) {
                onChange(schedule.copy(reminder = if (it == "at") "at:${Instant.now().plusSeconds(3600).epochSecond}" else it))
            }
            if (custom && zone != null) {
                val seconds = schedule.reminder.substringAfter(':').toLongOrNull()?.takeIf { it in 0..7289654399 } ?: Instant.now().epochSecond
                PlanningDateButton("提醒时间", LocalDateTime.ofInstant(Instant.ofEpochSecond(seconds), zone).toString(), false) { value ->
                    val local = LocalDateTime.parse(value)
                    if (zone.rules.getValidOffsets(local).isNotEmpty()) onChange(schedule.copy(reminder = "at:${local.atZone(zone).toEpochSecond()}"))
                }
            }
        }
    }
}

@Composable
private fun PlanningDateButton(label: String, value: String, allDay: Boolean, change: (String) -> Unit) {
    val context = LocalContext.current
    val shown = runCatching {
        if (allDay) LocalDate.parse(value).atTime(9, 0) else LocalDateTime.parse(value)
    }.getOrDefault(LocalDateTime.now().withSecond(0).withNano(0))
    OutlinedButton({
        DatePickerDialog(context, { _, y, m, d ->
            val day = LocalDate.of(y, m + 1, d)
            if (allDay) change(day.toString())
            else TimePickerDialog(context, { _, h, minute -> change(day.atTime(h, minute).toString()) }, shown.hour, shown.minute, true).show()
        }, shown.year, shown.monthValue - 1, shown.dayOfMonth).show()
    }) { Text("$label：${value.replace('T', ' ')}") }
}

internal fun lunarLabel(date: LocalDate): String {
    val lunar = ChineseCalendar(LunarZone.getTimeZone("Asia/Shanghai")).apply { timeInMillis = date.atTime(12, 0).toInstant(ZoneOffset.UTC).toEpochMilli() }
    val leap = if (lunar.get(LunarCalendar.IS_LEAP_MONTH) == 1) "闰" else ""
    return "农历 $leap${lunar.get(LunarCalendar.MONTH) + 1}月${lunar.get(LunarCalendar.DAY_OF_MONTH)}日"
}
