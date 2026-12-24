import { BusinessError } from '@kit.BasicServicesKit';
import { util } from '@kit.ArkTS';
import native from 'libpebble_rust.so';
import { DemoCommand, ReminderAlert, Snapshot } from './DemoModels';
import { Reader, SqlObservation, SqlRowSet, SqlStatement, Writer } from './LocalDatabase';

enum Command {
  Open = 6, Call = 7, UploadAvatar = 8, RestoreSession = 9, ExportSession = 10,
  RefreshSession = 11, Logout = 12, ClearSession = 13, ActiveReplica = 14, Write = 15,
  Synchronize = 16, Rows = 17, UploadFailures = 18, Mutate = 22, ConfigureSchema = 23,
  QuerySnapshot = 24, WatchSnapshot = 25, SetSyncEnabled = 26, SyncEnabled = 27,
  WatchStatus = 28, Profiles = 29, ProfileAvatar = 30, NextStatus = 32, NextCredentials = 33,
  Foreground = 34, Background = 35, WriteTransaction = 36, Demo = 37,
  DemoExecute = 38, DemoWatch = 39, DemoNext = 40, SetSubscriptions = 41, CurrentUser = 42,
  Login = 43, GuestLogin = 44, ListFunctions = 45, InvokeFunction = 46, PlanReminders = 47,
  WatchProfiles = 48, NextProfiles = 49,
}

export interface LoginInput {
  channel: string;
  target: string;
  password: string;
}

export interface CloudMethod {
  name: string;
  description: string | null;
  auth: string;
  module: string;
}

export interface UserProfile {
  id: string;
  name: string;
  version: string;
  avatarPath?: string;
  avatarVersion?: string;
}

interface ServiceFailure {
  code: string;
  message: string;
  status: number;
  fields_json: string;
}

export class ServiceError extends Error {
  readonly code: string;
  readonly status: number;
  readonly fieldsJson: string;

  constructor(code: string, message: string, status: number, fieldsJson: string) {
    super(message);
    this.code = code;
    this.status = status;
    this.fieldsJson = fieldsJson;
  }
}

const encoder = new util.TextEncoder();
const decoder = util.TextDecoder.create('utf-8');

export class PebbleService {
  private readonly handle: object;

  private constructor(handle: object) {
    this.handle = handle;
  }

  static async open(
    endpoint: string,
    environment: string,
    userAgent: string,
    acceptLanguage: string,
    allowInsecureHttp: boolean,
    deviceJson: Uint8Array,
    databaseDirectory: string,
    streams: Uint8Array,
  ): Promise<PebbleService> {
    const handle = await invoke(Command.Open, null, [
      encoder.encodeInto(endpoint),
      encoder.encodeInto(environment),
      encoder.encodeInto(userAgent),
      encoder.encodeInto(acceptLanguage),
      encoder.encodeInto(allowInsecureHttp ? '1' : '0'),
      deviceJson, encoder.encodeInto(databaseDirectory), streams,
    ]);
    return new PebbleService(handle as object);
  }

  close(): void {
    native.close(this.handle);
  }

  async setForeground(active: boolean): Promise<void> {
    await invoke(active ? Command.Foreground : Command.Background, this.handle, []);
  }

  async setSyncEnabled(enabled: boolean): Promise<void> {
    await invoke(Command.SetSyncEnabled, this.handle, [encoder.encodeInto(enabled ? '1' : '0')]);
  }

  async setSubscriptions(streams: Uint8Array): Promise<void> {
    await invoke(Command.SetSubscriptions, this.handle, [streams]);
  }

  async synchronize(): Promise<SyncPublication> {
    const result = await invoke(Command.Synchronize, this.handle, []);
    return JSON.parse(decode(result as ArrayBuffer)) as SyncPublication;
  }

  async currentUser(): Promise<Uint8Array | null> {
    const result = await invoke(Command.CurrentUser, this.handle, []);
    return result === null ? null : new Uint8Array(result as ArrayBuffer);
  }

  async openDemo(): Promise<DemoStore> {
    const handle = await invoke(Command.Demo, this.handle, []);
    return new DemoStore(handle as object);
  }

  async nextCredentials(after: bigint): Promise<CredentialChange | null> {
    const data = await invoke(Command.NextCredentials, this.handle, [encoder.encodeInto(after.toString())]);
    if (data === null) {
      return null;
    }
    const buffer = data as ArrayBuffer;
    const version = new DataView(buffer).getBigUint64(0, true);
    return new CredentialChange(version, buffer.byteLength === 8 ? null : new Uint8Array(buffer, 8));
  }

  async login(input: LoginInput): Promise<void> {
    await invoke(Command.Login, this.handle, [encoder.encodeInto(JSON.stringify(input))]);
  }

