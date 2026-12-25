// {
//     originalCollection: undefined,
//     collection: undefined,
//     field
//     get fieldIndex: int/-1,
//     get originalField: undefined
// }
export function settings(props) {
    const uniqueId = "f_" + app.utils.randomString();

    const cascadeOptions = [
        { label: "否", value: false },
        { label: "是", value: true },
    ];

    const isMultipleOptions = [
        { label: "单选", value: false },
        { label: "多选", value: true },
    ];

    const watchers = [
        // reset minSelect
        watch(
            () => props.field.maxSelect,
            (maxSelect) => {
                maxSelect = maxSelect || 1;
                if (maxSelect <= 1) {
                    props.field.minSelect = 0;
                } else {
                    props.field.backlinkName = "";
                    props.field.backlinkThrough = "";
                    props.field.backlinkCount = "";
                }
            },
        ),
    ];

    return app.components.fieldSettings(props, {
        header: [
            t.div(
                {
                    className: "field header-select collections-select",
                    onunmount: () => {
                        watchers.forEach((w) => w?.unwatch());
                    },
                },
                app.components.select({
                    required: true,
                    className: "inline-error",
                    placeholder: "选择集合*",
                    name: () => `fields.${props.fieldIndex}.collectionId`,
                    disabled: () => !!props.originalField?.id,
                    options: () =>
                        app.utils.sortedCollections(app.store.collections.filter((c) => c.type != "view")).map(
                            (c) => {
                                return { value: c.id, label: c.name };
                            },
                        ),
                    value: () => props.field.collectionId,
                    onchange: (opts) => {
                        props.field.collectionId = opts?.[0]?.value || "";
                        props.field.backlinkCount = "";
                    },
                    after: () => {
                        return [
                            t.hr({ className: "m-t-5 m-b-5" }),
                            t.button(
                                {
                                    type: "button",
                                    className: "btn sm outline",
                                    onclick: () => {
                                        app.modals.openCollectionUpsert({}, {
                                            onsave: (newCollection) => {
                                                props.field.collectionId = newCollection.id;
                                            },
                                        });
                                    },
                                },
                                t.i({ className: "ri-add-line", ariaHidden: true }),
                                t.span({ className: "txt" }, "新建集合"),
                            ),
                        ];
                    },
                }),
            ),
            t.div(
                {
                    className: "field header-select single-multiple-select",
                },
                app.components.select({
                    required: true,
                    options: isMultipleOptions,
                    value: () => {
                        return props.field.maxSelect > 1;
                    },
                    onchange: (opts) => {
                        if (opts?.[0]?.value) {
                            if (props.field.maxSelect << 0 < 2) {
                                props.field.maxSelect = 10;
                            }
                        } else {
                            props.field.maxSelect = 1;
                        }
                    },
                }),
            ),
        ],
        content: () =>
            t.div(
                { className: "grid sm" },
                t.div(
                    { className: "col-sm-6", hidden: () => props.field.maxSelect << 0 < 2 },
                    t.div(
                        { className: "field" },
                        t.label({ htmlFor: uniqueId + ".minSelect" }, "最少选择数量"),
                        t.input({
                            type: "number",
                            id: uniqueId + ".minSelect",
                            step: 1,
                            min: 0,
                            max: Number.MAX_SAFE_INTEGER,
                            placeholder: "不限制最少数量",
                            name: () => `fields.${props.fieldIndex}.minSelect`,
                            value: () => props.field.minSelect || "",
                            onchange: (e) => (props.field.minSelect = parseInt(e.target.value, 10)),
                        }),
                    ),
                ),
                t.div(
                    { className: "col-sm-6", hidden: () => props.field.maxSelect << 0 < 2 },
                    t.div(
                        { className: "field" },
                        t.label({ htmlFor: uniqueId + ".maxSelect" }, "最多选择数量"),
                        t.input({
                            type: "number",
                            id: uniqueId + ".maxSelect",
                            step: 1,
                            min: () => props.field.minSelect || 2,
                            max: Number.MAX_SAFE_INTEGER,
                            placeholder: "默认为单选",
                            name: () => `fields.${props.fieldIndex}.maxSelect`,
                            value: () => props.field.maxSelect || "",
                            onchange: (e) => {
                                const maxSelect = parseInt(e.target.value, 10);
                                if (maxSelect > 1) {
                                    props.field.maxSelect = maxSelect;
                                } else {
                                    props.field.maxSelect = 1;
                                }
                            },
                        }),
                    ),
                ),
                t.div(
                    { className: "col-sm-12" },
                    t.div(
                        { className: "field" },
                        t.label({ htmlFor: uniqueId + ".cascadeDelete" }, "级联删除"),
                        app.components.select({
                            required: true,
                            id: uniqueId + ".cascadeDelete",
                            name: () => `fields.${props.fieldIndex}.cascadeDelete`,
                            options: cascadeOptions,
                            value: () => props.field.cascadeDelete || false,
                            onchange: (opts) => {
                                props.field.cascadeDelete = !!opts?.[0].value;
                            },
                        }),
                    ),
                ),
                t.div(
                    { className: "col-sm-12", hidden: () => props.field.maxSelect > 1 },
                    t.div(
                        { className: "field" },
                        t.label({ htmlFor: uniqueId + ".backlinkName" }, "反向关联属性"),
                        t.input({
                            id: uniqueId + ".backlinkName",
                            name: () => `fields.${props.fieldIndex}.backlinkName`,
                            placeholder: "例如 members",
                            value: () => props.field.backlinkName || "",
                            oninput: (e) => {
                                props.field.backlinkName = e.target.value;
                                if (!e.target.value) {
                                    props.field.backlinkThrough = "";
                                    props.field.backlinkCount = "";
                                }
                            },
                        }),
                        t.div({ className: "field-help" }, "在目标集合的客户端模型中生成可分页的关联属性。"),
                    ),
                ),
                t.div(
                    { className: "col-sm-6", hidden: () => !props.field.backlinkName },
                    t.div(
                        { className: "field" },
                        t.label({ htmlFor: uniqueId + ".backlinkThrough" }, "中间集合的目标字段"),
                        app.components.select({
                            id: uniqueId + ".backlinkThrough",
                            name: () => `fields.${props.fieldIndex}.backlinkThrough`,
                            placeholder: "直接关联当前集合",
                            options: () =>
                                (props.collection?.fields || [])
                                    .filter((field) =>
                                        field.id && field.id !== props.field.id
                                        && field.type === "relation" && !(field.maxSelect > 1)
                                    )
                                    .map((field) => ({ label: field.name, value: field.id })),
                            value: () => props.field.backlinkThrough || "",
                            onchange: (opts) => (props.field.backlinkThrough = opts?.[0]?.value || ""),
                        }),
                    ),
                ),
                t.div(
                    { className: "col-sm-6", hidden: () => !props.field.backlinkName },
                    t.div(
                        { className: "field" },
                        t.label({ htmlFor: uniqueId + ".backlinkCount" }, "目标集合的计数字段"),
                        app.components.select({
                            id: uniqueId + ".backlinkCount",
                            name: () => `fields.${props.fieldIndex}.backlinkCount`,
                            placeholder: "按本地可见记录计数",
                            options: () => {
                                const owner = props.collection?.id === props.field.collectionId
                                    ? props.collection
                                    : app.store.collections.find((collection) =>
                                        collection.id === props.field.collectionId
                                    );
                                return (owner?.fields || [])
                                    .filter((field) => field.id && field.type === "number" && field.relationCount)
                                    .map((field) => ({ label: field.name, value: field.id }));
                            },
                            value: () => props.field.backlinkCount || "",
                            onchange: (opts) => (props.field.backlinkCount = opts?.[0]?.value || ""),
                        }),
                        t.div({ className: "field-help" }, "计数随目标集合的读取权限公开。"),
                    ),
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
                    t.small({ className: "txt-hint" }, () => props.field.maxSelect > 1 ? "(!=[])" : "(!='')"),
                    t.i({
                        className: "ri-information-line link-hint",
                        ariaDescription: app.attrs.tooltip(() =>
                            `字段值必须为非空${props.field.maxSelect > 1 ? "数组" : "字符串"}。`
                        ),
                    }),
                ),
            ),
        ],
    });
}
