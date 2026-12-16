import "./cloudMethods.css";
import {
    configEditor,
    configFields,
    focusSource,
    readConfig,
    registered,
    triggers,
    versionConfig,
} from "./cloudMethodConfig.js";
import { describeFailure, trialInput, trialPanel, trialState } from "./cloudMethodTrial.js";

const endpoint = "/api/admin/v1/cloud-methods";
const api = (path = "", method = "GET", body) => app.pb.send(endpoint + path, { method, body, requestKey: null });
const dateTime = (value) =>
    value
        ? new Date(typeof value === "number" ? (value < 1e12 ? value * 1000 : value) : value.replace(" ", "T") + "Z")
            .toLocaleString()
        : "—";
const icon = (name) => t.i({ className: name, ariaHidden: "true" });
const errorMessage = (err) => err?.response?.message || err?.message || "操作失败，请重试。";
const runStatus = {
    pending: ["待执行", "muted"],
    running: ["执行中", "info"],
    retrying: ["等待重试", "warning"],
    succeeded: ["成功", "success"],
    failed: ["失败", "failed"],
    canceled: ["已取消", "muted"],
};
const runSources = { trial: "后台试跑", client: "客户端调用", event: "注册事件" };
const releaseActions = { publish: "发布到开发", promote: "发布到生产", activate: "设为生效版本", disable: "停用方法" };

function button(label, onclick, options = {}) {
    const { className = "btn sm secondary", ...attributes } = options;
    return t.button({ type: "button", className, onclick, ...attributes }, label);
}

function status(label, mood) {
    return t.span({ className: `cm-status ${mood}` }, t.i({ ariaHidden: "true" }), label);
}

function sourceDisplay(source, loc) {
    return t.pre(
        { className: "cm-read-code", ariaLabel: "JavaScript 源码" },
        source.split("\n").map((line, i) =>
            t.span(
                { className: i + 1 === loc?.line ? "cm-code-mark" : "", id: `cm-version-line-${i + 1}` },
                t.span({ className: "cm-read-line", ariaHidden: "true" }, i + 1),
                line + "\n",
            )
        ),
    );
}

