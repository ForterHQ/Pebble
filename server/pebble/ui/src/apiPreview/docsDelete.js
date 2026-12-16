import { httpExamples } from "./httpExamples";
export function docsDelete(collection) {
    const isSuperusersOnly = collection.deleteRule === null;

    const responses = [
        {
            title: 204,
            value: "null",
        },
        {
            title: 400,
            value: `
                {
                  "status": 400,
                  "message": "Failed to delete record. Make sure that the record is not part of a required relation reference.",
                  "data": {}
                }
            `,
        },
    ];
    if (isSuperusersOnly) {
        responses.push({
            title: 403,
            value: `
                {
                  "status": 403,
                  "message": "Only superusers can access this action.",
                  "data": {}
                }
            `,
        });
    }
    responses.push({
        title: 404,
        value: `
            {
              "status": 404,
              "message": "The requested resource wasn't found.",
              "data": {}
            }
        `,
    });

    return t.div(
        { pbEvent: "apiPreviewDelete", className: "content" },
        // description
        t.p(null, `删除一条 ${collection.name} 记录。`),
        httpExamples([
            { method: "DELETE", path: `/api/collections/${collection.name}/records/RECORD_ID`, auth: true },
        ]),
        // api
        t.div({ className: "block m-t-base" }, t.strong(null, "接口详情")),
        t.div(
            { className: "alert danger api-preview-alert" },
            t.span({ className: "label method" }, "DELETE"),
            t.span({ className: "path" }, `/api/collections/${collection.name}/records/`, t.strong(null, ":id")),
            () => {
                if (isSuperusersOnly) {
                    return t.small({ className: "extra" }, "需要在 Authorization:TOKEN 请求头中提供超级用户令牌。");
                }
            },
        ),
        t.table(
            { className: "api-preview-table path-params" },
            t.thead(
                null,
                t.tr(
                    null,
                    t.th({ className: "min-width txt-primary" }, "路径参数"),
                    t.th({ className: "min-width" }, "类型"),
                    t.th(null, "说明"),
                ),
            ),
            t.tbody(
                null,
                t.tr(
                    null,
                    t.td({ className: "min-width" }, "id"),
                    t.td({ className: "min-width" }, t.span({ className: "label" }, "String")),
                    t.td(null, "要删除的记录 ID。"),
                ),
            ),
        ),
        // responses
        t.div({ className: "block m-t-base m-b-sm" }, t.strong(null, "响应示例")),
        app.components.codeBlockTabs({
            tabs: responses,
        }),
    );
}
