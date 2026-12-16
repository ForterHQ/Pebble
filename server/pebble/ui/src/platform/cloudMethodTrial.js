import { registered, types } from "./cloudMethodConfig.js";

let nextNode = 0;

function trialNode() {
    return store({ id: ++nextNode, raw: "", enabled: false, fields: {}, items: [] });
}

export function trialState(config) {
    const model = store({
        config,
        parameters: {},
        user: null,
        users: [],
        search: "",
        looking: false,
        searched: false,
        userError: "",
        busy: false,
        result: null,
        issues: [],
    });
    model.parameters = Object.fromEntries(Object.keys(config.input || {}).map((name) => [name, trialNode()]));
    return model;
}

function issueFor(model, path) {
    return model.issues.find((issue) => issue.path === path);
}

function fieldErrors(model, readPath) {
    return () => {
        const path = readPath();
        return model.issues.filter((issue) => issue.path === path)
            .map((issue) => t.small({ className: "cm-error", role: "alert" }, issue.message));
    };
}

function clearErrors(model, path) {
    model.issues = model.issues.filter((issue) =>
        issue.path !== path && !issue.path.startsWith(path + "[") && !issue.path.startsWith(path + ".")
    );
}

function getValue(rule, node, item = false) {
    if (!node) return undefined;
    if (rule.type === "object") {
        if (!node.enabled && !rule.required && !item) return undefined;
        return Object.fromEntries(
            Object.entries(rule.fields || {}).flatMap(([name, field]) => {
                const value = getValue(field, node.fields[name]);
                return value === undefined ? [] : [[name, value]];
            }),
        );
    }
    if (rule.type === "array") {
        if (!node.enabled && !rule.required && !item) return undefined;
        return node.items.map((node) => getValue(rule.items, node, true));
    }
    if (node.raw === "") return item && rule.type === "string" ? "" : undefined;
    if (rule.type === "number") return Number(node.raw);
    if (rule.type === "boolean") return node.raw === "true";
    return node.raw;
}

export function trialInput(model) {
    return Object.fromEntries(
        Object.entries(model.config.input || {}).flatMap(([name, rule]) => {
            const value = getValue(rule, model.parameters[name]);
            return value === undefined ? [] : [[name, value]];
        }),
    );
}

function valueField(model, node, rule, name, readPath, item = false) {
    const label = rule.label || name;
    const update = (value) => {
        node.raw = value;
        clearErrors(model, readPath());
    };
    const title = t.span(
        { className: "cm-trial-field-title" },
        label,
        rule.label && !item ? t.code(null, name) : null,
        t.small({ className: "cm-muted" }, rule.required ? "必填" : types[rule.type]),
    );
    const attrs = {
        "html-data-input": readPath,
        ariaInvalid: () => issueFor(model, readPath()) ? "true" : undefined,
        ariaLabel: label,
    };

    if (rule.type === "object" || rule.type === "array") {
        const fields = rule.fields || {};
        Object.keys(fields).forEach((key) => node.fields[key] ||= trialNode());
        return t.div(
            { className: "cm-trial-group" },
            t.div(
                { className: "cm-trial-group-head" },
                title,
                !rule.required && !item
                    ? t.label(
                        { className: "cm-check" },
                        t.input({
                            ...attrs,
                            ariaLabel: `填写${label}`,
                            type: "checkbox",
                            checked: () => node.enabled,
                            onchange: (event) => {
                                node.enabled = event.target.checked;
                                clearErrors(model, readPath());
                            },
                        }),
                        "填写",
                    )
                    : t.span({ ...attrs, tabIndex: -1 }),
            ),
            fieldErrors(model, readPath),
            () => {
                if (!item && !rule.required && !node.enabled) return null;
                if (rule.type === "object") {
                    if (!Object.keys(fields).length) return t.p({ className: "cm-muted" }, "无子字段");
                    return t.div(
                        { className: "cm-stack" },
                        Object.entries(fields).map(([key, field]) =>
                            valueField(model, node.fields[key], field, key, () => readPath() + "." + key)
                        ),
                    );
                }
                return t.div(
                    { className: "cm-stack" },
                    () =>
                        node.items.map((element, index) =>
                            t.div(
                                { className: "cm-trial-array-item" },
                                valueField(
                                    model,
                                    element,
                                    rule.items,
                                    `第 ${index + 1} 项`,
                                    () => `${readPath()}[${index}]`,
                                    true,
                                ),
                                t.button({
                                    type: "button",
                                    className: "cm-icon-btn",
                                    ariaLabel: `移除第 ${index + 1} 项`,
                                    onclick: () => {
                                        node.items = node.items.filter(({ id }) => id !== element.id);
                                        clearErrors(model, readPath());
                                    },
                                }, t.i({ className: "ri-close-line", ariaHidden: "true" })),
                            )
                        ),
                    rule.minItems || rule.maxItems
                        ? t.small(
                            { className: "cm-muted" },
                            [
                                rule.minItems ? `至少 ${rule.minItems} 项` : undefined,
                                rule.maxItems ? `最多 ${rule.maxItems} 项` : undefined,
                                rule.unique ? "不可重复" : undefined,
                            ].filter(Boolean).join(" · "),
                        )
                        : null,
                    t.button(
                        {
                            type: "button",
                            className: "cm-link-btn",
                            disabled: () => node.items.length >= (rule.maxItems || 500),
                            onclick: () => node.items = [...node.items, trialNode()],
                        },
                        t.i({ className: "ri-add-line", ariaHidden: "true" }),
                        "添加一项",
                    ),
                );
            },
        );
    }
    const control = rule.type === "boolean"
        ? t.select(
            { ...attrs, onchange: (event) => update(event.target.value) },
            ...[["", "请选择"], ["true", "是"], ["false", "否"]].map(([value, label]) =>
                t.option({ value, selected: () => node.raw === value }, label)
            ),
        )
        : t.input({
            ...attrs,
            type: rule.type === "number" ? "number" : "text",
            step: rule.type === "number" ? "any" : undefined,
            value: () => node.raw,
            oninput: (event) => update(event.target.value),
        });
    return t.label(
        { className: "cm-field" },
        title,
        control,
        rule.maxLength ? t.small({ className: "cm-muted" }, `最多 ${rule.maxLength} 个字符`) : null,
        fieldErrors(model, readPath),
    );
}

