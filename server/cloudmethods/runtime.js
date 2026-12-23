// This factory runs before the method source and keeps the host bridge private.
(function (exchange, writeLog, user, event) {
    const parse = JSON.parse;
    const stringify = JSON.stringify;
    const errors = new WeakMap();
    const finish = (value) => {
        const result = stringify(value);
        if (result === undefined) throw new TypeError("handle 必须返回 JSON 值");
        return result;
    };
    const comparisons = ["eq", "neq", "in", "notIn", "is", "gt", "gte", "lt", "lte", "containsText", "has", "hasAny", "hasAll"];
    const condition = (op, field, value) => ({ op, field, value });
    const group = (op) => (...children) => ({ op, children });
    const predicates = Object.freeze({
        ...Object.fromEntries(comparisons.map((op) => [op, (field, value) => condition(op, field, value)])),
        and: group("and"),
        or: group("or"),
        not: group("not"),
    });
    const execute = (query) => () => parse(exchange(finish(query)));
    const terminal = (query) => Object.freeze({ execute: execute(query) });
    const readBuilder = (query) => {
        const derive = (options) => readBuilder({ ...query, ...options });
        const filter = (node) => derive({ filters: [...(query.filters || []), node] });
        return Object.freeze({
            ...Object.fromEntries(comparisons.map((op) => [op, (field, value) => filter(condition(op, field, value))])),
            where: (build) => filter(build(predicates)),
            ...(query.op === "select" ? {
                expand: (path, options) => derive({
                    expands: [...(query.expands || []), {
                        path,
                        fields: options?.fields === null ? [] : options?.fields,
                        as: options?.as === null ? "" : options?.as,
                    }]
                }),
                order: (field, options) => derive({
                    order: [...(query.order || []), { field, descending: options?.ascending === false }]
                }),
                limit: (limit) => derive({ limit }),
                cursor: (cursor) => derive({ cursor }),
                single: () => terminal({ ...query, op: "single" }),
                maybeSingle: () => terminal({ ...query, op: "maybeSingle" }),
            } : {}),
            execute: execute(query),
        });
    };
    const mutation = (query) => Object.freeze({
        execute: execute(query),
        returning: (fields) => terminal({ ...query, returning: fields }),
    });
    const byID = (query, ready) => Object.freeze({
        eq: (field, id) => ready({ ...query, filters: [condition("eq", field, id)] }),
        in: (field, ids) => ready({ ...query, filters: [condition("in", field, ids)] }),
    });
    const ctx = Object.freeze({
        user: Object.freeze(parse(user)),
        event: Object.freeze(parse(event)),
        db: Object.freeze({
            from: (table) => Object.freeze({
                select: (fields = "*") => readBuilder({ table, op: "select", fields: fields === "*" ? undefined : fields ?? [] }),
                count: () => readBuilder({ table, op: "count" }),
                insert: (rows) => mutation({ table, op: "insert", rows: Array.isArray(rows) ? rows : [rows] }),
                update: (patch) => byID({ table, op: "update", patch }, mutation),
                updateMany: (changes) => mutation({ table, op: "updateMany", changes }),
                delete: () => byID({ table, op: "delete" }, terminal)
            })
        }),
        log: (...args) => writeLog(finish(args)),
        error: (code, message) => {
            const error = new Error(String(message));
            errors.set(error, { code: String(code), message: String(message) });
            return error;
        }
    });
    return {
        ctx,
        finish,
        parse,
        error: (value) => stringify(errors.get(value)) || ""
    };
})
