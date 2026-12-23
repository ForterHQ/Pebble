import { syntaxTree } from "@codemirror/language";
import { columnType, identifier } from "./cloudMethodAPI.js";

const property = (label, detail) => ({ label, detail, type: "property" });
const method = (label, detail) => ({ label, detail, type: "method" });
const execute = method("execute", "执行并返回结果");
const returning = method("returning", "指定写入后返回的字段");
const idFilters = [method("eq", "指定一个 ID"), method("in", "指定一组 ID")];
const filters = [
    method("eq", "等于"),
    method("neq", "不等于"),
    method("in", "包含在列表中"),
    method("notIn", "排除列表中的值"),
    method("is", "判断是否为 null"),
    method("gt", "大于"),
    method("gte", "大于等于"),
    method("lt", "小于"),
    method("lte", "小于等于"),
    method("containsText", "匹配文本子串"),
    method("has", "多选枚举包含指定编码"),
    method("hasAny", "多选枚举包含任一个编码"),
    method("hasAll", "多选枚举包含全部编码"),
];
const filterGroups = [method("and", "全部条件成立"), method("or", "任一条件成立"), method("not", "排除条件")];
const where = method("where", "用 and、or、not 组合条件");

function member(node) {
    if (node?.name !== "MemberExpression") return null;
    const base = node.firstChild;
    const marker = base.nextSibling;
    return { base, marker, key: marker?.nextSibling };
}

function resolveLocal(name, node, text, resolve) {
    for (let scope = node.parent; scope; scope = scope.parent) {
        const params = scope.getChild("ParamList")?.getChildren("VariableDefinition");
        if (params?.some((param) => text(param) === name)) {
            const args = scope.parent;
            const call = args?.name === "ArgList" && member(args.parent?.firstChild);
            if (text(params[0]) !== name || !call?.key || text(call.key) !== "where") return null;
            const receiver = resolve(call.base);
            return receiver?.kind === "query" || receiver?.kind === "count"
                ? { ...receiver, kind: "filter" }
                : null;
        }
        if (scope.name === "Block" || scope.name === "Script") {
            for (const declaration of scope.getChildren("VariableDeclaration")) {
                const binding = declaration.getChildren("VariableDefinition").find((symbol) => text(symbol) === name);
                if (!binding) continue;
                const assignment = binding.nextSibling;
                const value = assignment?.name === "Equals" && assignment.nextSibling;
                return declaration.firstChild.name === "const" && value && value.to <= node.from
                    ? resolve(value)
                    : null;
            }
        }
    }
    return null;
}

function resolveType(node, context, input, tables, event) {
    const text = (node) => context.state.sliceDoc(node.from, node.to);
    const resolve = (node) => resolveType(node, context, input, tables, event);
    if (node?.name === "VariableName") {
        const name = text(node);
        if (name === "ctx") return { kind: "context" };
        if (name === "input") return { kind: "input", fields: input };
        return resolveLocal(name, node, text, resolve);
    }
    const access = member(node);
    if (access) {
        const base = resolve(access.base);
        if (!base || !access.key) return null;
        const name = text(access.key);
        if (base.kind === "context" && name === "db") return { kind: "db" };
        if (base.kind === "context" && name === "user") return { kind: "user" };
        if (base.kind === "context" && name === "event" && event) return { kind: "event" };
        if (base.kind === "input") {
            const rule = base.fields.find((rule) => rule.name.trim() === name);
            if (rule?.type === "object") return { kind: "input", fields: rule.nested };
            if (rule?.type === "array") return { kind: "array", item: rule.item };
        }
        if (base.kind === "array" && access.marker.name === "[") {
            if (base.item?.type === "object") return { kind: "input", fields: base.item.nested };
            if (base.item?.type === "array") return { kind: "array", item: base.item.item };
        }
        return null;
    }
    if (node?.name !== "CallExpression") return null;
    const call = member(node.firstChild);
    if (!call?.key) return null;
    const receiver = resolve(call.base);
    const op = text(call.key);
    if (receiver?.kind === "db" && op === "from") {
        const argument = node.getChild("ArgList")?.getChild("String");
        const table = argument && tables.find(({ name }) => name === text(argument).slice(1, -1));
        return table ? { kind: "table", table } : null;
    }
    if (receiver?.kind === "table") {
        if (receiver.table.list && op === "select") return { ...receiver, kind: "query" };
        if (receiver.table.list && op === "count") return { ...receiver, kind: "count" };
        if (op === "update" || op === "delete") return { ...receiver, kind: "by-id", op };
        if (op === "insert" || op === "updateMany") return { ...receiver, kind: "write" };
    }
    if (receiver?.kind === "query" && (op === "single" || op === "maybeSingle")) return { kind: "result" };
    if (receiver?.kind === "query" || receiver?.kind === "count") return receiver;
    if (receiver?.kind === "by-id" && (op === "eq" || op === "in")) {
        return { ...receiver, kind: receiver.op === "delete" ? "deletion" : "write" };
    }
    if (receiver?.kind === "write" && op === "returning") return { kind: "returning" };
    return null;
}

