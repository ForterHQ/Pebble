import { recordSearchFields } from "@/collections/collectionFields";
import { enumLabel } from "@/fields/select/options";

window.app = window.app || {};
window.app.components = window.app.components || {};

/**
 * Creates a new records searchbar element with builtin autocomplete.
 * The searchbar is based on `app.components.search`.
 *
 * Note that the created element doesn't do any search. It is responsible
 * only for binding a reactive search input value.
 *
 * @example
 * ```js
 * app.components.recordsSearchbar({
 *     value: () => data.searchTerm,
 *     onsubmit: (newVal) => data.searchTerm = newVal,
 * })
 * ```
 *
 * @param  {Object} propsArg
 * @return {Element}
 */
window.app.components.recordsSearchbar = function(propsArg = {}) {
    const props = store({
        rid: undefined,
        id: undefined,
        hidden: undefined,
        inert: undefined,
        disabled: undefined,
        value: "",
        className: "",
        collection: undefined,
        onsubmit: (newValue) => {},
    });

    const watchers = app.utils.extendStore(props, propsArg);
    const enumFilters = () =>
        (props.collection?.fields ?? [])
            .filter((field) => field.type === "select" && !field.hidden)
            .flatMap((field) =>
                (field.options ?? []).map(({ code }) => ({
                    label: `${field.name} · ${enumLabel(field, code)}`,
                    value: app.pb.filter(`${field.name}${field.maxSelect > 1 ? ":each ?=" : " ="} {:code}`, { code }),
                }))
            );

    return t.div(
        {
            rid: props.rid,
            id: () => props.id,
            hidden: () => props.hidden,
            inert: () => props.inert,
            className: () => `full-width records-searchbar-wrapper ${props.className}`,
            onunmount: () => {
                watchers.forEach((w) => w?.unwatch());
            },
        },
        app.components.searchbar({
            placeholder: () => (!props.disabled && !props.collection?.id ? "加载中…" : "搜索或输入筛选条件…"),
            historyKey: () => "pbRecordsSearchHistory_" + props.collection?.id,
            disabled: () => props.disabled || !props.collection,
            value: () => props.value,
            autocomplete: (word) => {
                return app.utils.collectionAutocompleteKeys(props.collection, word, {
                    requestKeys: false,
                    collectionJoinKeys: false,
                });
            },
            onsubmit: props.onsubmit,
        }),
        () => {
            const options = enumFilters();
            if (!options.length) return null;
            return app.components.select({
                disabled: () => props.disabled,
                className: "records-enum-filter",
                placeholder: "选项筛选",
                options,
                value: [],
                onchange: ([choice]) => {
                    if (!choice) return;
                    const current = app.utils.normalizeSearchFilter(props.value, recordSearchFields(props.collection));
                    props.onsubmit(current ? `(${current}) && (${choice.value})` : choice.value);
                },
            });
        },
    );
};
