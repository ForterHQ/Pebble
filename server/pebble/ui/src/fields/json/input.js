import { jsonDraftProp } from "./onrecordsave";

// {
//     collection: undefined,
//     originalRecord: undefined,
//     record: undefined,
//     field: undefined,
// }
export function input(props) {
    const uniqueId = "json_" + app.utils.randomString();

    const document = () =>
        props.record[jsonDraftProp]?.[props.field.name]
            ?? props.jsonDocuments?.[props.field.name]
            ?? JSON.stringify(props.record[props.field.name] ?? null, null, 2);

    return t.div(
        { className: "record-field-input field-type-json" },
        t.div(
            { className: "field" },
            t.label(
                { htmlFor: uniqueId },
                t.i({ className: app.fieldTypes.json.icon, ariaHidden: true }),
                t.span({ className: "txt" }, () => props.field.name),
                t.span(
                    {
                        hidden: () => isValidStringifiedJSON(document().trim()),
                        className: "json-state",
                        ariaDescription: app.attrs.tooltip("JSON 格式无效", "left"),
                    },
                    t.i({ className: "ri-error-warning-fill txt-danger", ariaHidden: true }),
                ),
                t.span(
                    {
                        hidden: () => !isValidStringifiedJSON(document().trim()),
                        className: "json-state",
                        ariaDescription: app.attrs.tooltip("JSON 格式有效", "left"),
                    },
                    t.i({ className: "ri-checkbox-circle-fill txt-success", ariaHidden: true }),
                ),
            ),
            app.components.codeEditor({
                language: "js",
                id: uniqueId,
                name: () => props.field.name,
                required: () => props.field.required,
                value: document,
                oninput: (value) => {
                    props.record[jsonDraftProp] ??= {};
                    props.record[jsonDraftProp][props.field.name] = value;
                },
            }),
        ),
        () => {
            if (props.field.help) {
                return t.div({ className: "field-help" }, props.field.help);
            }
        },
    );
}

function isValidStringifiedJSON(val) {
    if (val === "") {
        return true;
    }

    try {
        JSON.parse(val);
        return true;
    } catch (_) {
        return false;
    }
}
