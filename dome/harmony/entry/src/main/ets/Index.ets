import { common } from '@kit.AbilityKit';
import { i18n } from '@kit.LocalizationKit';
import { DayNotifications } from './DayNotifications';
import {
  Countdown, DemoCommand, DemoSnapshotObservation, DemoStore, Pebble, PebbleUser, Delete, DeleteTag, Invite,
  ReplicaStatusObservation, RespondToInvite, SaveCountdown, SaveGroup, SaveTag, SaveTask, SetReminder, SetTaskStatus,
  Snapshot, Tag, Todo, Workspace, WorkspaceInvite
} from 'pebble-rust-database';

@Entry
@Component
struct Index {
  @State private endpoint: string = 'http://127.0.0.1:8090';
  @State private email: string = '';
  @State private password: string = '';
  @State private title: string = '';
  @State private targetDate: string = '';
  @State private inviteTarget: string = '';
  @State private groupId: string = '';
  @State private reminderRule: string = '';
  @State private tab: number = 0;
  @State private user: PebbleUser | undefined = undefined;
  @State private snapshot: Snapshot | undefined = undefined;
  @State private busy: boolean = false;
  @State private syncEnabled: boolean = false;
  @State private status: string = '';
  @State private notificationError: string = '';
  private client?: Pebble;
  private demo?: DemoStore;
  private observation?: DemoSnapshotObservation;
  private syncObservation?: ReplicaStatusObservation;
  private principal: string = '';
  private active: boolean = false;
  private foreground: boolean = true;
  private readonly notifications: DayNotifications = new DayNotifications();
  private reminderRevision: number = 0;

  aboutToAppear(): void {
    this.active = true;
  }

  onPageShow(): void {
    this.foreground = true;
    this.reportLifecycle();
    this.updateNotifications();
  }

  onPageHide(): void {
    this.foreground = false;
    this.reportLifecycle();
  }

  aboutToDisappear(): void {
    this.active = false;
    this.client?.close();
    this.client = undefined;
    this.detach();
  }

  private reportLifecycle(): void {
    this.client?.setForeground(this.foreground).catch((error: Error) => { this.status = error.message; });
  }

  private detach(): void {
    this.reminderRevision++;
    this.observation?.cancel();
    this.observation = undefined;
    this.syncObservation?.cancel();
    this.syncObservation = undefined;
    this.demo = undefined;
    this.snapshot = undefined;
    this.syncEnabled = false;
    this.principal = '';
    this.groupId = '';
  }

  private async connect(mode: string): Promise<void> {
    if (this.busy) {
      return;
    }
    this.busy = true;
    this.status = '';
    this.client?.close();
    this.detach();
    try {
      const context = this.getUIContext().getHostContext() as common.UIAbilityContext;
      const client = await Pebble.open(context, this.endpoint, 'development', true);
      if (!this.active) {
        client.close();
        return;
      }
      this.client = client;
      this.reportLifecycle();
      const restored = await client.auth.restoreSession();
      client.auth.observeSession((user: PebbleUser | undefined) => {
        if (this.active && client === this.client) {
          this.showAccount(client, user);
        }
      }, (error: Error) => {
        if (this.active && client === this.client) {
          this.status = error.message;
        }
      });
      if (restored !== undefined) {
        this.showAccount(client, restored);
      } else if (mode === 'guest') {
        await client.auth.loginAnonymously();
      } else if (mode === 'password') {
        await client.auth.login({ channel: 'email', target: this.email.trim(), password: this.password });
        this.password = '';
      } else {
        this.status = '此服务暂无已保存的会话';
      }
    } catch (error) {
      this.status = (error as Error).message;
    } finally {
      this.busy = false;
    }
  }

