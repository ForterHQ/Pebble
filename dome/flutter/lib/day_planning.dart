import 'package:timezone/data/latest.dart' as tzdata;
import 'package:timezone/timezone.dart' as tz;

import 'lunar_months.dart';

const taskStates = {
  'open': '待办',
  'in_progress': '进行中',
  'completed': '已完成',
  'closed': '已关闭',
};
const scheduleKinds = {
  'none': '无日期',
  'all_day': '全天',
  'scheduled': '指定时间',
  'range': '时间段',
};
const repeats = {
  'none': '不重复',
  'weekly': '每周',
  'monthly': '每月',
  'yearly': '每年',
};
const calendars = {'gregorian': '公历', 'lunar': '农历'};
const countdownReminders = {
  '': '不提醒',
  '1': '提前 1 天',
  '2': '提前 2 天',
  '3': '提前 3 天',
  '7': '提前 7 天',
};
const presetColors = {
  'blue': '蓝色',
  'green': '绿色',
  'orange': '橙色',
  'pink': '粉色',
  'purple': '紫色',
  'red': '红色',
};

Map<String, String> reminders(String kind) => kind == 'all_day'
    ? const {
        '': '不提醒',
        'morning:540': '当天 09:00',
        'morning:1980': '提前 1 天 09:00',
        'morning:3420': '提前 2 天 09:00',
        'morning:4860': '提前 3 天 09:00',
        'morning:10620': '提前 7 天 09:00',
      }
    : const {
        '': '不提醒',
        'before:0': '准时',
        'before:5': '提前 5 分钟',
        'before:15': '提前 15 分钟',
        'before:30': '提前 30 分钟',
        'before:60': '提前 1 小时',
        'before:1440': '提前 1 天',
      };

bool _initialized = false;
void initDayPlanning() {
  if (!_initialized) {
    tzdata.initializeTimeZones();
    _initialized = true;
  }
}

const _day = Duration(days: 1);
DateTime civil(DateTime d) => DateTime.utc(d.year, d.month, d.day);
String dayString(DateTime d) => d.toIso8601String().substring(0, 10);
DateTime? parseDay(String value) {
  if (!RegExp(r'^\d{4}-\d{2}-\d{2}$').hasMatch(value)) return null;
  final date = DateTime.tryParse('${value}T00:00:00Z');
  return date != null && dayString(date) == value ? date : null;
}

final _epoch = DateTime.utc(1800);
final _months = lunarMonthData
    .trim()
    .split(' ')
    .map((s) => int.parse(s, radix: 36))
    .toList(growable: false);

int _lunarIndex(int day) {
  var lo = 0;
  var hi = _months.length;
  while (lo < hi) {
    final mid = (lo + hi) ~/ 2;
    if ((_months[mid] >> 5) <= day) {
      lo = mid + 1;
    } else {
      hi = mid;
    }
  }
  return lo - 1;
}

String lunarLabel(DateTime date) {
  final number = civil(date).difference(_epoch).inDays;
  final i = _lunarIndex(number);
  if (i < 0 || i >= _months.length - 1) return '农历';
  final month = _months[i];
  return '农历 ${month.isOdd ? '闰' : ''}${(month & 31) >> 1}月${number - (month >> 5) + 1}日';
}

DateTime? nextOccurrence(
  DateTime source,
  DateTime reference,
  String repeat, {
  bool lunar = false,
}) {
  final origin = civil(source);
  final today = civil(reference);
  if (!origin.isBefore(today) || repeat == 'none') return origin;
  if (repeat == 'weekly') {
    return origin.add(
      _day * (((today.difference(origin).inDays + 6) ~/ 7) * 7),
    );
  }
  if (repeat == 'monthly') {
    for (var offset = 0; offset <= 1; offset++) {
      final max = DateTime.utc(today.year, today.month + offset + 1, 0).day;
      final candidate = DateTime.utc(
        today.year,
        today.month + offset,
        origin.day.clamp(1, max),
      );
      if (!candidate.isBefore(today)) return candidate;
    }
  }
  if (repeat == 'yearly' && !lunar) {
    for (var offset = 0; offset <= 8; offset++) {
      final candidate = DateTime.utc(
        today.year + offset,
        origin.month,
        origin.day,
      );
      if (candidate.day == origin.day && !candidate.isBefore(today)) {
        return candidate;
      }
    }
  }
  if (repeat == 'yearly' && lunar) {
    final start = origin.difference(_epoch).inDays;
    final target = today.difference(_epoch).inDays;
    final startMonth = _lunarIndex(start);
    if (startMonth < 0 || startMonth >= _months.length - 1) return null;
    final month = _months[startMonth] & 31;
    final offset = start - (_months[startMonth] >> 5);
    final first = _lunarIndex(target);
    for (var i = first < 0 ? 0 : first; i < _months.length - 1; i++) {
      final entry = _months[i];
      final candidate = (entry >> 5) + offset;
      if (entry & 31 == month &&
          candidate >= target &&
          candidate < (_months[i + 1] >> 5)) {
        return _epoch.add(_day * candidate);
      }
    }
  }
  return null;
}

