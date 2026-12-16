export let basePredefinedTags = [
    { value: "*:list" },
    { value: "*:view" },
    { value: "*:create" },
    { value: "*:update" },
    { value: "*:delete" },
    { value: "*:file", description: "适用于文件下载接口" },
    { value: "*:listAuthMethods" },
    { value: "*:authRefresh" },
    { value: "*:auth", description: "适用于所有认证方式" },
    { value: "*:authWithPassword" },
    { value: "*:authWithOAuth2" },
    { value: "*:authWithOTP" },
    { value: "*:requestOTP" },
    { value: "*:requestPasswordReset" },
    { value: "*:confirmPasswordReset" },
    { value: "*:requestVerification" },
    { value: "*:confirmVerification" },
    { value: "*:requestEmailChange" },
    { value: "*:confirmEmailChange" },
];

export function openRateLimitInfoModal() {
    const modal = rateLimitInfoModal();

    document.body.appendChild(modal);

    app.modals.open(modal);
}

function rateLimitInfoModal() {
    return t.div(
        {
            pbEvent: "rateLimitInfoModal",
            className: "modal rate-limit-info-modal",
            onafterclose: (el) => {
                el?.remove();
            },
        },
        t.header({ className: "modal-header" }, t.h5(null, "限流规则标签格式")),
        t.div(
            { className: "modal-content" },
            t.p(null, "按以下顺序匹配限流规则，命中第一条后停止："),
            t.ol(
                null,
                t.li(null, "精确标签（例如：", t.code(null, "users:create")),
                t.li(null, "通配标签（例如：", t.code(null, "*:create")),
                t.li(null, "请求方法＋精确路径（例如：", t.code(null, "POST /a/b")),
                t.li(null, "请求方法＋路径前缀（例如：", t.code(null, "POST /a/b", t.strong(null, "/"))),
                t.li(null, "精确路径（例如：", t.code(null, "/a/b")),
                t.li(null, "路径前缀（例如：", t.code(null, "/a/b", t.strong(null, "/"))),
            ),
            t.p(
                null,
                `多个规则使用同一个标签时，只考虑适用于当前用户的规则，例如访客（guest）或已登录用户（auth）。`,
            ),
            t.hr(),
            t.p(null, "限流规则标签支持以下格式："),
            t.ul(
                null,
                t.li(
                    { className: "m-b-sm" },
                    t.code(null, "[METHOD ]/my/path"),
                    "：完整匹配路由（",
                    t.strong(null, "末尾不能有斜杠"),
                    "；请求方法可省略）。",
                    t.br(),
                    "例如：",
                    t.ul(
                        { className: "m-0" },
                        t.li(
                            null,
                            t.code(null, "/hello"),
                            "：可匹配",
                            t.code(null, "GET /hello"),
                            ", ",
                            t.code(null, "POST /hello"),
                            "等。",
                        ),
                        t.li(null, t.code(null, "POST /hello"), "：仅匹配", t.code(null, "POST /hello")),
                    ),
                ),
                t.li(
                    { className: "m-b-sm" },
                    t.code(null, "[METHOD ]/my/prefix", t.strong(null, "/")),
                    "：按路径前缀匹配（",
                    t.strong(null, "末尾必须有斜杠；"),
                    "请求方法可省略）。例如：",
                    t.ul(
                        { className: "m-0" },
                        t.li(
                            null,
                            t.code(null, "/hello/"),
                            "：可匹配",
                            t.code(null, "GET /hello"),
                            ", ",
                            t.code(null, "POST /hello/a/b/c"),
                            "等。",
                        ),
                        t.li(
                            null,
                            t.code(null, "POST /hello/"),
                            "：可匹配",
                            t.code(null, "POST /hello"),
                            ", ",
                            t.code(null, "POST /hello/a/b/c"),
                            "等。",
                        ),
                    ),
                ),
                t.li(
                    { className: "m-b-0" },
                    t.code(null, "collectionName:predefinedTag"),
                    "：适用于指定集合的一项操作。",
                    "要让规则适用于所有集合，可以使用通配符",
                    t.code(null, "*"),
                    "。例如：",
                    t.code(null, "posts:create"),
                    ", ",
                    t.code(null, "users:listAuthMethods"),
                    ", ",
                    t.code(null, "*:auth"),
                    ".",
                    t.br(),
                    "预设的集合标签如下（",
                    t.em(null, "输入时会显示补全建议"),
                    "):",
                    t.ul({ className: "m-0" }, () => {
                        return basePredefinedTags.map((tag) => {
                            return t.li(null, tag.value.replace("*:", ":"), () => {
                                if (tag.description) {
                                    return t.em({ className: "txt-hint" }, " (", tag.description, ")");
                                }
                            });
                        });
                    }),
                ),
            ),
        ),
        t.footer(
            { className: "modal-footer" },
            t.button(
                {
                    type: "button",
                    className: "btn transparent m-r-auto",
                    onclick: () => app.modals.close(),
                },
                t.span({ className: "txt" }, "关闭"),
            ),
        ),
    );
}