  private async showAccount(client: Pebble, user: PebbleUser | undefined): Promise<void> {
    this.user = user;
    if (user === undefined) {
      this.detach();
      this.clearNotifications();
      return;
    }
    const principal = user.collectionId + ':' + user.id + ':' + user.accountGeneration;
    if (principal === this.principal) {
      return;
    }
    this.detach();
    this.clearNotifications();
    this.principal = principal;
    try {
      const demo = await client.database.openDemo();
      const observer = await demo.observe();
      if (!this.active || client !== this.client || this.principal !== principal) {
        observer.cancel();
        return;
      }
      this.demo = demo;
      this.observation = observer;
      this.watchStatus(client, demo);
      while (this.active && this.demo === demo) {
        const next = await observer.next();
        if (next === null || this.demo !== demo) {
          break;
        }
        this.snapshot = next;
        this.updateNotifications();
        if (this.groupId.length > 0 && !next.groups.some((group: Workspace) => group.id === this.groupId)) {
          this.groupId = '';
        }
      }
    } catch (error) {
      if (client === this.client && this.principal === principal) {
        this.status = (error as Error).message;
      }
    }
  }

  private async updateNotifications(): Promise<void> {
    const demo = this.demo;
    if (demo === undefined) {
      return;
    }
    const revision = ++this.reminderRevision;
    try {
      const alerts = await demo.planReminders(Math.floor(Date.now() / 1000), i18n.getTimeZone().getID());
      if (revision !== this.reminderRevision) {
        return;
      }
      const context = this.getUIContext().getHostContext() as common.UIAbilityContext;
      await this.notifications.replace(alerts, context.abilityInfo.bundleName);
      if (revision === this.reminderRevision) {
        this.notificationError = '';
      }
    } catch (error) {
      if (revision === this.reminderRevision) {
        this.notificationError = (error as Error).message;
      }
    }
  }

  private clearNotifications(): void {
    this.notifications.replace([], '').catch((error: Error) => { this.notificationError = error.message; });
  }

  private async enableNotifications(): Promise<void> {
    try {
      const context = this.getUIContext().getHostContext() as common.UIAbilityContext;
      await this.notifications.requestPermission(context);
      await this.updateNotifications();
    } catch (error) {
      this.notificationError = (error as Error).message;
    }
  }

  private async watchStatus(client: Pebble, demo: DemoStore): Promise<void> {
    try {
      const observation = await client.sync.observeStatus();
      if (this.demo !== demo) {
        observation.cancel();
        return;
      }
      this.syncObservation = observation;
      while (this.demo === demo) {
        const next = await observation.next();
        if (next === null || this.demo !== demo) {
          break;
        }
        this.syncEnabled = next.syncEnabled;
        this.status = next.retrying ? '正在重连 · 本地编辑可继续' :
          (next.error ?? next.latestRejection ?? (next.connected ? '已连接 · 待同步 ' + next.queuedTransactions : ''));
      }
    } catch (error) {
      if (this.demo === demo) {
        this.status = (error as Error).message;
      }
    }
  }

  private async command(command: DemoCommand): Promise<boolean> {
    try {
      const demo = this.demo;
      if (demo === undefined) {
        return false;
      }
      await demo.execute(command);
      return this.demo === demo;
    } catch (error) {
      this.status = (error as Error).message;
      return false;
    }
  }

  private async setSync(enabled: boolean): Promise<void> {
    try {
      await this.client?.sync.setEnabled(enabled);
    } catch (error) {
      this.status = (error as Error).message;
    }
  }

  private async add(): Promise<void> {
    const title = this.title.trim();
    if (title.length === 0) {
      return;
    }
    let saved: boolean = false;
    if (this.tab === 0) {
      const input: SaveTask = {
        kind: 'saveTask', title: title, note: '', tagIds: [],
        schedule: { kind: 'none', startsAt: '', endsAt: '', timeZone: '', reminder: '' },
        groupId: this.groupId, defaultReminder: true
      };
      saved = await this.command(input);
    } else if (this.tab === 1) {
      const input: SaveCountdown = {
        kind: 'saveCountdown', title: title, note: '', targetDate: this.targetDate,
        category: '生活', color: 'blue', calendar: 'gregorian', repeat: 'none', reminder: '',
        groupId: this.groupId, defaultReminder: true
      };
      saved = await this.command(input);
    } else if (this.tab === 2) {
      const input: SaveGroup = { kind: 'saveGroup', name: title, detail: '' };
      saved = await this.command(input);
    } else {
      const input: SaveTag = { kind: 'saveTag', name: title, color: 'blue' };
      saved = await this.command(input);
    }
    if (saved && this.title.trim() === title) {
      this.title = '';
    }
  }

