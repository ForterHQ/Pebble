import { exampleRecordBody } from "./docsCreate";
import { expandInfo } from "./expandInfo";
import { fieldsInfo } from "./fieldsInfo";
import { httpExamples } from "./httpExamples";

export function docsUpdate(collection) {
    const isSuperusersOnly = collection.updateRule === null;

    const isAuth = collection.type === "auth";

    const excludedTableFields = isAuth ? ["id", "password", "verified", "email", "emailVisibility"] : ["id"];

    const tableFields =
        collection.fields?.filter((f) =>
            !f.hidden && !f.relationCount && f.type != "autodate" && !excludedTableFields.includes(f.name)
        )
        || [];

    const baseDummyRecord = {
        collectionId: collection.id,
        collectionName: collection.name,
    };

    const responses = [
        {
            title: 200,
            value: JSON.stringify(
                Object.assign(baseDummyRecord, app.utils.getDummyFieldsData(collection)),
                null,
                2,
            ),
        },
        {
            title: 400,
            value: `
                {
                  "status": 400,
                  "message": "Failed to create record.",
                  "data": {
                    "${tableFields.find((f) => !f.primaryKey)?.name || "someField"}": {
                      "code": "validation_required",
                      "message": "Missing required value."
                    }
                  }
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
                  "message": "Only superusers can perform this action.",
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
        { pbEvent: "apiPreviewUpdate", className: "content" },
        // description
        t.p(null, `更新一条现有的 ${collection.name} 记录。`),
        t.p(
            null,
            "请求正文参数可以使用以下格式发送：",
            t.code(null, "application/json"),
            "\" 或 \"",
            t.code(null, "multipart/form-data"),
            ".",
        ),
        t.p(
            null,
            "文件只能通过以下方式上传：",
            t.code(null, "multipart/form-data"),
            "。更多信息和示例请参阅详细的",
            t.a({
                href: "#/help/files",
                target: "_blank",
                rel: "noopener noreferrer",
                textContent: "文件上传与处理文档",
            }),
            ".",
        ),
        t.p(
            null,
            t.em(
                null,
                "修改密码后，当前记录此前签发的所有令牌都会失效。如需保持用户登录状态，请在更新后重新进行认证。",
            ),
        ),
        httpExamples([
            {
                method: "PATCH",
                path: `/api/collections/${collection.name}/records/RECORD_ID`,
                auth: true,
                body: exampleRecordBody(collection, true),
            },
        ]),
        // api
        t.div({ className: "block m-t-base" }, t.strong(null, "接口详情")),
        t.div(
            { className: "alert warning api-preview-alert" },
            t.span({ className: "label method" }, "PATCH"),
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
                    t.td(null, "要更新的记录 ID。"),
                ),
            ),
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
                    t.td({ className: "min-width" }, "expand"),
                    t.td({ className: "min-width" }, t.span({ className: "label" }, "String")),
                    t.td(null, expandInfo()),
                ),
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
            tabs: responses,
        }),
    );
}