  async loginAnonymously(): Promise<void> {
    await invoke(Command.GuestLogin, this.handle, []);
  }

  async authRequest(operation: string, fields: Object): Promise<string> {
    const data = await invoke(Command.Call, this.handle,
      [encoder.encodeInto(operation), encoder.encodeInto(JSON.stringify(fields))]);
    return data === null ? '' : decode(data as ArrayBuffer);
  }

  async listFunctions(): Promise<CloudMethod[]> {
    const result = await invoke(Command.ListFunctions, this.handle, []);
    return JSON.parse(decode(result as ArrayBuffer)) as CloudMethod[];
  }

  async invokeFunction(name: string, input: Object | null): Promise<Object | null> {
    const result = await invoke(Command.InvokeFunction, this.handle,
      [encoder.encodeInto(name), encoder.encodeInto(JSON.stringify(input))]);
    return JSON.parse(decode(result as ArrayBuffer)) as Object | null;
  }

  async uploadAvatar(jpeg: Uint8Array): Promise<Uint8Array> {
    const result = await invoke(Command.UploadAvatar, this.handle, [jpeg]);
    return new Uint8Array(result as ArrayBuffer);
  }

  async restoreSession(credentials: Uint8Array): Promise<void> {
    await invoke(Command.RestoreSession, this.handle, [credentials]);
  }

  async exportSession(): Promise<Uint8Array | null> {
    const result = await invoke(Command.ExportSession, this.handle, []);
    return result === null ? null : new Uint8Array(result as ArrayBuffer);
  }

  async clearSession(): Promise<void> {
    await invoke(Command.ClearSession, this.handle, []);
  }

  async refreshSession(): Promise<void> {
    await invoke(Command.RefreshSession, this.handle, []);
  }

  async logout(): Promise<void> {
    await invoke(Command.Logout, this.handle, []);
  }

  async activeReplica(): Promise<PebbleReplica> {
    const handle = await invoke(Command.ActiveReplica, this.handle, []);
    return new PebbleReplica(handle as object);
  }
}

export class CredentialChange {
  readonly version: bigint;
  readonly credentials: Uint8Array | null;

  constructor(version: bigint, credentials: Uint8Array | null) {
    this.version = version;
    this.credentials = credentials;
  }
}

export interface ReplicaStatus {
  syncEnabled: boolean;
  running: boolean;
  connected: boolean;
  retrying: boolean;
  error: string | null;
  queuedTransactions: string;
  failedTransactions: string;
  latestRejection: string | null;
}

export class ReplicaStatusObservation {
  private readonly handle: object;

  constructor(handle: object) {
    this.handle = handle;
  }

  async next(): Promise<ReplicaStatus | null> {
    const result = await invoke(Command.NextStatus, this.handle, []);
    return result === null ? null : JSON.parse(decode(result as ArrayBuffer)) as ReplicaStatus;
  }

  cancel(): void {
    native.close(this.handle);
  }
}

export interface SyncRow {
  id: string;
  valuesJson: string;
}

export interface SyncPublication {
  revision: string;
  acceptedWrite: string | null;
}

export interface SyncFailure {
  transaction: string;
  code: string;
  message: string;
  requestJson: string;
}

export class PebbleReplica {
  private readonly handle: object;

  constructor(handle: object) {
    this.handle = handle;
  }

  async syncEnabled(): Promise<boolean> {
    const result = await invoke(Command.SyncEnabled, this.handle, []);
    return decode(result as ArrayBuffer) === 'true';
  }

  async statusObservation(): Promise<ReplicaStatusObservation> {
    const handle = await invoke(Command.WatchStatus, this.handle, []);
    return new ReplicaStatusObservation(handle as object);
  }

  async mutate(mutationJson: Uint8Array): Promise<string> {
    const result = await invoke(Command.Mutate, this.handle, [mutationJson]);
    return decode(result as ArrayBuffer);
  }

  async configureSchema(schemaJson: Uint8Array): Promise<void> {
    await invoke(Command.ConfigureSchema, this.handle, [schemaJson]);
  }

  async querySnapshot(statements: SqlStatement[]): Promise<SqlRowSet[]> {
    const data = await invoke(Command.QuerySnapshot, this.handle, [Writer.statements(statements)]);
    return new Reader(data as ArrayBuffer).snapshot();
  }

  async writeTransaction(statements: SqlStatement[]): Promise<string> {
    const data = await invoke(Command.WriteTransaction, this.handle, [Writer.statements(statements)]);
    return decode(data as ArrayBuffer);
  }

  async watchSnapshot(statements: SqlStatement[]): Promise<SqlObservation> {
    const handle = await invoke(Command.WatchSnapshot, this.handle, [Writer.statements(statements)]);
    return new SqlObservation(handle as object);
  }

