import { util } from '@kit.ArkTS';
import native from 'libpebble_rust.so';

export type SqlValue = null | bigint | number | string | Uint8Array;

export class SqlStatement {
  readonly sql: string;
  readonly arguments: SqlValue[];

  constructor(sql: string, values: SqlValue[] = []) {
    this.sql = sql;
    this.arguments = values;
  }
}

export class SqlRowSet {
  readonly columns: string[];
  readonly rows: SqlValue[][];

  constructor(columns: string[], rows: SqlValue[][]) {
    this.columns = columns;
    this.rows = rows;
  }
}

export class SqlWriteResult {
  readonly changedRows: bigint;
  readonly results: SqlRowSet[];

  constructor(changedRows: bigint, results: SqlRowSet[]) {
    this.changedRows = changedRows;
    this.results = results;
  }
}

enum NativeOperation {
  Open,
  Query,
  ReadSnapshot,
  WriteTransaction,
  WatchSnapshot,
  Next,
}

export class LocalDatabase {
  private readonly handle: object;

  private constructor(handle: object) {
    this.handle = handle;
  }

  static async open(path: string, owner: string): Promise<LocalDatabase> {
    const input = new Writer();
    input.text(path);
    input.text(owner);
    const handle = await native.call(NativeOperation.Open, null, input.payload());
    return new LocalDatabase(handle as object);
  }

  close(): void {
    native.close(this.handle);
  }

  async query(statement: SqlStatement): Promise<SqlRowSet> {
    const data = await native.call(NativeOperation.Query, this.handle, Writer.statements([statement]));
    return new Reader(data as ArrayBuffer).snapshot()[0];
  }

  async readSnapshot(statements: SqlStatement[]): Promise<SqlRowSet[]> {
    const data = await native.call(NativeOperation.ReadSnapshot, this.handle, Writer.statements(statements));
    return new Reader(data as ArrayBuffer).snapshot();
  }

  async writeTransaction(statements: SqlStatement[]): Promise<SqlWriteResult> {
    const data = await native.call(NativeOperation.WriteTransaction, this.handle, Writer.statements(statements));
    const reader = new Reader(data as ArrayBuffer);
    return new SqlWriteResult(reader.uint64(), reader.snapshot());
  }

  async watchSnapshot(statements: SqlStatement[]): Promise<SqlObservation> {
    const handle = await native.call(NativeOperation.WatchSnapshot, this.handle, Writer.statements(statements));
    return new SqlObservation(handle as object);
  }

  async watch(statement: SqlStatement): Promise<SqlRowObservation> {
    return new SqlRowObservation(await this.watchSnapshot([statement]));
  }
}

export class SqlObservation {
  private readonly handle: object;

  constructor(handle: object) {
    this.handle = handle;
  }

  async next(): Promise<SqlRowSet[] | null> {
    const data = await native.call(NativeOperation.Next, this.handle, new Uint8Array(0));
    return data === null ? null : new Reader(data as ArrayBuffer).snapshot();
  }

  cancel(): void {
    native.close(this.handle);
  }
}

export class SqlRowObservation {
  private readonly source: SqlObservation;

  constructor(source: SqlObservation) {
    this.source = source;
  }

  async next(): Promise<SqlRowSet | null> {
    const snapshot = await this.source.next();
    return snapshot === null ? null : snapshot[0];
  }

  cancel(): void {
    this.source.cancel();
  }
}

export class Writer {
  private data: Uint8Array = new Uint8Array(128);
  private view: DataView = new DataView(this.data.buffer);
  private size: number = 0;
  private encoder: util.TextEncoder = new util.TextEncoder();

  static statements(statements: SqlStatement[]): Uint8Array {
    const writer = new Writer();
    writer.count(statements.length);
    for (const statement of statements) {
      writer.text(statement.sql);
      writer.count(statement.arguments.length);
      for (const value of statement.arguments) {
        writer.value(value);
      }
    }
    return writer.payload();
  }

  payload(): Uint8Array {
    return this.data.subarray(0, this.size);
  }

  private reserve(size: number): number {
    const offset = this.size;
    this.size += size;
    if (this.size > this.data.length) {
      const data = new Uint8Array(Math.max(this.data.length * 2, this.size));
      data.set(this.data);
      this.data = data;
      this.view = new DataView(data.buffer);
    }
    return offset;
  }

  private count(value: number): void {
    if (value > 0xFFFFFFFF) {
      throw new RangeError('Pebble request is too large');
    }
    this.reserve(4);
    this.view.setUint32(this.size - 4, value, true);
  }

  private bytes(value: Uint8Array): void {
    this.count(value.length);
    const offset = this.reserve(value.length);
    this.data.set(value, offset);
  }

  text(value: string): void {
    this.bytes(this.encoder.encodeInto(value));
  }

  private tag(value: number): void {
    const offset = this.reserve(1);
    this.data[offset] = value;
  }

  private value(value: SqlValue): void {
    if (value === null) {
      this.tag(0);
    } else if (typeof value === 'bigint') {
      if (BigInt.asIntN(64, value) !== value) {
        throw new RangeError('SQLite integer must fit in signed 64 bits');
      }
      this.tag(1);
      const offset = this.reserve(8);
      this.view.setBigInt64(offset, value, true);
    } else if (typeof value === 'number') {
      this.tag(2);
      const offset = this.reserve(8);
      this.view.setFloat64(offset, value, true);
    } else if (typeof value === 'string') {
      this.tag(3);
      this.text(value);
    } else {
      this.tag(4);
      this.bytes(value);
    }
  }
}

export class Reader {
  private readonly buffer: ArrayBuffer;
  private readonly view: DataView;
  private readonly decoder: util.TextDecoder = util.TextDecoder.create('utf-8');
  private offset: number = 0;

  constructor(buffer: ArrayBuffer) {
    this.buffer = buffer;
    this.view = new DataView(buffer);
  }

  uint64(): bigint {
    const value = this.view.getBigUint64(this.offset, true);
    this.offset += 8;
    return value;
  }

  private count(): number {
    const value = this.view.getUint32(this.offset, true);
    this.offset += 4;
    return value;
  }

  private bytes(): Uint8Array {
    const length = this.count();
    const value = new Uint8Array(this.buffer, this.offset, length);
    this.offset += length;
    return value;
  }

  private text(): string {
    return this.decoder.decodeToString(this.bytes());
  }

  private value(): SqlValue {
    const tag = this.view.getUint8(this.offset++);
    switch (tag) {
      case 0: return null;
      case 1: {
        const value = this.view.getBigInt64(this.offset, true);
        this.offset += 8;
        return value;
      }
      case 2: {
        const value = this.view.getFloat64(this.offset, true);
        this.offset += 8;
        return value;
      }
      case 3: return this.text();
      case 4: return this.bytes();
      default: throw new Error('Invalid Pebble SQLite value');
    }
  }

  snapshot(): SqlRowSet[] {
    const values: SqlRowSet[] = [];
    const statementCount = this.count();
    for (let statement = 0; statement < statementCount; statement++) {
      const columns: string[] = [];
      const columnCount = this.count();
      for (let column = 0; column < columnCount; column++) {
        columns.push(this.text());
      }

      const rows: SqlValue[][] = [];
      const rowCount = this.count();
      for (let row = 0; row < rowCount; row++) {
        const valuesInRow: SqlValue[] = [];
        for (let column = 0; column < columnCount; column++) {
          valuesInRow.push(this.value());
        }
        rows.push(valuesInRow);
      }
      values.push(new SqlRowSet(columns, rows));
    }
    return values;
  }
}
