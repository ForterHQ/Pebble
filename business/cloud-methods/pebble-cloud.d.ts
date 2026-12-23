/** Pebble 云方法运行时。用于编辑器类型检查，运行时由 Pebble 注入 ctx。 */
export type Scalar = string | number | boolean | null;
export type JSONValue = Scalar | readonly JSONValue[] | { readonly [key: string]: JSONValue };
export type Row = Record<string, JSONValue>;
export type Input = Readonly<Record<string, JSONValue> & { requestId?: string }>;
type Operation = "select" | "count" | "insert" | "update" | "updateMany" | "delete";
type Relation = { table: string; multiple: boolean };
export type Schema = Record<string, {
    read: object;
    write: object;
    operations?: Operation;
    relations?: Record<string, Relation>;
}>;
export type UntypedSchema = Record<string, { read: Row; write: Row }>;
type Key<T> = Extract<keyof T, string>;
type Fields<T extends object> = readonly [Key<T>, ...Key<T>[]];

export interface CloudUser {
    readonly id: string;
    readonly environment: "development" | "production";
}

export interface RegistrationEvent {
    readonly id: string;
    readonly type: "auth.user.registered";
    /** UTC，RFC 3339。 */
    readonly occurredAt: string;
}

export interface CloudContext<Tables extends Schema = UntypedSchema, Event = RegistrationEvent | null> {
    readonly user: CloudUser;
    /** 客户端调用时为 null。 */
    readonly event: Event;
    readonly db: CloudDatabase<Tables>;
    /** 输出结构化试跑日志。 */
    log(...values: JSONValue[]): void;
    /** 创建业务异常；使用 throw ctx.error(code, message) 中止并回滚。 */
    error(code: string, message: string): Error;
}

type TableOperations<Table> = Table extends { operations: infer Ops extends Operation } ? Ops : Operation;
type RootTable<Tables> = {
    [Name in Key<Tables>]: TableOperations<Tables[Name]> extends never ? never : Name;
}[Key<Tables>];

export interface CloudDatabase<Tables extends Schema> {
    /** 打开授予直接查询或写入权限的普通业务集合。 */
    from<Name extends RootTable<Tables>>(table: Name): Pick<
        CloudTable<Tables[Name]["read"], Tables[Name]["write"], Tables, Name>,
        TableOperations<Tables[Name]>
    >;
}

export interface CloudTable<Read extends object, Write extends object, Tables extends Schema, Name extends Key<Tables>> {
    /** 返回当前版本授权的所有可读字段。 */
    select(fields?: "*"): ReadQuery<Read, Key<Read>, Tables, Name>;
    /** 指定返回字段，执行后返回一页记录。 */
    select<Field extends Key<Read>>(fields: readonly [Field, ...Field[]]): ReadQuery<Read, Field, Tables, Name>;
    /** 对当前用户可见且匹配条件的记录计数。 */
    count(): CountQuery<Read>;
    /** 新增一条或多条记录。 */
    insert(rows: Write | readonly Write[]): Mutation<Read>;
    /** 为指定 ID 应用相同补丁。 */
    update(patch: Partial<Write>): ByID<Mutation<Read>>;
    /** 为每个 ID 应用各自的补丁。 */
    updateMany(changes: readonly { id: string; patch: Partial<Write> }[]): Mutation<Read>;
    /** 删除指定 ID。 */
    delete(): ByID<Executable<{ affected: number }>>;
}

export interface Executable<Result> {
    /** 执行当前查询链。 */
    execute(): Result;
}

type NonNullScalar = Exclude<Scalar, null>;
type FieldValue<Value> = Extract<Value, NonNullScalar> extends never ? string : Extract<Value, NonNullScalar>;
type TextKey<Read> = { [K in Key<Read>]: string extends Read[K] ? K : never }[Key<Read>];

type ArrayValue<Value> = Value extends readonly (infer Item)[] ? Extract<Item, string | number> : never;
type ArrayKey<Read> = { [K in Key<Read>]: ArrayValue<Read[K]> extends never ? never : K }[Key<Read>];

