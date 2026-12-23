const jsonTypes = { string: "string", number: "number", boolean: "boolean" };
const key = (name) => JSON.stringify(name);
const modifier = (required) => required ? "" : "?";
export const identifier = /^[A-Za-z_][A-Za-z0-9_]*$/;

export function inputRules(editor) {
    if (editor.trigger !== "client") return [];
    return editor.parameters.filter(({ name }) => identifier.test(name.trim()) && name.trim() !== "requestId");
}

export function requestsWrite(editor) {
    return editor.trigger === "client"
        && editor.tables.some(({ insert, update, delete: remove }) => insert || update || remove);
}

export function grantedTables(editor, catalog) {
    const tables = editor.tables.map((grant) => {
        const table = catalog.find(({ name }) => name === grant.name);
        if (!table) return null;
        const permissions = Object.fromEntries(
            ["read", "insert", "update", "delete"].map((op) => [op, !!(grant[op] && table[op])]),
        );
        return {
            name: table.name,
            ...permissions,
            list: permissions.read && table.list,
            view: permissions.read && table.view,
            relations: table.relations,
            readFields: permissions.read ? table.fields : [],
            writeFields: permissions.insert || permissions.update
                ? table.fields.filter(({ writable }) => writable)
                : [],
        };
    }).filter((table) => table && (table.read || table.insert || table.update || table.delete));
    const viewable = new Set(tables.filter(({ view }) => view).map(({ name }) => name));
    return tables.map((table) => ({
        ...table,
        relations: table.read ? table.relations.filter(({ collection }) => viewable.has(collection)) : [],
    }));
}

function uniqueRules(rules) {
    return [...new Map(rules.flatMap((rule) => {
        const name = rule.name.trim();
        return identifier.test(name) ? [[name, rule]] : [];
    })).entries()];
}

function describeRule(rule) {
    if (rule?.type === "array") return `Array<${describeRule(rule.item)}>`;
    if (rule?.type === "object") {
        return "{ " + uniqueRules(rule.nested).map(([name, child]) =>
            `${key(name)}${modifier(child.required)}: ${describeRule(child)};`
        ).join(" ") + " }";
    }
    return jsonTypes[rule?.type] || "JSONValue";
}

export function columnType(field) {
    if (field.type === "select") {
        const options = field.options ?? [];
        const scalar = options.length
            ? options.map(({ code }) => JSON.stringify(code)).join(" | ")
            : field.valueType === "int"
            ? "number"
            : "string";
        return field.multiple ? `Array<${scalar}>` : `${scalar} | null`;
    }
    if (field.multiple) return "string[]";
    return {
        bool: "boolean",
        number: "number",
        json: "JSONValue",
        geoPoint: "{ lon: number; lat: number }",
    }[field.type] || "string";
}

const tableColumns = (fields, optional) =>
    "{ " + fields.map((field) => `${key(field.name)}${modifier(!optional)}: ${columnType(field)};`).join(" ") + " }";

export function methodDeclarations(editor, tables) {
    const rules = uniqueRules(inputRules(editor));
    const client = editor.trigger === "client";
    const input = rules.map(([name, rule]) => `    ${key(name)}${modifier(rule.required)}: ${describeRule(rule)};`);
    const writable = requestsWrite(editor);
    const handlerInput = client ? [...input, "    requestId?: string;"] : input;
    const publishedInput = [...input, writable ? "    requestId: string;" : "    requestId?: string;"];
    const schema = tables.map((table) =>
        `    ${key(table.name)}: { read: ${tableColumns(table.readFields, false)}; write: ${
            tableColumns(table.writeFields, true)
        }; operations: ${
            ["select", "count", "insert", "update", "updateMany", "delete"].filter((op) =>
                table[{ select: "list", count: "list", updateMany: "update" }[op] || op]
            ).map(key).join(" | ") || "never"
        }; relations: { ${
            table.relations.map(({ name, collection, multiple }) =>
                `${key(name)}: { table: ${key(collection)}; multiple: ${multiple}; };`
            ).join(" ")
        } } };`
    );
    return [
        "import type { CloudContext, JSONValue, RegistrationEvent } from \"./pebble-cloud\";",
        "",
        "export type MethodInput = {",
        ...handlerInput,
        "};",
        "",
        ...(client
            ? [
                "/** Input for SDK or HTTP calls to the published method. */",
                "export type MethodCallInput = {",
                ...publishedInput,
                "};",
                "",
            ]
            : []),
        "type MethodTables = {",
        ...schema,
        "};",
        "",
        `export type MethodContext = CloudContext<MethodTables, ${client ? "null" : "RegistrationEvent"}>;`,
        "",
    ].join("\n");
}

function inputSample(rule, sequence = 0) {
    if (rule?.type === "number") return sequence;
    if (rule?.type === "boolean") return false;
    if (rule?.type === "object") return requiredSample(rule.nested);
    if (rule?.type === "array") {
        const count = Math.min(Number(rule.minItems) || 1, 500);
        return Array.from({ length: count }, (_, index) => inputSample(rule.item, rule.unique ? index + 1 : 0));
    }
    if (sequence) return String.fromCodePoint(0x3400 + sequence);
    return "示例".slice(0, Number(rule?.maxLength) || 2);
}

export function requiredSample(rules) {
    return Object.fromEntries(
        uniqueRules(rules).filter(([, rule]) => rule.required).map(([name, rule]) => [name, inputSample(rule)]),
    );
}
