import { expandInfo } from "./expandInfo";
import { fieldsInfo } from "./fieldsInfo";
import { httpExamples } from "./httpExamples";

export function docsAuthWithPassword(collection) {
    const identityFields = collection.passwordAuth?.identityFields || [];

    const exampleIdentityLabel = identityFields.length == 0
        ? "NONE"
        : "YOUR_" + identityFields.join("_OR_").toUpperCase();

    const baseDummyRecord = {
        collectionId: collection.id,
        collectionName: collection.name,
    };

    const responses = [
        {
            title: 200,
            value: JSON.stringify(
                {
                    token: "...JWT...",
                    record: Object.assign(baseDummyRecord, app.utils.getDummyFieldsData(collection)),
                },
                null,
                2,
            ),
        },
        {
            title: 400,
            value: `
                {
                  "status": 400,
                  "message": "Failed to authenticate.",
                  "data": {
                    "identity": {
                      "code": "validation_required",
                      "message": "Missing required value."
                    }
                  }
                }
            `,
        },
    ];

    return t.div(
        {
            pbEvent: "apiPreviewAuthWithPassword",
            className: "content",
        },
        // description
        t.p(
            null,
            "使用以下凭证组合进行认证：",
            t.strong(null, identityFields.join("/")),
            "和",
            t.strong(null, "password"),
            "。",
        ),
        httpExamples([
            {
                method: "POST",
                path: `/api/collections/${collection.name}/auth-with-password`,
                body: { identity: exampleIdentityLabel, password: "YOUR_PASSWORD" },
            },
        ]),
        // api
        t.div({ className: "block m-t-base" }, t.strong(null, "接口详情")),
        t.div(
            { className: "alert success api-preview-alert" },
            t.span({ className: "label method" }, "POST"),
            t.span({ className: "path" }, `/api/collections/${collection.name}/auth-with-password`),
        ),
        t.table(
            { className: "api-preview-table body-params" },
            t.thead(
                null,
                t.tr(
                    null,
                    t.th({ className: "min-width txt-primary" }, "正文参数"),
                    t.th({ className: "min-width" }, "类型"),
                    t.th(null, "说明"),
                ),
            ),
            t.tbody(
                null,
                t.tr(
                    null,
                    t.td({ className: "min-width" }, "identity ", t.em(null, "（必填）")),
                    t.td({ className: "min-width" }, t.span({ className: "label" }, "String")),
                    t.td(
                        null,
                        app.utils.sentenize(identityFields.join("\" 或 \""), false),
                        "作为登录凭证。",
                    ),
                ),
                t.tr(
                    null,
                    t.td({ className: "min-width" }, "identityField ", t.em(null, "（可选）")),
                    t.td({ className: "min-width" }, t.span({ className: "label" }, "String")),
                    t.td(
                        null,
                        "存在多个身份字段时，请明确指定用于查找认证记录的字段名称。",
                        t.br(),
                        "留空则自动检测。",
                    ),
                ),
                t.tr(
                    null,
                    t.td({ className: "min-width" }, "password ", t.em(null, "（必填）")),
                    t.td({ className: "min-width" }, t.span({ className: "label" }, "String")),
                    t.td(null, "认证记录的密码。"),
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
