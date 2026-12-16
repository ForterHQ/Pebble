import { expandInfo } from "./expandInfo";
import { fieldsInfo } from "./fieldsInfo";
import { filterSyntax } from "./filterSyntax";
import { httpExamples } from "./httpExamples";

export function docsList(collection) {
    const isSuperusersOnly = collection.listRule === null;

    const baseDummyRecord = {
        collectionId: collection.id,
        collectionName: collection.name,
    };

    const responses = [
        {
            title: 200,
            value: JSON.stringify(
                {
                    page: 1,
                    perPage: 30,
                    totalPages: 1,
                    totalItems: 2,
                    items: [
                        Object.assign(baseDummyRecord, app.utils.getDummyFieldsData(collection)),
                        Object.assign(baseDummyRecord, app.utils.getDummyFieldsData(collection)),
                    ],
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
                  "message": "Something went wrong while processing your request.",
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

    return t.div(
        { pbEvent: "apiPreviewList", className: "content" },
        // description
        t.p(null, `获取分页的 ${collection.name} 记录列表，并支持排序和筛选。`),
        httpExamples([
            { path: `/api/collections/${collection.name}/records?page=1&perPage=50&sort=id`, auth: true },
        ]),
        // api
        t.div({ className: "block m-t-base" }, t.strong(null, "接口详情")),
        t.div(
            { className: "alert info api-preview-alert" },
            t.span({ className: "label method" }, "GET"),
            t.span({ className: "path" }, `/api/collections/${collection.name}/records`),
            () => {
                if (isSuperusersOnly) {
                    return t.small({ className: "extra" }, "需要在 Authorization:TOKEN 请求头中提供超级用户令牌。");
                }
            },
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
                    t.td({ className: "min-width" }, "page"),
                    t.td({ className: "min-width" }, t.span({ className: "label" }, "Number")),
                    t.td(null, "分页列表的页码（即偏移页，默认为 1）。"),
                ),
                t.tr(
                    null,
                    t.td({ className: "min-width" }, "perPage"),
                    t.td({ className: "min-width" }, t.span({ className: "label" }, "Number")),
                    t.td(null, "指定每页返回的最大记录数（默认为 30）。"),
                ),
                t.tr(
                    null,
                    t.td({ className: "min-width" }, "sort"),
                    t.td({ className: "min-width" }, t.span({ className: "label" }, "String")),
                    t.td(
                        null,
                        t.p(
                            null,
                            "指定记录的排序字段。",
                            t.br(),
                            "在属性前添加 - 或 +（默认）可分别按降序或升序排列。",
                        ),
                        t.p(
                            null,
                            "例如：",
                            app.components.codeBlock({
                                value: `// 按 created 降序、按 id 升序\n?sort=-created,id`,
                            }),
                        ),
                        t.p(
                            null,
                            "除集合中未隐藏的字段外，还可以使用以下特殊排序字段：",
                            t.code(null, "@random"),
                            " ",
                            t.code({ hidden: () => collection.type == "view" }, "@rowid"),
                            ".",
                        ),
                    ),
                ),
                t.tr(
                    null,
                    t.td({ className: "min-width" }, "filter"),
                    t.td({ className: "min-width" }, t.span({ className: "label" }, "String")),
                    t.td(
                        null,
                        t.p(null, "筛选返回的记录。例如："),
                        app.components.codeBlock({
                            value: `?filter=(id='abc' && created>'2022-01-01')`,
                            footnote: "所有查询参数都必须进行 URL 编码（SDK 会自动处理）。",
                        }),
                        filterSyntax(),
                    ),
                ),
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
                t.tr(
                    null,
                    t.td({ className: "min-width" }, "skipTotal"),
                    t.td({ className: "min-width" }, t.span({ className: "label" }, "Boolean")),
                    t.td(
                        null,
                        t.p(
                            null,
                            "设为",
                            t.code(null, "1/true"),
                            "将跳过总数查询，响应中的",
                            t.code(null, "totalItems"),
                            "和",
                            t.code(null, "totalPages"),
                            "的值均为 -1。",
                        ),
                        t.p(
                            null,
                            "当不需要总数统计或使用游标分页时，此选项可以显著提升查询速度。",
                            "出于性能考虑，该选项在以下 SDK 方法中默认开启：",
                            t.code(null, "getFirstListItem()"),
                            "和",
                            t.code(null, "getFullList()"),
                            " SDK 方法中默认开启。",
                        ),
                    ),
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
