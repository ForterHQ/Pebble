use crate::{Snapshot, Todo};
use chrono::{DateTime, Datelike, FixedOffset, NaiveDate, Offset, TimeZone};
use chrono_tz::{GapInfo, Tz};
use icu_calendar::{cal::ChineseTraditional, Date as CalendarDate};
use std::collections::{HashMap, HashSet};

const UNIX_EPOCH_DAY: i32 = 719_163;

#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord)]
struct Date {
    year: i32,
    month: u8,
    day: u8,
}

impl Date {
    fn parse(value: &str) -> Option<Self> {
        if value.len() != 10 {
            return None;
        }
        let (year, rest) = value.split_once('-')?;
        let (month, day) = rest.split_once('-')?;
        if year.len() != 4 || month.len() != 2 || day.len() != 2 {
            return None;
        }
        Self::new(year.parse().ok()?, month.parse().ok()?, day.parse().ok()?)
    }

    fn new(year: i32, month: u8, day: u8) -> Option<Self> {
        (year > 0 && year <= 9999 && day > 0 && day <= days_in_month(year, month)).then_some(Self {
            year,
            month,
            day,
        })
    }

    fn from_day(day: i32) -> Option<Self> {
        let date = NaiveDate::from_num_days_from_ce_opt(day.checked_add(UNIX_EPOCH_DAY)?)?;
        Self::new(date.year(), date.month() as u8, date.day() as u8)
    }

    fn day_number(self) -> i32 {
        self.naive_date().num_days_from_ce() - UNIX_EPOCH_DAY
    }

    fn naive_date(self) -> NaiveDate {
        NaiveDate::from_ymd_opt(self.year, self.month.into(), self.day.into())
            .expect("validated Gregorian date")
    }

    fn chinese(self) -> CalendarDate<ChineseTraditional> {
        CalendarDate::try_new_iso(self.year, self.month, self.day)
            .expect("validated Gregorian date")
            .to_calendar(ChineseTraditional::new())
    }

    fn iso(self) -> String {
        format!("{:04}-{:02}-{:02}", self.year, self.month, self.day)
    }
}

fn days_in_month(year: i32, month: u8) -> u8 {
    match month {
        1 | 3 | 5 | 7 | 8 | 10 | 12 => 31,
        4 | 6 | 9 | 11 => 30,
        2 if year % 4 == 0 && (year % 100 != 0 || year % 400 == 0) => 29,
        2 => 28,
        _ => 0,
    }
}

#[derive(Clone, Copy)]
enum ReminderZone {
    Named(Tz),
    Fixed(FixedOffset),
}

impl ReminderZone {
    fn parse(value: &str) -> Option<Self> {
        if let Ok(zone) = value.parse() {
            return Some(Self::Named(zone));
        }
        let offset = value
            .strip_prefix("GMT")
            .or_else(|| value.strip_prefix("UTC"))
            .unwrap_or(value);
        offset.parse().ok().map(Self::Fixed)
    }

    fn day(self, seconds: i64) -> Option<i32> {
        let time = DateTime::from_timestamp(seconds, 0)?.naive_utc();
        let offset = match self {
            Self::Named(zone) => zone.offset_from_utc_datetime(&time).fix(),
            Self::Fixed(offset) => offset,
        };
        let day = time.checked_add_offset(offset)?.date();
        Date::new(day.year(), day.month() as u8, day.day() as u8).map(Date::day_number)
    }

    fn local_time(self, day: i32, minute: u16) -> Option<i64> {
        let date = Date::from_day(day)?.naive_date();
        let time = date.and_hms_opt(u32::from(minute / 60), u32::from(minute % 60), 0)?;
        let offset = match self {
            Self::Fixed(offset) => offset,
            Self::Named(zone) => match zone.from_local_datetime(&time).earliest() {
                Some(at) => return Some(at.timestamp()),
                // Apply the offset before the gap to move the time forward by the size of the gap.
                None => GapInfo::new(&time, &zone)?.begin?.1.fix(),
            },
        };
        Some(offset.from_local_datetime(&time).single()?.timestamp())
    }
}

