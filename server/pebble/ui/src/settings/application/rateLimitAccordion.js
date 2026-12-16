import { basePredefinedTags, openRateLimitInfoModal } from "./rateLimitInfoModal";

// sort the specified rules list in place
export function sortRules(rules) {
    if (!rules) {
        return;
    }

    let compare = [{}, {}];

    rules.sort((a, b) => {
        compare[0].length = a.label.length;
        compare[0].isTag = a.label.includes(":") || !a.label.includes("/");
        compare[0].isWildcardTag = compare[0].isTag && a.label.startsWith("*");
        compare[0].isExactTag = compare[0].isTag && !compare[0].isWildcardTag;
        compare[0].isPrefix = !compare[0].isTag && a.label.endsWith("/");
        compare[0].hasMethod = !compare[0].isTag && a.label.includes(" /");

        compare[1].length = b.label.length;
        compare[1].isTag = b.label.includes(":") || !b.label.includes("/");
        compare[1].isWildcardTag = compare[1].isTag && b.label.startsWith("*");
        compare[1].isExactTag = compare[1].isTag && !compare[1].isWildcardTag;
        compare[1].isPrefix = !compare[1].isTag && b.label.endsWith("/");
        compare[1].hasMethod = !compare[1].isTag && b.label.includes(" /");

        for (let item of compare) {
            item.priority = 0; // reset

            if (item.isTag) {
                item.priority += 1000;

                if (item.isExactTag) {
                    item.priority += 10;
                } else {
                    item.priority += 5;
                }
            } else {
                if (item.hasMethod) {
                    item.priority += 10;
                }

                if (!item.isPrefix) {
                    item.priority += 5;
                }
            }
        }
        // sort additionally prefix paths based on their length
        if (
            compare[0].isPrefix
            && compare[1].isPrefix
            && ((compare[0].hasMethod && compare[1].hasMethod) || (!compare[0].hasMethod && !compare[1].hasMethod))
        ) {
            if (compare[0].length > compare[1].length) {
                compare[0].priority += 1;
            } else if (compare[0].length < compare[1].length) {
                compare[1].priority += 1;
            }
        }

        if (compare[0].priority > compare[1].priority) {
            return -1;
        }

        if (compare[0].priority < compare[1].priority) {
            return 1;
        }

        return 0;
    });

    return rules;
}

