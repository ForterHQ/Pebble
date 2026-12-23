import 'package:flutter_test/flutter_test.dart';
import 'package:pebble/day_notifications.dart';
import 'package:pebble/day_planning.dart';

void main() {
  test('calendar recurrence uses civil dates and clamps short months only', () {
    expect(parseDay('2026-02-29'), isNull);
    expect(
      nextOccurrence(
        DateTime.utc(2026, 1, 31),
        DateTime.utc(2026, 2, 1),
        'monthly',
      ),
      DateTime.utc(2026, 2, 28),
    );
    expect(
      nextOccurrence(
        DateTime.utc(2024, 2, 29),
        DateTime.utc(2026, 2, 1),
        'yearly',
      ),
      DateTime.utc(2028, 2, 29),
    );
    expect(
      nextOccurrence(
        DateTime.utc(2026, 3, 1),
        DateTime.utc(2026, 3, 3),
        'weekly',
      ),
      DateTime.utc(2026, 3, 8),
    );
  });

  test('lunar annual recurrence uses the same month, day and leap flag', () {
    final origin = DateTime.utc(2024, 2, 10);
    expect(lunarLabel(origin), '农历 1月1日');
    expect(
      nextOccurrence(origin, DateTime.utc(2025, 1, 1), 'yearly', lunar: true),
      DateTime.utc(2025, 1, 29),
    );
    expect(
      nextOccurrence(origin, DateTime.utc(2026, 1, 1), 'yearly', lunar: true),
      DateTime.utc(2026, 2, 17),
    );
  });

  test('timed tasks retain authored timezone and reject invalid ranges', () {
    final schedule = TaskSchedule(null)
      ..kind = 'range'
      ..zone = 'America/Los_Angeles'
      ..start = '2026-12-01T09:00'
      ..end = '2026-12-01T10:00';
    expect(schedule.values!['starts_at'], '2026-12-01T17:00:00.000Z');
    expect(schedule.values!['ends_at'], '2026-12-01T18:00:00.000Z');
    schedule.end = '2026-12-01T08:00';
    expect(schedule.values, isNull);
    schedule.kind = 'scheduled';
    schedule.start = '2026-03-08T02:30';
    expect(schedule.values, isNull);
  });

  test('a private off override suppresses a default task reminder', () {
    final now = DateTime.utc(2026, 12, 1);
    const task = {
      'id': 'task',
      'title': 'Task',
      'schedule_kind': 'scheduled',
      'starts_at': '2026-12-01T17:00:00Z',
      'reminder': 'before:15',
    };
    expect(
      planDayAlerts([task], [], [], [], now).single.when,
      DateTime.utc(2026, 12, 1, 16, 45),
    );
    expect(
      planDayAlerts(
        [task],
        [],
        [
          {'kind': 'task', 'record_id': 'task', 'rule': 'off'},
        ],
        [],
        now,
      ),
      isEmpty,
    );
    expect(
      planDayAlerts(
        [
          {...task, 'status': 'completed'},
        ],
        [],
        [],
        [],
        now,
      ),
      isEmpty,
    );
    expect(
      planDayAlerts(
        [
          {...task, 'group_id': 'g'},
        ],
        [],
        [],
        [
          {'id': 'g', 'dissolved_at': 'now'},
        ],
        now,
      ),
      isEmpty,
    );
  });
}
