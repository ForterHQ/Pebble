import { inputRow, providerNames, toggleRow } from "./fields";

export function openProviderDrawer(provider, send, reload, enable = false) {
    const data = store({ config: { ...provider.config }, secret: "", busy: false });
    const key = provider.key;
    const isSMS = key === "tencent_sms";
    const needsNativeConfig = key !== "apple" || !provider.android_ready;
    const isLogin = key === "email" || key === "phone";
    let modal;
    const formId = "auth-provider-" + app.utils.randomString();
    async function save() {
        if (data.busy) return;
        data.busy = true;
        try {
            await send("providers/" + key, {
                enabled: enable || provider.enabled,
                config: { ...data.config },
                secret: data.secret,
            });
            await reload();
            app.modals.close(modal);
            app.toasts.success(providerNames[key] + (enable ? "已启用" : "配置已保存"));
        } catch (err) {
            app.checkApiError(err);
        } finally {
            data.busy = false;
        }
    }
    const fields = [];
    if (isLogin) {
        fields.push(
            toggleRow("密码登录", data.config, "password", "允许使用密码登录"),
            toggleRow("验证码登录", data.config, "code", "允许使用验证码登录；未注册用户验证后自动注册"),
            t.p(
                { className: "auth-inline-note" },
                "注册时必须验证邮箱或手机号。服务器、发送方式与发送测试请在设置 → 邮件与短信配置。",
            ),
            t.a(
                { href: "#/settings/mail", className: "link-primary", onclick: () => app.modals.close(modal) },
                "前往邮件与短信设置",
            ),
        );
    } else if (isSMS) {
        data.config.region ||= "ap-guangzhou";
        fields.push(
            inputRow("SecretId", data.config, "secret_id", { required: true }),
            inputRow("短信应用 SDK AppID", data.config, "app_id", { required: true }),
            inputRow("短信签名", data.config, "sign_name", { required: true }),
            inputRow("地域", data.config, "region", { required: true }),
        );
        if (app.store.authServiceMode === "development") {
            fields.push();
        }
    } else {
        fields.push(
            inputRow(
                key === "apple" ? "客户端 ID（iOS Bundle ID）" : key === "wechat" ? "微信 AppID" : "Google Client ID",
                data.config,
                "client_id",
                { required: needsNativeConfig },
            ),
        );
        if (key === "apple" && provider.android_ready) {
            fields.push(
                t.p(
                    { className: "auth-inline-note" },
                    "Android 网页登录已配置。仅接入 Android 时，可留空 iOS 登录凭据。",
                ),
            );
        }
        if (key === "google") {
            fields.push(
                inputRow("重定向 URI", data.config, "redirect_uri", {
                    hint: "使用授权码交换时填写，必须与 Google 控制台一致。",
                }),
            );
        }
    }
    if (!isLogin && key !== "google") {
        fields.push(
            inputRow(
                isSMS ? "SecretKey" : key === "apple" ? "Apple Client Secret（JWT）" : "微信 AppSecret",
                data,
                "secret",
                {
                    type: "password",
                    autocomplete: "new-password",
                    required: needsNativeConfig && !provider.secret_set,
                    placeholder: provider.secret_set ? "已配置；留空保留现有密钥" : "请输入密钥",
                },
            ),
        );
    }
    modal = t.div(
        {
            className: "modal auth-provider-drawer",
            role: "dialog",
            ariaModal: "true",
            ariaLabel: providerNames[key] + "配置",
            onbeforeclose: () => !data.busy,
            onafterclose: el => el.remove(),
        },
        t.header(
            { className: "modal-header" },
            t.h5({ className: "m-r-auto" }, providerNames[key] + "配置"),
            t.button({
                type: "button",
                className: "btn transparent circle",
                ariaLabel: "关闭配置",
                onclick: () => app.modals.close(modal),
            }, t.i({ className: "ri-close-line" })),
        ),
        t.form(
            {
                id: formId,
                className: "modal-content auth-settings-form",
                onsubmit: e => {
                    e.preventDefault();
                    save();
                },
            },
            t.p(
                { className: "txt-hint" },
                isSMS
                    ? "通过 HTTPS API 发送短信，无需安装短信 SDK。短信模板请在认证服务 → 配置中按语言设置。"
                    : isLogin
                    ? "配置此登录方式允许使用的验证方法。"
                    : "登录凭据仅保存在服务端。",
            ),
            ...fields,
        ),
        t.footer(
            { className: "modal-footer" },
            t.button({
                type: "button",
                className: "btn secondary m-r-auto",
                disabled: () => data.busy,
                onclick: () => app.modals.close(modal),
            }, "取消"),
            t.button({
                type: "submit",
                "html-form": formId,
                className: () => "btn auth-primary " + (data.busy ? "loading" : ""),
                disabled: () => data.busy,
            }, enable ? "保存并启用" : "保存配置"),
        ),
    );
    document.body.appendChild(modal);
    app.modals.open(modal);
}
