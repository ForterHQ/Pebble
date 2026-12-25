export function clientModelExport() {
    const uniqueId = "client_model_" + app.utils.randomString();
    const state = store({ open: false, language: "swift", result: null, loading: false, error: "" });

    async function generate() {
        if (state.loading) return;
        state.loading = true;
        state.result = null;
        state.error = "";
        try {
            state.result = await app.pb.send("/api/sync-rules/v1/client-schema?language=" + state.language, {
                method: "GET",
                requestKey: null,
            });
        } catch (err) {
            state.error = err.response?.message || err.message || "模型生成失败，请重试。";
        } finally {
            state.loading = false;
        }
    }

    function download(schema) {
        const { source, filename, schema: manifest } = state.result;
        const blob = new Blob([schema ? JSON.stringify(manifest, null, 2) : source], {
            type: schema ? "application/json" : "text/plain;charset=utf-8",
        });
        const url = URL.createObjectURL(blob);
        app.utils.download(url, schema ? "pebble.schema.json" : filename);
        setTimeout(() => URL.revokeObjectURL(url), 1000);
    }

    return t.div(
        { className: "client-model-entry" },
        t.button(
            {
                type: "button",
                className: "btn outline block schema-deploy-trigger",
                onclick: () => {
                    state.open = true;
                    state.error = "";
                },
            },
            t.i({ className: "ri-code-box-line", ariaHidden: true }),
            t.span({ textContent: "客户端模型" }),
        ),
        () =>
            state.open
                ? t.div(
                    {
                        className: "schema-deploy-overlay",
                        onclick: (event) => {
                            if (event.target === event.currentTarget) state.open = false;
                        },
                    },
                    t.section(
                        {
                            className: "schema-deploy-drawer client-model-drawer",
                            role: "dialog",
                            ariaModal: "true",
                            ariaLabel: "客户端模型",
                        },
                        t.header(
                            { className: "schema-deploy-header" },
                            t.div(
                                null,
                                t.h2(null, "客户端模型"),
                                t.p({ className: "txt-hint" }, "按当前已生效的同步规则生成所有集合的模型。"),
                            ),
                            t.button(
                                {
                                    type: "button",
                                    className: "btn circle transparent",
                                    title: "关闭",
                                    onclick: () => state.open = false,
                                },
                                t.i({ className: "ri-close-line", ariaHidden: true }),
                            ),
                        ),
                        t.div(
                            { className: "schema-deploy-content client-model-content" },
                            t.div(
                                { className: "flex flex-wrap gap-10" },
                                t.label({ htmlFor: uniqueId + "_language" }, "语言"),
                                t.select(
                                    {
                                        id: uniqueId + "_language",
                                        disabled: () => state.loading,
                                        value: () => state.language,
                                        onchange: (event) => state.language = event.target.value,
                                    },
                                    t.option({ value: "swift" }, "Swift"),
                                    t.option({ value: "rust" }, "Rust"),
                                ),
                                t.button({
                                    type: "button",
                                    className: "btn sm secondary",
                                    disabled: () => state.loading,
                                    onclick: generate,
                                    textContent: () =>
                                        state.loading ? "生成中…" : state.result ? "刷新预览" : "生成预览",
                                }),
                            ),
                            t.p(
                                { className: "txt-danger txt-sm", role: "alert", hidden: () => !state.error },
                                () => state.error,
                            ),
                            () => {
                                const result = state.result;
                                if (!result) return;
                                return t.div(
                                    { className: "sync-model-result" },
                                    t.div(
                                        { className: "flex flex-wrap gap-10" },
                                        t.span(
                                            { className: "txt-hint txt-sm" },
                                            "版本 " + result.schema.version + " · " + result.schema.tables.length
                                                + " 个模型",
                                        ),
                                        t.button(
                                            { type: "button", className: "btn sm", onclick: () => download(false) },
                                            "下载 " + result.filename,
                                        ),
                                        t.button(
                                            {
                                                type: "button",
                                                className: "btn sm secondary",
                                                onclick: () => download(true),
                                            },
                                            "下载 Schema",
                                        ),
                                    ),
                                    t.pre({ tabIndex: 0, textContent: result.source }),
                                );
                            },
                        ),
                    ),
                )
                : null,
    );
}
