import { matchSystemNotificationLocale } from "../../platform/authentication/browserLanguage";
import { dataTable, inputRow, providerNames, selectRow, textRow } from "../../platform/authentication/fields";
import { openProviderDrawer } from "../../platform/authentication/providerDrawer";
import { settingsSidebar } from "../settingsSidebar";
import { readSMTPServers, smtpServerList } from "./smtpServerList";

export function pageNotificationSettings() {
    app.store.title = "邮件与短信";
    const data = store({
        loading: true,
        busy: false,
        config: null,
        smtpServers: [],
        meta: {},
        senderNames: {},
        senderLocale: "zh-CN",
        testTarget: "",
        testSubject: "",
        testBody: "",
        sendingTest: false,
        tab: "email",
    });
    const send = (path, body) =>
        app.pb.send("/api/auth/v1/admin/" + path, {
            method: body === undefined ? "GET" : "POST",
            ...(body === undefined ? {} : { body }),
        });
    function randomizeTestContent() {
        const token = app.utils.randomString(10).toUpperCase();
        const sentAt = new Date().toLocaleString("zh-CN");
        data.testSubject = `Pebble 邮件测试 ${token}`;
        data.testBody =
            `这是一封 Pebble 邮件发送测试。\n测试编号：${token}\n生成时间：${sentAt}\n收到此邮件表示邮件服务器已接受发送请求。`;
    }
    randomizeTestContent();
    async function load() {
        const [config, settings] = await Promise.all([send("config"), app.pb.settings.getAll()]);
        data.config = config;
        data.smtpServers = readSMTPServers(settings);
        data.meta = { ...settings.meta };
        data.senderNames = { ...(settings.meta.senderNames || {}) };
        if (!data.meta.senderAddress || data.meta.senderAddress === "support@example.com") {
            data.meta.senderAddress = "pebble@pebble.com";
            const meta = { senderAddress: data.meta.senderAddress };
            if (data.meta.senderName === "Support") {
                data.meta.senderName = data.meta.appName || "Pebble";
                meta.senderName = data.meta.senderName;
            }
            const updated = await app.pb.settings.update({ meta });
            app.store.settings = updated;
        }
        data.senderLocale = matchSystemNotificationLocale(config.locales, "en");
        app.store.authServiceMode = config.mode;
    }
    async function run(fn) {
        if (data.busy) return;
        data.busy = true;
        try {
            await fn();
        } catch (err) {
            app.checkApiError(err);
        } finally {
            data.busy = false;
        }
    }
    const button = (label, fn, primary = false) =>
        t.button({
            type: "button",
            className: primary ? "btn auth-primary" : "btn secondary",
            disabled: () => data.busy,
            onclick: () => run(fn),
        }, label);
    const saveButton = (label, fn) =>
        t.div(
            { className: "auth-actions" },
            button(label, async () => {
                await fn();
                app.toasts.success("设置已保存");
            }, true),
        );
    const section = (title, ...children) =>
        t.section({ className: "auth-settings-section" }, t.h4(null, title), ...children);
    load().catch(err => app.checkApiError(err)).finally(() => data.loading = false);
    function content() {
        if (data.loading) return t.p(null, "正在加载通知设置…");
        if (!data.config) return button("重试", load);
        const email = () =>
            t.div(
                { className: "auth-settings-form" },
                section(
                    "发件人信息",
                    selectRow(
                        "发件人语言",
                        data,
                        "senderLocale",
                        data.config.locales.map(x => ({ value: x.code, label: x.name })),
                    ),
                    inputRow("发件人名称", data.senderNames, data.senderLocale, {
                        placeholder: data.meta.appNames?.[data.senderLocale] || data.meta.appName,
                    }),
                    inputRow("发件人地址", data.meta, "senderAddress", { type: "email" }),
                    t.p(
                        { className: "txt-hint" },
                        "发件人名称按通知语言读取；留空时使用对应语言的产品名称，最终回退到默认应用名称。发件地址默认为 pebble@pebble.com。",
                    ),
                    saveButton("保存发件人信息", async () => {
                        const settings = await app.pb.settings.update({
                            meta: {
                                senderName: data.senderNames[data.senderLocale]
                                    || data.meta.appNames?.[data.senderLocale]
                                    || data.meta.appName,
                                senderNames: { ...data.senderNames },
                                senderAddress: data.meta.senderAddress,
                            },
                        });
                        app.store.settings = settings;
                        await load();
                    }),
                ),
                section(
                    "邮件传输",
                    smtpServerList(data, send, async smtpServers => {
                        const settings = await app.pb.settings.update({
                            smtpServers,
                            // The list takes over from the original single server, including when emptied.
                            smtp: { enabled: false, host: "", username: "", password: "", localName: "" },
                        });
                        app.store.settings = settings;
                        data.smtpServers = readSMTPServers(settings);
                    }),
                ),
            );
        const sms = () =>
            t.div(
                { className: "auth-settings-form" },
                section(
                    "短信服务器",
                    t.p(
                        { className: "txt-hint" },
                        "通过 HTTPS API 接入，无需短信 SDK。验证码 / 通知模板在认证服务 → 配置中按语言管理。",
                    ),
                    dataTable(
                        ["服务商", "状态", "操作"],
                        data.config.providers.filter(p => p.kind === "sms_delivery").map(p => [
                            providerNames[p.key],
                            p.enabled ? "已启用" : "未启用",
                            t.div(
                                { className: "auth-actions" },
                                button("配置", async () => openProviderDrawer(p, send, load)),
                                button(p.enabled ? "停用" : "启用", async () => {
                                    if (!p.enabled) {
                                        openProviderDrawer(p, send, load, true);
                                        return;
                                    }
                                    await send("providers/" + p.key, { enabled: false, config: p.config });
                                    await load();
                                }),
                            ),
                        ]),
                    ),
                ),
            );
        return t.div(
            null,
            t.div(
                { className: "auth-tabs", role: "tablist", ariaLabel: "邮件与短信设置" },
                [["email", "邮箱"], ["sms", "短信"]].map(([key, label]) =>
                    t.button({
                        type: "button",
                        role: "tab",
                        ariaSelected: () => data.tab === key,
                        className: () => data.tab === key ? "auth-tab active" : "auth-tab",
                        onclick: () => data.tab = key,
                    }, label)
                ),
            ),
            () =>
                data.tab === "email"
                    ? t.div(
                        null,
                        email(),
                        section(
                            "邮件发送测试",
                            inputRow("接收邮箱", data, "testTarget", { type: "email" }),
                            inputRow("邮件主题", data, "testSubject"),
                            textRow("邮件正文", data, "testBody", 5),
                            button(() => data.sendingTest ? "正在发送邮件…" : "发送测试邮件", async () => {
                                data.sendingTest = true;
                                try {
                                    const sent = await send("test-email", {
                                        target: data.testTarget,
                                        subject: data.testSubject,
                                        body: data.testBody,
                                        locale: data.senderLocale,
                                    });
                                    app.toasts.success(
                                        `测试邮件发送成功，已提交至${sent.email_transport || "邮件服务器"}。`,
                                        { duration: 3000, key: "mailTest" },
                                    );
                                    randomizeTestContent();
                                } finally {
                                    data.sendingTest = false;
                                }
                            }),
                        ),
                    )
                    : sms(),
        );
    }
    return t.div(
        { className: "page page-notification-settings" },
        settingsSidebar(),
        t.div(
            { className: "page-content full-height" },
            t.header(
                { className: "page-header" },
                t.nav(
                    { className: "breadcrumbs" },
                    t.div({ className: "breadcrumb-item" }, "设置"),
                    t.div({ className: "breadcrumb-item" }, "邮件与短信"),
                ),
            ),
            t.div({ className: "wrapper m-b-base" }, content),
            t.footer({ className: "page-footer" }, app.components.credits()),
        ),
    );
}