pub fn next_occurrence(start: &str, reference: &str, repeat: &str, lunar: bool) -> Option<String> {
    let start = Date::parse(start)?;
    let today = Date::parse(reference)?.day_number();
    Date::from_day(next_day(start, today, repeat, lunar)?).map(Date::iso)
}

fn next_day(start: Date, today: i32, repeat: &str, lunar: bool) -> Option<i32> {
    let first = start.day_number();
    if first >= today || repeat == "none" {
        return Some(first);
    }
    let date = Date::from_day(today)?;
    match repeat {
        "weekly" => Some(first + ((today - first + 6) / 7) * 7),
        "monthly" => (0..=1).find_map(|offset| {
            let index = i32::from(date.month) - 1 + offset;
            let year = date.year + index / 12;
            let month = (index % 12 + 1) as u8;
            let day = start.day.min(days_in_month(year, month));
            Date::new(year, month, day)
                .map(Date::day_number)
                .filter(|day| *day >= today)
        }),
        "yearly" if lunar => {
            let birth = start.chinese();
            let year = date.chinese().extended_year();
            (year..year + 100).find_map(|year| {
                let candidate = CalendarDate::try_new_from_codes(
                    None,
                    year,
                    birth.month().standard_code,
                    birth.day_of_month().0,
                    ChineseTraditional::new(),
                )
                .ok()?
                .to_iso();
                Date::new(
                    candidate.extended_year(),
                    candidate.month().month_number(),
                    candidate.day_of_month().0,
                )
                .map(Date::day_number)
                .filter(|day| *day >= today)
            })
        }
        "yearly" => (0..=8).find_map(|offset| {
            Date::new(date.year + offset, start.month, start.day)
                .map(Date::day_number)
                .filter(|day| *day >= today)
        }),
        _ => Some(first),
    }
}

#[derive(serde::Serialize)]
#[serde(rename_all = "camelCase")]
pub struct ReminderAlert {
    pub kind: String,
    pub record_id: String,
    pub title: String,
    pub note: String,
    pub epoch_seconds: i64,
}

pub fn plan_reminders(snapshot: &Snapshot, now: i64, zone: &str) -> Vec<ReminderAlert> {
    let zone = ReminderZone::parse(zone).unwrap_or(ReminderZone::Named(chrono_tz::UTC));
    let disabled: HashSet<_> = snapshot
        .groups
        .iter()
        .filter(|group| !group.dissolved_at.is_empty())
        .map(|group| group.id.as_str())
        .collect();
    let rules: HashMap<_, _> = snapshot
        .reminders
        .iter()
        .map(|rule| {
            (
                (rule.kind.as_str(), rule.record_id.as_str()),
                rule.rule.as_str(),
            )
        })
        .collect();
    let mut alerts = Vec::new();
    for task in &snapshot.todos {
        if !task.archived_at.is_empty()
            || matches!(task.status.as_str(), "completed" | "closed")
            || disabled.contains(task.group_id.as_str())
        {
            continue;
        }
        let rule = rules
            .get(&("task", task.id.as_str()))
            .copied()
            .unwrap_or(&task.reminder);
        if let Some(at) = task_time(task, rule, zone).filter(|at| *at > now) {
            alerts.push(alert(
                "task",
                &task.id,
                &task.title,
                &task.note,
                "任务提醒",
                at,
            ));
        }
    }
    if let Some(today) = zone.day(now) {
        for event in &snapshot.countdowns {
            if !event.archived_at.is_empty() || disabled.contains(event.group_id.as_str()) {
                continue;
            }
            let rule = rules
                .get(&("countdown", event.id.as_str()))
                .copied()
                .unwrap_or(&event.reminder);
            let days: i32 = match rule.parse() {
                Ok(days @ (1 | 2 | 3 | 7)) => days,
                _ => continue,
            };
            let Some(start) = Date::parse(&event.target_date) else {
                continue;
            };
            let mut reference = today + days;
            for _ in 0..if event.repeat_rule == "none" { 1 } else { 4 } {
                let Some(occurrence) = next_day(
                    start,
                    reference,
                    &event.repeat_rule,
                    event.calendar_type == "lunar",
                ) else {
                    break;
                };
                reference = occurrence + 1;
                if let Some(at) = zone
                    .local_time(occurrence - days, 540)
                    .filter(|at| *at > now)
                {
                    alerts.push(alert(
                        "countdown",
                        &event.id,
                        &event.title,
                        &event.note,
                        &format!("还有 {days} 天"),
                        at,
                    ));
                }
            }
        }
    }
    alerts.sort_by(|a, b| {
        (a.epoch_seconds, &a.kind, &a.record_id).cmp(&(b.epoch_seconds, &b.kind, &b.record_id))
    });
    alerts.truncate(56);
    alerts
}

