import { settingsSidebar } from "../settingsSidebar";
import { batchAccordion } from "./batchAccordion";
import { rateLimitAccordion, sortRules } from "./rateLimitAccordion";
import { superuserAccordion } from "./superuserAccordion";
import { trustedProxyAccordion } from "./trustedProxyAccordion";

export function pageApplicationSettings() {
    app.store.title = "应用设置";

    const data = store({
        isLoading: false,
        isSaving: false,
        formSettings: null,
        originalFormSettings: null,
        get originalFormSettingsHash() {
            return JSON.stringify(data.originalFormSettings);
        },
        get formSettingsHash() {
            return JSON.stringify(data.formSettings);
        },
        get hasChanges() {
            return data.originalFormSettingsHash != data.formSettingsHash;
        },
    });

    loadSettings();

    async function loadSettings() {
        data.isLoading = true;

        try {
            const settings = await app.pb.settings.getAll();
            init(settings);

            data.isLoading = false;
        } catch (err) {
            if (!err.isAbort) {
                app.checkApiError(err);
                // data.isLoading = false; don't reset in case of a server error
            }
        }
    }

    function hasSuperuserIPsChanged() {
        return JSON.stringify(data.formSettings?.superuserIPs)
            != JSON.stringify(data.originalFormSettings?.superuserIPs);
    }

    async function saveWithConfirm() {
        const oldSuperuserIPs = app.utils.toArray(data.originalFormSettings?.superuserIPs);
        const superuserIPs = app.utils.toArray(data.formSettings?.superuserIPs);

        if (
            !superuserIPs.length
            // no change
            || JSON.stringify(oldSuperuserIPs) == JSON.stringify(superuserIPs)
        ) {
            return save();
        }

        return app.modals.confirm(
            t.div(
                { className: "txt-center" },
                t.h6(
                    null,
                    "允许访问的超级用户 IP 将变更为：",
                    t.br(),
                    t.strong(null, superuserIPs.join(", ")),
                ),
                t.p(null, "请确认列表中包含你当前的 IP，否则可能会被锁定在后台之外。"),
                t.p(
                    { className: "txt-hint" },
                    "配置前请参阅",
                    t.a({
                        href: "#/help/admin-access",
                        target: "_blank",
                        rel: "noopener noreferrer",
                        className: "link-primary txt-bold txt-sm",
                        textContent: "超级用户 IP 限制",
                    }),
                    "。",
                ),
            ),
            () => save(),
            null,
            { yesButton: "确认保存" },
        );
    }

    async function save() {
        if (data.isSaving || !data.hasChanges) {
            return;
        }

        data.isSaving = true;

        data.formSettings.rateLimits.rules = sortRules(data.formSettings.rateLimits.rules);

        try {
            const redacted = app.utils.filterRedactedProps(data.formSettings);

            const updatedSettings = await app.pb.settings.update(redacted);

            // reauthenticate to ensure that the superuser has still access
            if (hasSuperuserIPsChanged()) {
                try {
                    await app.pb.collection("_superusers").authRefresh();
                } catch (_) {
                    app.pb.authStore.clear();
                }
            }

            init(updatedSettings);

            app.toasts.success("应用设置已保存。");
        } catch (err) {
            app.checkApiError(err);
        }

        data.isSaving = false;
    }

    function init(settings = {}) {
        // refresh local app settings
        app.store.settings = JSON.parse(JSON.stringify(settings));

        // load from the css style as fallback
        if (!settings.meta?.accentColor) {
            const cssColor = window.getComputedStyle(document.documentElement)?.getPropertyValue("--accentColor");
            if (cssColor?.startsWith("#")) {
                settings.meta = settings.meta || {};
                settings.meta.accentColor = cssColor.toLowerCase() || "";
            }
        }

        data.originalFormSettings = {
            superuserIPs: settings.superuserIPs || [],
            meta: settings.meta || {},
            batch: settings.batch || {},
            trustedProxy: settings.trustedProxy || { headers: [] },
            rateLimits: settings.rateLimits || { excludedIPs: [], rules: [] },
        };

        sortRules(data.originalFormSettings.rateLimits.rules);

        data.formSettings = JSON.parse(JSON.stringify(data.originalFormSettings));
    }

    function reset() {
        data.formSettings = JSON.parse(data.originalFormSettingsHash);
    }

    return t.div(
        {
            pbEvent: "pageApplicationSettings",
            className: "page page-application-settings",
        },
        settingsSidebar(),
        t.div(
            { className: "page-content full-height" },
            t.header(
                { className: "page-header" },
                t.nav(
                    { className: "breadcrumbs" },
                    t.div({ className: "breadcrumb-item" }, "设置"),
                    t.div({ className: "breadcrumb-item" }, "应用设置"),
                ),
            ),
            t.div(
                { className: "wrapper m-b-base" },
                () => {
                    if (data.isLoading) {
                        return t.div({ className: "block txt-center" }, t.span({ className: "loader lg" }));
                    }

                    return t.form(
                        {
                            pbEvent: "applicationSettingsForm",
                            className: "grid application-settings-form",
                            inert: () => data.isSaving,
                            onsubmit: (e) => {
                                e.preventDefault();
                                saveWithConfirm();
                            },
                        },
                        t.div(
                            { className: "col-md-12" },
                            t.div(
                                { className: "field" },
                                t.label({ htmlFor: "brandLogo" }, "产品 Logo"),
                                t.div(
                                    { className: "pebble-logo-preview" },
                                    t.img({
                                        src: () =>
                                            data.formSettings.meta.logo
                                            || import.meta.env.BASE_URL + "images/logo.svg?v=pebble-brand-2",
                                        alt: "产品 Logo 预览",
                                    }),
                                ),
                                t.input({
                                    id: "brandLogo",
                                    type: "file",
                                    accept: "image/png,image/jpeg",
                                    onchange: async e => {
                                        const file = e.target.files?.[0];
                                        if (!file) return;
                                        if (
                                            !["image/png", "image/jpeg"].includes(file.type) || file.size > 512 * 1024
                                        ) {
                                            app.toasts.error("请选择 512 KB 以内的 PNG 或 JPEG 图片");
                                            e.target.value = "";
                                            return;
                                        }
                                        try {
                                            const logo = await new Promise((resolve, reject) => {
                                                const reader = new FileReader();
                                                reader.onload = () => resolve(reader.result);
                                                reader.onerror = reject;
                                                reader.readAsDataURL(file);
                                            });
                                            data.formSettings.meta.logo = logo;
                                        } catch {
                                            app.toasts.error("读取图片失败，请重新选择");
                                        }
                                        e.target.value = "";
                                    },
                                }),
                                t.p(
                                    { className: "field-help" },
                                    "PNG / JPEG，最大 512 KB、2048 × 2048。保存后应用于后台、登录页及浏览器图标。",
                                ),
                                t.button({
                                    type: "button",
                                    className: "btn secondary sm",
                                    onclick: () => data.formSettings.meta.logo = "",
                                }, "恢复 Pebble 默认 Logo"),
                            ),
                        ),
                        t.div(
                            { className: "col-md-5" },
                            t.div(
                                { className: "field" },
                                t.label({ htmlFor: "meta.appName" }, "默认产品名称"),
                                t.p(
                                    { className: "field-help" },
                                    "默认 Pebble；各语言产品名及验证码 / 通知模板请在认证服务 → 配置中修改。",
                                ),
                                t.input({
                                    id: "meta.appName",
                                    name: "meta.appName",
                                    type: "text",
                                    required: true,
                                    value: () => data.formSettings.meta.appName || "",
                                    oninput: (e) => (data.formSettings.meta.appName = e.target.value),
                                }),
                            ),
                        ),
                        t.div(
                            { className: "col-md-5" },
                            t.div(
                                { className: "field" },
                                t.label({ htmlFor: "meta.appURL" }, "应用地址"),
                                t.input({
                                    id: "meta.appURL",
                                    name: "meta.appURL",
                                    // note: text for compatibility with older versions
                                    //
                                    // @todo consider reverting back to "url" once enforced on the backend too
                                    type: "text",
                                    required: true,
                                    value: () => data.formSettings.meta.appURL || "",
                                    oninput: (e) => (data.formSettings.meta.appURL = e.target.value),
                                }),
                            ),
                        ),
                        t.div(
                            { className: "col-md-2" },
                            // pass isSaving to ensure that it will be rerendered after save
                            () => accentColorField(data, data.isSaving),
                        ),
                        t.div(
                            { className: "col-lg-12" },
                            () => batchAccordion(data),
                            () => trustedProxyAccordion(data),
                            () => rateLimitAccordion(data),
                            () => superuserAccordion(data),
                        ),
                        t.div(
                            { className: "col-lg-12" },
                            t.div(
                                { className: "field" },
                                t.input({
                                    id: "meta.hideControls",
                                    name: "meta.hideControls",
                                    type: "checkbox",
                                    className: "switch",
                                    checked: () => data.formSettings.meta.hideControls,
                                    onchange: (e) => (data.formSettings.meta.hideControls = e.target.checked),
                                }),
                                t.label(
                                    { htmlFor: "meta.hideControls" },
                                    t.span({ className: "txt" }, "隐藏并锁定集合与记录管理操作"),
                                    t.i({
                                        className: "ri-information-line link-hint",
                                        ariaDescription: app.attrs.tooltip(
                                            "启用后可避免在生产环境中误操作：集合的新建和更新按钮将隐藏，更新记录时也需要额外解锁后才能保存。",
                                        ),
                                    }),
                                ),
                            ),
                        ),
                        t.div({ className: "col-lg-12" }, t.hr()),
                        t.div(
                            { className: "col-lg-12" },
                            t.div(
                                { className: "flex" },
                                t.div({ className: "m-r-auto" }),
                                t.button(
                                    {
                                        type: "button",
                                        className: "btn transparent secondary",
                                        disabled: () => data.isSaving,
                                        hidden: () => !data.hasChanges,
                                        onclick: reset,
                                    },
                                    t.span({ className: "txt" }, "Cancel"),
                                ),
                                t.button(
                                    {
                                        className: () => `btn expanded-lg ${data.isSaving ? "loading" : ""}`,
                                        disabled: () => !data.hasChanges || data.isSaving,
                                    },
                                    t.span({ className: "txt" }, "保存更改"),
                                ),
                            ),
                        ),
                    );
                },
            ),
            t.footer({ className: "page-footer" }, app.components.credits()),
        ),
    );
}

