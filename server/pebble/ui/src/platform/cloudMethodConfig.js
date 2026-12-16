import { grantedTables, inputRules, requestsWrite } from "./cloudMethodAPI.js";
import { downloadDevKit } from "./cloudMethodDevKit.js";
import { mountCloudEditor } from "./cloudMethodEditor.js";

export const registered = "auth.user.registered";
export const triggers = {
    client: { label: "客户端调用", icon: "ri-terminal-box-line" },
    [registered]: { label: "用户注册成功", icon: "ri-user-add-line" },
};
export const types = { string: "文本", number: "数字", boolean: "布尔值", object: "对象", array: "数组" };
export const operations = { read: "查询", insert: "新增", update: "修改", delete: "删除" };
const namePattern = /^[a-z][a-z0-9_-]*(\.[a-z][a-z0-9_-]*)*$/;
const parameterPattern = /^[A-Za-z_][A-Za-z0-9_]*$/;

let rowID = 0;
const rowRule = (rule = {}, name = "") =>
    store({
        ...rule,
        name,
        id: ++rowID,
        type: rule.type || "string",
        nested: Object.entries(rule.fields || {}).map(([name, rule]) => rowRule(rule, name)),
        item: rule.items ? rowRule(rule.items) : null,
    });

export function configEditor(draft, name = "") {
    const config = draft?.config;
    return store({
        name,
        description: config?.description || "",
        trigger: config?.trigger || "client",
        source: config?.source || "function handle(input, ctx) {\n  return { input, userId: ctx.user.id };\n}",
        parameters: Object.entries(config?.input || {}).map(([name, rule]) => rowRule(rule, name)),
        tables: Object.entries(config?.tables || {}).map(([name, grant]) => store({ name, ...grant })),
        tableToAdd: "",
        dirty: false,
        busy: false,
        error: "",
        errorField: "",
        location: null,
    });
}

function readRules(rows, fail) {
    const rules = new Map();
    for (const row of rows) {
        const name = row.name.trim();
        if (!parameterPattern.test(name) || name.length > 80 || name === "requestId") {
            fail("参数名须以字母或下划线开头，最多 80 个字符，requestId 由系统管理。", `param-${row.id}`);
        }
        if (rules.has(name)) fail("参数名重复。", `param-${row.id}`);
        rules.set(name, readRule(row, fail));
    }
    return Object.fromEntries(rules);
}

function readRule(row, fail) {
    const rule = { type: row.type };
    if (row.label?.trim()) rule.label = row.label.trim();
    if (row.required) rule.required = true;
    const readLimit = (field, max) => {
        const value = Number(row[field] || 0);
        if (!Number.isInteger(value) || value < 0 || value > max) {
            fail(`请输入 0 到 ${max} 之间的整数。`, `${field}-${row.id}`);
        }
        return value;
    };
    if (row.type === "string" && row.maxLength) rule.maxLength = readLimit("maxLength", 65536);
    if (row.type === "object") rule.fields = readRules(row.nested, fail);
    if (row.type === "array") {
        const min = readLimit("minItems", 500);
        const max = readLimit("maxItems", 500);
        if (max && max < min) fail("最多条数须大于或等于最少条数。", `maxItems-${row.id}`);
        if (min) rule.minItems = min;
        if (max) rule.maxItems = max;
        if (row.unique) rule.unique = true;
        rule.items = readRule(row.item, fail);
    }
    return rule;
}

export function readConfig(editor, catalog, fail) {
    const name = editor.name.trim();
    if (!namePattern.test(name) || name.length > 100) fail("每段以小写字母开头，最多 100 个字符。", "name");
    if (!editor.source.trim()) fail("请填写 JavaScript 源码。", "source");
    const input = editor.trigger === "client" ? readRules(editor.parameters, fail) : {};
    const tables = new Map();
    for (const row of editor.tables) {
        const table = catalog.find(({ name }) => name === row.name);
        if (!table) fail(`表 ${row.name} 已不可用，请移除后保存。`, `table-${row.name}`);
        const grant = Object.fromEntries(
            Object.entries(operations).map(([key, label]) => {
                if (row[key] && !table[key]) {
                    fail(`${row.name} 的${label}规则已锁定，请取消授权。`, `table-${row.name}-${key}`);
                }
                return [key, !!row[key]];
            }),
        );
        tables.set(row.name, grant);
    }
    return {
        trigger: editor.trigger,
        description: editor.description.trim(),
        source: editor.source,
        input,
        tables: Object.fromEntries(tables),
    };
}

