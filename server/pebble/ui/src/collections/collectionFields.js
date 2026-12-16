export function isCreatedByField(field) {
    return field.name === "_created_by" && field.system && field.type === "text";
}

function isSystemDisplayField(field) {
    return field.system || (field.type === "autodate" && ["_created", "_updated"].includes(field.name));
}

export function splitCollectionFields(fields = []) {
    return {
        primaryKey: fields.find((field) => field.primaryKey),
        businessFields: fields.filter((field) => !field.primaryKey && !isSystemDisplayField(field)),
        systemFields: fields.filter((field) => !field.primaryKey && isSystemDisplayField(field)),
    };
}

export function orderedCollectionFields(fields) {
    const { primaryKey, businessFields, systemFields } = splitCollectionFields(fields);
    const ordered = [...businessFields, ...systemFields];
    if (primaryKey) {
        ordered.unshift(primaryKey);
    }
    return ordered;
}

export function createdByIndexName(table) {
    return "idx_" + table + "_created_by";
}

export function recordSearchFields(collection) {
    return collection.fields.filter((field) => !field.hidden || isCreatedByField(field)).map((field) => field.name);
}