interface Comparisons<Read extends object, Result> {
    /** 多选枚举包含指定的编码。 */
    has<K extends ArrayKey<Read>>(field: K, value: ArrayValue<Read[K]>): Result;
    /** 多选枚举包含任一个编码。 */
    hasAny<K extends ArrayKey<Read>>(field: K, values: readonly ArrayValue<Read[K]>[]): Result;
    /** 多选枚举包含全部编码。 */
    hasAll<K extends ArrayKey<Read>>(field: K, values: readonly ArrayValue<Read[K]>[]): Result;
    eq<K extends Key<Read>>(field: K, value: FieldValue<Read[K]> | null): Result;
    neq<K extends Key<Read>>(field: K, value: FieldValue<Read[K]> | null): Result;
    in<K extends Key<Read>>(field: K, values: readonly FieldValue<Read[K]>[]): Result;
    notIn<K extends Key<Read>>(field: K, values: readonly FieldValue<Read[K]>[]): Result;
    is(field: Key<Read>, value: null): Result;
    gt<K extends Key<Read>>(field: K, value: FieldValue<Read[K]>): Result;
    gte<K extends Key<Read>>(field: K, value: FieldValue<Read[K]>): Result;
    lt<K extends Key<Read>>(field: K, value: FieldValue<Read[K]>): Result;
    lte<K extends Key<Read>>(field: K, value: FieldValue<Read[K]>): Result;
    /** 匹配非空子串，区分大小写。 */
    containsText(field: TextKey<Read>, value: string): Result;
}

declare const filterCondition: unique symbol;
export type Condition<Read extends object> = { readonly [filterCondition]: Read };

export interface FilterBuilder<Read extends object> extends Comparisons<Read, Condition<Read>> {
    and(first: Condition<Read>, ...rest: Condition<Read>[]): Condition<Read>;
    or(first: Condition<Read>, ...rest: Condition<Read>[]): Condition<Read>;
    not(condition: Condition<Read>): Condition<Read>;
}

interface QueryFilters<Read extends object, Result> extends Comparisons<Read, Result> {
    /** 组合多个条件。链上的多个筛选按 AND 合并。 */
    where(build: (filter: FilterBuilder<Read>) => Condition<Read>): Result;
}

export interface CountQuery<Read extends object>
    extends QueryFilters<Read, CountQuery<Read>>, Executable<{ count: number }> {}

type Relations<Tables extends Schema, Name extends Key<Tables>> =
    Tables[Name] extends { relations: infer Links extends Record<string, Relation> } ? Links : {};
type Target<Tables extends Schema, Name extends Key<Tables>, Link extends Key<Relations<Tables, Name>>> =
    Relations<Tables, Name>[Link] extends { table: infer Other extends Key<Tables> } ? Other : never;
type RelationPath<Tables extends Schema, Name extends Key<Tables>, Depth extends unknown[] = [1, 1, 1, 1, 1, 1]> =
    string extends Key<Tables> ? string
        : Depth extends [unknown, ...infer Rest] ? {
            [Link in Key<Relations<Tables, Name>>]:
                Link | `${Link}.${RelationPath<Tables, Target<Tables, Name, Link>, Rest>}`;
        }[Key<Relations<Tables, Name>>]
        : never;

type RelatedFields<Tables extends Schema, Name extends Key<Tables>, Path extends string> =
    string extends Key<Tables> ? string
        : Path extends `${infer Link}.${infer Rest}`
            ? RelatedFields<Tables, Target<Tables, Name, Extract<Link, Key<Relations<Tables, Name>>>>, Rest>
            : Key<Tables[Target<Tables, Name, Extract<Path, Key<Relations<Tables, Name>>>>]["read"]>;

type Expansion = { path: string; fields: readonly string[] | undefined; as: string | undefined };
type Head<Path> = Path extends `${infer First}.${string}` ? First : Path;
type Children<Plans, Link extends string> = Plans extends Expansion
    ? Plans["path"] extends `${Link}.${infer Rest}` ? { path: Rest; fields: Plans["fields"]; as: Plans["as"] } : never
    : never;