String readText(Map<String, Object?>? row, String key, [String fallback = '']) {
  final value = row?[key];
  return value is String && value.isNotEmpty ? value : fallback;
}

String _defaultZone() {
  initDayPlanning();
  return tz.local.name;
}

class TaskSchedule {
  TaskSchedule(Map<String, Object?>? row)
    : kind = readText(row, 'schedule_kind', 'none'),
      zone = readText(row, 'time_zone', _defaultZone()),
      reminder = readText(row, 'reminder') {
    initDayPlanning();
    final location = _location ?? tz.UTC;
    final startsAt = readText(row, 'starts_at');
    final endsAt = readText(row, 'ends_at');
    final parsedStart = DateTime.tryParse(startsAt);
    final parsedEnd = DateTime.tryParse(endsAt);
    final current = tz.TZDateTime.now(location);
    start = kind == 'all_day' && parsedStart != null
        ? parsedStart.toIso8601String().substring(0, 10)
        : _format(
            parsedStart == null
                ? current
                : tz.TZDateTime.from(parsedStart, location),
          );
    end = _format(
      parsedEnd == null
          ? current.add(const Duration(hours: 1))
          : tz.TZDateTime.from(parsedEnd, location),
    );
  }

  String kind, zone, reminder;
  late String start, end;

  static String _format(DateTime date) =>
      date.toIso8601String().substring(0, 16);

  tz.Location? get _location {
    try {
      return tz.getLocation(zone);
    } on tz.LocationNotFoundException {
      return null;
    }
  }

  String get reminderWallTime {
    final seconds = int.tryParse(reminder.split(':').last);
    final date = seconds == null || seconds < 0 || seconds > 7289654399
        ? DateTime.now()
        : DateTime.fromMillisecondsSinceEpoch(seconds * 1000, isUtc: true);
    return _format(tz.TZDateTime.from(date, _location ?? tz.UTC));
  }

  DateTime? instant(String value) {
    final location = _location;
    if (location == null ||
        !RegExp(r'^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}$').hasMatch(value)) {
      return null;
    }
    final wall = DateTime.tryParse('${value}Z');
    if (wall == null || _format(wall) != value) return null;
    final instant = tz.TZDateTime(
      location,
      wall.year,
      wall.month,
      wall.day,
      wall.hour,
      wall.minute,
    );
    return _format(instant) == value ? instant.toUtc() : null;
  }

  void changeKind(String next) {
    if (kind == 'all_day' && next != 'all_day') start = '${start}T09:00';
    if (next == 'all_day' && start.length >= 10) start = start.substring(0, 10);
    kind = next;
    reminder = '';
  }

  Map<String, Object?>? get values {
    final from = instant(start);
    final until = instant(end);
    if (kind != 'none' && _location == null) return null;
    if (kind == 'all_day' && parseDay(start) == null) return null;
    if ((kind == 'scheduled' || kind == 'range') && from == null) return null;
    if (kind == 'range' && (until == null || !until.isAfter(from!))) {
      return null;
    }
    return {
      'schedule_kind': kind,
      'starts_at': switch (kind) {
        'none' => '',
        'all_day' => start,
        _ => from!.toIso8601String(),
      },
      'ends_at': kind == 'range' ? until!.toIso8601String() : '',
      'time_zone': zone,
      'reminder': kind == 'none' ? '' : reminder,
    };
  }
}
