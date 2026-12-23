import { enumLabel, enumValues } from "./options";

// {
//     record: undefined,
//     field: undefined,
//     short: false,
// }
export function view(props) {
    return t.div(
        { className: "record-field-view field-type-select" },
        () => {
            const opts = enumValues(props.record[props.field.name]);

            if (!opts.length) {
                return t.span({ className: "missing-value" });
            }

            return opts.map((opt) => {
                const label = enumLabel(props.field, opt);
                return t.span({
                    className: "label",
                    title: label,
                    textContent: app.utils.truncate(label, 100),
                });
            });
        },
    );
}