const writeLabels = {
    rolled_back: "写入已回滚",
    committed: "写入已提交",
    no_changes: "无数据写入",
    replayed: "复用已提交结果",
};

export function describeFailure(result, openSource) {
    const { error, database, location, diagnostic } = result;
    if (!error) return null;
    const action = {
        select: "查询",
        count: "计数",
        single: "单条查询",
        maybeSingle: "单条查询",
        insert: "新增",
        update: "修改",
        updateMany: "批量修改",
        delete: "删除",
    };
    const context = [
        database?.item ? `批次第 ${database.item} 项` : null,
        database?.filter ? `筛选条件 ${database.filter}` : null,
        database?.relation ? `关联路径 ${database.relation}` : null,
        database?.field ? `字段 ${database.field}` : null,
        error.message,
    ].filter(Boolean).join(" · ");
    return t.div(
        { className: "cm-failure" },
        t.strong(null, database ? `${action[database.operation] || "操作"} ${database.table} 失败` : error.message),
        database ? t.p(null, context) : null,
        diagnostic ? t.p(null, diagnostic.split("\n")[0]) : null,
        t.code({ className: "cm-muted" }, error.code),
        location
            ? t.button({
                type: "button",
                className: "cm-link-btn",
                onclick: () => openSource(location),
            }, `查看源码第 ${location.line} 行，第 ${location.column} 列`)
            : null,
        diagnostic?.includes("\n")
            ? t.details(null, t.summary(null, "JavaScript 诊断"), t.pre(null, diagnostic))
            : null,
    );
}

function resultView(result, openSource) {
    const metrics = t.div(
        { className: "cm-result-metrics" },
        t.span(null, result.elapsedMs + " ms"),
        t.span(null, `${result.writes} 条写入`),
        t.span(null, writeLabels[result.writeState] || "无数据写入"),
    );
    return t.div(
        { className: "cm-stack" },
        t.div(
            { className: `cm-result-summary ${result.error ? "failed" : "succeeded"}` },
            t.strong(null, result.error ? "试跑失败" : "试跑成功"),
            metrics,
        ),
        describeFailure(result, openSource),
        !result.error && Object.hasOwn(result, "result")
            ? t.div(
                { className: "cm-result-block" },
                t.div(
                    { className: "cm-pane-head" },
                    t.h4(null, "返回值"),
                    t.button({
                        type: "button",
                        className: "cm-link-btn",
                        onclick: async (event) => {
                            const button = event.currentTarget;
                            try {
                                await navigator.clipboard.writeText(JSON.stringify(result.result, null, 2));
                                button.textContent = "已复制";
                            } catch {
                                button.textContent = "复制失败";
                            }
                        },
                    }, "复制"),
                ),
                t.pre(null, JSON.stringify(result.result, null, 2)),
            )
            : null,
        result.logs?.length
            ? t.div(
                { className: "cm-result-block" },
                t.h4(null, "运行日志"),
                t.pre(null, result.logs.map((value) => JSON.stringify(value)).join("\n")),
            )
            : null,
        result.event
            ? t.dl(
                { className: "cm-event-summary" },
                t.dt(null, "事件 ID"),
                t.dd(null, result.event.id),
                t.dt(null, "发生时间"),
                t.dd(null, new Date(result.event.occurredAt).toLocaleString()),
            )
            : null,
    );
}

