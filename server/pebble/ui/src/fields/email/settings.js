// {
//     originalCollection: undefined,
//     collection: undefined,
//     field
//     get fieldIndex: int/-1,
//     get originalField: undefined
// }
export function settings(props) {
    const uniqueId = "f_" + app.utils.randomString();

    return app.components.fieldSettings(props, {
        content: () =>
            t.div(
                { className: "grid sm" },
                t.div(
                    { className: "col-sm-6" },
                    t.div(
                        { className: "field" },
                        t.label(
                            { htmlFor: uniqueId + ".exceptDomains" },
                            t.span({ className: "txt" }, "排除的域名"),
                            t.i({
                                className: "ri-information-line link-hint",
                                ariaDescription: app.attrs.tooltip(
                                    `不允许的域名列表。\n设置“仅允许的域名”后，此字段将停用。`,
                                ),
                            }),
                        ),
                        t.input({
                            type: "text",
                            id: uniqueId + ".exceptDomains",
                            disabled: () => !app.utils.isEmpty(props.field.onlyDomains),
                            name: () => `fields.${props.fieldIndex}.exceptDomains`,
                            value: () => app.utils.joinNonEmpty(props.field.exceptDomains),
                            onchange: (
                                e,
                            ) => (props.field.exceptDomains = app.utils.splitNonEmpty(e.target.value, ",")),
                        }),
                    ),
                    t.div({ className: "field-help" }, "用逗号分隔。"),
                ),
                t.div(
                    { className: "col-sm-6" },
                    t.div(
                        { className: "field" },
                        t.label(
                            { htmlFor: uniqueId + ".onlyDomains" },
                            t.span({ className: "txt" }, "仅允许的域名"),
                            t.i({
                                className: "ri-information-line link-hint",
                                ariaDescription: app.attrs.tooltip(
                                    `仅允许的域名列表。\n设置“排除的域名”后，此字段将停用。`,
                                ),
                            }),
                        ),
                        t.input({
                            type: "text",
                            id: uniqueId + ".onlyDomains",
                            disabled: () => !app.utils.isEmpty(props.field.exceptDomains),
                            name: () => `fields.${props.fieldIndex}.onlyDomains`,
                            value: () => app.utils.joinNonEmpty(props.field.onlyDomains),
                            onchange: (e) => (props.field.onlyDomains = app.utils.splitNonEmpty(e.target.value, ",")),
                        }),
                    ),
                    t.div({ className: "field-help" }, "用逗号分隔。"),
                ),
                t.div(
                    { className: "col-sm-12" },
                    t.div(
                        { className: "field" },
                        t.label({ htmlFor: uniqueId + ".help" }, "帮助文本"),
                        t.input({
                            type: "text",
                            id: uniqueId + ".help",
                            name: () => `fields.${props.fieldIndex}.help`,
                            value: () => props.field.help || "",
                            oninput: (e) => (props.field.help = e.target.value),
                        }),
                    ),
                ),
            ),
        footer: () => [
            t.div(
                { className: "field" },
                t.input({
                    className: "sm",
                    type: "checkbox",
                    id: uniqueId + ".required",
                    name: () => `fields.${props.fieldIndex}.required`,
                    checked: () => !!props.field.required,
                    onchange: (e) => (props.field.required = e.target.checked),
                }),
                t.label(
                    { htmlFor: uniqueId + ".required" },
                    t.span({ className: "txt" }, "必填"),
                    t.small({ className: "txt-hint" }, "(!='')"),
                    t.i({
                        className: "ri-information-line link-hint",
                        ariaDescription: app.attrs.tooltip("字段值必须为非空字符串。"),
                    }),
                ),
            ),
        ],
    });
}
