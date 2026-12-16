export function pageSuperuserLogin(route) {
    app.store.showHeader = true;
    app.store.title = "超级管理员登录";

    const data = store({
        authMethods: {},
        adminInitialized: null,
        adminStatusLoaded: false,
        isFirstAdminSubmitting: false,
        firstAdminEmail: "",
        firstAdminPassword: "",
        firstAdminPasswordConfirm: "",
        showFirstAdminPassword: false,
        showFirstAdminPasswordConfirm: false,

        identity: route.query.demoEmail?.[0] || "",
        password: route.query.demoPassword?.[0] || "",
        showPassword: false,

        otpId: "",
        lastOTPId: "",
        otpEmail: "",
        otpPassword: "",

        mfaId: "",
        totalSteps: 1,
        get currentStep() {
            return 1 + !!data.mfaId + !!data.otpId;
        },

        isAuthMethodsLoading: true,
        isPasswordAuthSubmitting: false,
        isOTPRequestSubmitting: false,
        isOTPAuthSubmitting: false,
    });

    async function loadAuthMethods() {
        data.isAuthMethodsLoading = true;

        try {
            const systemStatus = await app.pb.send("/api/sync/v1/system/status", { method: "GET" });
            data.adminInitialized = !!systemStatus.admin_initialized;
            data.adminStatusLoaded = true;
            if (!data.adminInitialized) {
                data.isAuthMethodsLoading = false;
                return;
            }
            data.authMethods = await app.pb.collection("_superusers").listAuthMethods();

            data.totalSteps = 1;
            data.mfaId = "";
            data.otpId = "";

            if (data.authMethods.mfa?.enabled && data.authMethods.otp?.enabled) {
                data.totalSteps += 2; // otp request + auth
            }
        } catch (err) {
            app.checkApiError(err);
        }

        data.isAuthMethodsLoading = false;
    }

    async function createFirstAdmin() {
        if (data.isFirstAdminSubmitting) return;
        const email = data.firstAdminEmail.trim();
        if (!email) {
            showFirstAdminError("请输入管理员邮箱。");
            return;
        }
        if (!/^[^@\s]+@[^@\s]+\.[^@\s]+$/.test(email)) {
            showFirstAdminError("请输入有效的邮箱地址。");
            return;
        }
        if (data.firstAdminPassword.length < 10) {
            showFirstAdminError("密码至少需要 10 个字符。");
            return;
        }
        if (data.firstAdminPassword !== data.firstAdminPasswordConfirm) {
            showFirstAdminError("两次输入的密码不一致，请重新确认。");
            return;
        }
        data.isFirstAdminSubmitting = true;
        try {
            await app.pb.send("/api/sync/v1/system/first-admin", {
                method: "POST",
                body: {
                    email,
                    password: data.firstAdminPassword,
                    passwordConfirm: data.firstAdminPasswordConfirm,
                },
            });
            await app.pb.collection("_superusers").authWithPassword(email, data.firstAdminPassword);
            app.toasts?.success?.("超级管理员创建成功");
            window.location.hash = "#/";
        } catch (err) {
            showFirstAdminError(firstAdminErrorMessage(err));
        } finally {
            data.isFirstAdminSubmitting = false;
        }
    }

    loadAuthMethods();

    return t.div(
        {
            pbEvent: "pageSuperuserLogin",
            className: "wrapper sm m-auto p-b-base",
        },
        t.header(
            { className: "txt-center m-b-base" },
            t.img({ className: "main-logo", src: () => app.store.mainLogo, ariaHidden: true, alt: "应用标志" }),
            t.h5(
                { className: "m-t-10" },
                t.span(null, () => app.store.title),
                () => {
                    if (data.totalSteps > 1) {
                        return t.span(null, () => ` (${data.currentStep}/${data.totalSteps})`);
                    }
                },
            ),
        ),
        t.p(
            { className: "txt-center m-b-base" },
            () =>
                data.adminInitialized === false
                    ? "首次使用，请创建系统超级管理员。管理员账号在开发环境和生产环境之间共用。"
                    : "使用系统超级管理员账号登录；管理员登录后可切换开发环境和生产环境。",
        ),
        () => {
            if (data.isAuthMethodsLoading) {
                return t.div({ className: "block txt-center" }, t.span({ className: "loader lg" }));
            }

            if (!data.adminStatusLoaded) {
                return t.div({ className: "block alert alert-warning" }, "无法读取管理员初始化状态，请刷新页面重试。");
            }
            if (!data.adminInitialized) return firstAdminForm(data, createFirstAdmin);

            if (data.authMethods.password?.enabled && !data.mfaId) {
                return authWithPasswordForm(data);
            }

            if (data.authMethods.otp?.enabled) {
                if (!data.otpId) {
                    return requestOTPForm(data);
                }

                return authWithOTPForm(data);
            }
        },
    );
}