const icon = (name) => t.i({ className: name, ariaHidden: "true" });
const errorFor = (editor, field) => () =>
    editor.errorField === field && editor.error
        ? t.small({ className: "cm-error", role: "alert" }, editor.error)
        : null;

function change(editor, target, key, value) {
    target[key] = value;
    editor.dirty = true;
    editor.error = "";
    editor.errorField = "";
    editor.location = null;
}

function inputField(editor, label, field, target, key, attrs = {}) {
    return t.label(
        { className: "cm-field" },
        t.span({ className: attrs.ariaLabel ? "visually-hidden" : "" }, label),
        t.input({
            type: "text",
            "html-data-field": field,
            ariaInvalid: () => editor.errorField === field ? "true" : undefined,
            value: () => target[key] ?? "",
            oninput: (event) =>
                change(editor, target, key, event.target.validity.badInput ? "invalid" : event.target.value),
            ...attrs,
        }),
        errorFor(editor, field),
    );
}

function checkbox(label, value, update, attrs = {}) {
    return t.input({
        type: "checkbox",
        ariaLabel: label,
        checked: value,
        onchange: (event) => update(event.target.checked),
        ...attrs,
    });
}

function typePicker(editor, row, depth, label = "参数类型") {
    return t.select(
        {
            ariaLabel: label,
            onchange: (event) => {
                const type = event.target.value;
                if (type === "array" && !row.item) row.item = rowRule();
                change(editor, row, "type", type);
            },
        },
        ...Object.entries(types).filter(([key]) => depth < 4 || (key !== "array" && key !== "object")).map((
            [key, label],
        ) => t.option({ value: key, selected: () => row.type === key }, label)),
    );
}

function ruleOptions(editor, row, depth) {
    const limit = (field, label, max) =>
        inputField(editor, label, `${field}-${row.id}`, row, field, {
            type: "number",
            min: 0,
            max,
            step: 1,
            placeholder: "不限",
        });
    if (row.type === "string") {
        return t.div({ className: "cm-rule-options" }, limit("maxLength", "最大长度", 65536));
    }
    if (row.type === "array") {
        return t.div(
            { className: "cm-rule-options cm-stack" },
            t.div(
                { className: "cm-inline-fields" },
                limit("minItems", "最少条数", 500),
                limit("maxItems", "最多条数", 500),
                t.label(
                    { className: "cm-check" },
                    checkbox("元素不可重复", () => !!row.unique, (value) => change(editor, row, "unique", value)),
                    "元素不可重复",
                ),
            ),
            t.div(
                { className: "cm-nested-rule" },
                t.label(
                    { className: "cm-field" },
                    t.span(null, "元素类型"),
                    typePicker(editor, row.item, depth + 1, "元素类型"),
                ),
                () => ruleOptions(editor, row.item, depth + 1),
            ),
        );
    }
    if (row.type === "object" && depth < 4) {
        return t.div({ className: "cm-nested-rule" }, ruleList(editor, row, "nested", depth + 1));
    }
    return null;
}

function ruleList(editor, parent, key, depth = 0) {
    return t.div(
        { className: "cm-rule-list" },
        () =>
            parent[key].length
                ? t.div(
                    { className: "cm-rule-head", ariaHidden: "true" },
                    t.span(null, "参数名"),
                    t.span(null, "显示名称"),
                    t.span(null, "类型"),
                    t.span(null, "必填"),
                    t.span(),
                )
                : t.p({ className: "cm-muted cm-empty-inline" }, depth ? "暂无子字段" : "这个方法还没有配置入参。"),
        () =>
            parent[key].map((row) =>
                t.div(
                    { rid: row.id, className: "cm-rule-row" },
                    t.div(
                        { className: "cm-rule-head" },
                        inputField(editor, "参数名", `param-${row.id}`, row, "name", {
                            ariaLabel: "参数名",
                            placeholder: "参数名",
                            maxLength: 80,
                        }),
                        inputField(editor, "显示名称", `label-${row.id}`, row, "label", {
                            ariaLabel: "显示名称",
                            placeholder: "选填",
                            maxLength: 80,
                        }),
                        typePicker(editor, row, depth),
                        checkbox("必填", () => !!row.required, (value) => change(editor, row, "required", value)),
                        t.button({
                            className: "cm-icon-btn",
                            type: "button",
                            ariaLabel: "移除参数",
                            onclick: () => change(editor, parent, key, parent[key].filter(({ id }) => id !== row.id)),
                        }, icon("ri-close-line")),
                    ),
                    () => ruleOptions(editor, row, depth),
                )
            ),
        t.button(
            {
                className: "cm-link-btn",
                type: "button",
                disabled: () => parent[key].length >= 32,
                onclick: () => change(editor, parent, key, [...parent[key], rowRule()]),
            },
            icon("ri-add-line"),
            depth ? "添加子字段" : "添加参数",
        ),
    );
}

