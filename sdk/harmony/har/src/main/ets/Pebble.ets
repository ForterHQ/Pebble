import { common } from '@kit.AbilityKit';
import { util } from '@kit.ArkTS';
import { relationalStore } from '@kit.ArkData';
import { deviceInfo } from '@kit.BasicServicesKit';
import { AuthCapabilities, AuthDevice, BoundIdentity, DeviceSession, OAuthChallenge, VerificationChallenge }
  from './AuthModels';
import {
  CloudMethod, DemoStore, LoginInput, PebbleService,
  ReplicaStatusObservation, ServiceError, SyncFailure, SyncPublication, UserProfile, UserProfileObservation
} from './PebbleService';
import { SqlObservation, SqlRowSet, SqlStatement } from './LocalDatabase';

export interface PebbleUser {
  id: string;
  collectionId: string;
  name: string;
  accountGeneration: string;
}

interface AuthFields {
  target?: string;
  channel?: string;
  purpose?: string;
  locale?: string;
  region?: string;
  challenge_id?: string;
  code?: string;
  password?: string;
  name?: string;
  device_id?: string;
  session_id?: string;
  identity_id?: string;
  provider?: string;
  state?: string;
  binding?: boolean;
}

interface Device {
  device_id: string;
  device_platform: string;
  device_model: string;
  device_os_version: string;
  app_version: string;
  app_build: string;
}

const encoder = new util.TextEncoder();
const decoder = util.TextDecoder.create('utf-8');

class CredentialStore {
  private readonly store: relationalStore.RdbStore;

  private constructor(store: relationalStore.RdbStore) {
    this.store = store;
  }

  static async open(context: common.Context): Promise<CredentialStore> {
    const options: relationalStore.StoreConfig = {
      name: 'pebble-credentials.db',
      securityLevel: relationalStore.SecurityLevel.S3,
      encrypt: true,
    };
    const store = await relationalStore.getRdbStore(context, options);
    await store.executeSql('CREATE TABLE IF NOT EXISTS credentials (id TEXT PRIMARY KEY, data BLOB NOT NULL)');
    return new CredentialStore(store);
  }

  async load(id: string): Promise<Uint8Array | null> {
    const rows = await this.store.querySql('SELECT data FROM credentials WHERE id=?', [id]);
    try {
      return rows.goToFirstRow() ? rows.getBlob(0) : null;
    } finally {
      rows.close();
    }
  }

  async save(id: string, data: Uint8Array | null): Promise<void> {
    if (data === null) {
      await this.store.executeSql('DELETE FROM credentials WHERE id=?', [id]);
    } else {
      await this.store.executeSql('INSERT OR REPLACE INTO credentials VALUES (?,?)', [id, data]);
    }
  }
}

export class Pebble {
  private readonly service: PebbleService;
  readonly auth: AuthClient;
  readonly sync: SyncClient;
  readonly database: DatabaseClient;
  readonly users: UsersClient;
  readonly functions: FunctionsClient;
  private closed: boolean = false;
  private current?: PebbleUser;
  private changes?: Promise<void>;
  private persistence: Promise<void> = Promise.resolve();

  private readonly store: CredentialStore;
  private readonly identity: string;

  private constructor(service: PebbleService, store: CredentialStore, identity: string) {
    this.service = service;
    this.auth = new AuthClient(this, service);
    this.sync = new SyncClient(service);
    this.database = new DatabaseClient(service);
    this.users = new UsersClient(service);
    this.functions = new FunctionsClient(service);
    this.store = store;
    this.identity = identity;
  }

  static async open(context: common.UIAbilityContext, endpoint: string,
    environment: string, allowInsecureHttp: boolean, streams: Uint8Array = new Uint8Array(0)): Promise<Pebble> {
    const store = await CredentialStore.open(context);
    let installation = await store.load('installation');
    if (installation === null) {
      installation = encoder.encodeInto(util.generateRandomUUID());
      await store.save('installation', installation);
    }
    const identity = endpoint.trim().replace(/\/+$/, '') + '|' + environment;
    const device: Device = {
      device_id: decoder.decodeToString(installation),
      device_platform: 'harmony',
      device_model: deviceInfo.productModel,
      device_os_version: deviceInfo.osFullName,
      app_version: '1.0',
      app_build: '1',
    };
    const service = await PebbleService.open(endpoint, environment, 'Pebble-Harmony/1', 'zh-CN',
      allowInsecureHttp, encoder.encodeInto(JSON.stringify(device)), context.databaseDir, streams);
    return new Pebble(service, store, identity);
  }

