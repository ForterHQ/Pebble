import { exampleRecordBody } from "./docsCreate";
import { httpExamples } from "./httpExamples";
export function docsBatch(collection) {
    const baseDummyRecord = {
        collectionId: collection.id,
        collectionName: collection.name,
    };

    const responses = [
        {
            title: 200,
            value: JSON.stringify(
                [
                    {
                        status: 200,
                        body: Object.assign(baseDummyRecord, app.utils.getDummyFieldsData(collection)),
                    },
                    {
                        status: 200,
                        body: Object.assign(baseDummyRecord, app.utils.getDummyFieldsData(collection)),
                    },
                ],
                null,
                2,
            ),
        },
        {
            title: 400,
            value: `
                {
                  "status": 400,
                  "message": "Batch transaction failed.",
                  "data": {
                    "requests": {
                      "1": {
                        "code": "batch_request_failed",
                        "message": "Batch request failed.",
                        "response": {
                          "status": 400,
                          "message": "Failed to create record.",
                          "data": {
                            "id": {
                              "code": "validation_min_text_constraint",
                              "message": "Must be at least 3 character(s).",
                              "params": { "min": 3 }
                            }
                          }
                        }
                      }
                    }
                  }
                }
            `,
        },
        {
            title: 403,
            value: `
                {
                  "status": 403,
                  "message": "Batch requests are not allowed.",
                  "data": {}
                }
            `,
        },
    ];

    return t.div(
        { pbEvent: "apiPreviewBatch", className: "content" },
        // description
        t.p(null, `在单个请求中以事务方式批量创建、更新、插入或更新、删除多条记录。`),
        t.div(
            { className: "alert warning" },
            t.p(
                { className: "txt-bold" },
                "批量 Web API 需要在以下位置手动启用并配置：",
                t.a({
                    href: "#/settings",
                    target: "_blank",
                    title: "在新标签页中打开",
                    textContent: "应用设置",
                }),
                "。",
            ),
            t.p(
                null,
                "此接口会在单个数据库事务中处理所有请求。若配置不当，可能降低应用性能。建议限制处理数量和请求正文大小，并避免通过缓慢的 S3 网络上传大文件，或调用响应缓慢的外部 API。",
            ),
        ),
        httpExamples([
            {
                method: "POST",
                path: "/api/batch",
                auth: true,
                body: {
                    requests: [
                        {
                            method: "POST",
                            url: `/api/collections/${collection.name}/records`,
                            body: exampleRecordBody(collection),
                        },
                    ],
                },
            },
        ]),
        // api
        t.div({ className: "block m-t-sm" }, t.strong(null, "接口详情")),
        t.div(
            { className: "alert success api-preview-alert" },
            t.span({ className: "label method" }, "POST"),
            t.span({ className: "path" }, "/api/batch"),
        ),
        t.p(
            null,
            "请求只接受一个必填的",
            t.code(null, "requests: Array<Request>"),
            "参数，用于指定要处理的批量请求列表。",
        ),
        t.p(
            null,
            "使用官方 SDK 时，SDK 服务会自动构造批量请求。",
        ),
        t.p(null, "不使用 SDK 时，批量请求支持以下操作："),
        t.ul(
            null,
            t.li(null, "创建记录：", t.code(null, "POST /api/collections/{collection}/records")),
            t.li(null, "更新记录：", t.code(null, "PATCH /api/collections/{collection}/records")),
            t.li(
                null,
                "插入或更新记录：",
                t.code(null, "PUT /api/collections/{collection}/records"),
                t.br(),
                t.small({ className: "txt-hint" }, "（请求正文必须包含 id 字段）"),
            ),
            t.li(null, "删除记录：", t.code(null, "DELETE /api/collections/{collection}/records/{id}")),
        ),
        t.p(null, "每项批量操作", t.em(null, "请求"), "包含以下属性："),
        t.ul(
            null,
            t.li(null, t.code(null, "url"), t.em(null, "（可以包含查询参数）")),
            t.li(null, t.code(null, "method"), t.em(null, "（GET、POST、PUT、PATCH、DELETE）")),
            t.li(
                null,
                t.code(null, "headers"),
                t.br(),
                t.em(
                    null,
                    "（目前不支持为每个请求单独设置 Authorization 请求头，批量请求共用同一认证状态。）",
                ),
            ),
            t.li(
                null,
                t.code(null, "body"),
                t.br(),
                "当批量请求以",
                t.code(null, "multipart/form-data"),
                "格式提交时，请求正文应包含 id 字段。其他批量操作字段应以序列化 JSON 的形式放在",
                t.code(null, "@jsonPayload"),
                "字段和文件键名必须符合以下格式：",
                t.code(null, "requests.N.fileField"),
                "\" 或 \"",
                t.code(null, "requests[N].fileField"),
                ".",
                t.br(),
                "官方 SDK 会自动处理此过程。若你希望手动构造 JS",
                t.code(null, "FormData"),
                "请求正文可能如下所示：",
                app.components.codeBlock({
                    className: "m-t-10",
                    value: `
                        const batchBody = new FormData();

                        batchBody.append("@jsonPayload", JSON.stringify({
                          requests: [
                            // 创建
                            {
                              url: "/api/collections/users/records?expand=someRelField",
                              method: "POST",
                              body: { someField: "test1" }
                            },
                            // 更新
                            {
                              url: "/api/collections/users/records/RECORD_ID",
                              method: "PATCH",
                              body: { someField: "test2" }
                            }
                          ]
                        }))

                        // 将文件绑定到第一个请求
                        batchBody.append("requests.0.someFileField", new File(...))

                        // 将文件绑定到第二个请求
                        batchBody.append("requests.1.someFileField", new File(...))
                    `,
                }),
            ),
        ),
        // responses
        t.div({ className: "block m-t-base m-b-sm" }, t.strong(null, "响应示例")),
        app.components.codeBlockTabs({
            tabs: responses,
        }),
    );
}
