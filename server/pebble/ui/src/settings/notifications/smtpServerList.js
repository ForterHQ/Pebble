import { inputRow, selectRow, toggleRow } from "../../platform/authentication/fields";

export function readSMTPServers(settings) {
    return (settings.smtpServers || []).map((server, index) => ({
        ...server,
        id: server.id || `smtp-${index + 1}`,
        name: server.name || `SMTP ${index + 1}`,
        authMethod: server.authMethod || "PLAIN",
    }));
}

export function smtpServerList(data, send, save) {
    const state = store({ busy: false });
    const busy = () => state.busy || data.busy;
    async function persist(servers) {
        if (busy()) return false;
        state.busy = true;
        try {
            await save(servers.map(({ passwordSet, ...server }) => server));
            return true;
        } catch (err) {
            app.checkApiError(err);
            return false;
        } finally {
            state.busy = false;
        }
    }
    const open = (server, index) =>
        openSMTPDrawer({
            server,
            index,
            count: data.smtpServers.length,
            send,
            busy,
            save: (draft, position) => {
                const servers = data.smtpServers.filter(item => item.id !== draft.id);
                servers.splice(position, 0, draft);
                return persist(servers);
            },
            remove: () => persist(data.smtpServers.filter(item => item.id !== server.id)),
        });

    return t.div(
        { className: "smtp-settings" },
        t.p({ className: "txt-hint" }, "按优先级尝试已启用的 SMTP；全部失败或没有启用项时使用 sendmail。"),
        t.ul(
            { className: "smtp-server-list", ariaLabel: "SMTP 服务器" },
            () =>
                data.smtpServers.length
                    ? data.smtpServers.map((server, index) =>
                        t.li(
                            { className: "smtp-server-cell" },
                            t.button(
                                {
                                    type: "button",
                                    className: "smtp-cell-link",
                                    disabled: busy,
                                    onclick: () => open(server, index),
                                },
                                t.span(
                                    { className: "smtp-cell-copy" },
                                    t.strong(null, server.name),
                                    t.small(
                                        { className: "txt-hint" },
                                        `优先级 ${index + 1} · ${server.host}:${server.port}`,
                                    ),
                                ),
                                t.i({ className: "ri-arrow-right-s-line", ariaHidden: "true" }),
                            ),
                            t.button({
                                type: "button",
                                className: "smtp-cell-switch",
                                role: "switch",
                                ariaLabel: `启用 ${server.name}`,
                                ariaChecked: String(server.enabled),
                                title: server.enabled ? "停用 SMTP" : "启用 SMTP",
                                disabled: busy,
                                onclick: async () => {
                                    const enabled = !server.enabled;
                                    if (
                                        await persist(data.smtpServers.map(item =>
                                            item.id === server.id ? { ...item, enabled } : item
                                        ))
                                    ) {
                                        app.toasts.success(enabled ? "SMTP 已启用" : "SMTP 已停用");
                                    }
                                },
                            }),
                        )
                    )
                    : t.li({ className: "smtp-empty txt-hint" }, "暂无 SMTP，当前使用 sendmail。"),
        ),
        t.button(
            {
                type: "button",
                className: "btn secondary",
                disabled: busy,
                onclick: () => open(null, data.smtpServers.length),
            },
            t.i({ className: "ri-add-line", ariaHidden: "true" }),
            "添加 SMTP",
        ),
    );
}

