import { clientModelExport } from "./clientModelExport";

const ENDPOINT = "/api/sync/v1/admin/environment/schema-diff";
const DEPLOY_ENDPOINT = "/api/sync/v1/admin/environment/schema-deploy";

export function schemaDeploymentDrawer() {
    const state = store({ open: false, loading: false, deploying: false, error: "", diff: null });

    async function open() {
        state.open = true;
        state.loading = true;
        state.error = "";
        try {
            state.diff = await app.pb.send(ENDPOINT, { method: "GET" });
        } catch (err) {
            state.error = err?.response?.message || err?.message || "读取结构差异失败";
        } finally {
            state.loading = false;
        }
    }

    async function deploy() {
        if (!state.diff?.token || state.deploying) return;
        state.deploying = true;
        state.error = "";
        try {
            await app.pb.send(DEPLOY_ENDPOINT, { method: "POST", body: { token: state.diff.token } });
            app.toasts?.success?.("数据库结构已部署到生产环境");
            state.diff = await app.pb.send(ENDPOINT, { method: "GET" });
        } catch (err) {
            state.error = err?.response?.message || err?.message || "部署失败，请重新检查结构差异";
        } finally {
            state.deploying = false;
        }
    }

    return [
        t.button(
            {
                type: "button",
                className: "btn outline block schema-deploy-trigger",
                disabled: () => app.store.environment !== "development",
                title: () =>
                    app.store.environment === "development" ? "比较并部署到生产环境" : "请切换到开发环境发起部署",
                onclick: open,
            },
            t.i({ className: "ri-upload-cloud-2-line", ariaHidden: true }),
            t.span({ textContent: "部署" }),
        ),
        () =>
            state.open
                ? t.div(
                    {
                        className: "schema-deploy-overlay",
                        onclick: (e) => {
                            if (e.target === e.currentTarget) state.open = false;
                        },
                    },
                    t.section(
                        {
                            className: "schema-deploy-drawer",
                            role: "dialog",
                            ariaModal: "true",
                            ariaLabel: "部署",
                        },
                        t.header(
                            { className: "schema-deploy-header" },
                            t.div(
                                null,
                                t.h2(null, "部署"),
                                t.p(
                                    { className: "txt-hint" },
                                    "比较开发环境与生产环境的数据库结构。只部署结构，不复制记录或文件。",
                                ),
                            ),
                            t.button({
                                type: "button",
                                className: "btn circle transparent",
                                title: "关闭",
                                onclick: () => state.open = false,
                            }, t.i({ className: "ri-close-line", ariaHidden: true })),
                        ),
                        t.div(
                            { className: "schema-deploy-content" },
                            () =>
                                state.loading
                                    ? t.div(
                                        { className: "schema-deploy-empty" },
                                        t.span({ className: "loader sm" }),
                                        "正在检查数据库结构…",
                                    )
                                    : null,
                            () => state.error ? t.div({ className: "alert alert-danger" }, state.error) : null,
                            () =>
                                !state.loading && state.diff?.changes?.length === 0
                                    ? t.div(
                                        { className: "schema-deploy-empty" },
                                        t.i({ className: "ri-checkbox-circle-line" }),
                                        t.strong(null, "Development 与 Production 结构一致"),
                                    )
                                    : null,
                            () =>
                                !state.loading && state.diff?.changes?.length
                                    ? t.div(
                                        { className: "schema-deploy-list" },
                                        ...state.diff.changes.map(change =>
                                            t.article(
                                                {
                                                    className: `schema-deploy-change ${
                                                        change.deployable ? "is-deployable" : "is-blocked"
                                                    }`,
                                                },
                                                t.div(
                                                    { className: "schema-deploy-change-top" },
                                                    t.code(null, change.object),
                                                    t.span(
                                                        { className: "schema-deploy-badge" },
                                                        change.deployable ? "可部署" : "需迁移",
                                                    ),
                                                ),
                                                t.strong(null, change.change),
                                                t.p(null, change.detail),
                                                () =>
                                                    change.reason
                                                        ? t.p({ className: "schema-deploy-reason" }, change.reason)
                                                        : null,
                                            )
                                        ),
                                    )
                                    : null,
                        ),
                        t.footer(
                            { className: "schema-deploy-footer" },
                            t.span({ className: "txt-hint" }, () =>
                                state.diff?.changes?.length
                                    ? `共 ${state.diff.changes.length} 项变更`
                                    : "无待部署变更"),
                            t.button({
                                type: "button",
                                className: "btn secondary",
                                onclick: () => state.open = false,
                            }, "取消"),
                            t.button({
                                type: "button",
                                className: () => `btn primary ${state.deploying ? "loading" : ""}`,
                                disabled: () =>
                                    state.loading || state.deploying || !state.diff?.changes?.length
                                    || state.diff?.changes?.some(change => !change.deployable),
                                onclick: deploy,
                            }, "部署"),
                        ),
                    ),
                )
                : null,
        clientModelExport(),
    ];
}
