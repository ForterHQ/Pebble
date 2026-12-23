import 'dart:convert';

import 'package:flutter/foundation.dart';
import 'package:flutter/services.dart';
import 'package:flutter_local_notifications/flutter_local_notifications.dart';
import 'package:pebble_flutter/pebble_flutter.dart';
import 'package:timezone/timezone.dart' as tz;

import 'day_planning.dart';

class DayRoute {
  const DayRoute(this.user, this.kind, this.record);
  final String user, kind, record;
}

class DayAlerts {
  static final instance = DayAlerts._();
  DayAlerts._();

  final _notifications = FlutterLocalNotificationsPlugin();
  final route = ValueNotifier<DayRoute?>(null);
  Future<bool>? _starting;
  Future<void> _serial = Future.value();
  String? _user;
  final _fingerprints = <int, (String, String, DateTime)>{};

  Future<bool> _start() => _starting ??= _initialize();
  Future<bool> _initialize() async {
    if (kIsWeb ||
        (defaultTargetPlatform != TargetPlatform.android &&
            defaultTargetPlatform != TargetPlatform.iOS)) {
      return false;
    }
    initDayPlanning();
    try {
      final zone = await const MethodChannel('withday_demo/device')
          .invokeMethod<String>('timeZone');
      if (zone == null) return false;
      tz.setLocalLocation(tz.getLocation(zone));
    } on MissingPluginException {
      // Widget tests and non-mobile hosts have no device channel.
      return false;
    } on tz.LocationNotFoundException {
      tz.setLocalLocation(tz.UTC);
    }
    try {
      await _notifications.initialize(
        const InitializationSettings(
          android: AndroidInitializationSettings('@mipmap/ic_launcher'),
          iOS: DarwinInitializationSettings(
            requestAlertPermission: false,
            requestBadgePermission: false,
            requestSoundPermission: false,
          ),
        ),
        onDidReceiveNotificationResponse: (response) => _open(response.payload),
      );
      final launch = await _notifications.getNotificationAppLaunchDetails();
      if (launch?.didNotificationLaunchApp == true) {
        _open(launch?.notificationResponse?.payload);
      }
      return true;
    } on MissingPluginException {
      return false;
    }
  }

  void initialize() {
    _start();
  }

  void _open(String? payload) {
    try {
      final data = jsonDecode(payload ?? '');
      if (data is List &&
          data.length == 3 &&
          data.every((item) => item is String)) {
        route.value = DayRoute(
          data[0] as String,
          data[1] as String,
          data[2] as String,
        );
      }
    } on FormatException {
      return;
    }
  }

  Future<bool> permission() async {
    if (!await _start()) return false;
    final android = _notifications
        .resolvePlatformSpecificImplementation<
          AndroidFlutterLocalNotificationsPlugin
        >();
    if (android != null) {
      return await android.areNotificationsEnabled() ?? false;
    }
    final ios = _notifications
        .resolvePlatformSpecificImplementation<
          IOSFlutterLocalNotificationsPlugin
        >();
    return (await ios?.checkPermissions())?.isEnabled ?? false;
  }

  Future<bool> request() async {
    if (!await _start()) return false;
    final android = _notifications
        .resolvePlatformSpecificImplementation<
          AndroidFlutterLocalNotificationsPlugin
        >();
    if (android != null) {
      return await android.requestNotificationsPermission() ?? false;
    }
    return await _notifications
            .resolvePlatformSpecificImplementation<
              IOSFlutterLocalNotificationsPlugin
            >()
            ?.requestPermissions(alert: true, sound: true, badge: true) ??
        false;
  }

  void setUser(String? user) {
    if (_user == user) return;
    _user = user;
    _enqueue(() async {
      if (await _start() && _user == null) {
        await _notifications.cancelAll();
        _fingerprints.clear();
      }
    });
  }

  void _enqueue(Future<void> Function() action) {
    _serial = _serial.then((_) => action()).catchError((
      Object error,
      StackTrace stack,
    ) {
      debugPrint('Notification scheduling error: $error');
    });
  }