export function rateLimitAccordion(pageData) {
    const audienceOptions = [
        { value: "", label: "所有用户" },
        { value: "@guest", label: "仅访客" },
        { value: "@auth", label: "仅已认证用户" },
    ];

    const accordionData = store({
        predefinedTags: basePredefinedTags,
        showMoreOptions: false,
        get originalRateLimitFieldsHash() {
            return JSON.stringify(pageData.originalFormSettings?.rateLimits.rules)
                + JSON.stringify(pageData.originalFormSettings?.rateLimits.excludedIPs);
        },
        get hasRateLimitFieldsChanged() {
            const newHash = JSON.stringify(pageData.formSettings?.rateLimits.rules)
                + JSON.stringify(pageData.formSettings?.rateLimits.excludedIPs);
            return accordionData.originalRateLimitFieldsHash != newHash;
        },
        get enableWarn() {
            return (
                !pageData.formSettings?.rateLimits?.enabled
                && pageData.formSettings?.rateLimits?.rules?.length
                && accordionData.hasRateLimitFieldsChanged
            );
        },
    });

    loadPredefinedTags();

    async function loadPredefinedTags() {
        let collections = [];

        // fetch an up-to-date collections list
        try {
            collections = await app.pb.collections.getFullList();
        } catch (err) {
            console.warn("loadPredefinedTags: failed to load collections", err);
            return;
        }

        accordionData.predefinedTags = [];

        for (const collection of collections) {
            if (collection.system) {
                continue;
            }

            accordionData.predefinedTags.push({ value: collection.name + ":list" });
            accordionData.predefinedTags.push({ value: collection.name + ":view" });

            if (collection.type != "view") {
                accordionData.predefinedTags.push({ value: collection.name + ":create" });
                accordionData.predefinedTags.push({ value: collection.name + ":update" });
                accordionData.predefinedTags.push({ value: collection.name + ":delete" });
            }

            if (collection.type == "auth") {
                accordionData.predefinedTags.push({
                    value: collection.name + ":listAuthMethods",
                });
                accordionData.predefinedTags.push({
                    value: collection.name + ":authRefresh",
                });
                accordionData.predefinedTags.push({ value: collection.name + ":auth" });
                accordionData.predefinedTags.push({
                    value: collection.name + ":authWithPassword",
                });
                accordionData.predefinedTags.push({
                    value: collection.name + ":authWithOAuth2",
                });
                accordionData.predefinedTags.push({
                    value: collection.name + ":authWithOTP",
                });
                accordionData.predefinedTags.push({
                    value: collection.name + ":requestOTP",
                });
                accordionData.predefinedTags.push({
                    value: collection.name + ":requestPasswordReset",
                });
                accordionData.predefinedTags.push({
                    value: collection.name + ":confirmPasswordReset",
                });
                accordionData.predefinedTags.push({
                    value: collection.name + ":requestVerification",
                });
                accordionData.predefinedTags.push({
                    value: collection.name + ":confirmVerification",
                });
                accordionData.predefinedTags.push({
                    value: collection.name + ":requestEmailChange",
                });
                accordionData.predefinedTags.push({
                    value: collection.name + ":confirmEmailChange",
                });
            }

            if (collection.fields.find((f) => f.type == "file")) {
                accordionData.predefinedTags.push({ value: collection.name + ":file" });
            }
        }

        accordionData.predefinedTags = accordionData.predefinedTags.concat(basePredefinedTags);
    }

    function newRule() {
        if (!Array.isArray(pageData.formSettings.rateLimits.rules)) {
            pageData.formSettings.rateLimits.rules = [];
        }

        pageData.formSettings.rateLimits.rules.push({
            label: "",
            maxRequests: 200,
            duration: 3,
            audience: "",
        });

        // enable the rate limiter if this is the first rule that is being added
        if (pageData.formSettings.rateLimits.rules.length == 1) {
            pageData.formSettings.rateLimits.enabled = true;
        }
    }

    function removeRule(i) {
        pageData.formSettings.rateLimits.rules.splice(i, 1);

        if (!pageData.formSettings.rateLimits.rules.length) {
            pageData.formSettings.rateLimits.enabled = false;
        }
    }

    const watchers = [];

    return t.details(
        {
            pbEvent: "rateLimitAccordion",
            className: "accordion rate-limit-accordion",
            name: "settingsAccordion",
            onmount: () => {
                watchers.push(
                    // clear rules errors on any rule change since an error could be
                    // for a duplicated tag that may have been updated in a different rule
                    watch(
                        () => JSON.stringify(pageData.formSettings.rateLimits.rules),
                        () => {
                            if (!app.store.errors?.rateLimits?.rules) {
                                return;
                            }

                            delete app.store.errors.rateLimits;
                        },
                    ),
                    // ensure that the excluded IP field is visible in case of an error
                    watch(
                        () => app.store.errors?.rateLimits?.excludedIPs,
                        (newErr) => {
                            if (newErr) {
                                accordionData.showMoreOptions = true;
                                return;
                            }
                        },
                    ),
                );
            },
            onunmount: () => {
                watchers.forEach((w) => w?.unwatch());
            },
        },
        t.summary(
            null,
            t.i({ className: "ri-pulse-fill", ariaHidden: true }),
            t.span({ className: "txt" }, "请求频率限制"),
            t.div({ className: "flex-fill" }),
            () => {
                if (pageData.formSettings.rateLimits.enabled) {
                    return t.span({ className: "label success" }, "已启用");
                }
                return t.span({ className: "label" }, "未启用");
            },
            () => {
                if (pageData.formSettingsHash && !app.utils.isEmpty(app.store.errors?.rateLimits)) {
                    return t.i({
                        className: "ri-error-warning-fill txt-danger",
                        ariaDescription: app.attrs.tooltip("存在错误", "left"),
                    });
                }
            },
        ),
        t.div(
            { className: "grid sm" },
            t.div(
                { className: "col-lg-12" },
                t.div(
                    { className: "flex" },
                    t.div(
                        { className: "field" },
                        t.input({
                            id: "rateLimits.enabled",
                            name: "rateLimits.enabled",
                            type: "checkbox",
                            className: "switch",
                            checked: () => pageData.formSettings.rateLimits.enabled || false,
                            onchange: (e) => (pageData.formSettings.rateLimits.enabled = e.target.checked),
                        }),
                        t.label(
                            { htmlFor: "rateLimits.enabled" },
                            t.span(
                                { className: () => `txt ${accordionData.enableWarn ? "txt-warning" : ""}` },
                                "启用",
                            ),
                        ),
                    ),
                    t.button(
                        {
                            type: "button",
                            className: "link-hint txt-sm m-l-auto",
                            onclick: () => openRateLimitInfoModal(),
                        },
                        t.em(null, "了解请求频率限制规则"),
                    ),
                ),
            ),
            t.div(
                { className: "col-lg-12" },
                t.div(
                    { className: "rate-limit-table-wrapper" },
                    t.table(
                        { className: "rate-limit-table" },
                        t.thead(
                            {
                                hidden: () => !pageData.formSettings.rateLimits.rules?.length,
                            },
                            t.tr(
                                null,
                                t.th({ className: "col-label" }, "限流规则标识"),
                                t.th(
                                    { className: "col-requests" },
                                    "最大请求数",
                                    t.br(),
                                    t.small(null, "（每个 IP）"),
                                ),
                                t.th(
                                    { className: "col-duration" },
                                    "时间间隔",
                                    t.br(),
                                    t.small(null, "（秒）"),
                                ),
                                t.th({ className: "col-audience" }, "适用用户"),
                                t.th({ className: "col-action" }),
                            ),
                        ),
                        t.tbody(
                            null,
                            () => {
                                const rows = [];
                                const rules = pageData.formSettings.rateLimits.rules || [];

                                for (let i = 0; i < rules.length; i++) {
                                    const rule = rules[i];

                                    rows.push(
                                        t.tr(
                                            { className: "rate-limit-row" },
                                            t.td(
                                                { className: "col-label" },
                                                t.div(
                                                    { className: "field" },
                                                    t.input({
                                                        type: "text",
                                                        required: true,
                                                        className: "inline-error",
                                                        id: "rateLimits.rules." + i + ".label",
                                                        name: "rateLimits.rules." + i + ".label",
                                                        placeholder: "标签（users:create）或路径（/api/）",
                                                        "html-list": "rateLimits.rules." + i + ".label_list",
                                                        value: () => rule.label,
                                                        oninput: (e) => (rule.label = e.target.value),
                                                    }),
                                                    t.datalist(
                                                        {
                                                            id: "rateLimits.rules." + i + ".label_list",
                                                        },
                                                        () => {
                                                            return accordionData.predefinedTags.map((tag) => {
                                                                return t.option({ value: tag.value }, tag.label || "");
                                                            });
                                                        },
                                                    ),
                                                ),
                                            ),
                                            t.td(
                                                { className: "col-requests" },
                                                t.div(
                                                    { className: "field" },
                                                    t.input({
                                                        type: "number",
                                                        required: true,
                                                        placeholder: "最大请求数*",
                                                        className: "inline-error",
                                                        min: 1,
                                                        step: 1,
                                                        name: "rateLimits.rules." + i + ".maxRequests",
                                                        value: () => rule.maxRequests || 0,
                                                        oninput: (e) => rule.maxRequests = parseInt(e.target.value, 10),
                                                    }),
                                                ),
                                            ),
                                            t.td(
                                                { className: "col-duration" },
                                                t.div(
                                                    { className: "field" },
                                                    t.input({
                                                        type: "number",
                                                        required: true,
                                                        placeholder: "时间间隔*",
                                                        className: "inline-error",
                                                        min: 1,
                                                        step: 1,
                                                        name: "rateLimits.rules." + i + ".duration",
                                                        value: () => rule.duration,
                                                        oninput: (e) => rule.duration = parseInt(e.target.value, 10),
                                                    }),
                                                ),
                                            ),
                                            t.td(
                                                { className: "col-audience" },
                                                t.div(
                                                    { className: "field" },
                                                    app.components.select({
                                                        name: "rateLimits.rules." + i + ".audience",
                                                        className: "inline-error",
                                                        options: audienceOptions,
                                                        required: true,
                                                        value: () => rule.audience || "",
                                                        onchange: (selected) => {
                                                            rule.audience = selected?.[0]?.value;
                                                        },
                                                    }),
                                                ),
                                            ),
                                            t.td(
                                                { className: "col-action" },
                                                t.button(
                                                    {
                                                        type: "button",
                                                        araiaDescription: app.attrs.tooltip("删除规则"),
                                                        className: "btn sm secondary transparent circle",
                                                        onclick: () => removeRule(i),
                                                    },
                                                    t.i({ className: "ri-close-line" }),
                                                ),
                                            ),
                                        ),
                                    );
                                }

                                return rows;
                            },
                            t.tr(
                                { className: "rate-limit-row" },
                                t.td(
                                    { colSpan: 99, className: "col-new-btn" },
                                    t.button(
                                        {
                                            type: "button",
                                            className: "btn secondary sm full-width",
                                            onclick: () => newRule(),
                                        },
                                        t.i({ className: "ri-add-line", ariaHidden: true }),
                                        t.span({ className: "txt" }, "添加限流规则"),
                                    ),
                                ),
                            ),
                        ),
                    ),
                ),
            ),
            t.div(
                { className: "col-lg-12" },
                t.button(
                    {
                        type: "button",
                        className: () => `btn secondary sm ${!accordionData.showMoreOptions ? "transparent" : ""}`,
                        onclick: () => accordionData.showMoreOptions = !accordionData.showMoreOptions,
                    },
                    t.span({ className: "txt" }, "更多选项"),
                    t.i({
                        ariaHidden: true,
                        className: () => accordionData.showMoreOptions ? "ri-arrow-up-s-line" : "ri-arrow-down-s-line",
                    }),
                ),
                app.components.slide(
                    () => accordionData.showMoreOptions,
                    t.div(
                        { className: "p-t-10" },
                        t.div(
                            { className: "fields" },
                            t.div(
                                { className: "field" },
                                t.label(
                                    { htmlFor: "excludedIPs" },
                                    t.span({ className: "txt" }, "排除的 IP 地址和网段"),
                                ),
                                t.input({
                                    id: "excludedIPs",
                                    name: "rateLimits.excludedIPs",
                                    type: "text",
                                    value: () => app.utils.joinNonEmpty(pageData.formSettings.rateLimits.excludedIPs),
                                    oninput: (e) => {
                                        const newValue = app.utils.splitNonEmpty(e.target.value, ",");
                                        const newStr = app.utils.joinNonEmpty(newValue);
                                        const oldStr = app.utils.joinNonEmpty(
                                            pageData.formSettings.rateLimits.excludedIPs,
                                        );

                                        // has an actual change
                                        if (oldStr != newStr) {
                                            pageData.formSettings.rateLimits.excludedIPs = newValue;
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
                                                app.utils.isEmpty(pageData.formSettings.rateLimits.excludedIPs)
                                                    ? "hidden"
                                                    : ""
                                            }`,
                                        onclick: () => {
                                            pageData.formSettings.rateLimits.excludedIPs = [];

                                            if (app.store.errors?.rateLimits?.excludedIPs) {
                                                delete app.store.errors.rateLimits.excludedIPs;
                                            }
                                        },
                                    },
                                    t.span({ className: "txt" }, "清除"),
                                ),
                            ),
                        ),
                        t.div(
                            { className: "field-help" },
                            t.p(null, "输入以逗号分隔的 IP 地址或 CIDR 网段，这些地址将不受限流规则约束。"),
                            t.p(
                                null,
                                "超级用户始终不受限流约束，可以不限次数地发送请求。",
                            ),
                        ),
                    ),
                ),
            ),
        ),
    );
}