type OutputKey<Plan, Link extends string> = [Plan] extends [never] ? Link
    : Plan extends { as: infer Alias extends string } ? Alias : Link;
type SelectedFields<Plan, Row> = [Plan] extends [never] ? Key<Row>
    : Plan extends { fields: readonly (infer Field)[] } ? Extract<Field, Key<Row>> : Key<Row>;

type ExpandedRelation<Tables extends Schema, Name extends Key<Tables>, Link extends Key<Relations<Tables, Name>>,
    Plans extends Expansion, Other extends Key<Tables> = Target<Tables, Name, Link>> =
    Relations<Tables, Name>[Link] extends { multiple: true }
        ? RelatedRow<Tables, Other, Link, Plans>[]
        : RelatedRow<Tables, Other, Link, Plans> | null;
type RelatedRow<Tables extends Schema, Name extends Key<Tables>, Link extends string, Plans extends Expansion> =
    ExpandedRow<Tables[Name]["read"], SelectedFields<Extract<Plans, { path: Link }>, Tables[Name]["read"]>,
        Tables, Name, Children<Plans, Link>>;

type ExpandedRow<Read extends object, Field extends Key<Read>, Tables extends Schema, Name extends Key<Tables>,
    Plans extends Expansion, Links extends Key<Relations<Tables, Name>> = Extract<Head<Plans["path"]>, Key<Relations<Tables, Name>>>> =
    [Links] extends [never] ? Pick<Read, Field>
        : Omit<Pick<Read, Field>, { [Link in Links]: OutputKey<Extract<Plans, { path: Link }>, Link> }[Links]> & {
            [Link in Links as OutputKey<Extract<Plans, { path: Link }>, Link>]:
                ExpandedRelation<Tables, Name, Link, Plans>;
        };

export interface ReadQuery<Read extends object, Field extends Key<Read>, Tables extends Schema, Name extends Key<Tables>,
    Plans extends Expansion = never> extends
    QueryFilters<Read, ReadQuery<Read, Field, Tables, Name, Plans>>,
    Executable<{ rows: ExpandedRow<Read, Field, Tables, Name, Plans>[]; nextCursor?: string }>
{
    /** 展开点分隔的关联路径。省略 fields 时返回目标的所有可读字段。 */
    expand<
        const Path extends RelationPath<Tables, Name>,
        const Fields extends readonly [RelatedFields<Tables, Name, Path>, ...RelatedFields<Tables, Name, Path>[]] | undefined = undefined,
        const Alias extends string | undefined = undefined,
    >(path: Path, options?: { fields?: Fields; as?: Alias }):
        ReadQuery<Read, Field, Tables, Name, Plans | { path: Path; fields: Fields; as: Alias }>;

    /** 连续调用可设置主次排序。 */
    order(field: Key<Read> | "id", options?: { ascending?: boolean }): this;
    /** 每页 1 到 100 条，默认 50 条。 */
    limit(count: number): this;
    /** 传入同一查询返回的 nextCursor。 */
    cursor(nextCursor: string): this;
    /** 必须恰好匹配一条记录。与 limit 和 cursor 分开使用。 */
    single(): Executable<{ row: ExpandedRow<Read, Field, Tables, Name, Plans> }>;
    /** 零条返回 null，多条报错。与 limit 和 cursor 分开使用。 */
    maybeSingle(): Executable<{ row: ExpandedRow<Read, Field, Tables, Name, Plans> | null }>;
}

export interface ByID<Query> {
    eq(field: "id", id: string): Query;
    in(field: "id", ids: readonly string[]): Query;
}

export interface Mutation<Read extends object> extends Executable<{ affected: number }> {
    /** 需要查询授权及 View Rule，只适用于新增和修改。 */
    returning<Selection extends Fields<Read>>(
        fields: Selection,
    ): Executable<{ affected: number; rows: Pick<Read, Selection[number]>[] }>;
}