  async restoreSession(): Promise<PebbleUser | undefined> {
    const bytes = await this.store.load(this.identity);
    if (bytes !== null) {
      await this.service.restoreSession(bytes);
      this.current = await this.readCurrentUser();
    }
    return this.current;
  }

  observeSession(onChange: (user: PebbleUser | undefined) => void, onError: (error: Error) => void): void {
    if (this.changes === undefined) {
      this.changes = this.persistChanges(onChange).catch((error: Error) => { onError(error); });
    }
  }

  private async persistChanges(onChange: (user: PebbleUser | undefined) => void): Promise<void> {
    let version: bigint = 0n;
    while (!this.closed) {
      const change = await this.service.nextCredentials(version);
      if (change === null || this.closed) {
        break;
      }
      await this.persistCurrentSession();
      version = change.version;
      this.current = await this.readCurrentUser();
      onChange(this.current);
    }
  }

  async logout(): Promise<void> {
    try {
      await this.service.logout();
    } finally {
      await this.persistCurrentSession();
    }
  }

  async persistCurrentSession(): Promise<void> {
    const task = this.persistence.catch(() => {}).then(async () => {
      if (!this.closed) {
        const data = await this.service.exportSession();
        await this.store.save(this.identity, data);
      }
    });
    this.persistence = task;
    return task;
  }

  async setForeground(active: boolean): Promise<void> {
    await this.service.setForeground(active);
  }

  private async readCurrentUser(): Promise<PebbleUser | undefined> {
    const bytes = await this.service.currentUser();
    return bytes === null ? undefined : JSON.parse(decoder.decodeToString(bytes)) as PebbleUser;
  }

  close(): void {
    this.closed = true;
    this.service.close();
  }
}


export class AuthClient {
  private readonly client: Pebble;
  private readonly service: PebbleService;

  constructor(client: Pebble, service: PebbleService) {
    this.client = client;
    this.service = service;
  }

  async login(input: LoginInput): Promise<void> {
    await this.service.login(input);
    await this.client.persistCurrentSession();
  }

  async loginAnonymously(): Promise<void> {
    await this.service.loginAnonymously();
    await this.client.persistCurrentSession();
  }

  async restoreSession(): Promise<PebbleUser | undefined> {
    return this.client.restoreSession();
  }

  observeSession(onChange: (user: PebbleUser | undefined) => void, onError: (error: Error) => void): void {
    this.client.observeSession(onChange, onError);
  }

  async logout(): Promise<void> {
    await this.client.logout();
  }

  async refresh(): Promise<void> {
    await this.service.refreshSession();
    await this.client.persistCurrentSession();
  }

  async methods(): Promise<AuthCapabilities> {
    return this.decode<AuthCapabilities>('methods');
  }

  async requestCode(target: string, channel: string = 'email', purpose: string = 'login',
    locale?: string, region?: string): Promise<VerificationChallenge> {
    const input: AuthFields = { target: target, channel: channel, purpose: purpose, locale: locale, region: region };
    return this.decode<VerificationChallenge>('requestCode', input);
  }

  async verifyCode(challenge: VerificationChallenge, target: string, code: string, channel: string = 'email',
    purpose: string = 'login', password: string = '', name: string = ''): Promise<void> {
    const input = this.verification(challenge, channel, target, code);
    input.purpose = purpose;
    input.password = password;
    input.name = name;
    await this.updateSession('verifyCode', input);
  }

  async resetPassword(challenge: VerificationChallenge, channel: string, target: string, code: string,
    password: string): Promise<void> {
    const input = this.verification(challenge, channel, target, code);
    input.password = password;
    input.purpose = 'reset';
    await this.service.authRequest('resetPassword', input);
  }

