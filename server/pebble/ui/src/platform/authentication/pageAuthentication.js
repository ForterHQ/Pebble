import { authUsersTable, formatAuthUserTime } from "./authUsersTable";
import { matchSystemNotificationLocale } from "./browserLanguage";
import { dataTable, inputRow, providerNames, purposeNames, selectRow, textRow, toggleRow } from "./fields";
import { openProviderDrawer } from "./providerDrawer";

export function pageAuthentication() {
    app.store.title = "认证服务";
    const data = store({
        loading: true,
        config: null,
        busy: false,
        tab: "认证方式",
        templates: [],
        defaults: [],
        audit: [],
        selected: null,
        selectedLoading: false,
        selectedError: "",
        revealedSubjects: {},
        extraDraft: "{}",
        policy: {},
        locale: "zh-CN",
        templateLocale: "zh-CN",
        productNames: {},
        savedProductNames: {},
        templatePurpose: "login",
        templateChannel: "email",
        template: {},
        savedTemplate: null,
        preview: null,
        testChannel: "email",
        testTarget: "",
        testPurpose: "login",
        testLocale: "",
        testResult: "",
        meta: {},
    });
    const send = (path, body) =>
        app.pb.send("/api/auth/v1/admin/" + path, {
            method: body === undefined ? "GET" : "POST",
            ...(body === undefined ? {} : { body }),
        });
    async function run(fn, message = "设置已保存") {
        if (data.busy) return;
        data.busy = true;
        try {
            await fn();
            if (message) app.toasts.success(message);
        } catch (err) {
            app.checkApiError(err);
        } finally {
            data.busy = false;
        }
    }
    const button = (label, fn, primary = false, message = "", disabled = () => false) =>
        t.button({
            type: "button",
            className: primary ? "btn auth-primary" : "btn secondary",
            disabled: () => data.busy || disabled(),
            onclick: () => run(fn, message),
        }, label);
    const saveButton = (label, fn) => t.div({ className: "auth-actions" }, button(label, fn, true, "设置已保存"));
    const languages = () => data.config.locales.map(x => ({ value: x.code, label: x.name }));
    const section = (title, ...children) =>
        t.section({ className: "auth-settings-section" }, t.h4(null, title), ...children);
    const isSelectedTemplate = x =>
        x.locale === data.templateLocale && x.channel === data.templateChannel && x.purpose === data.templatePurpose;
    function selectTemplate() {
        const current = data.templates.find(isSelectedTemplate);
        data.savedTemplate = current || null;
        data.template = current ? { ...current } : {};
        data.preview = null;
    }
    function templateChanged() {
        const saved = data.savedTemplate;
        return !!saved && ["subject", "body", "provider_template_id", "param_order"].some(
            key => (data.template[key] ?? "") !== (saved[key] ?? ""),
        );
    }
    function productNameChanged() {
        return (data.productNames[data.templateLocale] || "") !== (data.savedProductNames[data.templateLocale] || "");
    }
    async function load() {
        const [config, templates, defaults, settings, audit] = await Promise.all([
            send("config"),
            send("templates"),
            send("templates/defaults"),
            app.pb.settings.getAll(),
            send("audit"),
        ]);
        if (!data.config) data.templateLocale = config.default_locale;
        data.config = config;
        if (!data.testLocale) data.testLocale = matchSystemNotificationLocale(config.locales, config.default_locale);
        data.templates = templates;
        data.defaults = defaults;
        data.audit = audit;
        data.policy = { ...config.policy };
        data.locale = config.default_locale;
        data.meta = { ...settings.meta };
        data.productNames = { ...(settings.meta.appNames || {}) };
        data.savedProductNames = { ...data.productNames };
        app.store.authServiceMode = config.mode;
        selectTemplate();
    }
    load().catch(err => app.checkApiError(err)).finally(() => data.loading = false);
    async function toggleProvider(p) {
        if (!p.enabled && p.key === "phone" && !p.ready) {
            openProviderDrawer(p, send, load, true);
            return;
        }
        if (!p.enabled && !p.ready && ["apple", "google", "wechat", "tencent_sms"].includes(p.key)) {
            openProviderDrawer(p, send, load, true);
            return;
        }
        await send("providers/" + p.key, { enabled: !p.enabled, config: p.config });
        await load();
        app.toasts.success(providerNames[p.key] + (p.enabled ? "已停用" : "已启用"));
    }
    function methods() {
        return t.div(
            null,
            dataTable(
                ["认证方式", "启用状态", "操作"],
                data.config.providers.filter(x => x.kind === "login").map(p => [
                    ["email", "phone", "apple", "google", "wechat"].includes(p.key)
                        ? t.button(
                            {
                                type: "button",
                                className: "auth-provider-cell",
                                onclick: () => openProviderDrawer(p, send, load),
                            },
                            providerNames[p.key],
                            t.i({ className: "ri-arrow-right-s-line" }),
                        )
                        : providerNames[p.key],
                    t.span({
                        className: p.enabled
                            ? (p.ready ? "auth-status enabled" : "auth-status pending")
                            : "auth-status",
                    }, p.enabled ? (p.ready ? "已启用" : "已启用 · 待配置") : "未启用"),
                    t.div(
                        { className: "auth-actions" },
                        button(p.enabled ? "停用" : "启用", () => toggleProvider(p)),
                        p.enabled && ["email", "phone", "apple", "google", "wechat"].includes(p.key)
                            ? button("配置", async () => openProviderDrawer(p, send, load))
                            : null,
                    ),
                ]),
            ),
            t.p(
                { className: "txt-hint" },
                "点击认证方式打开右侧配置；邮件和短信服务器及发送测试在「设置 → 邮件与短信」中管理。停用会阻止该方式的新登录。",
            ),
        );
    }
    async function saveTemplate() {
        if (productNameChanged()) {
            const settings = await app.pb.settings.update({ meta: { appNames: { ...data.productNames } } });
            app.store.settings = settings;
            data.savedProductNames = { ...data.productNames };
        }
        if (templateChanged()) {
            const saved = await send("templates", { ...data.template });
            data.templates = data.templates.filter(row => !isSelectedTemplate(row));
            data.templates.push(saved);
            if (isSelectedTemplate(saved)) selectTemplate();
        }
    }
    function configuration() {
        return t.div(
            { className: "auth-settings-form" },
            section(
                "安全配置",
                toggleRow("允许新用户注册", data.policy, "registration_enabled"),
                inputRow("密码 / 验证码尝试次数计算周期（分钟）", data.policy, "attempt_window_seconds", {
                    type: "number",
                    scale: 60,
                    min: 1,
                    max: 1440,
                    hint: "默认 60 分钟。按同一账号累计失败次数。",
                }),
                inputRow("密码 / 验证码最大失败次数", data.policy, "max_failures", {
                    type: "number",
                    min: 1,
                    max: 100,
                }),
                inputRow("密码 / 验证码校验冻结时长（小时）", data.policy, "lock_seconds", {
                    type: "number",
                    scale: 3600,
                    min: 1,
                    max: 168,
                    hint: "默认 24 小时。",
                }),
                inputRow("密码最小长度", data.policy, "password_min_length", {
                    type: "number",
                    min: 8,
                    max: 128,
                    hint: "默认 8 位；服务端使用 Argon2id 保存密码摘要。",
                }),
                inputRow("验证码有效期（秒）", data.policy, "code_seconds", { type: "number", min: 60, max: 900 }),
                inputRow("单个验证码最大尝试次数", data.policy, "code_attempts", { type: "number", min: 1, max: 10 }),
                inputRow("验证码重发间隔（秒）", data.policy, "code_resend_seconds", {
                    type: "number",
                    min: 30,
                    max: 300,
                }),
                inputRow("访问凭证有效期（秒）", data.policy, "access_seconds", { type: "number", min: 60, max: 3600 }),
                inputRow("会话空闲有效期（秒）", data.policy, "idle_seconds", {
                    type: "number",
                    min: 0,
                    max: 31536000,
                    hint: "设为 0 表示不限。刷新时检查距上次成功刷新的时间。",
                }),
                inputRow("会话最长有效期（秒）", data.policy, "absolute_seconds", {
                    type: "number",
                    min: 0,
                    max: 31536000,
                    hint: "设为 0 表示不限。刷新时检查距登录的时间。",
                }),
                inputRow("请求签名时间窗口（秒）", data.policy, "signature_window_seconds", {
                    type: "number",
                    min: 30,
                    max: 300,
                }),
                selectRow("默认通知语言", data, "locale", languages()),
                saveButton("保存安全配置", async () => {
                    await send("policy", {
                        policy: { ...data.policy },
                        default_locale: data.locale,
                        version: data.config.version,
                    });
                    await load();
                }),
            ),
            templateSection(),
            section(
                "验证码发送测试",
                selectRow("发送渠道", data, "testChannel", [{ value: "email", label: "邮箱" }, {
                    value: "phone",
                    label: "手机号（+86）",
                }]),
                inputRow("接收邮箱 / 手机号", data, "testTarget", {
                    placeholder: "邮箱地址或 +86 手机号",
                }),
                selectRow(
                    "验证码用途",
                    data,
                    "testPurpose",
                    Object.entries(purposeNames).filter(([key]) => !["security", "login_notice"].includes(key)).map(
                        ([value, label]) => ({ value, label }),
                    ),
                ),
                selectRow("发送语言", data, "testLocale", languages()),
                button("发送测试验证码", async () => {
                    const result = await send("test-delivery", {
                        channel: data.testChannel,
                        target: data.testTarget,
                        purpose: data.testPurpose,
                        locale: data.testLocale,
                    });
                    app.toasts.success("发送语言：" + result.locale + "。验证码已提交发送。", { duration: 2000 });
                }),
            ),
        );
    }
    function templateSection() {
        return section(
            "验证码 / 通知模板",
            selectRow("语言", data, "templateLocale", languages(), selectTemplate),
            t.p(
                { className: "txt-hint" },
                "默认产品名称：" + data.meta.appName
                    + "。在设置 → 应用设置中修改默认名称与 Logo。此处留空使用默认名称；通知模板中的 PRODUCT_NAME 按模板语言取值。",
            ),
            () =>
                inputRow("该语言产品名称", data.productNames, data.templateLocale, {
                    maxlength: 255,
                    placeholder: data.meta.appName,
                }),
            selectRow("通知渠道", data, "templateChannel", [{ value: "email", label: "邮件" }, {
                value: "phone",
                label: "短信",
            }], () => {
                if (
                    data.templateChannel === "phone" && ["security", "login_notice"].includes(data.templatePurpose)
                ) data.templatePurpose = "login";
                selectTemplate();
            }),
            () =>
                selectRow(
                    "模板用途",
                    data,
                    "templatePurpose",
                    Object.entries(purposeNames).filter(([k]) =>
                        data.templateChannel === "email" || !["security", "login_notice"].includes(k)
                    ).map(([value, label]) => ({ value, label })),
                    selectTemplate,
                ),
            () =>
                data.savedTemplate && t.div(
                    { className: "auth-template-editor" },
                    t.p(
                        { className: "auth-inline-note" },
                        data.templatePurpose === "login_notice" ? "发送时使用默认通知语言。" : "保存后生效。",
                    ),
                    data.templateChannel === "email"
                        ? inputRow("邮件标题模板", data.template, "subject", {
                            maxlength: 300,
                            disabled: () => data.busy,
                        })
                        : null,
                    textRow(
                        data.templateChannel === "email" ? "邮件正文模板" : "短信内容模板",
                        data.template,
                        "body",
                        6,
                        { disabled: () => data.busy },
                    ),
                    t.p(
                        { className: "txt-hint" },
                        ["security", "login_notice"].includes(data.templatePurpose)
                            ? "可用参数：{{PRODUCT_NAME}} 产品名称；新设备登录通知还可使用 {{ALERT_INFO}} 登录时间、IP 和设备信息。"
                            : "可用参数：{{PRODUCT_NAME}} 产品名称；{{CODE}} 验证码；{{EXPIRES_MINUTES}} 有效分钟数。验证码模板必须包含 {{CODE}}。",
                    ),
                    data.templateChannel === "phone"
                        ? t.div(
                            null,
                            inputRow("腾讯云已审核模板 ID", data.template, "provider_template_id", {
                                disabled: () => data.busy,
                            }),
                            t.p(
                                { className: "txt-hint" },
                                "短信参数顺序：第 1 个为验证码，第 2 个为有效分钟数。请在服务商模板中使用同一顺序。",
                            ),
                        )
                        : null,
                    t.div(
                        { className: "auth-actions" },
                        button("预览", async () =>
                            data.preview = await send("templates/preview", {
                                locale: data.templateLocale,
                                subject: data.template.subject || "",
                                body: data.template.body,
                            }), false),
                        button("恢复内置默认", async () => {
                            const row = data.defaults.find(isSelectedTemplate);
                            data.template.subject = row.subject;
                            data.template.body = row.body;
                            data.template.param_order = row.param_order;
                            data.preview = null;
                        }),
                        button("保存", saveTemplate, true, "名称和模板已保存", () =>
                            !templateChanged() && !productNameChanged()),
                    ),
                    () =>
                        data.preview
                            ? t.div(
                                { className: "auth-email-preview", dir: "auto" },
                                t.strong(null, data.preview.subject),
                                t.p({ style: "white-space:pre-wrap" }, data.preview.body),
                            )
                            : null,
                ),
        );
    }
    async function refreshSelected(userID, draft = true) {
        data.selectedLoading = true;
        data.selectedError = "";
        try {
            const selected = await send("users/" + userID);
            selected.identities ||= [];
            selected.devices ||= [];
            selected.sessions ||= [];
            data.selected = selected;
            if (draft) data.extraDraft = JSON.stringify(selected.user.extra || {}, null, 2);
        } catch (err) {
            data.selectedError = err?.response?.message || err?.message || "加载用户身份与设备失败，请重试。";
            throw err;
        } finally {
            data.selectedLoading = false;
        }
    }
    function openUserDrawer(userID) {
        data.selected = null;
        data.revealedSubjects = {};
        let modal;
        const close = () => app.modals.close(modal);
        const revokeSession = async sessionID => {
            await send("sessions/revoke", { session_id: sessionID });
            await refreshSelected(userID, false);
        };
        const revokeDevice = async deviceID => {
            await send("devices/revoke", { device_id: deviceID });
            await refreshSelected(userID, false);
        };
        modal = t.div(
            {
                className: "modal auth-user-drawer",
                role: "dialog",
                ariaModal: "true",
                ariaLabel: "用户身份与设备",
                onafterclose: el => {
                    data.revealedSubjects = {};
                    el.remove();
                },
            },
            t.header(
                { className: "modal-header isolated" },
                t.h5({ className: "m-r-auto" }, "用户身份与设备"),
                t.button(
                    { type: "button", className: "btn transparent circle", ariaLabel: "关闭", onclick: close },
                    t.i({ className: "ri-close-line" }),
                ),
            ),
            t.div(
                { className: "modal-content auth-user-content" },
                () => {
                    const current = data.selected;
                    if (data.selectedLoading) return t.p({ className: "txt-hint" }, "正在加载用户身份与设备…");
                    if (data.selectedError) {
                        return t.div(
                            { className: "auth-user-section" },
                            t.h4(null, "加载失败"),
                            t.p({ role: "alert" }, data.selectedError),
                            button("重试", () => refreshSelected(userID)),
                        );
                    }
                    if (!current || current.user.id !== userID) {
                        return t.p({ className: "txt-hint" }, "正在加载用户资料…");
                    }
                    const identities = current.identities || [];
                    const devices = current.devices || [];
                    const allSessions = current.sessions || [];
                    return t.div(
                        null,
                        t.section(
                            { className: "auth-user-section" },
                            t.h4(null, "用户资料"),
                            t.div(
                                { className: "auth-account-drawer-uid" },
                                t.span(null, `UID ${current.user.id}`),
                                button(
                                    "复制 UID",
                                    () => navigator.clipboard.writeText(current.user.id),
                                    false,
                                    "已复制 UID",
                                ),
                            ),
                            t.p(
                                null,
                                `昵称：${current.user.name || "未设置昵称"} · ${
                                    current.user.account_type === "anonymous" ? "游客" : "正式用户"
                                } · ${current.user.status === "active" ? "正常" : "停用"}`,
                            ),
                            t.p(null, `创建时间 ${formatAuthUserTime(current.created)}`),
                            t.p(null, `最近登录 ${formatAuthUserTime(current.last_login_at)}`),
                            t.label({ className: "field-label" }, "用户扩展数据（JSON 字典）"),
                            t.textarea({
                                className: "input",
                                rows: 7,
                                value: () => data.extraDraft,
                                oninput: e => data.extraDraft = e.target.value,
                                style: "width:100%;font-family:monospace",
                            }),
                            button("保存扩展数据", async () => {
                                let extra;
                                try {
                                    extra = JSON.parse(data.extraDraft);
                                } catch {
                                    throw new Error("扩展数据必须是有效 JSON");
                                }
                                if (!extra || Array.isArray(extra) || typeof extra !== "object") {
                                    throw new Error("扩展数据必须是 JSON 对象");
                                }
                                await send("users/" + userID + "/extra", { extra });
                                await refreshSelected(userID);
                            }, true),
                        ),
                        t.section(
                            { className: "auth-user-section" },
                            t.h4(null, "已绑定身份"),
                            dataTable(
                                ["登录方式", "身份标识", "验证时间", "状态"],
                                identities.map(i => [
                                    providerNames[i.provider] || i.provider,
                                    ["email", "phone"].includes(i.provider)
                                        ? t.div(
                                            { className: "auth-account-drawer-identity" },
                                            t.span(null, () => data.revealedSubjects[i.id] || i.subject),
                                            () =>
                                                data.revealedSubjects[i.id]
                                                    ? null
                                                    : button("查看完整标识", async () => {
                                                        const result = await send(
                                                            `users/${encodeURIComponent(userID)}/identities/${
                                                                encodeURIComponent(i.id)
                                                            }/subject`,
                                                        );
                                                        if (modal.isConnected) {
                                                            data.revealedSubjects = {
                                                                ...data.revealedSubjects,
                                                                [i.id]: result.subject,
                                                            };
                                                        }
                                                    }),
                                        )
                                        : i.subject,
                                    i.verified_at ? new Date(i.verified_at * 1000).toLocaleString() : "未验证",
                                    i.disabled_at ? "已停用" : "有效",
                                ]),
                            ),
                        ),
                        t.section(
                            { className: "auth-user-section" },
                            t.h4(null, "登录设备"),
                            devices.length
                                ? devices.map(device => {
                                    const sessions = allSessions.filter(session => session.device_id === device.id);
                                    return t.article(
                                        { className: "auth-device-card" },
                                        t.div(
                                            { className: "auth-device-heading" },
                                            t.div(
                                                null,
                                                t.label(
                                                    { className: "field-label" },
                                                    `设备：${device.model || device.platform || "未知设备"}`,
                                                ),
                                                t.p(
                                                    { className: "txt-hint" },
                                                    `${device.platform} · ${device.os_version || "系统版本未知"}`,
                                                ),
                                            ),
                                            button("撤销此设备全部会话", () => revokeDevice(device.id)),
                                        ),
                                        t.div(
                                            { className: "auth-device-meta" },
                                            t.span(
                                                null,
                                                `App ${device.app_version || "未知"} (${device.app_build || "未知"})`,
                                            ),
                                            t.span(
                                                null,
                                                `首次登录：${new Date(device.first_seen_at * 1000).toLocaleString()}`,
                                            ),
                                            t.span(
                                                null,
                                                `最近活动：${new Date(device.last_seen_at * 1000).toLocaleString()}`,
                                            ),
                                            t.span(null, `最近 IP：${device.last_ip || "未知"}`),
                                            t.span(
                                                { title: device.user_agent || "" },
                                                `客户端：${device.user_agent || "未知"}`,
                                            ),
                                        ),
                                        dataTable(
                                            ["会话 ID", "创建时间", "最近活动", "最近刷新", "状态", "操作"],
                                            sessions.map(session => [
                                                session.id,
                                                new Date(session.created_at * 1000).toLocaleString(),
                                                new Date(session.last_seen_at * 1000).toLocaleString(),
                                                new Date(session.refreshed_at * 1000).toLocaleString(),
                                                session.revoked_at ? "已撤销" : "有效",
                                                session.revoked_at
                                                    ? "—"
                                                    : button("撤销会话", () => revokeSession(session.id)),
                                            ]),
                                        ),
                                    );
                                })
                                : t.p({ className: "txt-hint" }, "该用户尚未登记设备。"),
                        ),
                    );
                },
            ),
        );
        document.body.appendChild(modal);
        app.modals.open(modal);
        refreshSelected(userID).catch(() => {});
    }
    const users = authUsersTable(openUserDrawer);
    return t.div(
        { className: "page page-authentication" },
        t.div(
            { className: "page-content full-height" },
            t.header(
                { className: "page-header" },
                t.nav({ className: "breadcrumbs" }, t.div({ className: "breadcrumb-item" }, "认证服务")),
            ),
            t.div(
                { className: "wrapper platform-content m-b-base" },
                t.h3(null, "认证服务"),
                t.p({ className: "txt-hint" }, "管理登录方式、用户、安全配置与多语言通知。"),
                t.div(
                    { className: "auth-tabs", role: "tablist", ariaLabel: "认证服务" },
                    ...["认证方式", "认证用户", "配置", "用量与审计"].map(tab =>
                        t.button({
                            type: "button",
                            role: "tab",
                            ariaSelected: () => data.tab === tab ? "true" : "false",
                            className: () => data.tab === tab ? "auth-tab active" : "auth-tab",
                            onclick: () => {
                                if (data.tab === tab) return;
                                data.tab = tab;
                                if (tab === "认证用户") users.load();
                            },
                        }, tab)
                    ),
                ),
                () => {
                    if (data.tab === "认证用户") return users.render();
                    if (data.loading) return t.p(null, "正在加载认证设置…");
                    if (!data.config) return button("重试", load);
                    if (data.tab === "认证方式") return methods();
                    if (data.tab === "配置") return configuration();
                    return t.div(
                        null,
                        button("刷新", load),
                        dataTable(
                            ["事件", "结果", "用户", "目标", "时间"],
                            data.audit.map(
                                x => [
                                    x.event,
                                    x.result,
                                    x.user_id,
                                    x.masked_target,
                                    new Date(x.created_at * 1000).toLocaleString(),
                                ],
                            ),
                        ),
                    );
                },
            ),
        ),
    );
}
