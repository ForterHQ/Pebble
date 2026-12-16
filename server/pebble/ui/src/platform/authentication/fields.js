export function inputRow(label, object, key, options = {}) {
    const id = "auth_" + app.utils.randomString();
    const { hint, type = "text", scale = 1, ...attrs } = options;
    return t.div(
        { className: "auth-config-row" },
        t.label({ htmlFor: id }, label),
        t.div(
            { className: "auth-config-value" },
            t.div(
                { className: "field" },
                t.input({
                    id,
                    type,
                    ...attrs,
                    value: () => type === "number" ? (object[key] ?? 0) / scale : object[key] ?? "",
                    oninput: e => object[key] = type === "number" ? Number(e.target.value) * scale : e.target.value,
                }),
            ),
            hint ? t.small({ className: "txt-hint" }, hint) : null,
        ),
    );
}
export function selectRow(label, object, key, options, onchange) {
    const id = "auth_" + app.utils.randomString();
    return t.div(
        { className: "auth-config-row" },
        t.label({ htmlFor: id }, label),
        t.div(
            { className: "field" },
            t.select({
                id,
                value: () => object[key],
                onchange: e => {
                    object[key] = e.target.value;
                    onchange?.();
                },
            }, ...options.map(x => t.option({ value: x.value, selected: () => object[key] === x.value }, x.label))),
        ),
    );
}
export function toggleRow(label, object, key, hint) {
    const id = "auth_" + app.utils.randomString();
    return t.div(
        { className: "auth-config-row" },
        t.label({ htmlFor: id }, label),
        t.div(
            { className: "field auth-config-value" },
            t.input({
                id,
                type: "checkbox",
                checked: () => !!object[key],
                onchange: e => object[key] = e.target.checked,
            }),
            t.label({ htmlFor: id }, hint || "允许"),
        ),
    );
}
export function textRow(label, object, key, rows = 5, attrs = {}) {
    const id = "auth_" + app.utils.randomString();
    return t.div(
        { className: "auth-config-row" },
        t.label({ htmlFor: id }, label),
        t.div(
            { className: "field" },
            t.textarea({
                id,
                rows,
                ...attrs,
                value: () => object[key] || "",
                oninput: e => object[key] = e.target.value,
            }),
        ),
    );
}
export const purposeNames = {
    login: "验证码登录",
    register: "验证邮箱 / 手机号（注册）",
    reset: "重置登录密码",
    bind: "绑定邮箱 / 手机号",
    reverify: "身份再次验证",
    security: "账号安全通知",
    login_notice: "新设备登录通知",
};
export const providerNames = {
    email: "邮箱地址",
    phone: "手机号码",
    apple: "Apple",
    wechat: "微信",
    google: "Google",
    anonymous: "匿名登录",
    tencent_sms: "腾讯云短信",
};
export function dataTable(headers, rows) {
    return t.div(
        { className: "auth-table-wrap" },
        t.table(
            { className: "table auth-method-table" },
            t.thead(null, t.tr(null, ...headers.map(x => t.th(null, x)))),
            t.tbody(
                null,
                ...(rows.length
                    ? rows.map(row => t.tr(null, ...row.map(x => t.td(null, x))))
                    : [t.tr(null, t.td({ colspan: headers.length }, "暂无数据"))]),
            ),
        ),
    );
}
