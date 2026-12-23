export function enumLabel(field, code) {
    const option = field.options?.find((option) => option.code === code);
    return option ? selectOptionLabel(option) : String(code);
}

export function enumValues(value) {
    return Array.isArray(value) ? value : value == null ? [] : [value];
}

export function selectOptionLabel({ code, note }) {
    return note ? `${code ?? ""}（${note}）` : String(code ?? "");
}

export function nextSelectOptionCode(field, originalField) {
    if (field.valueType === "text") {
        return "";
    }

    const next = field.options.reduce(
        (next, { code }) => Number.isSafeInteger(code) ? Math.max(next, code + 1) : next,
        originalField?.nextCode ?? 0,
    );
    return Number.isSafeInteger(next) ? next : "";
}

export function selectOptionIssue(field, originalField, index) {
    const code = field.options[index].code;
    if (field.valueType === "int") {
        if (!Number.isSafeInteger(code) || code < 0) {
            return "请输入 0 到 9007199254740991 之间的整数。";
        }
        const firstUnused = originalField?.nextCode ?? 0;
        if (code < firstUnused && !originalField.options?.some((option) => option.code === code)) {
            return `新增选项的值至少为 ${firstUnused}。`;
        }
    } else if (typeof code !== "string" || !code || code.trim() !== code || code.includes("\0")) {
        return "请输入非空文本，去掉首尾空格。";
    }

    if (field.options.findIndex((option) => option.code === code) !== index) {
        return `选项值「${code}」已存在。`;
    }

    return "";
}