function accentColorField(pageData) {
    const uniqueId = "accent_" + app.utils.randomString();

    const local = store({
        isTooLight: false,
    });

    let colorChangeTimeoutId;
    let tempNoAnimationTimeoutId;

    function changeAccentColor(color) {
        // temporary disable animations to minimize flickering
        clearTimeout(tempNoAnimationTimeoutId);
        document.documentElement.style.setProperty("--animationSpeed", "0");

        if (color) {
            document.documentElement.style.setProperty("--accentColor", color.toLowerCase());
        } else {
            document.documentElement.style.removeProperty("--accentColor");
        }

        // restore animation
        tempNoAnimationTimeoutId = setTimeout(() => {
            document.documentElement.style.removeProperty("--animationSpeed");
        }, 100);
    }

    const watchers = [
        watch(() => pageData.formSettings?.meta?.accentColor, (newColor) => {
            clearTimeout(colorChangeTimeoutId);
            colorChangeTimeoutId = setTimeout(() => {
                changeAccentColor(newColor);
            }, 100);
        }),
    ];

    return t.div(
        {
            className: "field",
            ariaDescription: app.attrs.tooltip(() => local.isTooLight ? "颜色过浅，请选择更深的颜色" : ""),
            onunmount: () => {
                clearTimeout(colorChangeTimeoutId);
                changeAccentColor(pageData.formSettings.meta.accentColor);
                watchers.forEach((w) => w?.unwatch());
            },
        },
        t.label(
            { htmlFor: uniqueId },
            t.span({ className: "txt" }, "主题色"),
            t.i({
                hidden: () => !local.isTooLight,
                className: "txt-warning ri-alert-line",
            }),
        ),
        app.components.colorPicker({
            id: uniqueId,
            name: "meta.accentColor",
            predefinedColors: () => app.store.predefinedAccentColors,
            value: () => pageData.formSettings.meta.accentColor,
            onchange: (color) => {
                // @todo consider removing the constraint once contrast-color is implemented
                local.isTooLight = false;
                if (!app.utils.isDarkEnoughForWhiteText(color)) {
                    local.isTooLight = true;
                    return;
                }

                pageData.formSettings.meta.accentColor = color;
            },
        }),
    );
}