function permissionTable(editor, catalog) {
    return t.section(
        { className: "cm-pane" },
        t.div({ className: "cm-pane-head" }, t.h3(null, "数据权限")),
        () =>
            editor.tables.length
                ? t.div(
                    { className: "cm-table-scroll" },
                    t.table(
                        { className: "cm-table cm-permission-table" },
                        t.thead(
                            null,
                            t.tr(
                                null,
                                t.th(null, "数据表"),
                                ...Object.values(operations).map((label) => t.th(null, label)),
                                t.th(),
                            ),
                        ),
                        t.tbody(
                            null,
                            editor.tables.map((row) => {
                                const table = catalog().find(({ name }) => name === row.name);
                                return t.tr(
                                    null,
                                    t.th(
                                        null,
                                        t.code(null, row.name),
                                        table ? null : t.small({ className: "cm-error" }, "表已不可用"),
                                        errorFor(editor, `table-${row.name}`),
                                    ),
                                    ...Object.entries(operations).map(([key, label]) =>
                                        t.td(
                                            {
                                                title: !table?.[key]
                                                    ? "集合规则已锁定"
                                                    : key === "read" && !table.list
                                                    ? "可作为关联目标，直接查询所需的 List Rule 已锁定"
                                                    : key === "read" && !table.view
                                                    ? "可直接查询，关联展开所需的 View Rule 已锁定"
                                                    : undefined,
                                            },
                                            checkbox(
                                                `${row.name} ${label}`,
                                                () => !!row[key],
                                                (value) => change(editor, row, key, value),
                                                {
                                                    disabled: () => !table?.[key] && !row[key],
                                                    "html-data-field": `table-${row.name}-${key}`,
                                                },
                                            ),
                                            errorFor(editor, `table-${row.name}-${key}`),
                                        )
                                    ),
                                    t.td(
                                        null,
                                        t.button({
                                            type: "button",
                                            className: "cm-icon-btn",
                                            ariaLabel: `移除表 ${row.name}`,
                                            "html-data-field": `table-${row.name}`,
                                            onclick: () =>
                                                change(
                                                    editor,
                                                    editor,
                                                    "tables",
                                                    editor.tables.filter(({ name }) => name !== row.name),
                                                ),
                                        }, icon("ri-close-line")),
                                    ),
                                );
                            }),
                        ),
                    ),
                )
                : t.p({ className: "cm-muted cm-empty-inline" }, "尚未授权数据表。"),
        () => {
            const available = catalog().filter(({ name }) => !editor.tables.some((row) => row.name === name));
            return t.div(
                { className: "cm-actions cm-table-add" },
                t.select(
                    {
                        ariaLabel: "选择数据表",
                        disabled: !available.length,
                        onchange: (event) => editor.tableToAdd = event.target.value,
                    },
                    t.option({ value: "" }, "选择数据表"),
                    ...available.map(({ name }) =>
                        t.option({ value: name, selected: () => editor.tableToAdd === name }, name)
                    ),
                ),
                t.button(
                    {
                        type: "button",
                        className: "btn sm secondary",
                        disabled: () => !editor.tableToAdd || editor.tables.length >= 16,
                        onclick: () => {
                            const name = editor.tableToAdd;
                            editor.tableToAdd = "";
                            change(editor, editor, "tables", [...editor.tables, store({ name })]);
                        },
                    },
                    icon("ri-add-line"),
                    "添加数据表",
                ),
            );
        },
    );
}

