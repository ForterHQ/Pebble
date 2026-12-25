import { toDeleteProp } from "@/base/fieldSettings";
import { orderedCollectionFields, splitCollectionFields } from "./collectionFields";

export function supportsCollectionSync(collection) {
    return collection?.type === "base" && !collection.system && collection.name !== "users"
        && !collection.name?.startsWith("_") && !collection.name?.startsWith("sync_");
}

function quoteIdentifier(name) {
    return "\"" + name.replaceAll("\"", "\"\"") + "\"";
}

export function createCollectionSyncRules(getCollection) {
    const state = store({
        config: null,
        enabled: false,
        queryDraft: "",
        useDefaultQuery: false,
        autoSubscribe: true,
        priority: 3,
        error: "",
        get query() {
            if (!state.useDefaultQuery) {
                return state.queryDraft;
            }
            const collection = getCollection();
            if (!collection?.name) {
                return "";
            }
            const fields = splitCollectionFields(collection.fields).businessFields
                .filter((field) => field.name && !field[toDeleteProp] && !field.hidden && field.type !== "password")
                .map((field) => quoteIdentifier(field.name));
            return `SELECT ${["id", ...fields].join(", ")}\nFROM ${
                quoteIdentifier(collection.name)
            }\nWHERE _created_by = auth.user_id()`;
        },
        get dirty() {
            const config = state.config;
            return !!config && (
                state.enabled !== config.enabled || (state.enabled && (
                    state.query.trim() !== config.query.trim()
                    || state.autoSubscribe !== config.auto_subscribe
                    || state.priority !== config.priority
                ))
            );
        },
        get canSave() {
            return state.dirty && !state.config.read_only && (!state.enabled || !!state.query.trim());
        },
        get payload() {
            return {
                enabled: state.enabled,
                query: state.enabled ? state.query.trim() : "",
                auto_subscribe: state.enabled ? state.autoSubscribe : true,
                priority: state.enabled ? state.priority : 3,
            };
        },
    });
    let path = "";
    let refresh;
    let generation = 0;

    function setQuery(query) {
        state.queryDraft = query;
        state.useDefaultQuery = false;
        state.error = "";
    }

    function setEnabled(enabled) {
        state.error = "";
        state.enabled = enabled;
        if (enabled && !state.query.trim()) {
            state.useDefaultQuery = true;
        }
    }

    function reset() {
        state.enabled = state.config?.enabled ?? false;
        setQuery(state.config?.query ?? "");
        state.autoSubscribe = state.config?.auto_subscribe ?? true;
        state.priority = state.config?.priority ?? 3;
    }

    function poll() {
        clearTimeout(refresh);
        if (path && state.config?.pending) {
            refresh = setTimeout(() => load(false), 1000);
        }
    }

    async function load(initial = true) {
        if (!path) {
            return;
        }
        const request = generation;
        try {
            const config = await app.pb.send(path, { method: "GET", requestKey: null });
            if (request === generation) {
                const keepDraft = !initial && state.dirty && !config.read_only;
                state.config = config;
                if (!keepDraft) {
                    reset();
                }
            }
        } catch (err) {
            if (request === generation && initial) {
                state.error = err.message || "读取同步规则失败。";
            }
        } finally {
            if (request === generation) {
                poll();
            }
        }
    }

    function open(collection) {
        dispose();
        state.config = collection.id ? null : { enabled: false, query: "", auto_subscribe: true, priority: 3 };
        reset();
        if (collection.id && supportsCollectionSync(collection)) {
            path = "/api/sync-rules/v1/collections/" + encodeURIComponent(collection.id);
            load();
        }
    }

    function dispose() {
        ++generation;
        clearTimeout(refresh);
        path = "";
    }

    async function save() {
        const request = ++generation;
        clearTimeout(refresh);
        state.error = "";
        try {
            const config = await app.pb.send(path, {
                method: "PUT",
                requestKey: null,
                body: state.payload,
            });
            if (request === generation) {
                state.config = config;
                reset();
            }
            return config;
        } catch (err) {
            if (request === generation) {
                state.error = err.response?.details || err.response?.message || err.message || "保存同步规则失败。";
            }
            throw err;
        } finally {
            if (request === generation) {
                poll();
            }
        }
    }

    return { state, open, dispose, load, save, reset, setEnabled, setQuery };
}