function showFirstAdminError(message) {
    app.toasts?.error?.(message, { duration: 5000, key: "first-admin-error" });
}

function firstAdminErrorMessage(err) {
    const status = err?.status;
    const message = err?.response?.message || err?.message || "";
    if (status === 0 || /failed to fetch|networkerror|网络/i.test(message)) {
        return "无法连接服务器，请检查网络连接后重试。";
    }
    if (/超级管理员已创建/.test(message)) return "超级管理员已创建，请返回登录页面登录。";
    if (/邮箱已被使用|email.*(already|exist|taken)/i.test(message)) return "该邮箱已被使用，请更换邮箱。";

    const fields = err?.response?.data || {};
    if (fields.email) {
        const detail = fields.email.message || "";
        if (/already|exist|unique|taken/i.test(detail)) return "该邮箱已被使用，请更换邮箱。";
        if (/valid|format/i.test(detail)) return "邮箱格式不正确，请检查后重试。";
        if (/blank|required/i.test(detail)) return "请输入管理员邮箱。";
    }
    if (fields.password) {
        const detail = fields.password.message || "";
        if (/short|length|min/i.test(detail)) return "密码至少需要 10 个字符。";
        if (/blank|required/i.test(detail)) return "请输入管理员密码。";
    }
    if (fields.passwordConfirm) return "两次输入的密码不一致，请重新确认。";
    if (status === 400) return "创建失败：请检查邮箱格式、邮箱是否已注册，以及密码是否符合要求。";
    if (status >= 500) return "服务器暂时无法完成创建，请稍后重试；如问题持续，请联系管理员查看服务端日志。";
    return "创建失败，请检查填写内容和网络连接后重试。";
}

function firstAdminForm(data, submit) {
    return t.form(
        {
            pbEvent: "firstAdminForm",
            className: "grid auth-with-password-form",
            onsubmit: (e) => {
                e.preventDefault();
                submit();
            },
        },
        t.div(
            { className: "col-12" },
            t.div(
                { className: "field" },
                t.label({ htmlFor: "first_admin_email" }, "管理员邮箱"),
                t.input({
                    id: "first_admin_email",
                    name: "email",
                    type: "email",
                    required: true,
                    autocomplete: "email",
                    value: () => data.firstAdminEmail,
                    oninput: (e) => (data.firstAdminEmail = e.target.value),
                }),
            ),
            t.div(
                { className: "fields" },
                t.div(
                    { className: "field" },
                    t.label({ htmlFor: "first_admin_password" }, "密码"),
                    t.input({
                        id: "first_admin_password",
                        name: "password",
                        type: () => data.showFirstAdminPassword ? "text" : "password",
                        required: true,
                        minlength: 10,
                        autocomplete: "new-password",
                        value: () => data.firstAdminPassword,
                        oninput: (e) => (data.firstAdminPassword = e.target.value),
                    }),
                ),
                t.div(
                    { className: "field addon" },
                    t.button(
                        {
                            type: "button",
                            tabIndex: -1,
                            className: "btn sm transparent secondary circle tooltip-right",
                            ariaLabel: app.attrs.tooltip(() => data.showFirstAdminPassword ? "隐藏密码" : "显示密码"),
                            onclick: () => (data.showFirstAdminPassword = !data.showFirstAdminPassword),
                        },
                        t.i({
                            className: () => data.showFirstAdminPassword ? "ri-eye-off-line" : "ri-eye-line",
                            ariaHidden: true,
                        }),
                    ),
                ),
            ),
            t.div(
                { className: "fields" },
                t.div(
                    { className: "field" },
                    t.label({ htmlFor: "first_admin_password_confirm" }, "确认密码"),
                    t.input({
                        id: "first_admin_password_confirm",
                        name: "passwordConfirm",
                        type: () => data.showFirstAdminPasswordConfirm ? "text" : "password",
                        required: true,
                        minlength: 10,
                        autocomplete: "new-password",
                        value: () => data.firstAdminPasswordConfirm,
                        oninput: (e) => (data.firstAdminPasswordConfirm = e.target.value),
                    }),
                ),
                t.div(
                    { className: "field addon" },
                    t.button(
                        {
                            type: "button",
                            tabIndex: -1,
                            className: "btn sm transparent secondary circle tooltip-right",
                            ariaLabel: app.attrs.tooltip(() =>
                                data.showFirstAdminPasswordConfirm ? "隐藏密码" : "显示密码"
                            ),
                            onclick: () => (data.showFirstAdminPasswordConfirm = !data.showFirstAdminPasswordConfirm),
                        },
                        t.i({
                            className: () => data.showFirstAdminPasswordConfirm ? "ri-eye-off-line" : "ri-eye-line",
                            ariaHidden: true,
                        }),
                    ),
                ),
            ),
            () =>
                data.firstAdminError
                    ? t.div({ className: "col-12 block alert alert-warning", role: "alert" }, data.firstAdminError)
                    : null,
            t.button({
                type: "submit",
                className: () => `btn primary block ${data.isFirstAdminSubmitting ? "loading" : ""}`,
                disabled: () => data.isFirstAdminSubmitting,
            }, "创建超级管理员"),
        ),
    );
}