  private remove(collection: string, id: string): void {
    const input: Delete = { kind: 'delete', id: id, collection: collection };
    this.command(input);
  }

  private respond(id: string, accept: boolean): void {
    const input: RespondToInvite = { kind: 'respondToInvite', id: id, status: accept ? 'accepted' : 'declined' };
    this.command(input);
  }

  private async invite(group: Workspace): Promise<void> {
    const input: Invite = {
      kind: 'invite', groupId: group.id, groupName: group.name, userId: this.inviteTarget.trim()
    };
    if (input.userId.length > 0 && await this.command(input)) {
      this.inviteTarget = '';
    }
  }

  private reminder(recordKind: string, recordId: string): void {
    const current = this.snapshot?.reminders.find((item) => item.kind === recordKind && item.recordId === recordId);
    const input: SetReminder = {
      kind: 'setReminder', id: current?.id, recordKind: recordKind, recordId: recordId, rule: this.reminderRule
    };
    this.command(input);
  }

  private async logout(): Promise<void> {
    try {
      await this.client?.auth.logout();
    } catch (error) {
      this.status = (error as Error).message;
    } finally {
      this.user = undefined;
      this.detach();
      this.clearNotifications();
    }
  }

  @Builder
  private Tasks() {
    List({ space: 8 }) {
      ForEach(this.snapshot?.todos.filter((item: Todo) => item.groupId === this.groupId) ?? [], (item: Todo) => {
        ListItem() {
          Row({ space: 6 }) {
            Text(item.title).layoutWeight(1)
            Button(item.status === 'completed' ? '重开' : '完成').onClick(() => {
              const input: SetTaskStatus = {
                kind: 'setTaskStatus', id: item.id, status: item.status === 'completed' ? 'open' : 'completed'
              };
              this.command(input);
            })
            Button('删除').onClick(() => { this.remove('todos', item.id); })
          }.width('100%')
        }
      }, (item: Todo) => item.id + ':' + item.title + ':' + item.status)
    }.width('100%').layoutWeight(1)
  }

  @Builder
  private Countdowns() {
    Button('启用系统提醒').onClick(() => { this.enableNotifications(); })
    if (this.notificationError.length > 0) {
      Text(this.notificationError).fontColor(Color.Red)
    }
    TextInput({ placeholder: '日期 YYYY-MM-DD', text: this.targetDate })
      .onChange((value: string) => { this.targetDate = value; })
    Select([{ value: '不提醒' }, { value: '提前 1 天' }, { value: '提前 2 天' }, { value: '提前 7 天' }])
      .selected(0).onSelect((index: number) => { this.reminderRule = ['', '1', '2', '7'][index]; })
    List({ space: 8 }) {
      ForEach(this.snapshot?.countdowns.filter((item: Countdown) => item.groupId === this.groupId) ?? [], (item: Countdown) => {
        ListItem() {
          Row({ space: 6 }) {
            Column() {
              Text(item.title)
              Text(item.targetDate)
            }.layoutWeight(1)
            Button('保存提醒').onClick(() => { this.reminder('countdown', item.id); })
            Button('删除').onClick(() => { this.remove('countdowns', item.id); })
          }.width('100%')
        }
      }, (item: Countdown) => item.id + ':' + item.title + ':' + item.targetDate)
    }.width('100%').layoutWeight(1)
  }

