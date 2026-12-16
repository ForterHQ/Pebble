export function fieldsInfo() {
    return t.div(
        { className: "api-fields-info" },
        t.p(
            null,
            "以逗号分隔的字段列表，用于指定 JSON 响应中要返回的字段（默认返回全部字段）。例如：",
        ),
        app.components.codeBlock({
            value:
                `// return all root level fields and only\n// "relField.someField" from expand\n?fields=*,expand.relField.someField`,
        }),
        t.p(null, "使用 ", t.code(null, "*"), " 匹配指定深度的所有键。"),
        t.p(null, "此外还支持以下字段修饰符："),
        t.ul(
            null,
            t.li(
                null,
                t.code(null, ":excerpt(maxLength, withEllipsis?)"),
                t.br(),
                "返回字段字符串值的简短纯文本版本。例如：",
                t.code(null, "?fields=*,someTextField:excerpt(200,true)"),
            ),
        ),
    );
}