// Auth with password
// -------------------------------------------------------------------

async function authWithPassword(data) {
    if (data.isPasswordAuthSubmitting) {
        return;
    }

    data.isPasswordAuthSubmitting = true;

    try {
        await app.pb.collection("_superusers").authWithPassword(data.identity, data.password);
        app.toasts.removeAll();
        app.store.errors = null;
        window.location.hash = "#/";
    } catch (err) {
        if (err.status == 401) {
            data.mfaId = err.response.mfaId;

            // show the otp forms
            if (
                // if the identity field is just the email use it to directly send an otp request
                data.authMethods?.password?.identityFields?.length == 1
                && data.authMethods.password.identityFields[0] == "email"
            ) {
                // prefill and request
                data.otpEmail = data.identity;
                await requestOTP(data);
            } else if (/^[^@\s]+@[^@\s]+$/.test(data.identity)) {
                // only prefill
                data.otpEmail = data.identity;
            }
        } else if (err.status != 400) {
            app.checkApiError(err);
        } else {
            app.toasts.error("邮箱或密码不正确。");
        }
    }

    data.isPasswordAuthSubmitting = false;
}

function authWithPasswordForm(data) {
    return t.form(
        {
            pbEvent: "authWithPasswordForm",
            className: "grid auth-with-password-form",
            onsubmit: (e) => {
                e.preventDefault();
                authWithPassword(data);
            },
        },
        t.div(
            { className: "col-12" },
            t.div(
                { className: "field" },
                t.label(
                    { htmlFor: "login_identity" },
                    () =>
                        data.authMethods.password.identityFields.map((field) => field === "email" ? "邮箱" : field)
                            .join("或"),
                ),
                t.input({
                    id: "login_identity",
                    name: "identity",
                    type: () => {
                        if (
                            data.authMethods.password.identityFields.length == 1
                            && data.authMethods.password.identityFields[0] == "email"
                        ) {
                            return "email";
                        }
                        return "text";
                    },
                    required: true,
                    autofocus: true,
                    value: () => data.identity,
                    oninput: (e) => (data.identity = e.target.value),
                }),
            ),
        ),
        t.div(
            { className: "col-12" },
            t.div(
                { className: "fields" },
                t.div(
                    { className: "field" },
                    t.label({ htmlFor: "login_pass" }, "密码"),
                    t.input({
                        id: "login_pass",
                        name: "password",
                        required: true,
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
            t.a(
                {
                    href: "#/request-password-reset",
                    className: "link-hint m-t-5",
                    onclick: (e) => e.stopPropagation(),
                },
                t.small(null, "忘记密码"),
            ),
        ),
        t.div(
            { className: "col-12" },
            t.button(
                {
                    className: () => `btn lg block next ${data.isPasswordAuthSubmitting ? "loading" : ""}`,
                    disabled: () => data.isPasswordAuthSubmitting,
                },
                t.span({ className: "txt" }, () => (data.totalSteps > 1 ? "下一步" : "登录")),
                t.i({ className: "ri-arrow-right-line", ariaHidden: true }),
            ),
        ),
    );
}

// Request OTP
// -------------------------------------------------------------------

async function requestOTP(data) {
    if (data.isOTPRequestSubmitting) {
        return;
    }

    data.isOTPRequestSubmitting = true;

    try {
        const result = await app.pb.collection("_superusers").requestOTP(data.otpEmail);
        data.otpId = result.otpId;
        data.lastOTPId = data.otpId;
        app.toasts.removeAll();
        app.store.errors = null;
    } catch (err) {
        // reset the form
        if (err.status == 429) {
            data.otpId = data.lastOTPId;
        }

        app.checkApiError(err);
    }

    data.isOTPRequestSubmitting = false;
}

function requestOTPForm(data) {
    return t.form(
        {
            pbEvent: "requestOTPForm",
            className: "grid request-otp-form",
            onsubmit: (e) => {
                e.preventDefault();
                requestOTP(data);
            },
        },
        t.div(
            { className: "col-12" },
            t.div(
                { className: "field" },
                t.label({ htmlFor: "otp_email" }, "邮箱"),
                t.input({
                    id: "otp_email",
                    name: "email",
                    type: "email",
                    required: true,
                    autofocus: true,
                    value: () => data.otpEmail,
                    oninput: (e) => (data.otpEmail = e.target.value),
                }),
            ),
        ),
        t.div(
            { className: "col-12" },
            t.button(
                {
                    className: () => `btn lg block ${data.isOTPRequestSubmitting ? "loading" : ""}`,
                    disabled: () => data.isOTPRequestSubmitting,
                },
                t.i({ className: "ri-mail-send-line", ariaHidden: true }),
                t.span({ className: "txt" }, "发送验证码"),
            ),
        ),
    );
}

// Auth with OTP
// -------------------------------------------------------------------

async function authWithOTP(data) {
    if (data.isOTPAuthSubmitting) {
        return;
    }

    data.isOTPAuthSubmitting = true;

    try {
        await app.pb.collection("_superusers").authWithOTP(data.otpId || data.lastOTPId, data.otpPassword, {
            mfaId: data.mfaId,
        });
        app.toasts.removeAll();
        app.store.errors = null;
        window.location.hash = "#/";
    } catch (err) {
        app.checkApiError(err);
    }

    data.isOTPAuthSubmitting = false;
}

function authWithOTPForm(data) {
    return t.form(
        {
            pbEvent: "authWithOTPForm",
            className: "grid auht-with-otp-form",
            onsubmit: (e) => {
                e.preventDefault();
                authWithOTP(data);
            },
        },
        () => {
            if (data.otpEmail) {
                return t.div(
                    { className: "col-12" },
                    t.div(
                        { className: "content txt-center" },
                        "请查收发送至你的",
                        t.strong(null, data.otpEmail),
                        "收件箱，并在下方输入收到的一次性验证码。",
                    ),
                );
            }
        },
        t.div(
            { className: "col-12" },
            t.div(
                { className: "field" },
                t.label({ htmlFor: "otp_id" }, "验证码编号"),
                t.input({
                    id: "otp_id",
                    name: "otpId",
                    type: "text",
                    required: true,
                    placeholder: () => data.lastOTPId,
                    value: () => data.otpId,
                    onchange: (e) => {
                        data.otpId = e.target.value || data.lastOTPId;
                        e.target.value = data.otpId;
                    },
                }),
            ),
        ),
        t.div(
            { className: "col-12" },
            t.div(
                { className: "fields" },
                t.div(
                    { className: "field" },
                    t.label({ htmlFor: "otp_password" }, "一次性密码"),
                    t.input({
                        id: "otp_password",
                        name: "password",
                        required: true,
                        type: () => (data.showPassword ? "text" : "password"),
                        value: () => data.otpPassword,
                        oninput: (e) => (data.otpPassword = e.target.value),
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
                        }),
                    ),
                ),
            ),
        ),
        t.div(
            { className: "col-12" },
            t.button(
                {
                    className: () => `btn lg block next ${data.isOTPAuthSubmitting ? "loading" : ""}`,
                    disabled: () => data.isOTPAuthSubmitting,
                },
                t.span({ className: "txt" }, "登录"),
                t.i({ className: "ri-arrow-right-line", ariaHidden: true }),
            ),
            t.div(
                { className: "block m-t-sm txt-center" },
                t.button(
                    {
                        type: "button",
                        className: "link-hint txt-sm",
                        disabled: () => data.isOTPAuthSubmitting,
                        onclick: () => {
                            data.otpId = "";
                            data.otpPassword = "";
                        },
                    },
                    "重新发送验证码",
                ),
            ),
        ),
    );
}