export function pageCloudMethods() {
    app.store.title = "云方法";
    const production = app.store.environment === "production";
    const environmentLabel = production ? "生产环境" : "开发环境";
    const state = store({
        methods: [],
        catalog: [],
        detail: null,
        editor: null,
        creating: false,
        busy: false,
        loaded: false,
        search: "",
        tab: "config",
        notice: "",
        error: "",
        trial: null,
        runs: [],
        run: null,
        version: null,
        versionLocation: null,
    });

    const path = (name = state.detail?.name) => "/" + encodeURIComponent(name);
    const selectedDraft = () => state.detail?.draft;
    const canTest = () => !!selectedDraft() && !state.editor?.dirty;
    const methodState = (method) =>
        method.activeVersion
            ? status("已发布", "success")
            : method.hasVersions
            ? status("已停用", "muted")
            : status("草稿", "warning");

    async function perform(work, clearNotice = true) {
        if (state.busy) return;
        state.busy = true;
        state.error = "";
        if (clearNotice) state.notice = "";
        try {
            await work();
        } catch (err) {
            state.error = errorMessage(err);
        } finally {
            state.busy = false;
        }
    }

    async function loadMethods() {
        state.methods = (await api()).methods;
        state.loaded = true;
    }

    function showDetail(detail) {
        state.editor = !detail || production ? null : configEditor(detail.draft, detail.name);
        state.trial = detail?.draft ? trialState(detail.draft.config) : null;
        state.run = null;
        state.runs = [];
        state.version = null;
        state.versionLocation = null;
        state.tab = "config";
        state.detail = detail;
    }

    async function select(name) {
        showDetail(await api(path(name)));
    }

    function open(name) {
        if (state.detail?.name === name) return;
        const load = () => perform(() => select(name));
        if (state.editor?.dirty) app.modals.confirm("放弃当前方法未保存的更改？", load);
        else load();
    }

    async function refreshDetail() {
        const [detail] = await Promise.all([api(path()), loadMethods()]);
        state.detail = detail;
    }

    async function save(editor, form, revision = "") {
        if (editor.busy) return;
        editor.busy = true;
        editor.error = "";
        editor.errorField = "";
        editor.location = null;
        const fail = (message, field) => {
            editor.errorField = field;
            throw new Error(message);
        };
        try {
            const config = readConfig(editor, state.catalog, fail);
            const draft = await api(path(editor.name.trim()) + "/draft", "PUT", { revision, config });
            editor.dirty = false;
            return draft;
        } catch (err) {
            const response = err?.response;
            if (response?.code === "INVALID_SCRIPT") {
                editor.errorField = "source";
                editor.location = response.location;
            }
            if (!revision && response?.code === "DRAFT_CHANGED") editor.errorField = "name";
            editor.error = !revision && response?.code === "DRAFT_CHANGED"
                ? "这个方法名已存在，请换一个名称。"
                : errorMessage(err);
            requestAnimationFrame(() => {
                if (editor.errorField === "source") {
                    focusSource(form, editor.location);
                    return;
                }
                const target = editor.errorField
                    ? form.querySelector(`[data-field="${CSS.escape(editor.errorField)}"]`)
                    : form.querySelector("[role=alert]");
                target?.focus();
                target?.scrollIntoView({ block: "nearest" });
            });
        } finally {
            editor.busy = false;
        }
    }

    function create() {
        if (state.creating) return;
        state.creating = true;
        const editor = configEditor();
        const formId = "cm-create-form";
        let confirming = false;
        const drawer = t.div(
            {
                className: "modal cm-drawer",
                role: "dialog",
                ariaModal: "true",
                ariaLabel: "新建云方法",
                onkeydown: (event) => {
                    if (
                        !event.defaultPrevented && event.key === "Escape" && event.target !== drawer
                        && app.modals.getTop() === drawer
                    ) {
                        event.preventDefault();
                        app.modals.close(drawer);
                    }
                },
                onbeforeclose: (_element, force) => {
                    if (force) return;
                    if (editor.busy || confirming) return false;
                    if (!editor.dirty) return;
                    confirming = true;
                    return new Promise((resolve) =>
                        app.modals.confirm("放弃未保存的云方法？", () => {
                            confirming = false;
                            resolve(true);
                        }, () => {
                            confirming = false;
                            resolve(false);
                        }, { yesButton: "放弃", noButton: "继续编辑" })
                    );
                },
                onafterclose: () => {
                    drawer.remove();
                    state.creating = false;
                },
            },
            t.header(
                { className: "modal-header isolated" },
                t.div({ className: "cm-drawer-heading" }, icon("ri-code-box-line"), t.h4(null, "新建云方法")),
                button(icon("ri-close-line"), () => app.modals.close(drawer), {
                    className: "cm-icon-btn",
                    ariaLabel: "关闭",
                    disabled: () => editor.busy,
                }),
            ),
            t.form(
                {
                    id: formId,
                    className: "modal-content",
                    noValidate: true,
                    onsubmit: async (event) => {
                        event.preventDefault();
                        const draft = await save(editor, event.currentTarget);
                        if (!draft || !drawer.isConnected) return;
                        await app.modals.close(drawer);
                        await perform(async () => {
                            state.search = "";
                            await Promise.all([select(draft.name), loadMethods()]);
                            state.tab = "trial";
                            state.notice = "草稿已保存";
                        });
                    },
                },
                t.fieldset(
                    { className: "cm-config-fields", disabled: () => editor.busy },
                    ...configFields(editor, () => state.catalog, true),
                ),
            ),
            t.footer(
                { className: "modal-footer cm-drawer-footer" },
                button("取消", () => app.modals.close(drawer), { disabled: () => editor.busy }),
                t.button({
                    type: "submit",
                    "html-form": formId,
                    className: "btn sm cm-primary",
                    disabled: () => editor.busy,
                }, "保存草稿"),
            ),
        );
        document.body.appendChild(drawer);
        app.modals.open(drawer);
    }

    async function findUsers(model) {
        if (model.looking) return;
        model.looking = true;
        model.userError = "";
        try {
            const query = new URLSearchParams({
                q: model.search.trim(),
                registered: model.config.trigger === registered ? "1" : "0",
            });
            const result = await api("/_test-users?" + query);
            model.users = result.items;
            model.searched = true;
        } catch (err) {
            model.userError = errorMessage(err);
        } finally {
            model.looking = false;
        }
    }

    async function run(model, commit, form) {
        if (!canTest() || model.busy) return;
        if (!model.user) {
            model.userError = "请先选择一个测试用户。";
            form.querySelector("input[type=\"search\"]")?.focus();
            return;
        }
        model.busy = true;
        model.issues = [];
        model.userError = "";
        try {
            const result = await api(path() + "/test", "POST", {
                revision: selectedDraft().revision,
                userId: model.user.id,
                input: trialInput(model),
                commit,
            });
            model.issues = (result.error?.fields || []).map((issue) => ({ ...issue }));
            model.result = result;
        } catch (err) {
            model.result = {
                error: { code: err.response?.code || "REQUEST_FAILED", message: errorMessage(err) },
                elapsedMs: 0,
                writes: 0,
            };
        } finally {
            model.busy = false;
        }
        if (model.issues.length) {
            requestAnimationFrame(() => {
                const first = model.issues[0]?.path;
                const target = first && form.querySelector(`[data-input="${CSS.escape(first)}"]`);
                target?.focus();
                target?.scrollIntoView({ block: "nearest" });
            });
        }
    }

    function release(action, version) {
        const labels = {
            publish: "开发版本已发布",
            promote: "所选版本已发布到生产环境",
            activate: "生效版本已切换",
            disable: "云方法已停用",
        };
        const execute = () =>
            perform(async () => {
                const route = action === "disable" ? "activate" : action;
                const payload = action === "publish" ? { revision: selectedDraft().revision } : { version };
                await api(path() + "/" + route, "POST", payload);
                state.notice = labels[action];
                if (action !== "promote") await refreshDetail();
            });
        if (action === "publish") execute();
        else app.modals.confirm(`确定${releaseActions[action]}？`, execute);
    }

    function confirmDelete() {
        const { name, activeVersion } = state.detail;
        app.modals.confirm(
            t.div(
                { className: "cm-stack" },
                t.h6(null, `删除${environmentLabel}的「${name}」？`),
                t.p(null, "此操作将永久删除该方法的草稿、版本和执行记录。已写入的业务数据会保留。"),
                activeVersion ? t.p(null, "生效版本会立即下线，尚未执行的注册任务将取消。") : null,
            ),
            () =>
                perform(async () => {
                    await api(path(name), "DELETE");
                    showDetail(null);
                    state.methods = state.methods.filter((method) => method.name !== name);
                    state.notice = `已删除「${name}」`;
                    await loadMethods();
                    const next = state.methods[0];
                    if (next) await select(next.name);
                }),
            undefined,
            { yesButton: "确认删除" },
        );
    }

    function switchTab(next) {
        state.tab = next;
        if (next === "runs") refreshRuns();
    }

    function refreshRuns() {
        return perform(async () => {
            state.runs = (await api(path() + "/runs")).runs;
            if (state.run) state.run = state.runs.find(({ id }) => id === state.run.id) || null;
        }, false);
    }

    function openSource(location) {
        if (production) return;
        state.editor.location = location;
        state.tab = "config";
        requestAnimationFrame(() => focusSource(document.querySelector(".cm-method-main") || document, location));
    }

    function viewVersion(id, location = null) {
        return perform(async () => {
            state.version = await api(path() + "/versions/" + encodeURIComponent(id));
            state.versionLocation = location;
            state.tab = "versions";
            if (location) {
                requestAnimationFrame(() =>
                    document.getElementById(`cm-version-line-${location.line}`)?.scrollIntoView({ block: "center" })
                );
            }
        }, false);
    }

    function configPanel() {
        const editor = state.editor;
        if (production || !editor) {
            const config = state.detail?.activeConfig;
            return config
                ? t.div(
                    { className: "cm-stack cm-content" },
                    t.section(
                        { className: "cm-pane" },
                        t.div({ className: "cm-pane-head" }, t.h3(null, "生效配置")),
                        versionConfig(config),
                    ),
                    t.section(
                        { className: "cm-pane" },
                        t.div({ className: "cm-pane-head" }, t.h3(null, "JavaScript")),
                        sourceDisplay(config.source),
                    ),
                )
                : t.p({ className: "cm-empty" }, "当前没有生效版本。");
        }
        return t.form(
            {
                className: "cm-content cm-stack",
                noValidate: true,
                onsubmit: (event) => {
                    event.preventDefault();
                    const form = event.currentTarget;
                    return perform(async () => {
                        const draft = await save(editor, form, selectedDraft()?.revision);
                        if (!draft) return;
                        state.detail.draft = draft;
                        state.trial = trialState(draft.config);
                        state.notice = "草稿已保存";
                        await refreshDetail();
                    });
                },
            },
            t.fieldset(
                { className: "cm-config-fields", disabled: () => state.busy },
                ...configFields(editor, () => state.catalog, false),
            ),
            t.div(
                { className: "cm-actions cm-sticky-save" },
                t.span(
                    { className: "cm-muted" },
                    () => editor.dirty ? "有未保存的更改" : selectedDraft() ? "草稿已保存" : "",
                ),
                t.button({
                    type: "submit",
                    className: "btn sm cm-primary",
                    disabled: () => state.busy || !editor.dirty,
                }, "保存草稿"),
            ),
        );
    }

    function runDetails(run) {
        const [label, mood] = runStatus[run.status] || [run.status, "muted"];
        const hasVersion = state.detail?.versions.some(({ id }) => id === run.version);
        const loc = run.detail.location;
        return t.div(
            { className: "cm-run-detail" },
            t.div({ className: "cm-pane-head" }, t.h4(null, "本次执行"), status(label, mood)),
            t.dl(
                { className: "cm-event-summary" },
                t.dt(null, "用户 ID"),
                t.dd(null, run.userId),
                t.dt(null, "版本"),
                t.dd(null, run.version),
                run.eventId ? [t.dt(null, "事件 ID"), t.dd(null, run.eventId)] : null,
                run.attempts ? [t.dt(null, "执行次数"), t.dd(null, run.attempts)] : null,
                run.nextAttemptAt ? [t.dt(null, "下次重试"), t.dd(null, dateTime(run.nextAttemptAt))] : null,
                run.detail.writeState
                    ? [
                        t.dt(null, "写入"),
                        t.dd(
                            null,
                            `${run.detail.writes} 条 · ${
                                {
                                    committed: "已提交",
                                    rolled_back: "已回滚",
                                    replayed: "复用已提交结果",
                                    no_changes: "无数据写入",
                                }[run.detail.writeState] || "无数据写入"
                            }`,
                        ),
                    ]
                    : null,
            ),
            describeFailure({
                ...run.detail,
                location: loc && (hasVersion || run.version === selectedDraft()?.revision) ? loc : null,
            }, (location) => hasVersion ? viewVersion(run.version, location) : openSource(location)),
            run.detail.error?.fields?.length
                ? t.ul(
                    { className: "cm-field-issues" },
                    run.detail.error.fields.map(({ path, message }) => t.li(null, t.code(null, path), message)),
                )
                : null,
            loc && !hasVersion && run.version !== selectedDraft()?.revision
                ? t.p({ className: "cm-muted" }, `源码第 ${loc.line} 行，第 ${loc.column} 列`)
                : null,
        );
    }

    function runsPanel() {
        return t.div(
            { className: "cm-content" },
            t.section(
                { className: "cm-pane" },
                t.div(
                    { className: "cm-pane-head" },
                    t.h3(null, "执行记录"),
                    button("刷新", refreshRuns, { disabled: () => state.busy }),
                ),
                () =>
                    state.runs.length
                        ? t.div(
                            { className: "cm-table-scroll" },
                            t.table(
                                { className: "cm-table cm-run-table" },
                                t.thead(
                                    null,
                                    t.tr(
                                        null,
                                        ...["执行时间", "来源", "结果", "耗时"].map((text) => t.th(null, text)),
                                        t.th(),
                                    ),
                                ),
                                t.tbody(
                                    null,
                                    state.runs.map((run) => {
                                        const [label, mood] = runStatus[run.status] || [run.status, "muted"];
                                        return t.tr(
                                            null,
                                            t.td(null, dateTime(run.createdAt)),
                                            t.td(null, runSources[run.source]),
                                            t.td(null, status(label, mood)),
                                            t.td(
                                                null,
                                                run.detail.elapsedMs == null ? "—" : run.detail.elapsedMs + " ms",
                                            ),
                                            t.td(
                                                null,
                                                button("详情", () => state.run = run, {
                                                    ariaLabel: `查看执行详情 ${dateTime(run.createdAt)}`,
                                                }),
                                            ),
                                        );
                                    }),
                                ),
                            ),
                        )
                        : t.p({ className: "cm-empty" }, () => state.busy ? "正在读取执行记录…" : "暂无执行记录。"),
                () => state.run ? runDetails(state.run) : null,
            ),
        );
    }

    function versionsPanel() {
        return t.div(
            { className: "cm-content cm-stack" },
            t.section(
                { className: "cm-pane" },
                t.div(
                    { className: "cm-pane-head" },
                    t.h3(null, "版本与发布"),
                    t.div(
                        { className: "cm-actions" },
                        production ? null : button("发布到开发", () => release("publish"), {
                            className: "btn sm cm-primary",
                            disabled: () =>
                                state.busy || !selectedDraft() || state.editor?.dirty
                                || selectedDraft().revision === state.detail?.activeVersion,
                        }),
                        () =>
                            state.detail?.activeVersion
                                ? button("停用方法", () => release("disable", ""), { disabled: () => state.busy })
                                : null,
                    ),
                ),
                () =>
                    state.detail?.versions.length
                        ? t.div(
                            { className: "cm-version-list" },
                            state.detail.versions.map((version) =>
                                t.div(
                                    { className: "cm-version-row" },
                                    t.div(
                                        null,
                                        t.code(null, version.id),
                                        t.small({ className: "cm-muted" }, dateTime(version.created)),
                                    ),
                                    version.id === state.detail?.activeVersion ? status("生效中", "success") : null,
                                    t.div(
                                        { className: "cm-actions" },
                                        button("查看", () => viewVersion(version.id)),
                                        version.id === state.detail?.activeVersion
                                            ? null
                                            : button("设为生效版本", () => release("activate", version.id)),
                                        production ? null : button("发布到生产", () => release("promote", version.id)),
                                    ),
                                )
                            ),
                        )
                        : t.p({ className: "cm-empty" }, "暂无发布版本。"),
                () =>
                    state.detail?.events.length
                        ? t.details(
                            { className: "cm-release-history" },
                            t.summary(null, "发布记录"),
                            t.ul(
                                null,
                                state.detail.events.map((event) =>
                                    t.li(
                                        null,
                                        dateTime(event.created) + " · " + (releaseActions[event.action] || event.action)
                                            + " · " + (event.version || "停用"),
                                    )
                                ),
                            ),
                        )
                        : null,
            ),
            () =>
                state.version
                    ? t.section(
                        { className: "cm-pane cm-stack" },
                        t.div({ className: "cm-pane-head" }, t.h3(null, "版本详情"), t.code(null, state.version.id)),
                        state.version.config.description ? t.p(null, state.version.config.description) : null,
                        versionConfig(state.version.config),
                        sourceDisplay(state.version.config.source, state.versionLocation),
                    )
                    : null,
        );
    }

    function detailPanel() {
        if (!state.detail) {
            return t.div(
                { className: "cm-empty cm-detail-empty" },
                icon("ri-code-box-line"),
                t.h3(null, "选择一个云方法"),
                t.p(null, production ? "在左侧查看方法及生产版本。" : "或点「新建云方法」开始配置。"),
            );
        }
        const tabs = [
            ["config", "配置", "ri-equalizer-2-line"],
            ...(!production ? [["trial", "试跑", "ri-play-circle-line"]] : []),
            ["runs", "执行记录", "ri-pulse-line"],
            ["versions", "版本", "ri-git-branch-line"],
        ];
        return t.div(
            { className: "cm-detail" },
            t.header(
                { className: "cm-detail-head" },
                t.div(
                    { className: "cm-method-mark" },
                    icon(() =>
                        (triggers[selectedDraft()?.config?.trigger || state.detail?.activeConfig?.trigger]
                            || triggers.client).icon
                    ),
                ),
                t.div(
                    { className: "cm-detail-title" },
                    t.div(
                        null,
                        t.h2(null, () => state.detail?.name),
                        () =>
                            state.detail
                            && methodState({ ...state.detail, hasVersions: state.detail.versions.length > 0 }),
                    ),
                    () => {
                        const description = selectedDraft()?.config.description
                            || state.detail?.activeConfig?.description;
                        return description ? t.p(null, description) : null;
                    },
                    t.div(
                        { className: "cm-meta" },
                        t.span(
                            null,
                            () =>
                                triggers[selectedDraft()?.config?.trigger || state.detail?.activeConfig?.trigger]?.label
                                || "触发方式待配置",
                        ),
                        () => {
                            const active = state.detail?.activeConfig;
                            const version = state.detail?.activeVersion;
                            const draftTrigger = selectedDraft()?.config.trigger;
                            return version
                                ? t.span(
                                    null,
                                    "生效版本 ",
                                    t.code(null, version.slice(0, 8)),
                                    active && draftTrigger && active.trigger !== draftTrigger
                                        ? " · " + triggers[active.trigger]?.label
                                        : "",
                                )
                                : null;
                        },
                    ),
                ),
                button([icon("ri-delete-bin-line"), "删除云方法"], confirmDelete, {
                    className: "btn sm outline danger cm-delete-method",
                    disabled: () => state.busy || state.trial?.busy || state.editor?.busy,
                }),
            ),
            t.nav(
                { className: "cm-tabs", ariaLabel: "云方法详情" },
                tabs.map(([key, label, glyph]) =>
                    t.button(
                        {
                            type: "button",
                            className: () => state.tab === key ? "active" : "",
                            ariaCurrent: () => state.tab === key ? "page" : undefined,
                            disabled: () => state.busy || state.trial?.busy,
                            onclick: () => switchTab(key),
                        },
                        icon(glyph),
                        label,
                    )
                ),
            ),
            () => {
                if (state.tab === "runs") return runsPanel();
                if (state.tab === "versions") return versionsPanel();
                if (state.tab === "trial") {
                    return state.trial
                        ? t.div(
                            { className: "cm-content" },
                            trialPanel(state.trial, { ready: canTest, run, findUsers, openSource }),
                        )
                        : t.p({ className: "cm-empty" }, "保存草稿后即可试跑。");
                }
                return configPanel();
            },
        );
    }

    function listPanel() {
        const nameMatches = (method, value) =>
            !value || (method.name + " " + method.description).toLowerCase().includes(value);
        return t.aside(
            { className: "cm-method-list", ariaLabel: "云方法列表" },
            t.div(
                { className: "cm-search" },
                icon("ri-search-line"),
                t.input({
                    type: "search",
                    ariaLabel: "搜索云方法",
                    placeholder: "搜索方法",
                    value: () => state.search,
                    oninput: (event) => state.search = event.target.value,
                }),
            ),
            () => {
                const found = state.methods.filter((method) => nameMatches(method, state.search.trim().toLowerCase()));
                if (!found.length) {
                    return t.p(
                        { className: "cm-empty-inline cm-muted" },
                        !state.loaded ? "正在加载…" : state.search ? "没有匹配的方法。" : "暂无云方法。",
                    );
                }
                return t.nav(
                    null,
                    found.map((method) =>
                        t.button(
                            {
                                type: "button",
                                className: () =>
                                    "cm-method-row" + (state.detail?.name === method.name ? " active" : ""),
                                ariaCurrent: () => state.detail?.name === method.name ? "true" : undefined,
                                disabled: () => state.busy || state.trial?.busy,
                                onclick: () => open(method.name),
                            },
                            icon((triggers[method.trigger] || triggers.client).icon),
                            t.span(
                                { className: "cm-method-row-label" },
                                t.strong(null, method.name),
                                t.small(null, triggers[method.trigger]?.label || "触发方式待配置"),
                            ),
                            methodState(method),
                        )
                    ),
                );
            },
        );
    }

    perform(async () => {
        await Promise.all([
            loadMethods(),
            !production ? api("/_collections").then((rows) => state.catalog = rows) : null,
        ]);
        if (state.methods.length) await select(state.methods[0].name);
    });

    return t.div(
        { className: "page cm-page" },
        t.div(
            { className: "page-content full-height", inert: () => state.creating },
            t.div(
                { className: "cm-workspace" },
                t.header(
                    { className: "cm-page-heading" },
                    t.div(null, t.h1(null, "云方法"), status(environmentLabel, production ? "warning" : "info")),
                    t.div(
                        { className: "cm-actions" },
                        t.a(
                            { className: "btn secondary", href: "#/platform/functions/guide" },
                            icon("ri-book-open-line"),
                            "开发手册",
                        ),
                        production
                            ? null
                            : button([icon("ri-add-line"), "新建云方法"], create, {
                                className: "btn cm-primary",
                                disabled: () => state.creating || state.busy || state.trial?.busy,
                            }),
                    ),
                ),
                () => state.error ? t.p({ className: "cm-message error", role: "alert" }, state.error) : null,
                () => state.notice ? t.p({ className: "cm-message success", role: "status" }, state.notice) : null,
                t.div({ className: "cm-layout" }, listPanel(), t.main({ className: "cm-method-main" }, detailPanel)),
            ),
        ),
    );
}
