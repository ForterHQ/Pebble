import { expandInfo } from "./expandInfo";
import { fieldsInfo } from "./fieldsInfo";
import { filterSyntax } from "./filterSyntax";
import { httpExamples } from "./httpExamples";

export function docsCreate(collection) {
    const isSuperusersOnly = collection.createRule === null;

    const isAuth = collection.type === "auth";

    const excludedTableFields = isAuth ? ["password", "verified", "email", "emailVisibility"] : [];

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
                    "${isAuth ? "email" : tableFields.find((f) => !f.primaryKey)?.name || "someField"}": {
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

    return t.div(
        { pbEvent: "apiPreviewCreate", className: "content" },
        // description
        t.p(null, `创建一条新的 ${collection.name} 记录。`),
        t.p(
            null,
            "请求正文参数可以使用以下格式发送：",
            t.code(null, "application/json"),
            "或",
            t.code(null, "multipart/form-data"),
            "。",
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
            "。",
        ),
        httpExamples([
            {
                method: "POST",
                path: `/api/collections/${collection.name}/records`,
                auth: true,
                body: exampleRecordBody(collection),
            },
            ...(isAuth
                ? [{
                    label: "可选：向新账号申请邮箱验证",
                    method: "POST",
                    path: `/api/collections/${collection.name}/request-verification`,
                    body: { email: "test@example.com" },
                }]
                : []),
        ]),
        // api
        t.div({ className: "block m-t-base" }, t.strong(null, "接口详情")),
        t.div(
            { className: "alert success api-preview-alert" },
            t.span({ className: "label method" }, "POST"),
            t.span({ className: "path" }, `/api/collections/${collection.name}/records`),
            () => {
                if (isSuperusersOnly) {
                    return t.small({ className: "extra" }, "需要在 Authorization:TOKEN 请求头中提供超级用户令牌。");
                }
            },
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
                () => {
                    if (!isAuth) {
                        return;
                    }

                    return [
                        t.tr(
                            null,
                            t.th(
                                { colSpan: 99 },
                                "认证专用字段",
                            ),
                        ),
                        t.tr(
                            null,
                            t.td(
                                { className: "min-width" },
                                "email ",
                                () => {
                                    if (collection.fields?.find((f) => f.name == "email")?.required) {
                                        return t.em(null, "（必填）");
                                    }
                                    return t.em(null, "（可选）");
                                },
                            ),
                            t.td({ className: "min-width" }, t.span({ className: "label" }, "String")),
                            t.td(null, "认证记录的邮箱地址。"),
                        ),
                        t.tr(
                            null,
                            t.td(
                                { className: "min-width" },
                                "emailVisibility ",
                                () => {
                                    if (collection.fields?.find((f) => f.name == "emailVisibility")?.required) {
                                        return t.em(null, "（必填）");
                                    }
                                    return t.em(null, "（可选）");
                                },
                            ),
                            t.td({ className: "min-width" }, t.span({ className: "label" }, "Boolean")),
                            t.td(
                                null,
                                "获取记录数据时是否显示认证记录的邮箱地址。",
                                t.br(),
                                "超级用户和记录所有者始终可以查看邮箱地址。",
                            ),
                        ),
                        t.tr(
                            null,
                            t.td(
                                { className: "min-width" },
                                "password ",
                                t.em(null, "（必填）"),
                            ),
                            t.td({ className: "min-width" }, t.span({ className: "label" }, "String")),
                            t.td(null, "认证记录的密码。"),
                        ),
                        t.tr(
                            null,
                            t.td(
                                { className: "min-width" },
                                "passwordConfirm ",
                                t.em(null, "（必填）"),
                            ),
                            t.td({ className: "min-width" }, t.span({ className: "label" }, "String")),
                            t.td(null, "再次输入认证记录的密码以确认。"),
                        ),
                        t.tr(
                            null,
                            t.td(
                                { className: "min-width" },
                                "verified ",
                                t.em(null, "（可选）"),
                            ),
                            t.td({ className: "min-width" }, t.span({ className: "label" }, "String")),
                            t.td(
                                null,
                                t.p(null, "表示认证记录是否已验证。"),
                                t.p(
                                    null,
                                    "此字段仅限超级用户或具有“管理”权限的认证记录设置。",
                                ),
                            ),
                        ),
                        t.tr(
                            null,
                            t.th(
                                { colSpan: 99 },
                                "其他字段",
                            ),
                        ),
                    ];
                },
                () => {
                    return tableFields.map((f) => {
                        return t.tr(
                            null,
                            t.td(
                                { className: "min-width" },
                                f.name,
                                t.em(null, f.required && !f.autogeneratePattern ? "（必填）" : "（可选）"),
                            ),
                            t.td(
                                { className: "min-width" },
                                t.span(
                                    { className: "label" },
                                    () => {
                                        const dummyData = app.fieldTypes[f.type]?.dummyData(f, true);
                                        const dummyDataType = typeof dummyData;

                                        if (f.type == "file") return "File";
                                        if (dummyDataType === "string") return "String";
                                        if (dummyDataType == "number") return "Number";
                                        if (dummyDataType == "bool") return "Boolean";
                                        if (Array.isArray(dummyData)) return "Array";
                                        if (app.utils.isObject(dummyData)) return "Object";

                                        return "Mixed";
                                    },
                                ),
                            ),
                            t.td(
                                null,
                                t.code(null, f.type),
                                "字段类型的值。",
                                t.br(),
                                t.small(
                                    { className: "txt-hint" },
                                    "更多详情请参阅",
                                    t.a({
                                        href: "#/help/fields",
                                        target: "_blank",
                                        rel: "noopener noreferrer",
                                        textContent: "字段文档",
                                    }),
                                    ".",
                                ),
                            ),
                        );
                    });
                },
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

export function exampleRecordBody(collection, forUpdate = false) {
    const payload = app.utils.getDummyFieldsData(collection, true);
    delete payload.id;
    for (const { name, type } of collection.fields || []) {
        if (type === "file" || typeof payload[name] === "string" && payload[name].startsWith("[[")) {
            delete payload[name];
        }
    }
    if (collection.type === "auth") {
        delete payload.verified;
        if (forUpdate) {
            delete payload.email;
            payload.oldPassword = "CURRENT_PASSWORD";
        }
        payload.password = "EXAMPLE_PASSWORD";
        payload.passwordConfirm = "EXAMPLE_PASSWORD";
    }
    return payload;
}