  async reverify(password: string): Promise<void> {
    const input: AuthFields = { password: password };
    await this.service.authRequest('reverify', input);
  }

  async reverifyCode(challenge: VerificationChallenge, channel: string, target: string, code: string): Promise<void> {
    await this.service.authRequest('reverify', this.verification(challenge, channel, target, code));
  }

  async identities(): Promise<BoundIdentity[]> {
    return this.decode<BoundIdentity[]>('identities');
  }

  async devices(): Promise<AuthDevice[]> {
    return this.decode<AuthDevice[]>('devices');
  }

  async sessions(): Promise<DeviceSession[]> {
    return this.decode<DeviceSession[]>('sessions');
  }

  async revokeDevice(id: string): Promise<void> {
    const input: AuthFields = { device_id: id };
    await this.service.authRequest('revokeDevice', input);
  }

  async revokeSession(id: string): Promise<void> {
    const input: AuthFields = { session_id: id };
    await this.service.authRequest('revokeSession', input);
  }

  async bind(challenge: VerificationChallenge, channel: string, target: string, code: string,
    password: string = ''): Promise<void> {
    const input = this.verification(challenge, channel, target, code);
    input.password = password;
    input.purpose = 'bind';
    await this.updateSession('bind', input);
  }

  async unbind(id: string): Promise<void> {
    const input: AuthFields = { identity_id: id };
    await this.updateSession('unbind', input);
  }

  async changePassword(password: string): Promise<void> {
    const input: AuthFields = { password: password };
    await this.updateSession('changePassword', input);
  }

  async prepareOAuth(provider: string, binding: boolean = false): Promise<OAuthChallenge> {
    const input: AuthFields = { provider: provider, binding: binding };
    return this.decode<OAuthChallenge>('prepareOAuth', input);
  }

  async completeOAuth(challenge: OAuthChallenge, state: string, code: string, binding: boolean = false): Promise<void> {
    if (state !== challenge.state) {
      throw new ServiceError('INVALID_ARGUMENT', 'OAuth state does not match the challenge', 0, '');
    }
    const input: AuthFields = {
      challenge_id: challenge.challenge_id, state: state, code: code, binding: binding
    };
    await this.updateSession('completeOAuth', input);
  }

  private verification(challenge: VerificationChallenge, channel: string, target: string,
    code: string): AuthFields {
    return { challenge_id: challenge.challenge_id, channel: channel, target: target, code: code };
  }

  private async decode<T>(operation: string, fields: AuthFields = {}): Promise<T> {
    return JSON.parse(await this.service.authRequest(operation, fields)) as T;
  }

  private async updateSession(operation: string, fields: AuthFields): Promise<void> {
    await this.service.authRequest(operation, fields);
    await this.client.persistCurrentSession();
  }
}

export class SyncClient {
  private readonly service: PebbleService;

  constructor(service: PebbleService) {
    this.service = service;
  }

  async enabled(): Promise<boolean> {
    return (await this.service.activeReplica()).syncEnabled();
  }

  async setEnabled(enabled: boolean): Promise<void> {
    await this.service.setSyncEnabled(enabled);
  }

  async synchronize(): Promise<SyncPublication> {
    return this.service.synchronize();
  }

  async observeStatus(): Promise<ReplicaStatusObservation> {
    return (await this.service.activeReplica()).statusObservation();
  }

  async listUploadFailures(limit: number = 1000): Promise<SyncFailure[]> {
    return (await this.service.activeReplica()).uploadFailures(limit);
  }

  async setSubscriptions(config: StreamConfiguration): Promise<void> {
    await this.service.setSubscriptions(encoder.encodeInto(JSON.stringify(config)));
  }
}

export interface StreamSubscription {
  stream: string;
  parameters?: Record<string, Object>;
  override_priority?: number;
}

export interface StreamConfiguration {
  include_defaults?: boolean;
  subscriptions: StreamSubscription[];
}