function modelExport(uniqueId) {
    const preview = store({ language: "swift", result: null, loading: false, error: "" });
    async function generate() {
        if (preview.loading) return;
        preview.loading = true;
        preview.result = null;
        preview.error = "";
        try {
            preview.result = await app.pb.send("/api/sync-rules/v1/client-schema?language=" + preview.language, {
                method: "GET",
                requestKey: null,
            });
        } catch (err) {
            preview.error = err.response?.message || err.message || "模型生成失败，请重试。";
        } finally {
            preview.loading = false;
        }
    }

    function download(schema) {
        const { source, filename, schema: manifest } = preview.result;
        const blob = new Blob([schema ? JSON.stringify(manifest, null, 2) : source], {
            type: schema ? "application/json" : "text/plain;charset=utf-8",
        });
        const url = URL.createObjectURL(blob);
        app.utils.download(url, schema ? "pebble.schema.json" : filename);
        setTimeout(() => URL.revokeObjectURL(url), 1000);
    }

    return t.details(
        { className: "sync-model-export" },
        t.summary(null, "客户端模型"),
        t.p({ className: "txt-hint txt-sm" }, "按当前已生效的同步规则生成所有集合的模型。"),
        t.div(
            { className: "flex flex-wrap gap-10" },
            t.label({ htmlFor: uniqueId + "_language" }, "语言"),
            t.select(
                {
                    id: uniqueId + "_language",
                    disabled: () => preview.loading,
                    onchange: (event) => {
                        preview.language = event.target.value;
                        generate();
                    },
                },
                t.option({ value: "swift" }, "Swift"),
                t.option({ value: "rust" }, "Rust"),
            ),
            t.button({
                type: "button",
                className: "btn sm secondary",
                disabled: () => preview.loading,
                onclick: generate,
                textContent: () => preview.loading ? "生成中…" : preview.result ? "刷新预览" : "生成预览",
            }),
        ),
        t.p({ className: "txt-danger txt-sm", role: "alert", hidden: () => !preview.error }, () => preview.error),
        () => {
            const result = preview.result;
            if (!result) return;
            return t.div(
                { className: "sync-model-result" },
                t.div(
                    { className: "flex flex-wrap gap-10" },
                    t.span({ className: "txt-hint txt-sm" }, "版本 " + result.schema.version + " · " + result.schema.tables.length + " 个模型"),
                    t.button({ type: "button", className: "btn sm", onclick: () => download(false) }, "下载 " + result.filename),
                    t.button({ type: "button", className: "btn sm secondary", onclick: () => download(true) }, "下载 Schema"),
                ),
                t.pre({ tabIndex: 0, textContent: result.source }),
            );
        },
    );
}

