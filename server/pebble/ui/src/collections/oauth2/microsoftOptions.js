window.app = window.app || {};
window.app.oauth2 = window.app.oauth2 || {};

// note: data is the providerSettingsModal form store
window.app.oauth2.microsoft = function(providerInfo, namePrefix, data) {
    const uniqueId = "microsoft_" + app.utils.randomString();

    const idTokenEmailClaimOptions = [
        {
            value: "",
            selected: `Graph API "mail" field (default)`,
            label: () => {
                return t.div(
                    { className: "option-content" },
                    t.strong(null, "Graph API ", t.code(null, "mail"), "字段（默认）"),
                    t.br(),
                    t.small(
                        { className: "txt-hint" },
                        `从 Graph API 的 /me 接口读取 mail 字段。这是历史默认选项，通常适用于受控或单租户 AD 环境。`,
                    ),
                );
            },
        },
        {
            value: "email",
            selected: `"email" id_token claim`,
            label: () => {
                return t.div(
                    { className: "option-content" },
                    t.strong(null, t.code(null, "email"), "（id_token 声明）"),
                    t.br(),
                    t.small(
                        { className: "txt-hint" },
                        `读取令牌的 email 字段。自约 2023 年起，除非另有配置，Microsoft 默认只在邮箱被视为已验证时提供此字段。`,
                    ),
                );
            },
        },
        {
            value: "email_and_xms_edov",
            selected: `"email" + "xms_edov" id_token claims`,
            label: () => {
                return t.div(
                    { className: "option-content" },
                    t.strong(null, t.code(null, "email"), " + ", t.code(null, "xms_edov"), "（id_token 声明）"),
                    t.br(),
                    t.small(
                        { className: "txt-hint" },
                        `读取令牌的 email 字段，并检查邮箱域名的所有者是否已验证。`,
                    ),
                );
            },
        },
        {
            value: "verified_primary_email",
            selected: `"verified_primary_email" id_token claim`,
            label: () => {
                return t.div(
                    { className: "option-content" },
                    t.strong(null, t.code(null, "verified_primary_email"), "（id_token 声明）"),
                    t.br(),
                    t.small(
                        { className: "txt-hint" },
                        `读取用户配置的 PrimaryAuthoritativeEmail 属性。`,
                    ),
                );
            },
        },
        {
            value: "any_verified",
            selected: `Either "verified_primary_email" OR "email" + "xms_edov" id_token claims`,
            label: () => {
                return t.div(
                    { className: "option-content" },
                    t.strong(
                        null,
                        "以下任一项：",
                        t.code(null, "verified_primary_email"),
                        " 或 ",
                        t.code(null, "email"),
                        " + ",
                        t.code(null, "xms_edov"),
                        "（id_token 声明）",
                    ),
                    t.br(),
                    t.small({ className: "txt-hint" }, "从这两个选项中读取第一个非空值。"),
                );
            },
        },
    ];

    return t.div(
        { pbEvent: "oauth2MicrosoftOptions", className: "oauth2-microsoft-options" },
        t.p({ className: "txt-bold" }, "Azure AD / Entra ID"),
        t.div(
            { className: "grid" },
            t.div(
                { className: "col-12" },
                t.div(
                    { className: "field" },
                    t.label({ htmlFor: uniqueId + ".authURL" }, "授权地址"),
                    t.input({
                        id: uniqueId + ".authURL",
                        name: namePrefix + ".authURL",
                        type: "url",
                        required: true,
                        value: () => data.config.authURL || "",
                        oninput: (e) => data.config.authURL = e.target.value,
                    }),
                ),
                t.div(
                    { className: "field-help" },
                    "例如：https://login.microsoftonline.com/YOUR_DIRECTORY_TENANT_ID/oauth2/v2.0/authorize",
                ),
            ),
            t.div(
                { className: "col-12" },
                t.div(
                    { className: "field" },
                    t.label({ htmlFor: uniqueId + ".tokenURL" }, "令牌地址"),
                    t.input({
                        id: uniqueId + ".tokenURL",
                        name: namePrefix + ".tokenURL",
                        type: "url",
                        required: true,
                        value: () => data.config.tokenURL || "",
                        oninput: (e) => data.config.tokenURL = e.target.value,
                    }),
                ),
                t.div(
                    { className: "field-help" },
                    "例如：https://login.microsoftonline.com/YOUR_DIRECTORY_TENANT_ID/oauth2/v2.0/token",
                ),
            ),
            t.div(
                { className: "col-12" },
                t.div(
                    { className: "field" },
                    t.label({ htmlFor: uniqueId + ".extra.idTokenEmailClaim" }, "邮箱来源"),
                    app.components.select({
                        id: uniqueId + ".extra.idTokenEmailClaim",
                        options: idTokenEmailClaimOptions,
                        value: () => data.config.extra?.idTokenEmailClaim || "",
                        onchange: (selectedOpts) => {
                            data.config.extra = data.config.extra || {};
                            data.config.extra.idTokenEmailClaim = selectedOpts[0]?.value;
                        },
                    }),
                ),
                t.div(
                    { className: "field-help" },
                    t.p(null, "默认所需的最小授权范围为：", t.code(null, "User.Read"), () => {
                        if (data.config.extra?.idTokenEmailClaim) {
                            return ["和", t.code(null, "openid"), "（用于获取 id_token）"];
                        }
                    }, "."),
                    t.p(
                        null,
                        "对于可选声明（例如 ",
                        t.code(null, "email"),
                        "），可能需要在租户中显式启用。",
                    ),
                ),
            ),
        ),
    );
};
