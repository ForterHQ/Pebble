export function clientModelExport() {
    const uniqueId = "client_model_" + app.utils.randomString();
    const preview = store({ language: "swift", result: null, loading: false, error: "" });

    async function generate() {
        if (preview.loading) return;
        preview.loading = true;
        preview.result = null;
        preview.error = "";
        try {
            preview.result = await app.pb.send("/api/sync-rules/v1/client-schema?language=" + preview.language, {
                method: "GET",
                requestKey: null,
            });
        } catch (err) {
            preview.error = err.response?.message || err.message || "模型生成失败，请重试。";
        } finally {
            preview.loading = false;
        }
    }

    function download(schema) {
        const { source, filename, schema: manifest } = preview.result;
        const blob = new Blob([schema ? JSON.stringify(manifest, null, 2) : source], {
            type: schema ? "application/json" : "text/plain;charset=utf-8",
        });
        const url = URL.createObjectURL(blob);
        app.utils.download(url, schema ? "pebble.schema.json" : filename);
        setTimeout(() => URL.revokeObjectURL(url), 1000);
    }

    return t.details(
        { className: "sync-model-export schema-deploy-model" },
        t.summary(null, "客户端模型"),
        t.p({ className: "txt-hint txt-sm" }, "按当前已生效的同步规则生成所有集合的模型。"),
        t.div(
            { className: "flex flex-wrap gap-10" },
            t.label({ htmlFor: uniqueId + "_language" }, "语言"),
            t.select(
                {
                    id: uniqueId + "_language",
                    disabled: () => preview.loading,
                    onchange: (event) => {
                        preview.language = event.target.value;
                        generate();
                    },
                },
                t.option({ value: "swift" }, "Swift"),
                t.option({ value: "rust" }, "Rust"),
            ),
            t.button({
                type: "button",
                className: "btn sm secondary",
                disabled: () => preview.loading,
                onclick: generate,
                textContent: () => preview.loading ? "生成中…" : preview.result ? "刷新预览" : "生成预览",
            }),
        ),
        t.p({ className: "txt-danger txt-sm", role: "alert", hidden: () => !preview.error }, () => preview.error),
        () => {
            const result = preview.result;
            if (!result) return;
            return t.div(
                { className: "sync-model-result" },
                t.div(
                    { className: "flex flex-wrap gap-10" },
                    t.span(
                        { className: "txt-hint txt-sm" },
                        "版本 " + result.schema.version + " · " + result.schema.tables.length + " 个模型",
                    ),
                    t.button(
                        { type: "button", className: "btn sm", onclick: () => download(false) },
                        "下载 " + result.filename,
                    ),
                    t.button(
                        { type: "button", className: "btn sm secondary", onclick: () => download(true) },
                        "下载 Schema",
                    ),
                ),
                t.pre({ tabIndex: 0, textContent: result.source }),
            );
        },
    );
}
