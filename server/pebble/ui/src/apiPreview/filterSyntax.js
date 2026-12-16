export function filterSyntax() {
    const data = store({
        show: false,
    });

    return t.div(
        { className: "filter-details m-t-10" },
        t.button(
            {
                type: "button",
                className: "btn secondary sm",
                onclick: () => data.show = !data.show,
            },
            () => {
                if (data.show) {
                    return [
                        t.span({ className: "txt" }, "收起详情"),
                        t.i({ className: "ri-arrow-up-s-line", ariaHidden: true }),
                    ];
                }

                return [
                    t.span({ className: "txt" }, "展开详情"),
                    t.i({ className: "ri-arrow-down-s-line", ariaHidden: true }),
                ];
            },
        ),
        app.components.slide(
            () => data.show,
            t.div(
                { className: "block p-t-5" },
                t.p(
                    null,
                    "筛选表达式遵循以下格式：",
                    t.code(
                        null,
                        t.span({ className: "txt-success" }, "OPERAND"),
                        t.span({ className: "txt-danger" }, " OPERATOR "),
                        t.span({ className: "txt-success" }, "OPERAND"),
                    ),
                    "”，其中：",
                ),
                t.ul(
                    null,
                    t.li(
                        null,
                        t.span({ className: "txt-code txt-success" }, "OPERAND"),
                        "可以是上述字段字面值、函数、字符串（单引号或双引号）、数字、null、true 或 false。",
                    ),
                    t.li(
                        null,
                        t.span({ className: "txt-code txt-danger" }, "OPERATOR"),
                        "可选值如下：",
                        t.ul(
                            null,
                            t.li(null, t.code({ className: "filter-op" }, "="), "等于"),
                            t.li(null, t.code({ className: "filter-op" }, "!="), "不等于"),
                            t.li(null, t.code({ className: "filter-op" }, ">"), "大于"),
                            t.li(null, t.code({ className: "filter-op" }, ">="), "大于或等于"),
                            t.li(null, t.code({ className: "filter-op" }, "<"), "小于"),
                            t.li(null, t.code({ className: "filter-op" }, "<="), "小于或等于"),
                            t.li(
                                null,
                                t.code({ className: "filter-op" }, "~"),
                                "包含",
                                t.div(
                                    { className: "txt-sm txt-hint" },
                                    t.em(
                                        null,
                                        "（若未显式设置，会自动在右侧字符串操作数两侧添加 % 通配符）",
                                    ),
                                ),
                            ),
                            t.li(
                                null,
                                t.code({ className: "filter-op" }, "!~"),
                                "不包含",
                                t.div(
                                    { className: "txt-sm txt-hint" },
                                    t.em(
                                        null,
                                        "(auto wraps the right string OPERAND in a \"%\" for wildcard match if not explicitly set)",
                                    ),
                                ),
                            ),
                            // any/at-least-one-of
                            t.li(
                                null,
                                t.code({ className: "filter-op" }, "?="),
                                t.span({ className: "txt-hint" }, " 任意/至少一个"),
                                "等于",
                            ),
                            t.li(
                                null,
                                t.code({ className: "filter-op" }, "?!="),
                                t.span({ className: "txt-hint" }, " 任意/至少一个"),
                                "不等于",
                            ),
                            t.li(
                                null,
                                t.code({ className: "filter-op" }, "?>"),
                                t.span({ className: "txt-hint" }, " 任意/至少一个"),
                                "大于",
                            ),
                            t.li(
                                null,
                                t.code({ className: "filter-op" }, "?>="),
                                t.span({ className: "txt-hint" }, " 任意/至少一个"),
                                "大于或等于",
                            ),
                            t.li(
                                null,
                                t.code({ className: "filter-op" }, "?<"),
                                t.span({ className: "txt-hint" }, " 任意/至少一个"),
                                "小于",
                            ),
                            t.li(
                                null,
                                t.code({ className: "filter-op" }, "?<="),
                                t.span({ className: "txt-hint" }, " 任意/至少一个"),
                                "小于或等于",
                            ),
                            t.li(
                                null,
                                t.code({ className: "filter-op" }, "?~"),
                                t.span({ className: "txt-hint" }, " 任意/至少一个"),
                                "包含",
                                t.div(
                                    { className: "txt-sm txt-hint" },
                                    t.em(
                                        null,
                                        "(auto wraps the right string OPERAND in a \"%\" for wildcard match if not explicitly set)",
                                    ),
                                ),
                            ),
                            t.li(
                                null,
                                t.code({ className: "filter-op" }, "?!~"),
                                t.span({ className: "txt-hint" }, " 任意/至少一个"),
                                "不包含",
                                t.div(
                                    { className: "txt-sm txt-hint" },
                                    t.em(
                                        null,
                                        "(auto wraps the right string OPERAND in a \"%\" for wildcard match if not explicitly set)",
                                    ),
                                ),
                            ),
                        ),
                        t.p(
                            null,
                            "可以使用括号对多个表达式进行分组和组合：",
                            t.code(null, "(...)"),
                            ", ",
                            t.code(null, "&&"),
                            "”、“（AND）”和",
                            t.code(null, "||"),
                            "（OR）标记。",
                        ),
                    ),
                ),
            ),
        ),
    );
}