export interface ReplicaColumn {
  name: string;
  type: 'text' | 'integer' | 'real' | 'json';
  logical_type?: string;
}

export interface ReplicaTable {
  name: string;
  columns: ReplicaColumn[];
}

export interface ReplicaSchema {
  tables: ReplicaTable[];
}

export interface Mutation {
  action: 'PUT' | 'PATCH' | 'DELETE';
  collection: string;
  row_id?: string;
  values?: Record<string, Object>;
}

export class DatabaseClient {
  private readonly service: PebbleService;

  constructor(service: PebbleService) {
    this.service = service;
  }

  async openDemo(): Promise<DemoStore> {
    return this.service.openDemo();
  }

  async configureSchema(schema: ReplicaSchema): Promise<void> {
    const replica = await this.service.activeReplica();
    await replica.configureSchema(encoder.encodeInto(JSON.stringify(schema)));
  }

  async query(statement: SqlStatement): Promise<SqlRowSet> {
    return (await this.readSnapshot([statement]))[0];
  }

  async readSnapshot(statements: SqlStatement[]): Promise<SqlRowSet[]> {
    return (await this.service.activeReplica()).querySnapshot(statements);
  }

  async watchSnapshot(statements: SqlStatement[]): Promise<SqlObservation> {
    return (await this.service.activeReplica()).watchSnapshot(statements);
  }

  async mutate(mutation: Mutation): Promise<string> {
    return (await this.service.activeReplica()).mutate(encoder.encodeInto(JSON.stringify(mutation)));
  }

  async writeTransaction(mutations: Mutation[]): Promise<bigint> {
    const number = await (await this.service.activeReplica()).write(encoder.encodeInto(JSON.stringify(mutations)));
    return BigInt(number);
  }

  async writeSqlTransaction(statements: SqlStatement[]): Promise<bigint> {
    return BigInt(await (await this.service.activeReplica()).writeTransaction(statements));
  }

}

export type UserFetchPolicy = 'localOnly' | 'remoteOnly' | 'remoteAndStore' | 'cacheFirst';

interface ProfileInput {
  ids: string[];
  policy: UserFetchPolicy;
}

interface AvatarInput {
  id: string;
  version: string;
  policy: UserFetchPolicy;
}

export class UsersClient {
  private readonly service: PebbleService;

  constructor(service: PebbleService) {
    this.service = service;
  }

  async me(): Promise<PebbleUser | undefined> {
    const bytes = await this.service.currentUser();
    return bytes === null ? undefined : JSON.parse(decoder.decodeToString(bytes)) as PebbleUser;
  }

  async get(id: string, policy: UserFetchPolicy = 'cacheFirst'): Promise<UserProfile | undefined> {
    return (await this.getMany([id], policy))[id];
  }

  async getMany(ids: string[], policy: UserFetchPolicy = 'cacheFirst'): Promise<Record<string, UserProfile>> {
    const input: ProfileInput = { ids: ids, policy: policy };
    const data = await (await this.service.activeReplica()).profiles(encoder.encodeInto(JSON.stringify(input)));
    return JSON.parse(decoder.decodeToString(data)) as Record<string, UserProfile>;
  }

  async watchMany(ids: string[]): Promise<UserProfileObservation> {
    return (await this.service.activeReplica()).watchProfiles(ids);
  }

  async avatar(profile: UserProfile, policy: UserFetchPolicy = 'cacheFirst'): Promise<Uint8Array | null> {
    if (profile.avatarVersion === undefined) {
      return null;
    }
    const input: AvatarInput = { id: profile.id, version: profile.avatarVersion, policy: policy };
    return (await this.service.activeReplica()).profileAvatar(encoder.encodeInto(JSON.stringify(input)));
  }
}

export class FunctionsClient {
  private readonly service: PebbleService;

  constructor(service: PebbleService) {
    this.service = service;
  }

  async list(): Promise<CloudMethod[]> {
    return this.service.listFunctions();
  }

  async invoke(name: string, input: Object | null): Promise<Object | null> {
    return this.service.invokeFunction(name, input);
  }
}