function members(type, event) {
    switch (type?.kind) {
        case "context":
            return [
                property("db", "数据库操作"),
                property("user", "执行用户"),
                property("event", event ? "注册事件" : "null"),
                method("log", "输出试跑日志"),
                method("error", "创建业务异常"),
            ];
        case "input":
            return type.fields.filter(({ name }) => identifier.test(name?.trim())).map((rule) =>
                property(rule.name.trim(), [rule.label, rule.type, rule.required && "必填"].filter(Boolean).join(" · "))
            );
        case "user":
            return [property("id", "用户 ID"), property("environment", "当前运行环境")];
        case "event":
            return [
                property("id", "事件 ID"),
                property("type", "auth.user.registered"),
                property("occurredAt", "UTC · RFC 3339"),
            ];
        case "db":
            return [method("from", "选择已授权数据表")];
        case "table":
            return [
                type.table.list && method("select", "读取全部可读字段或指定字段"),
                type.table.list && method("count", "统计符合条件的可见记录"),
                type.table.insert && method("insert", "新增一条或多条"),
                type.table.update && method("update", "按 ID 统一修改"),
                type.table.update && method("updateMany", "按 ID 逐条修改"),
                type.table.delete && method("delete", "按 ID 删除"),
            ].filter(Boolean);
        case "query":
            return [
                ...filters,
                where,
                type.table.relations.length && method("expand", "读取关联对象或对象数组"),
                method("order", "设置主次排序"),
                method("limit", "页大小"),
                method("cursor", "继续分页"),
                method("single", "查询唯一一条记录"),
                method("maybeSingle", "查询零条或一条记录"),
                execute,
            ].filter(Boolean);
        case "count":
            return [...filters, where, execute];
        case "filter":
            return [...filterGroups, ...filters];
        case "by-id":
            return idFilters;
        case "write":
            return type.table.view ? [returning, execute] : [execute];
        case "returning":
        case "deletion":
        case "result":
            return [execute];
        default:
            return [];
    }
}

function enclosingArguments(node) {
    for (let parent = node.parent; parent; parent = parent.parent) {
        if (parent.name === "ArgList") return parent;
        if (parent.name === "Block" || parent.name === "TemplateString") return null;
    }
    return null;
}

function relationTarget(table, path, tables) {
    for (const part of path.split(".")) {
        const relation = table?.relations.find(({ name }) => name === part);
        table = relation && tables.find(({ name }) => name === relation.collection);
    }
    return table;
}

