export function trustedProxyAccordion(pageData) {
    const commonProxyHeaders = ["X-Forwarded-For", "Fly-Client-IP", "CF-Connecting-IP"];

    const ipOptions = [
        { label: "使用最左侧 IP", value: true },
        { label: "使用最右侧 IP", value: false },
    ];

    const proxyInfo = store({
        isLoading: false,
        realIP: "",
        possibleProxyHeader: "",
        get suggestedProxyHeaders() {
            if (!proxyInfo.possibleProxyHeader) {
                return commonProxyHeaders;
            }

            return [proxyInfo.possibleProxyHeader].concat(
                commonProxyHeaders.filter((h) => h != proxyInfo.possibleProxyHeader),
            );
        },
        get isEnabled() {
            return !app.utils.isEmpty(pageData.formSettings.trustedProxy?.headers);
        },
    });

    async function loadProxyInfo() {
        proxyInfo.isLoading = true;

        try {
            const health = await app.pb.health.check({ requestKey: "loadProxyInfo" });

            proxyInfo.realIP = health.data?.realIP || "";
            proxyInfo.possibleProxyHeader = health.data?.possibleProxyHeader || "";
            proxyInfo.isLoading = false;
        } catch (err) {
            if (!err.isAbort) {
                app.checkApiError(err);
                proxyInfo.isLoading = false;
            }
        }
    }

    return t.details(
        {
            pbEvent: "trustedProxyAccordion",
            className: "accordion trusted-proxy-accordion",
            name: "settingsAccordion",
            onmount: (el) => {
                el._infoWatcher?.unwatch();
                el._infoWatcher = watch(() => JSON.stringify(app.store.settings?.trustedProxy), (newHash, oldHash) => {
                    if (newHash != oldHash) {
                        loadProxyInfo();
                    }
                });
            },
            onunmount: (el) => {
                el._infoWatcher?.unwatch();
            },
        },
        t.summary(
            null,
            t.i({ className: "ri-route-line", ariaHidden: true }),
            t.span({ className: "txt" }, "IP 代理请求头"),
            () => {
                if (proxyInfo.isLoading) {
                    return t.span({ className: "loader sm" });
                }

                if (!proxyInfo.isEnabled && proxyInfo.possibleProxyHeader) {
                    return t.i({
                        className: "ri-alert-line txt-warning",
                        ariaDescription: app.attrs.tooltip(
                            "检测到代理请求头。\n建议将其加入可信列表。",
                            "right",
                        ),
                    });
                }

                if (
                    proxyInfo.isEnabled
                    && proxyInfo.possibleProxyHeader
                    && !pageData.formSettings.trustedProxy.headers.includes(proxyInfo.possibleProxyHeader)
                ) {
                    return t.i({
                        className: "ri-alert-line txt-hint",
                        ariaDescription: app.attrs.tooltip(
                            "配置的代理请求头与检测到的请求头不匹配。",
                            "right",
                        ),
                    });
                }
            },
            t.div({ className: "flex-fill" }),
            () => {
                if (proxyInfo.isEnabled) {
                    return t.span({ className: "label success" }, "已启用");
                }
                return t.span({ className: "label" }, "未启用");
            },
            () => {
                if (!app.utils.isEmpty(app.store.errors?.trustedProxy)) {
                    return t.i({
                        className: "ri-error-warning-fill txt-danger",
                        ariaDescription: app.attrs.tooltip("存在错误", "left"),
                    });
                }
            },
        ),
        t.p(
            { className: "m-t-0" },
            "下方应显示你的真实 IP。如果显示不正确，请根据当前环境配置正确的代理请求头。",
        ),
        t.div(
            { className: "alert info m-b-sm" },
            t.div(
                { className: "flex gap-5" },
                t.span(null, "解析出的用户 IP："),
                t.strong(null, () => proxyInfo.isLoading ? "..." : (proxyInfo.realIP || "无")),
            ),
            t.div(
                { className: "flex gap-5" },
                t.span(null, "检测到的代理请求头："),
                t.strong(null, () => proxyInfo.isLoading ? "..." : (proxyInfo.possibleProxyHeader || "无")),
            ),
        ),
        t.div(
            { className: "content m-b-sm" },
            t.p(
                null,
                `当 Pebble 部署在 Fly 等平台，或通过 NGINX 等代理访问时，不同用户的请求可能显示为同一个 IP 地址，也就是连接到 Pebble 的代理服务器 IP。`,
            ),
            t.p(
                null,
                `此时需要正确配置代理，并在下方列出 Pebble 可信任的请求头，以便获取用户的真实 IP 地址（用于请求限流、日志记录等）。`,
            ),
            t.p({ className: "txt-bold" }, "使用代理时，为避免请求头被伪造，建议："),
            t.ul(
                { className: "txt-bold" },
                t.li(
                    null,
                    "使用仅由代理控制、用户无法手动设置的请求头",
                ),
                t.li(null, "确保 Pebble 服务器只能通过代理访问"),
            ),
            t.p(null, "如果 Pebble 未部署在代理之后，可以清空请求头字段。"),
        ),
        t.div(
            { className: "grid sm" },
            t.div(
                { className: "col-lg-9" },
                t.div(
                    { className: "fields" },
                    t.div(
                        { className: "field" },
                        t.label({ htmlFor: "trustedProxy.headers" }, "可信 IP 代理请求头"),
                        t.input({
                            type: "text",
                            id: "trustedProxy.headers",
                            name: "trustedProxy.headers",
                            placeholder: "留空以停用",
                            value: () => app.utils.joinNonEmpty(pageData.formSettings.trustedProxy.headers),
                            oninput: (e) => {
                                const newValue = app.utils.splitNonEmpty(e.target.value, ",");
                                const newStr = app.utils.joinNonEmpty(newValue);
                                const oldStr = app.utils.joinNonEmpty(pageData.formSettings.trustedProxy.headers);

                                // has an actual change
                                if (oldStr != newStr) {
                                    pageData.formSettings.trustedProxy.headers = newValue;
                                }
                            },
                        }),
                    ),
                    t.div(
                        { className: "field addon" },
                        t.button(
                            {
                                type: "button",
                                className: () =>
                                    `btn sm secondary transparent ${
                                        app.utils.isEmpty(pageData.formSettings.trustedProxy.headers) ? "hidden" : ""
                                    }`,
                                onclick: () => {
                                    pageData.formSettings.trustedProxy.headers = [];
                                },
                            },
                            t.span({ className: "txt" }, "清除"),
                        ),
                    ),
                ),
                t.div(
                    { className: "field-help" },
                    "请输入以逗号分隔的请求头，例如：",
                    t.div({ className: "inline-flex gap-5" }, () => {
                        return proxyInfo.suggestedProxyHeaders.map((header) => {
                            return t.div({
                                role: "button",
                                className: "label sm link-primary",
                                onclick: () => {
                                    pageData.formSettings.trustedProxy.headers = [header];
                                },
                                textContent: header,
                            });
                        });
                    }),
                ),
            ),
            t.div(
                { className: "col-lg-3" },
                t.div(
                    { className: "field" },
                    t.label(
                        { htmlFor: "trustedProxy.useLeftmostIP" },
                        t.span({ className: "txt" }, "IP 选择优先级"),
                        t.i({
                            className: "ri-information-line tooltip-right",
                            ariaDescription: app.attrs.tooltip(
                                "当代理返回多个 IP 时使用此选项。通常认为最右侧 IP 更可信，但具体情况取决于代理配置。",
                            ),
                        }),
                    ),
                    app.components.select({
                        id: "trustedProxy.useLeftmostIP",
                        name: "trustedProxy.useLeftmostIP",
                        options: ipOptions,
                        required: true,
                        value: () => pageData.formSettings.trustedProxy.useLeftmostIP || false,
                        onchange: (selected) => {
                            pageData.formSettings.trustedProxy.useLeftmostIP = selected?.[0]?.value;
                        },
                    }),
                ),
            ),
        ),
    );
}
