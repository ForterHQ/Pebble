import { providerNames } from "./fields";

const providers = {
    apple: "ri-apple-fill",
    email: "ri-mail-fill",
    phone: "ri-smartphone-line",
    wechat: "ri-wechat-fill",
    google: "ri-google-fill",
    anonymous: "ri-user-line",
};

const labels = { ...providerNames, apple: "苹果账号" };
const timeZone = Intl.DateTimeFormat().resolvedOptions().timeZone;

export function formatAuthUserTime(value) {
    if (!value) return "—";
    const date = new Date(typeof value === "number" ? value * 1000 : value.replace(" ", "T"));
    if (Number.isNaN(date.getTime())) return "—";
    const pad = n => String(n).padStart(2, "0");
    return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())} ${pad(date.getHours())}:${
        pad(date.getMinutes())
    }:${pad(date.getSeconds())}`;
}

const headings = [
    ["UID", "Pebble 账号的唯一 ID，点击查看账号详情。"],
    ["认证方式", "优先显示最近一次登录使用的有效身份。"],
    ["状态", "账号当前是否允许登录。"],
    ["ProviderUID", "对应认证方式的身份标识。"],
    ["创建时间", `账号创建时间，按 ${timeZone} 显示。`],
    ["最近登录时间", `最近一次成功登录，按 ${timeZone} 显示。`],
    ["操作"],
];

const api = (path = "", options = {}) =>
    app.pb.send("/api/auth/v1/admin/users" + path, { ...options, requestKey: null });

export function authUsersTable(openUser) {
    const state = store({
        search: "",
        provider: "",
        status: "",
        page: 1,
        pages: 0,
        total: 0,
        items: [],
        loading: true,
        error: "",
        updating: "",
    });
    let request = 0;
    let submittedSearch = "";

    async function load(page = state.page) {
        const current = ++request;
        state.loading = true;
        state.error = "";
        try {
            const result = await api("", {
                query: { page, q: submittedSearch, provider: state.provider, status: state.status },
            });
            if (request !== current) return;
            state.page = result.page;
            state.pages = result.total_pages;
            state.total = result.total;
            state.items = result.items;
        } catch (error) {
            if (request === current) state.error = error?.response?.message || "加载认证用户失败，请重试。";
        } finally {
            if (request === current) state.loading = false;
        }
    }

    function changeAccount(row, action) {
        const id = encodeURIComponent(row.id);
        const remove = action === "删除";
        const disable = action === "停用";
        const effect = remove
            ? "账号及其登录凭据将被永久删除。此操作无法撤销。"
            : disable
            ? "账号将无法登录，所有设备上的现有会话都会失效。"
            : "账号将恢复登录权限，用户需要重新登录。";
        app.modals.confirm(
            t.div(
                { className: "auth-account-confirm" },
                t.h5(null, `${action}账号`),
                t.p(
                    { className: "auth-account-confirm-id" },
                    `${row.id} · ${labels[row.provider] || "无有效认证方式"}`,
                ),
                t.p(null, effect),
            ),
            async () => {
                state.updating = row.id;
                try {
                    if (remove) await api(`/${id}`, { method: "DELETE" });
                    else {await api(`/${id}/status`, {
                            method: "POST",
                            body: { status: disable ? "disabled" : "active" },
                        });}
                    app.toasts.success(`账号已${action}`);
                    await load();
                } catch (error) {
                    app.checkApiError(error);
                    return false;
                } finally {
                    state.updating = "";
                }
            },
            null,
            { yesButton: action },
        );
    }

    function filter(label, options, key, icon) {
        return t.div(
            { className: () => state[key] ? "auth-accounts-filter is-active" : "auth-accounts-filter" },
            t.i({ className: `auth-accounts-filter-icon ${icon}`, ariaHidden: "true" }),
            t.select(
                {
                    ariaLabel: label,
                    onchange: event => {
                        state[key] = event.target.value;
                        load(1);
                    },
                },
                ...[["", label], ...options].map(([value, name]) =>
                    t.option({ value, selected: () => state[key] === value }, name)
                ),
            ),
            t.i({ className: "auth-accounts-filter-chevron ri-arrow-down-s-line", ariaHidden: "true" }),
        );
    }

    function clearSearch() {
        state.search = "";
        if (submittedSearch) {
            submittedSearch = "";
            load(1);
        }
    }

    function providerCell(row) {
        if (!row.provider) return "—";
        return t.span(
            { className: "auth-account-provider" },
            t.i({
                className: `auth-account-provider-icon provider-${row.provider} ${providers[row.provider]}`,
                ariaHidden: "true",
            }),
            labels[row.provider],
            row.identity_count > 1
                ? t.span(
                    { className: "auth-account-more", title: `${row.identity_count} 个有效绑定` },
                    `+${row.identity_count - 1}`,
                )
                : null,
        );
    }

    function rowView(row) {
        return t.tr(
            null,
            t.td(
                null,
                t.button({
                    type: "button",
                    className: "auth-account-uid",
                    title: row.id,
                    onclick: () => openUser(row.id),
                }, row.id),
            ),
            t.td(null, providerCell(row)),
            t.td(
                null,
                t.span(
                    { className: `auth-account-status ${row.status === "active" ? "is-active" : ""}` },
                    row.status === "active" ? "正常" : "已停用",
                ),
            ),
            t.td(null, t.span({ className: "auth-account-subject", title: row.provider_uid }, row.provider_uid || "—")),
            t.td({ className: "auth-account-time" }, formatAuthUserTime(row.created)),
            t.td({ className: "auth-account-time" }, formatAuthUserTime(row.last_login_at)),
            t.td(
                null,
                t.div(
                    { className: "auth-account-row-actions" },
                    ...["删除", row.status === "active" ? "停用" : "启用"].map(action =>
                        t.button({
                            type: "button",
                            className: "auth-account-action",
                            disabled: () => !!state.updating,
                            onclick: () => changeAccount(row, action),
                        }, action)
                    ),
                ),
            ),
        );
    }

    function render() {
        return t.section(
            { className: "auth-accounts", ariaLabel: "认证用户" },
            t.div(
                { className: "auth-accounts-tools" },
                t.form(
                    {
                        className: "auth-accounts-search",
                        role: "search",
                        onsubmit: event => {
                            event.preventDefault();
                            submittedSearch = state.search.trim();
                            load(1);
                        },
                    },
                    t.i({ className: "auth-accounts-search-icon ri-search-line", ariaHidden: "true" }),
                    t.input({
                        type: "search",
                        ariaLabel: "搜索认证用户",
                        placeholder: "搜索 UID、昵称或登录标识",
                        maxlength: 250,
                        value: () => state.search,
                        oninput: event => {
                            state.search = event.target.value;
                            if (!state.search) clearSearch();
                        },
                    }),
                    t.button({
                        type: "button",
                        className: "auth-accounts-clear",
                        hidden: () => !state.search,
                        ariaLabel: "清除搜索",
                        title: "清除搜索",
                        onclick: event => {
                            event.currentTarget.form.querySelector("input").focus();
                            clearSearch();
                        },
                    }, t.i({ className: "ri-close-line", ariaHidden: "true" })),
                    t.button({ type: "submit", className: "auth-accounts-submit" }, "搜索"),
                ),
                t.div(
                    { className: "auth-accounts-filters" },
                    filter(
                        "全部认证方式",
                        Object.keys(providers).map(key => [key, labels[key]]),
                        "provider",
                        "ri-shield-user-line",
                    ),
                    filter("全部状态", [["active", "正常"], ["disabled", "已停用"]], "status", "ri-pulse-line"),
                ),
            ),
            t.div(
                { className: "auth-accounts-panel" },
                t.div(
                    { className: "auth-accounts-scroll", tabIndex: 0, role: "region", ariaLabel: "认证用户列表" },
                    t.table(
                        {
                            className: "table auth-accounts-table",
                            ariaBusy: () => state.loading ? "true" : "false",
                        },
                        t.thead(
                            null,
                            t.tr(
                                null,
                                ...headings.map(([label, help]) =>
                                    t.th(
                                        { scope: "col", title: help || "" },
                                        label,
                                    )
                                ),
                            ),
                        ),
                        t.tbody(null, () => {
                            if (state.loading) {
                                return t.tr(
                                    null,
                                    t.td(
                                        {
                                            colspan: headings.length,
                                            className: "auth-account-feedback",
                                            role: "status",
                                        },
                                        "正在加载认证用户…",
                                    ),
                                );
                            }
                            if (state.error) {
                                return t.tr(
                                    null,
                                    t.td(
                                        { colspan: headings.length, className: "auth-account-feedback", role: "alert" },
                                        state.error,
                                        " ",
                                        t.button({
                                            type: "button",
                                            className: "auth-account-action",
                                            onclick: () => load(),
                                        }, "重试"),
                                    ),
                                );
                            }
                            if (!state.items.length) {
                                return t.tr(
                                    null,
                                    t.td(
                                        { colspan: headings.length, className: "auth-account-feedback" },
                                        "没有符合条件的认证用户",
                                    ),
                                );
                            }
                            return state.items.map(rowView);
                        }),
                    ),
                ),
                () =>
                    !state.loading && !state.error && state.total > 0
                        ? t.nav(
                            { className: "auth-accounts-pagination", ariaLabel: "认证用户分页" },
                            t.span(null, `共 ${state.total} 个用户`),
                            t.div(
                                null,
                                t.button({
                                    type: "button",
                                    className: "auth-accounts-page-button",
                                    ariaLabel: "上一页",
                                    disabled: state.page <= 1,
                                    onclick: () => load(state.page - 1),
                                }, t.i({ className: "ri-arrow-left-s-line", ariaHidden: "true" })),
                                t.span(null, `${state.page} / ${state.pages}`),
                                t.button({
                                    type: "button",
                                    className: "auth-accounts-page-button",
                                    ariaLabel: "下一页",
                                    disabled: state.page >= state.pages,
                                    onclick: () => load(state.page + 1),
                                }, t.i({ className: "ri-arrow-right-s-line", ariaHidden: "true" })),
                            ),
                        )
                        : null,
            ),
        );
    }

    return { load, render };
}
