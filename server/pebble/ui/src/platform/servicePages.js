// Platform pages are part of the Pebble dashboard and use its authenticated API.
function link(label, href) {
    return t.a({ className: "btn secondary", href }, label);
}
function table(headers, rows, empty) {
    return t.div(
        { style: "overflow-x:auto" },
        t.table(
            { className: "table" },
            t.thead(null, t.tr(null, ...headers.map((h) => t.th(null, h)))),
            t.tbody(
                null,
                ...(rows.length
                    ? rows.map((row) => t.tr(null, ...row.map((cell) => t.td(null, cell))))
                    : [t.tr(null, t.td({ colspan: headers.length }, empty || "暂无数据"))]),
            ),
        ),
    );
}
function layout(title, description, tabs, render) {
    app.store.title = title;
    const state = store({ tab: tabs[0] });
    return t.div(
        { className: "page" },
        t.div(
            { className: "page-content full-height" },
            t.header(
                { className: "page-header" },
                t.nav({ className: "breadcrumbs" }, t.div({ className: "breadcrumb-item" }, title)),
            ),
            t.div(
                { className: "wrapper platform-content m-b-base" },
                t.h3(null, title),
                t.p(null, description),
                t.div(
                    { style: "display:flex;gap:8px;flex-wrap:wrap;margin:24px 0" },
                    ...tabs.map((tab) =>
                        t.button({
                            type: "button",
                            className: () => state.tab === tab ? "btn" : "btn secondary",
                            onclick: () => state.tab = tab,
                        }, tab)
                    ),
                ),
                () => render(state.tab),
            ),
        ),
    );
}
function info(text, action, href) {
    return t.div(null, t.p(null, text), action ? link(action, href) : null);
}

export { pageAuthentication } from "./authentication/pageAuthentication";

export function pageStorage() {
    const data = store({ loading: true, settings: null, error: false });
    app.pb.settings.getAll().then((s) => {
        data.settings = s;
        data.loading = false;
    }).catch((err) => {
        data.loading = false;
        data.error = true;
        if (!err.isAbort) app.checkApiError(err);
    });
    return layout("云存储", "使用 Pebble 文件字段存储应用文件，并通过集合规则控制访问。", [
        "存储配置",
        "文件",
        "规则",
        "用量",
    ], (tab) => {
        if (tab === "文件") return info("文件附属于集合记录，可在对应集合中管理。", "打开数据库", "#/collections");
        if (tab === "规则") {
            return info("文件访问受记录权限及文件字段配置约束，请在对应集合中配置。", "管理集合规则", "#/collections");
        }
        if (tab === "用量") return info("文件容量和流量统计尚未实现。");
        if (data.loading) return t.p(null, "正在读取存储配置…");
        if (data.error) return t.p(null, "无法读取存储配置，请检查管理员权限。");
        return t.div(
            null,
            table(["存储方式", "当前状态", "操作"], [[
                "文件存储",
                data.settings?.s3?.enabled ? "S3 兼容存储" : "本地存储",
                link("配置", "#/settings/storage"),
            ]]),
            t.p(
                { className: "txt-hint" },
                "Swift 同步 SDK 目前不传输文件内容；文件上传和下载使用 Pebble 文件接口。",
            ),
        );
    });
}
