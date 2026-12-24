import { common } from '@kit.AbilityKit';
import { BusinessError } from '@kit.BasicServicesKit';
import { reminderAgentManager } from '@kit.BackgroundTasksKit';
import { notificationManager } from '@kit.NotificationKit';
import { ReminderAlert } from 'pebble-rust-database';

const MAX_REMINDERS = 30;

export class DayNotifications {
  private pending: Promise<void> = Promise.resolve();
  private requested: number = 0;
  private applied: string | undefined = undefined;

  async requestPermission(context: common.UIAbilityContext): Promise<void> {
    if (!await notificationManager.isNotificationEnabled()) {
      await notificationManager.requestEnableNotification(context);
    }
  }

  replace(alerts: ReminderAlert[], bundleName: string): Promise<void> {
    const revision = ++this.requested;
    const task = this.pending.catch(() => {}).then(async () => {
      if (revision !== this.requested) {
        return;
      }
      const authorized = alerts.length > 0 && await notificationManager.isNotificationEnabled();
      const upcoming = authorized ? alerts.filter((alert) => alert.epochSeconds * 1000 > Date.now())
        .slice(0, MAX_REMINDERS) : [];
      const key = JSON.stringify(upcoming);
      if (revision !== this.requested || key === this.applied) {
        return;
      }
      this.applied = undefined;
      try {
        await reminderAgentManager.cancelAllReminders();
      } catch (error) {
        // The reminder agent has no entry for a fresh installation.
        if ((error as BusinessError).code !== 1700004) {
          throw new Error((error as BusinessError).message);
        }
      }
      for (let index = 0; index < upcoming.length && revision === this.requested; index++) {
        const alert = upcoming[index];
        const remaining = Math.ceil((alert.epochSeconds * 1000 - Date.now()) / 1000);
        if (remaining <= 0) {
          continue;
        }
        const request: reminderAgentManager.ReminderRequestTimer = {
          reminderType: reminderAgentManager.ReminderType.REMINDER_TYPE_TIMER,
          triggerTimeInSeconds: remaining,
          notificationId: index + 1,
          title: alert.title,
          content: alert.note,
          ringDuration: 0,
          wantAgent: { pkgName: bundleName, abilityName: 'EntryAbility' },
        };
        await reminderAgentManager.publishReminder(request);
      }
      if (revision === this.requested) {
        this.applied = key;
      }
    });
    this.pending = task;
    return task;
  }
}