export function trialPanel(model, { ready, run, findUsers, openSource }) {
    const eventTrial = model.config.trigger === registered;
    const locked = () => model.busy || !ready();
    return t.div(
        { className: "cm-trial-layout" },
        t.form(
            {
                className: "cm-pane cm-trial-form",
                noValidate: true,
                onsubmit: (event) => {
                    event.preventDefault();
                    run(model, false, event.currentTarget);
                },
            },
            t.div({ className: "cm-pane-head" }, t.h3(null, eventTrial ? "模拟注册事件" : "试跑参数")),
            () => !ready() ? t.p({ className: "cm-message", role: "status" }, "保存草稿后即可按新配置试跑。") : null,
            t.fieldset(
                { className: "cm-config-fields", disabled: locked },
                t.label(
                    { className: "cm-field" },
                    t.span(null, "测试用户"),
                    t.div(
                        { className: "cm-user-search" },
                        t.input({
                            type: "search",
                            ariaLabel: "搜索测试用户",
                            placeholder: "输入姓名、ID 或完整邮箱",
                            value: () => model.search,
                            oninput: (event) => model.search = event.target.value,
                            onkeydown: (event) => {
                                if (event.key === "Enter") {
                                    event.preventDefault();
                                    findUsers(model);
                                }
                            },
                        }),
                        t.button({
                            type: "button",
                            className: "btn sm secondary",
                            disabled: () => model.looking,
                            onclick: () => findUsers(model),
                        }, "搜索"),
                    ),
                ),
                () =>
                    model.user
                        ? t.div(
                            { className: "cm-user-selected" },
                            t.i({ className: "ri-user-3-line", ariaHidden: "true" }),
                            t.div(
                                null,
                                t.strong(null, model.user.name || model.user.id),
                                t.code(null, model.user.id),
                            ),
                            t.button({
                                type: "button",
                                className: "cm-icon-btn",
                                ariaLabel: "清除测试用户",
                                onclick: () => model.user = null,
                            }, t.i({ className: "ri-close-line", ariaHidden: "true" })),
                        )
                        : null,
                () =>
                    !model.users.length
                        ? (model.searched && !model.looking
                            ? t.small({ className: "cm-muted" }, "未找到匹配的测试用户。")
                            : null)
                        : t.div(
                            { className: "cm-user-results", ariaLabel: "匹配用户" },
                            model.users.map((user) =>
                                t.button({
                                    className: "cm-user-option",
                                    type: "button",
                                    onclick: () => {
                                        model.user = user;
                                        model.users = [];
                                        model.searched = false;
                                        model.userError = "";
                                    },
                                }, user.name || user.id)
                            ),
                        ),
                () => model.userError ? t.p({ className: "cm-error", role: "alert" }, model.userError) : null,
                eventTrial
                    ? t.dl(
                        { className: "cm-event-summary" },
                        t.dt(null, "事件"),
                        t.dd(null, "用户注册成功"),
                        t.dt(null, "触发用户"),
                        t.dd(null, () => model.user?.id || "选择测试用户"),
                        t.dt(null, "事件 ID 和时间"),
                        t.dd(null, "运行时生成"),
                    )
                    : Object.entries(model.config.input || {}).map(([name, rule]) =>
                        valueField(model, model.parameters[name], rule, name, () => name)
                    ),
            ),
            t.div(
                { className: "cm-actions cm-trial-actions" },
                t.button(
                    { type: "submit", className: "btn cm-primary", disabled: locked },
                    () => model.busy ? "运行中…" : eventTrial ? "模拟注册并回滚" : "运行并回滚",
                ),
                t.button({
                    type: "button",
                    className: "cm-link-btn",
                    disabled: locked,
                    onclick: (event) => {
                        const form = event.currentTarget.form;
                        if (!model.user) {
                            run(model, true, form);
                            return;
                        }
                        app.modals.confirm("本次试跑会把变更写入开发数据库。确定提交？", () => run(model, true, form));
                    },
                }, "提交到开发库"),
            ),
        ),
        t.section(
            { className: "cm-pane cm-trial-output" },
            t.div({ className: "cm-pane-head" }, t.h3(null, "执行结果")),
            () =>
                model.busy
                    ? t.p({ className: "cm-muted", role: "status" }, "正在运行云方法…")
                    : model.result
                    ? resultView(model.result, openSource)
                    : t.div(
                        { className: "cm-empty" },
                        t.i({ className: "ri-terminal-box-line", ariaHidden: "true" }),
                        t.p(null, "试跑后的结果和日志会显示在这里。"),
                    ),
        ),
    );
}