function relationOptions(node, arg, table, tables, context) {
    if (arg?.name !== "String") return [];
    if (node.from === arg.from) {
        const path = context.state.sliceDoc(arg.from + 1, context.pos);
        const prefix = path.slice(0, path.lastIndexOf(".") + 1);
        if (prefix.split(".").length > 6) return [];
        const parent = prefix ? relationTarget(table, prefix.slice(0, -1), tables) : table;
        return parent?.relations.map(({ name, collection, multiple }) =>
            property(prefix + name, multiple ? `${collection}[]` : `${collection} | null`)
        ) || [];
    }

    const fieldList = node.parent;
    const fieldProperty = fieldList?.parent;
    if (fieldList?.name !== "ArrayExpression" || fieldProperty?.name !== "Property") return [];
    const key = fieldProperty.firstChild;
    if (context.state.sliceDoc(key.from, key.to).replace(/^['"]|['"]$/g, "") !== "fields") return [];

    const path = context.state.sliceDoc(arg.from + 1, arg.to - 1);
    return relationTarget(table, path, tables)?.readFields.map((field) => property(field.name, columnType(field)))
        || [];
}

function stringOptions(node, args, receiver, op, tables, context) {
    const arg = args.firstChild?.nextSibling;
    if (receiver?.kind === "query" && op === "expand") {
        return relationOptions(node, arg, receiver.table, tables, context);
    }
    if (!arg || node.from < arg.from || node.to > arg.to) return [];
    if (receiver?.kind === "db" && op === "from") {
        return tables.filter(({ list, insert, update, delete: remove }) => list || insert || update || remove)
            .map(({ name }) => property(name, "已授权集合"));
    }
    const rootFields = receiver?.table?.readFields || [];
    if (receiver?.kind === "table" && receiver.table.list && op === "select" && node.parent?.name === "ArgList") {
        return [property("*", "全部可读字段")];
    }
    if (receiver?.kind === "by-id" && (op === "eq" || op === "in")) return [property("id", "记录 ID")];
    if (receiver?.kind === "query" && op === "order" && !rootFields.some(({ name }) => name === "id")) {
        return [property("id", "记录 ID"), ...rootFields.map((field) => property(field.name, columnType(field)))];
    }
    const canFilter = ["query", "count", "filter"].includes(receiver?.kind);
    if (canFilter && op === "containsText") {
        return rootFields.filter(({ type, multiple }) => !multiple && ["text", "editor", "email", "url"].includes(type))
            .map((field) => property(field.name, columnType(field)));
    }
    if (canFilter && ["has", "hasAny", "hasAll"].includes(op)) {
        return rootFields.filter(({ type, multiple }) => multiple && type === "select")
            .map((field) => property(field.name, columnType(field)));
    }
    const read = (receiver?.kind === "table" && op === "select") || (receiver?.kind === "write" && op === "returning")
        || (receiver?.kind === "query" && op === "order") || (canFilter && filters.some(({ label }) => label === op));
    return read
        ? rootFields.map((field) => {
            const examples = field.options?.slice(0, 4).map(({ code, note }) =>
                note ? `${code}（${note}）` : String(code)
            );
            return property(field.name, [columnType(field), ...(examples ?? [])].join(" · "));
        })
        : [];
}

export function cloudCompletion(getConfig) {
    return (context) => {
        const node = syntaxTree(context.state).resolveInner(context.pos, -1);
        const { input, tables, event, writes } = getConfig();
        const fields = event
            ? input
            : [...input, { name: "requestId", type: "string", label: writes ? "客户端写入必填" : "请求 ID" }];
        const resolve = (node) => resolveType(node, context, fields, tables, event);
        if (node.name === "String") {
            const args = enclosingArguments(node);
            const call = args && member(args.parent.firstChild);
            if (!call?.key) return null;
            const op = context.state.sliceDoc(call.key.from, call.key.to);
            const options = stringOptions(node, args, resolve(call.base), op, tables, context);
            if (!options.length) return null;
            const start = node.from + 1;
            const quote = context.state.sliceDoc(node.from, start);
            const end = context.state.sliceDoc(node.to - 1, node.to) === quote && node.to > start
                ? node.to - 1
                : node.to;
            if (context.pos > end || context.pos < start) return null;
            return { from: start, to: end, options };
        }
        if (node.name.includes("Comment") || node.name.includes("TemplateString")) return null;
        for (let candidate = node; candidate; candidate = candidate.parent) {
            const access = member(candidate);
            if (
                access?.marker && (access.marker.name === "." || access.marker.name === "?.")
                && context.pos >= access.marker.to && context.pos <= candidate.to
                && /^\s*[\w$]*$/.test(context.state.sliceDoc(access.marker.to, context.pos))
            ) {
                const options = members(resolve(access.base), event);
                if (options.length) {
                    const word = context.matchBefore(/[\w$]+/);
                    return {
                        from: Math.max(access.marker.to, word?.from ?? context.pos),
                        options,
                        validFor: /^[\w$]*$/,
                    };
                }
                return null;
            }
        }
        return null;
    };
}
