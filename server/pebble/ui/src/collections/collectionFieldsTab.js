import { createdByIndexName, isCreatedByField, splitCollectionFields } from "./collectionFields";

export function collectionFieldsTab(upsertData) {
    const groupedFields = () => splitCollectionFields(upsertData.collection.fields);
    const primaryKey = () => groupedFields().primaryKey;
    const businessFields = () => groupedFields().businessFields.filter((field) => app.fieldTypes[field.type]?.settings);
    const hasCreator = () => upsertData.collection.fields?.some(isCreatedByField);
    const hasCreatorIndexPreview = () => upsertData.isNew && hasCreator() && upsertData.collection.name !== "users";
    const isManagedIndex = (index) =>
        hasCreator()
        && index.toLowerCase() === createdByIndexName(upsertData.originalCollection.name).toLowerCase();
    const indexes = () =>
        (upsertData.collection.indexes || []).map((sql, position) => {
            const parsed = app.utils.parseIndex(sql);
            return { sql, position, parsed, managed: isManagedIndex(parsed.indexName) };
        });

    function fieldSettings(field) {
        return app.fieldTypes[field.type]?.settings?.({
            field,
            get originalCollection() {
                return upsertData.originalCollection;
            },
            get collection() {
                return upsertData.collection;
            },
            get originalField() {
                return upsertData.originalCollection?.fields?.find((f) => field.id && f.id == field.id);
            },
            get fieldIndex() {
                return upsertData.collection.fields?.findIndex((f) => field.id ? f.id == field.id : f == field);
            },
        });
    }

    function systemFieldSettings(field) {
        if (isCreatedByField(field)) {
            return t.div(
                { className: "managed-collection-field" },
                t.i({ className: "ri-user-line", ariaHidden: true }),
                t.code(null, field.name),
                t.span({ className: "label info" }, "系统字段"),
                t.span({ className: "txt-hint txt-sm" }, "创建时自动填写"),
            );
        }
        return fieldSettings(field);
    }

    return t.div(
        { className: "collection-tab-content collection-fields-tab-content" },
        app.components.sortable({
            handle: ".sort-handle",
            data: businessFields,
            dataItem: fieldSettings,
            before: () =>
                t.div({ className: "fixed-collection-fields" }, () => {
                    const field = primaryKey();
                    return field && fieldSettings(field);
                }),
            after: () =>
                t.div(
                    { className: "fixed-collection-fields" },
                    () => groupedFields().systemFields.map(systemFieldSettings),
                ),
            onchange: (sortedList) => {
                const sortedFields = new Set(sortedList);
                let next = 0;
                upsertData.collection.fields = upsertData.collection.fields.map((field) =>
                    sortedFields.has(field) ? sortedList[next++] : field
                );
            },
        }),
        () => app.components.addCollectionFieldButton(upsertData.collection),
        // indexes
        t.hr(),
        t.p(
            { className: "txt-bold" },
            "唯一约束和索引（",
            () =>
                (upsertData.collection.indexes?.length || 0) + Number(!!primaryKey())
                + Number(!!hasCreatorIndexPreview()),
            ")",
        ),
        app.components.sortable({
            className: "indexes-list",
            data: () => indexes().filter((index) => !index.managed),
            onchange: function(sortedList) {
                let next = 0;
                upsertData.collection.indexes = indexes().map((index) =>
                    index.managed ? index.sql : sortedList[next++].sql
                );
            },
            dataItem: ({ sql, position, parsed }) => {
                const error = () => app.store.errors?.indexes?.[position]?.message || "";
                return t.button(
                    {
                        type: "button",
                        className: () => `label handle ${error() ? "danger error" : "success"}`,
                        ariaDescription: app.attrs.tooltip(error),
                        onclick: () => app.modals.openIndexUpsert(upsertData.collection, sql),
                    },
                    () => {
                        if (parsed.unique) {
                            return t.strong(null, "唯一：");
                        }
                    },
                    t.span({ className: "txt" }, parsed.columns?.map((c) => c.name).join(", ")),
                );
            },
            before: () => {
                const field = primaryKey();
                const items = [];
                if (field) {
                    items.push(t.span(
                        { className: "label", title: "数据库自动创建唯一主键索引" },
                        t.i({ className: "ri-key-line", ariaHidden: true }),
                        field.name + " · 主键索引",
                    ));
                }
                return items;
            },
            after: () => {
                const items = [
                    t.button(
                        {
                            type: "button",
                            className: "label handle",
                            onclick: () => app.modals.openIndexUpsert(upsertData.collection),
                        },
                        t.i({ className: "ri-add-line", ariaHidden: true }),
                        t.span({ className: "txt" }, "新建索引"),
                    ),
                ];
                const managedNames = indexes().filter((index) => index.managed).map((index) => index.parsed.indexName);
                if (hasCreatorIndexPreview()) {
                    const name = upsertData.collection.name;
                    managedNames.push(name ? createdByIndexName(name) : "idx_<表名>_created_by");
                }
                for (const name of managedNames) {
                    items.push(t.span(
                        { className: "label", title: name },
                        t.i({ className: "ri-lock-line", ariaHidden: true }),
                        "_created_by · 系统索引",
                    ));
                }
                return items;
            },
        }),
    );
}