  void reconcile(
    String user,
    List<DatabaseRow> tasks,
    List<DatabaseRow> countdowns,
    List<DatabaseRow> overrides,
    List<DatabaseRow> groups,
    bool enabled,
  ) {
    setUser(user);
    _enqueue(() async {
      if (_user != user || !await _start()) return;
      final alerts = enabled && await permission()
          ? planDayAlerts(
              tasks,
              countdowns,
              overrides,
              groups,
              tz.TZDateTime.now(tz.local),
            )
          : <DayAlert>[];
      final desired = <int, DayAlert>{};
      for (final alert in alerts) {
        var id = _key(
          '$user/${alert.kind}/${alert.id}/${alert.when.millisecondsSinceEpoch}',
        );
        while (desired.containsKey(id)) {
          id = (id + 1) & 0x7fffffff;
        }
        desired[id] = alert;
      }
      final current = await _notifications.pendingNotificationRequests();
      if (_user != user) return;
      final ids = current.map((item) => item.id).toSet();
      for (final old in current.where(
        (item) => !desired.containsKey(item.id),
      )) {
        await _notifications.cancel(old.id);
        _fingerprints.remove(old.id);
      }
      for (final entry in desired.entries) {
        if (_user != user) return;
        final alert = entry.value;
        final fingerprint = (alert.title, alert.note, alert.when);
        if (ids.contains(entry.key) &&
            _fingerprints[entry.key] == fingerprint) {
          continue;
        }
        await _notifications.zonedSchedule(
          entry.key,
          alert.title,
          alert.note,
          tz.TZDateTime.from(alert.when, tz.UTC),
          const NotificationDetails(
            android: AndroidNotificationDetails(
              'withday-reminders',
              '任务与倒数日',
              importance: Importance.defaultImportance,
            ),
            iOS: DarwinNotificationDetails(),
          ),
          androidScheduleMode: AndroidScheduleMode.inexactAllowWhileIdle,
          payload: jsonEncode([user, alert.kind, alert.id]),
        );
        _fingerprints[entry.key] = fingerprint;
      }
    });
  }

  static int _key(String value) {
    var hash = 0;
    for (final unit in value.codeUnits) {
      hash = ((hash * 31) + unit) & 0x7fffffff;
    }
    return hash;
  }
}

class DayAlert {
  const DayAlert(this.kind, this.id, this.title, this.note, this.when);
  final String kind, id, title, note;
  final DateTime when;
}

List<DayAlert> planDayAlerts(
  List<DatabaseRow> tasks,
  List<DatabaseRow> countdowns,
  List<DatabaseRow> overrides,
  List<DatabaseRow> groups,
  DateTime now,
) {
  initDayPlanning();
  final alerts = <DayAlert>[];
  final disabled = groups
      .where((row) => readText(row, 'dissolved_at').isNotEmpty)
      .map((row) => row['id'])
      .toSet();
  final rules = {
    for (final row in overrides)
      (row['kind'], row['record_id']): readText(row, 'rule'),
  };
  for (final task in tasks) {
    if (readText(task, 'archived_at').isNotEmpty ||
        disabled.contains(task['group_id']) ||
        const {'completed', 'closed'}.contains(task['status'])) {
      continue;
    }
    final kind = readText(task, 'schedule_kind', 'none');
    final rule = rules[('task', task['id'])] ?? readText(task, 'reminder');
    final parts = rule.split(':');
    if (kind == 'none' || parts.length != 2) continue;
    final minutes = int.tryParse(parts[1]);
    if (minutes == null || minutes < 0) continue;
    final from = readText(task, 'starts_at');
    DateTime? date;
    if (parts[0] == 'at' && minutes <= 7289654399) {
      date = DateTime.fromMillisecondsSinceEpoch(minutes * 1000, isUtc: true);
    } else if (kind == 'all_day' && parts[0] == 'morning' && minutes < 11520) {
      final wall = parseDay(from);
      if (wall != null) {
        try {
          final zone = tz.getLocation(readText(task, 'time_zone', 'UTC'));
          date = tz.TZDateTime(
            zone,
            wall.year,
            wall.month,
            wall.day - minutes ~/ 1440,
            minutes % 1440 ~/ 60,
            minutes % 60,
          );
        } on tz.LocationNotFoundException {
          continue;
        }
      }
    } else if (kind != 'all_day' && parts[0] == 'before' && minutes <= 10080) {
      date = DateTime.tryParse(from)?.subtract(Duration(minutes: minutes));
    }
    if (date != null && date.isAfter(now)) {
      alerts.add(
        DayAlert(
          'task',
          readText(task, 'id'),
          readText(task, 'title'),
          readText(task, 'note', '任务提醒'),
          date,
        ),
      );
    }
  }
  for (final event in countdowns) {
    if (readText(event, 'archived_at').isNotEmpty ||
        disabled.contains(event['group_id'])) {
      continue;
    }
    final day = parseDay(readText(event, 'target_date'));
    final rule =
        rules[('countdown', event['id'])] ?? readText(event, 'reminder');
    final days = int.tryParse(rule);
    if (day == null || !const {1, 2, 3, 7}.contains(days)) continue;
    final repeat = readText(event, 'repeat_rule', 'none');
    var ref = civil(now).add(Duration(days: days!));
    for (var i = 0; i < (repeat == 'none' ? 1 : 4); i++) {
      final next = nextOccurrence(
        day,
        ref,
        repeat,
        lunar: event['calendar_type'] == 'lunar',
      );
      if (next == null) break;
      final due = next.subtract(Duration(days: days));
      final instant = tz.TZDateTime(tz.local, due.year, due.month, due.day, 9);
      if (instant.isAfter(now)) {
        alerts.add(
          DayAlert(
            'countdown',
            readText(event, 'id'),
            readText(event, 'title'),
            readText(event, 'note', '还有 $days 天'),
            instant,
          ),
        );
      }
      ref = next.add(const Duration(days: 1));
    }
  }
  alerts.sort((a, b) => a.when.compareTo(b.when));
  return alerts.take(56).toList();
}