  async profiles(input: Uint8Array): Promise<Uint8Array> {
    const data = await invoke(Command.Profiles, this.handle, [input]);
    return new Uint8Array(data as ArrayBuffer);
  }

  async profileAvatar(input: Uint8Array): Promise<Uint8Array | null> {
    const data = await invoke(Command.ProfileAvatar, this.handle, [input]);
    return data === null ? null : new Uint8Array(data as ArrayBuffer);
  }

  async watchProfiles(ids: string[]): Promise<UserProfileObservation> {
    const handle = await invoke(Command.WatchProfiles, this.handle, [encoder.encodeInto(JSON.stringify(ids))]);
    return new UserProfileObservation(handle as object);
  }

  async write(mutationsJson: Uint8Array): Promise<string> {
    const result = await invoke(Command.Write, this.handle, [mutationsJson]);
    return decode(result as ArrayBuffer);
  }

  async rows(collection: string, after: string | null, limit: number): Promise<SyncRow[]> {
    const result = await invoke(Command.Rows, this.handle, [
      encoder.encodeInto(collection),
      encoder.encodeInto(after ?? ''),
      limitBytes(limit),
    ]);
    return JSON.parse(decode(result as ArrayBuffer)) as SyncRow[];
  }

  async uploadFailures(limit: number): Promise<SyncFailure[]> {
    const result = await invoke(Command.UploadFailures, this.handle, [limitBytes(limit)]);
    return JSON.parse(decode(result as ArrayBuffer)) as SyncFailure[];
  }
}

export class UserProfileObservation {
  private readonly handle: object;

  constructor(handle: object) {
    this.handle = handle;
  }

  async next(): Promise<Record<string, UserProfile> | null> {
    const value = await invoke(Command.NextProfiles, this.handle, []);
    return value === null ? null : JSON.parse(decode(value as ArrayBuffer)) as Record<string, UserProfile>;
  }

  cancel(): void {
    native.close(this.handle);
  }
}

export class DemoStore {
  private readonly handle: object;

  constructor(handle: object) {
    this.handle = handle;
  }

  async execute(command: DemoCommand): Promise<string | null> {
    const value = await invoke(Command.DemoExecute, this.handle, [encoder.encodeInto(JSON.stringify(command))]);
    return value === null ? null : decode(value as ArrayBuffer);
  }

  async planReminders(now: number, zone: string): Promise<ReminderAlert[]> {
    const result = await invoke(Command.PlanReminders, this.handle,
      [encoder.encodeInto(now.toString()), encoder.encodeInto(zone)]);
    return JSON.parse(decode(result as ArrayBuffer)) as ReminderAlert[];
  }

  async observe(): Promise<DemoSnapshotObservation> {
    const handle = await invoke(Command.DemoWatch, this.handle, []);
    return new DemoSnapshotObservation(handle as object);
  }
}

export class DemoSnapshotObservation {
  private readonly handle: object;

  constructor(handle: object) {
    this.handle = handle;
  }

  async next(): Promise<Snapshot | null> {
    const value = await invoke(Command.DemoNext, this.handle, []);
    return value === null ? null : JSON.parse(decode(value as ArrayBuffer)) as Snapshot;
  }

  cancel(): void {
    native.close(this.handle);
  }
}

function decode(data: ArrayBuffer): string {
  return decoder.decodeToString(new Uint8Array(data));
}

function limitBytes(limit: number): Uint8Array {
  if (!Number.isInteger(limit) || limit < 0 || limit > 0xFFFFFFFF) {
    throw new ServiceError('INVALID_ARGUMENT', 'Expected an unsigned limit', 0, '[]');
  }
  const bytes = new Uint8Array(4);
  new DataView(bytes.buffer).setUint32(0, limit, true);
  return bytes;
}

async function invoke(command: Command, handle: object | null, fields: Uint8Array[]): Promise<object | ArrayBuffer | null> {
  let length = 0;
  for (const field of fields) {
    length += 4 + field.byteLength;
  }
  const payload = new Uint8Array(length);
  const view = new DataView(payload.buffer);
  let offset = 0;
  for (const field of fields) {
    view.setUint32(offset, field.byteLength, true);
    offset += 4;
    payload.set(field, offset);
    offset += field.byteLength;
  }
  try {
    return await native.call(command, handle, payload);
  } catch (failure) {
    const error = failure as BusinessError;
    if (String(error.code) !== 'PEBBLE_SERVICE') {
      throw new ServiceError(String(error.code), error.message, 0, '[]');
    }
    const details = JSON.parse(error.message) as ServiceFailure;
    throw new ServiceError(details.code, details.message, details.status, details.fields_json);
  }
}
