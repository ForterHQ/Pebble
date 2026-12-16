import { ClientResponseError } from "pebble-client";

export const jsonDraftProp = "@@jsonDraft";

// {
//     originalRecord: undefined,
//     record: undefined,
//     field: undefined,
//     payload: {},
//     jsonDocuments: {},
// }
export function onrecordsave(props) {
    const name = props.field.name;
    const draft = props.record[jsonDraftProp]?.[name];
    if (draft === undefined) {
        if (props.originalRecord?.id) {
            delete props.payload[name];
        }
        return;
    }
    const document = draft.trim() || "null";
    try {
        JSON.parse(document);
        props.jsonDocuments[name] = document;
        delete props.payload[name];
    } catch (err) {
        // simulate API error
        throw new ClientResponseError({
            status: 400,
            response: {
                message: "JSON 数据格式无效",
                data: {
                    [props.field.name]: {
                        code: "invalid_json",
                        message: err.toString(),
                    },
                },
            },
        });
    }
}