  @Builder
  private Workspaces() {
    TextInput({ placeholder: '受邀人的用户 ID', text: this.inviteTarget })
      .onChange((value: string) => { this.inviteTarget = value; })
    List({ space: 8 }) {
      ListItem() {
        Button('个人清单').onClick(() => { this.groupId = ''; this.tab = 0; })
      }
      ForEach(this.snapshot?.groups ?? [], (group: Workspace) => {
        ListItem() {
          Row({ space: 6 }) {
            Text(group.name).layoutWeight(1).onClick(() => { this.groupId = group.id; this.tab = 0; })
            Button('邀请').enabled(group.ownerId === this.user?.id).onClick(() => { this.invite(group); })
          }.width('100%')
        }
      }, (group: Workspace) => group.id + ':' + group.name)
      ForEach(this.snapshot?.invites.filter((invite: WorkspaceInvite) =>
        invite.userId === this.user?.id && invite.status === 'pending' && invite.inviterId.length > 0) ?? [],
        (invite: WorkspaceInvite) => {
          ListItem() {
            Row({ space: 6 }) {
              Text(invite.groupName).layoutWeight(1)
              Button('接受').onClick(() => { this.respond(invite.id, true); })
              Button('拒绝').onClick(() => { this.respond(invite.id, false); })
            }.width('100%')
          }
        }, (invite: WorkspaceInvite) => invite.id)
    }.width('100%').layoutWeight(1)
  }

  @Builder
  private Tags() {
    List({ space: 8 }) {
      ForEach(this.snapshot?.tags ?? [], (tag: Tag) => {
        ListItem() {
          Row({ space: 6 }) {
            Text(tag.name).layoutWeight(1)
            Button('删除').onClick(() => {
              const input: DeleteTag = { kind: 'deleteTag', id: tag.id };
              this.command(input);
            })
          }.width('100%')
        }
      }, (tag: Tag) => tag.id + ':' + tag.name)
    }.width('100%').layoutWeight(1)
  }

  build() {
    Column({ space: 16 }) {
      Text('Pebble').fontSize(26).fontWeight(FontWeight.Medium)
      if (this.user === undefined) {
        TextInput({ placeholder: '服务地址', text: this.endpoint })
          .onChange((value: string) => { this.endpoint = value; })
        TextInput({ placeholder: '邮箱', text: this.email })
          .onChange((value: string) => { this.email = value; })
        TextInput({ placeholder: '密码', text: this.password }).type(InputType.Password)
          .onChange((value: string) => { this.password = value; })
        Row({ space: 8 }) {
          Button('登录').enabled(!this.busy).onClick(() => { this.connect('password'); })
          Button('恢复会话').enabled(!this.busy).onClick(() => { this.connect('restore'); })
          Button('游客').enabled(!this.busy).onClick(() => { this.connect('guest'); })
        }
      } else {
        Row({ space: 12 }) {
          Text(this.user?.name).layoutWeight(1)
          Text('同步')
          Toggle({ type: ToggleType.Switch, isOn: this.syncEnabled })
            .enabled(this.snapshot !== undefined).onChange((value: boolean) => { this.setSync(value); })
          Button('退出').onClick(() => { this.logout(); })
        }.width('100%')
        Row({ space: 6 }) {
          ForEach(['待办', '倒数日', '工作区', '标签'], (name: string, index: number) => {
            Button(name).layoutWeight(1).onClick(() => { this.tab = index; this.title = ''; })
          }, (name: string) => name)
        }.width('100%')
        Row({ space: 8 }) {
          TextInput({ placeholder: '输入名称', text: this.title }).layoutWeight(1)
            .onChange((value: string) => { this.title = value; }).onSubmit(() => { this.add(); })
          Button('添加').enabled(this.snapshot !== undefined && this.title.trim().length > 0)
            .onClick(() => { this.add(); })
        }
        if (this.tab === 0) {
          this.Tasks()
        } else if (this.tab === 1) {
          this.Countdowns()
        } else if (this.tab === 2) {
          this.Workspaces()
        } else {
          this.Tags()
        }
      }
      if (this.status.length > 0) {
        Text(this.status).fontSize(14)
      }
    }.padding(20).width('100%').height('100%')
  }
}