export function collectionSyncRules(upsertData) {
    const { state, load, setEnabled, setQuery } = upsertData.syncRules;
    const uniqueId = "sync_rules_" + app.utils.randomString();
    const disabled = () => !state.config || !!state.config.read_only || upsertData.isSaving;
    const queryEditor = app.components.codeEditor({
        id: uniqueId + "_query",
        ariaLabelledBy: uniqueId + "_query_label",
        language: "sql",
        className: "sync-rules-editor",
        placeholder: () =>
            state.useDefaultQuery
                ? "填写集合名称后生成默认查询"
                : "输入 Sync Streams SELECT 查询",
        value: () => state.query,
        disabled,
        oninput: setQuery,
    });

    function status() {
        if (state.dirty) return { text: "未保存", style: "warning" };
        if (state.config?.error) return { text: "发布失败", style: "danger" };
        if (state.config?.pending) return { text: "发布中", style: "info" };
        if (state.config?.active) return { text: "已启用", style: "success" };
        return { text: "未启用", style: "" };
    }

    return t.section(
        { className: "collection-sync-rules", "html-aria-labelledby": uniqueId + "_title" },
        t.header(
            { className: "sync-rules-header" },
            t.span({ className: "sync-rules-icon", ariaHidden: true }, t.i({ className: "ri-loop-right-line" })),
            t.div(
                { className: "sync-rules-heading" },
                t.h6({ id: uniqueId + "_title" }, "同步规则"),
                t.p({ className: "txt-hint txt-sm" }, "选择此集合下发到客户端的记录和字段。"),
            ),
            t.span({
                className: () => "label sm " + status().style,
                hidden: () => !state.config && !upsertData.isNew,
                role: "status",
                textContent: () => status().text,
            }),
        ),
        () => {
            if (!state.config && !state.error) {
                return t.p({ className: "txt-hint txt-sm sync-rules-notice", role: "status" }, "正在读取同步规则…");
            }
            if (!state.config) {
                return t.div(
                    { className: "sync-rules-notice flex gap-10" },
                    t.span({ className: "txt-danger", role: "alert" }, state.error),
                    t.button({ type: "button", className: "btn sm secondary", onclick: () => load() }, "重试"),
                );
            }
        },
        t.div(
            { className: "sync-rules-body", hidden: () => !state.config },
            t.div(
                { className: "field sync-rules-switch" },
                t.input({
                    id: uniqueId + "_enabled",
                    type: "checkbox",
                    className: "switch sm",
                    checked: () => state.enabled,
                    disabled,
                    onchange: (e) => setEnabled(e.target.checked),
                }),
                t.label({ htmlFor: uniqueId + "_enabled" }, "启用同步"),
            ),
            t.div(
                { className: "sync-rules-config", hidden: () => !state.enabled },
                t.div(
                    { className: "field sync-rules-query" },
                    t.label({ id: uniqueId + "_query_label" }, "下发查询"),
                    queryEditor,
                    () => {
                        if (/\bselect\s+(?:[\w"]+\.)?\*/i.test(state.query)) {
                            return t.p(
                                { className: "txt-hint txt-sm" },
                                "SELECT * 会下发系统字段。需要控制下发范围时，请列出所需字段。",
                            );
                        }
                    },
                    t.div(
                        {
                            className: "field-help flex flex-wrap gap-5",
                            role: "group",
                            "html-aria-labelledby": uniqueId + "_fields_label",
                        },
                        t.span({ id: uniqueId + "_fields_label" }, "可用字段"),
                        () =>
                            orderedCollectionFields(upsertData.collection.fields)
                                .filter((field) => field.name && !field[toDeleteProp])
                                .map((field) =>
                                    t.button({
                                        type: "button",
                                        className: "label handle",
                                        textContent: field.name,
                                        disabled,
                                        onclick: () => queryEditor.insertText(quoteIdentifier(field.name)),
                                    })
                                ),
                    ),
                    t.p(
                        { className: "field-help" },
                        "用 SELECT 指定同步字段，用 WHERE 限定记录范围。查询需包含 ",
                        t.code(null, "id"),
                        "。",
                    ),
                    t.p(
                        {
                            className: "txt-danger txt-sm",
                            hidden: () => disabled() || !!state.query.trim() || !!state.error,
                        },
                        () =>
                            state.useDefaultQuery
                                ? "请先填写集合名称。"
                                : "请输入同步查询后再保存。",
                    ),
                ),
                t.div(
                    { className: "sync-rules-options" },
                    t.div(
                        { className: "field sync-rules-switch" },
                        t.input({
                            id: uniqueId + "_auto",
                            type: "checkbox",
                            className: "switch sm",
                            checked: () => state.autoSubscribe,
                            disabled,
                            onchange: (e) => {
                                state.error = "";
                                state.autoSubscribe = e.target.checked;
                            },
                        }),
                        t.label(
                            { htmlFor: uniqueId + "_auto" },
                            t.span(null, "自动订阅"),
                            t.small({ className: "txt-hint" }, "客户端连接后自动订阅此集合。"),
                        ),
                    ),
                    t.div(
                        { className: "field" },
                        t.label({ htmlFor: uniqueId + "_priority" }, "同步优先级"),
                        t.select(
                            {
                                id: uniqueId + "_priority",
                                value: () => String(state.priority),
                                disabled,
                                onchange: (e) => {
                                    state.error = "";
                                    state.priority = Number(e.target.value);
                                },
                            },
                            t.option({ value: "0" }, "0 · 最高"),
                            t.option({ value: "1" }, "1 · 高"),
                            t.option({ value: "2" }, "2 · 中"),
                            t.option({ value: "3" }, "3 · 默认"),
                        ),
                    ),
                ),
            ),
            () => state.config?.active ? modelExport(uniqueId) : null,
            t.p(
                {
                    className: "txt-hint txt-sm",
                    role: "status",
                    hidden: () => !state.config?.pending || !!state.config?.error,
                },
                () => state.config?.active ? "发布期间继续使用已生效的规则。" : "规则构建完成后将自动生效。",
            ),
            t.p(
                { className: "txt-hint txt-sm", hidden: () => !state.config?.read_only },
                () => state.config?.read_only,
            ),
            t.p(
                { className: "alert danger", role: "alert", hidden: () => !state.error && !state.config?.error },
                () => state.error || state.config?.error,
            ),
        ),
    );
}