fn task_time(task: &Todo, rule: &str, zone: ReminderZone) -> Option<i64> {
    if task.schedule_kind == "none" {
        return None;
    }
    let (kind, amount) = rule.split_once(':')?;
    let amount: i64 = amount.parse().ok()?;
    match kind {
        "at" if (0..=7_289_654_399).contains(&amount) => Some(amount),
        "morning" if task.schedule_kind == "all_day" && (0..11_520).contains(&amount) => {
            let day = Date::parse(&task.starts_at)?.day_number() - (amount / 1440) as i32;
            ReminderZone::parse(&task.time_zone)
                .unwrap_or(zone)
                .local_time(day, (amount % 1440) as u16)
        }
        "before"
            if matches!(task.schedule_kind.as_str(), "scheduled" | "range")
                && (0..=10_080).contains(&amount) =>
        {
            utc_epoch(&task.starts_at).map(|time| time - amount * 60)
        }
        _ => None,
    }
}

fn utc_epoch(value: &str) -> Option<i64> {
    DateTime::parse_from_rfc3339(value)
        .ok()
        .map(|time| time.timestamp())
}

fn alert(kind: &str, id: &str, title: &str, note: &str, fallback: &str, at: i64) -> ReminderAlert {
    ReminderAlert {
        kind: kind.into(),
        record_id: id.into(),
        title: title.into(),
        note: if note.trim().is_empty() {
            fallback
        } else {
            note
        }
        .into(),
        epoch_seconds: at,
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn schedules_fixed_offsets_and_daylight_saving_gaps() {
        let day = Date::parse("2026-03-08").unwrap().day_number();
        let fixed = ReminderZone::parse("UTC+05:30").unwrap();
        assert_eq!(
            fixed.local_time(day, 540),
            utc_epoch("2026-03-08T03:30:00Z")
        );
        let denver = ReminderZone::parse("America/Denver").unwrap();
        assert_eq!(
            denver.local_time(day, 150),
            utc_epoch("2026-03-08T09:30:00Z")
        );
    }

    #[test]
    fn uses_clamped_months_and_preserves_leap_day_birthdays() {
        assert_eq!(
            next_occurrence("2024-01-31", "2024-02-01", "monthly", false).as_deref(),
            Some("2024-02-29")
        );
        assert_eq!(
            next_occurrence("2024-02-29", "2025-02-01", "yearly", false).as_deref(),
            Some("2028-02-29")
        );
        assert_eq!(
            next_occurrence("2024-01-01", "2024-01-09", "weekly", false).as_deref(),
            Some("2024-01-15")
        );
        assert_eq!(
            next_occurrence("2024-02-10", "2024-02-11", "yearly", true).as_deref(),
            Some("2025-01-29")
        );
        assert_eq!(utc_epoch("1970-01-01T00:01:00Z"), Some(60));
    }
}