function sourceEditor(editor, catalog, update) {
    const editorHost = t.div({
        className: "cm-source-body",
        onmount: (element) => {
            element.cloudEditor = mountCloudEditor(element, () => editor.source, update, () => ({
                input: inputRules(editor),
                tables: grantedTables(editor, catalog()),
                event: editor.trigger === registered,
                writes: requestsWrite(editor),
            }));
        },
        onunmount: (element) => {
            element.cloudEditor?.destroy();
            delete element.cloudEditor;
        },
    });
    return t.div(
        { className: "cm-source", "html-data-field": "source" },
        t.div(
            { className: "cm-source-bar" },
            t.h3(null, "方法源码"),
            t.div(
                { className: "cm-source-actions" },
                t.a(
                    {
                        className: "btn sm secondary",
                        href: "#/platform/functions/guide",
                        target: "_blank",
                        rel: "noopener",
                    },
                    icon("ri-book-open-line"),
                    "开发手册",
                ),
                t.button(
                    {
                        type: "button",
                        className: "btn sm secondary",
                        onclick: () => downloadDevKit(editor, grantedTables(editor, catalog())),
                    },
                    icon("ri-download-2-line"),
                    "下载开发包",
                ),
            ),
        ),
        editorHost,
        t.div({ className: "cm-source-hint" }, "JavaScript · Ctrl+Space 补全"),
    );
}

export function focusSource(container, location) {
    const element = container.querySelector(".cm-source-body");
    if (!element) return;
    element.scrollIntoView({ block: "nearest" });
    element.cloudEditor?.focus(location);
}

export function configFields(editor, catalog, creating) {
    const changeSource = (value) => change(editor, editor, "source", value);
    const source = sourceEditor(editor, catalog, changeSource);
    return [
        () =>
            !editor.errorField && editor.error
                ? t.p({ className: "cm-message error", role: "alert", tabIndex: -1 }, editor.error)
                : null,
        t.section(
            { className: "cm-pane" },
            t.div({ className: "cm-pane-head" }, t.h3(null, "基本信息")),
            t.div(
                { className: "cm-inline-fields" },
                inputField(editor, "方法名", "name", editor, "name", {
                    placeholder: "module.action",
                    readOnly: !creating,
                    autofocus: creating,
                    maxLength: 100,
                }),
                inputField(editor, "用途说明", "description", editor, "description", { maxLength: 400 }),
            ),
            t.label(
                { className: "cm-field cm-trigger-picker" },
                t.span(null, "触发方式"),
                t.select(
                    {
                        ariaLabel: "触发方式",
                        onchange: (event) => change(editor, editor, "trigger", event.target.value),
                    },
                    ...Object.entries(triggers).map(([key, option]) =>
                        t.option({ value: key, selected: () => editor.trigger === key }, option.label)
                    ),
                ),
            ),
        ),
        source,
        errorFor(editor, "source"),
        t.section(
            { className: "cm-pane" },
            t.div({ className: "cm-pane-head" }, t.h3(null, "入参配置")),
            () =>
                editor.trigger === registered
                    ? t.p(
                        { className: "cm-event-note" },
                        icon("ri-link-m"),
                        t.span(
                            null,
                            "注册用户和事件由系统提供。脚本可读取 ",
                            t.code(null, "ctx.user"),
                            " 和 ",
                            t.code(null, "ctx.event"),
                            "。",
                        ),
                    )
                    : ruleList(editor, editor, "parameters"),
        ),
        permissionTable(editor, catalog),
    ];
}

export function versionConfig(config) {
    const describe = (rule) => rule.type === "array" && rule.items ? `${types[rule.items.type]}数组` : types[rule.type];
    return t.div(
        { className: "cm-versions-data" },
        t.p({ className: "cm-muted" }, triggers[config.trigger]?.label),
        t.div(
            null,
            t.h4(null, "入参"),
            t.ul(
                null,
                Object.entries(config.input || {}).map(([name, rule]) =>
                    t.li(null, t.code(null, name), " · " + describe(rule) + (rule.required ? " · 必填" : " · 选填"))
                ),
            ),
            Object.keys(config.input || {}).length ? null : t.p({ className: "cm-muted" }, "无自定义入参"),
        ),
        t.div(
            null,
            t.h4(null, "数据权限"),
            t.ul(
                null,
                Object.entries(config.tables || {}).map(([name, grant]) =>
                    t.li(
                        null,
                        t.code(null, name),
                        " · "
                            + (Object.entries(operations).filter(([key]) => grant[key]).map(([, label]) => label).join(
                                "、",
                            ) || "未授权"),
                    )
                ),
            ),
            Object.keys(config.tables || {}).length ? null : t.p({ className: "cm-muted" }, "无表权限"),
        ),
    );
}
