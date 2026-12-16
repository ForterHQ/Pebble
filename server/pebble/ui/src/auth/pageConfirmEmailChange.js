import Pebble, { getTokenPayload } from "pebble-client";

export function pageConfirmEmailChange(route) {
    const token = route.params?.token || "";
    const tokenPayload = getTokenPayload(token);

    if (!tokenPayload.newEmail || !tokenPayload.collectionId) {
        app.toasts.error("邮箱变更令牌无效或已过期。"), window.location.hash = "#/";
        return;
    }

    app.store.title = "确认变更邮箱";

    const data = store({
        password: "",
        isSubmitting: false,
        isSuccess: false,
        showPassword: false,
    });

    async function submit() {
        if (data.isSubmitting) {
            return;
        }

        data.isSubmitting = true;

        // init a custom client to avoid interfering with the superuser state
        const client = new Pebble(app.pb.baseURL);

        try {
            await client.collection(tokenPayload.collectionId).confirmEmailChange(token, data.password);
            data.isSuccess = true;
        } catch (err) {
            app.checkApiError(err);
            data.isSuccess = false;
        }

        data.isSubmitting = false;
    }

    return t.div(
        {
            pbEvent: "pageConfirmEmailChange",
            className: "wrapper sm m-auto p-b-base",
        },
        t.header(
            { className: "txt-center m-b-base" },
            t.img({ className: "main-logo", src: () => app.store.mainLogo, ariaHidden: true, alt: "应用标志" }),
            t.h5({ className: "m-t-10" }, () => app.store.title),
        ),
        () => {
            if (data.isSuccess) {
                return t.div(
                    {
                        pbEvent: "confirmEmailChangeAlert",
                        className: "alert success txt-center",
                    },
                    t.p(null, "邮箱已成功变更。"),
                    t.p(null, "你现在可以使用新邮箱地址返回登录。"),
                );
            }

            return t.form(
                {
                    pbEvent: "confirmEmailChangeForm",
                    className: "grid confirm-email-change-form",
                    onsubmit: (e) => {
                        e.preventDefault();
                        submit();
                    },
                },
                t.div(
                    { className: "col-12" },
                    t.div(
                        { className: "content txt-center m-b-sm" },
                        "请输入密码，确认将邮箱地址变更为",
                        t.strong(null, tokenPayload.newEmail),
                        ":",
                    ),
                    t.div(
                        { className: "fields" },
                        t.div(
                            { className: "field" },
                            t.label({ htmlFor: "password_confirm" }, "密码"),
                            t.input({
                                id: "password_confirm",
                                name: "password",
                                required: true,
                                autofocus: true,
                                type: () => (data.showPassword ? "text" : "password"),
                                value: () => data.password,
                                oninput: (e) => (data.password = e.target.value),
                            }),
                        ),
                        t.div(
                            { className: "field addon" },
                            t.button(
                                {
                                    type: "button",
                                    tabIndex: -1,
                                    className: "btn sm transparent secondary circle tooltip-right",
                                    ariaLabel: app.attrs.tooltip(() => data.showPassword ? "隐藏密码" : "显示密码"),
                                    onclick: () => (data.showPassword = !data.showPassword),
                                },
                                t.i({
                                    className: () => (data.showPassword ? "ri-eye-off-line" : "ri-eye-line"),
                                    ariaHidden: true,
                                }),
                            ),
                        ),
                    ),
                ),
                t.div(
                    { className: "col-12" },
                    t.button(
                        {
                            className: () => `btn lg block ${data.isSubmitting ? "loading" : ""}`,
                            disabled: () => data.isSubmitting,
                        },
                        t.span({ className: "txt" }, "确认新邮箱"),
                    ),
                ),
            );
        },
    );
}
