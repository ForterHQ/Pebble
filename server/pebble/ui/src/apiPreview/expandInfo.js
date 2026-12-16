export function expandInfo() {
    return t.div(
        { className: "api-expand-info" },
        t.p(null, "自动展开记录关联。例如："),
        app.components.codeBlock({
            value: `?expand=relField1,relField2.subRelField`,
        }),
        t.p(
            null,
            "最多支持展开 6 层嵌套关联。",
            t.br(),
            "展开的关联数据会附加到每条记录的",
            t.code(null, "expand"),
            "属性中（例如：",
            t.code(null, `"expand": {"relField1": {...}, ...}`),
            "）。",
        ),
        t.p(
            null,
            "仅展开当前请求用户有权",
            t.strong(null, "查看权限"),
            "即可查看。",
        ),
    );
}
