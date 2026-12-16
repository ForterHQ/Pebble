import { fieldsInfo } from "./fieldsInfo";
import { httpExamples } from "./httpExamples";

export function docsListAuthMethods(collection) {
    const data = store({
        isLoading: false,
        authMethods: [],
        get responses() {
            return [
                {
                    title: 200,
                    value: data.isLoading ? "..." : JSON.stringify(data.authMethods, null, 2),
                },
                {
                    title: 404,
                    value: `
                        {
                          "status": 404,
                          "message": "Missing collection context.",
                          "data": {}
                        }
                    `,
                },
            ];
        },
    });

    async function listAuthMethods() {
        data.isLoading = true;

        try {
            data.authMethods = await app.pb.collection(collection.name).listAuthMethods();
            data.isLoading = false;
        } catch (err) {
            if (!err?.isAbort) {
                app.checkApiError(err);
                data.isLoading = false;
            }
        }
    }

    return t.div(
        {
            pbEvent: "apiPreviewListAuthMethods",
            className: "content",
            onmount: () => {
                listAuthMethods();
            },
        },
        // description
        t.p(null, `返回${collection.name}集合允许使用的公开认证方式列表。`),
        httpExamples([
            { path: `/api/collections/${collection.name}/auth-methods` },
        ]),
        // api
        t.div({ className: "block m-t-base" }, t.strong(null, "接口详情")),
        t.div(
            { className: "alert info api-preview-alert" },
            t.span({ className: "label method" }, "GET"),
            t.span({ className: "path" }, `/api/collections/${collection.name}/auth-methods`),
        ),
        t.table(
            { className: "api-preview-table query-params" },
            t.thead(
                null,
                t.tr(
                    null,
                    t.th({ className: "min-width txt-primary" }, "?查询参数"),
                    t.th({ className: "min-width" }, "类型"),
                    t.th(null, "说明"),
                ),
            ),
            t.tbody(
                null,
                t.tr(
                    null,
                    t.td({ className: "min-width" }, "fields"),
                    t.td({ className: "min-width" }, t.span({ className: "label" }, "String")),
                    t.td(null, fieldsInfo()),
                ),
            ),
        ),
        // responses
        t.div({ className: "block m-t-base m-b-sm" }, t.strong(null, "响应示例")),
        app.components.codeBlockTabs({
            tabs: () => data.responses,
        }),
    );
}