function openSMTPDrawer({ server, index, count, send, busy, save, remove }) {
    const id = "smtp-" + app.utils.randomString(12);
    const formId = id + "-form";
    const passwordId = id + "-password";
    const title = server ? "编辑 SMTP" : "添加 SMTP";
    const draft = store({
        id,
        name: "",
        host: "",
        port: 587,
        username: "",
        authMethod: "PLAIN",
        tls: false,
        localName: "",
        enabled: false,
        ...server,
    });
    const state = store({
        position: String(index),
        password: "",
        changedPassword: false,
        showPassword: false,
        revealing: false,
    });
    let modal;
    modal = t.div(
        {
            className: "modal auth-provider-drawer smtp-drawer",
            role: "dialog",
            ariaModal: "true",
            ariaLabel: title,
            onbeforeclose: () => !busy(),
            onafterclose: el => el.remove(),
        },
        t.header(
            { className: "modal-header isolated" },
            t.h5({ className: "m-r-auto" }, title),
            t.button({
                type: "button",
                className: "btn transparent circle",
                ariaLabel: "关闭配置",
                disabled: busy,
                onclick: () => app.modals.close(modal),
            }, t.i({ className: "ri-close-line", ariaHidden: "true" })),
        ),
        t.form(
            {
                id: formId,
                className: "modal-content auth-settings-form",
                onsubmit: async e => {
                    e.preventDefault();
                    const item = { ...draft, name: draft.name.trim(), host: draft.host.trim() };
                    if (!item.name || !item.host) {
                        app.toasts.error("请填写名称和 SMTP 服务器地址。");
                        return;
                    }
                    if (state.changedPassword && state.password) item.password = state.password;
                    if (await save(item, Number(state.position))) {
                        app.modals.close(modal);
                        app.toasts.success(server ? "SMTP 配置已保存" : "SMTP 已添加");
                    }
                },
            },
            inputRow("名称", draft, "name", { required: true, placeholder: "例如：主邮件服务器" }),
            inputRow("SMTP 服务器地址", draft, "host", { required: true, placeholder: "smtp.example.com" }),
            inputRow("SMTP 端口", draft, "port", { type: "number", required: true, min: 1, max: 65535 }),
            inputRow("SMTP 用户名", draft, "username", { autocomplete: "off", name: `${id}-username` }),
            t.div(
                { className: "auth-config-row" },
                t.label({ htmlFor: passwordId }, "SMTP 授权码 / 密码"),
                t.div(
                    { className: "auth-config-value auth-secret-field" },
                    t.input({
                        id: passwordId,
                        name: passwordId,
                        type: () => state.showPassword ? "text" : "password",
                        value: () => state.password,
                        placeholder: server?.passwordSet
                            ? "••••••••（留空保留已保存的授权码）"
                            : "请输入 SMTP 授权码或密码",
                        autocomplete: "new-password",
                        autocapitalize: "off",
                        spellcheck: false,
                        "data-1p-ignore": "true",
                        "data-lpignore": "true",
                        oninput: e => {
                            state.changedPassword = true;
                            state.password = e.target.value;
                        },
                    }),
                    t.button(
                        {
                            type: "button",
                            className: "auth-secret-toggle",
                            ariaLabel: () => state.showPassword ? "隐藏授权码" : "显示授权码",
                            disabled: () => state.revealing || busy(),
                            onclick: async () => {
                                if (
                                    !state.showPassword && server?.passwordSet && !state.changedPassword
                                    && !state.password
                                ) {
                                    state.revealing = true;
                                    try {
                                        state.password =
                                            (await send(`smtp/credential?id=${encodeURIComponent(server.id)}`)).password
                                            || "";
                                    } catch (err) {
                                        app.checkApiError(err);
                                        return;
                                    } finally {
                                        state.revealing = false;
                                    }
                                }
                                state.showPassword = !state.showPassword;
                            },
                        },
                        t.i({
                            className: () => state.showPassword ? "ri-eye-off-line" : "ri-eye-line",
                            ariaHidden: "true",
                        }),
                    ),
                ),
            ),
            selectRow("SMTP 认证方式", draft, "authMethod", [{ value: "PLAIN", label: "PLAIN" }, {
                value: "LOGIN",
                label: "LOGIN",
            }]),
            toggleRow("隐式 TLS", draft, "tls", "465 端口自动使用隐式 TLS，587 端口通常使用 STARTTLS"),
            inputRow("EHLO 域名（可选）", draft, "localName"),
            selectRow(
                "发送优先级",
                state,
                "position",
                Array.from({ length: count + (server ? 0 : 1) }, (_, i) => ({
                    value: String(i),
                    label: i === 0 ? "1（最高）" : String(i + 1),
                })),
            ),
            toggleRow("发送状态", draft, "enabled", "启用此 SMTP"),
        ),
        t.footer(
            { className: "modal-footer smtp-drawer-footer" },
            server
                ? t.button({
                    type: "button",
                    className: "btn transparent danger",
                    disabled: busy,
                    onclick: () =>
                        app.modals.confirm(
                            `删除「${server.name}」？`,
                            async () => {
                                if (!await remove()) return false;
                                app.modals.close(modal);
                                app.toasts.success("SMTP 已删除");
                            },
                            null,
                            { yesButton: "删除", noButton: "取消" },
                        ),
                }, "删除")
                : null,
            t.button({
                type: "button",
                className: "btn secondary",
                disabled: busy,
                onclick: () => app.modals.close(modal),
            }, "取消"),
            t.button({ type: "submit", "html-form": formId, className: "btn auth-primary", disabled: busy }, "保存"),
        ),
    );
    document.body.appendChild(modal);
    app.modals.open(modal);
}
