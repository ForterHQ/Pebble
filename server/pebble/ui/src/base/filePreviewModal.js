window.app = window.app || {};
window.app.modals = window.app.modals || {};

/**
 * Opens a new file preview popup.
 *
 * @example
 * ```js
 * app.modals.openFilePreview(url)
 * ```
 *
 * @param {string|Promise|Function} urlOrFactory URL or image Blob source.
 * @param {string} filename Required when previewing a Blob.
 */
window.app.modals.openFilePreview = function(urlOrFactory, filename = "") {
    const modal = filePreviewModal(urlOrFactory, filename);

    document.body.appendChild(modal);

    app.modals.open(modal);
};

function filePreviewModal(urlOrFactory, filename) {
    const controller = new AbortController();
    let imageURL;
    const data = store({
        url: "",
        error: "",
        get filename() {
            if (filename) return filename;
            const url = data.url;
            const queryParamsIdx = url.indexOf("?");

            return url.substring(url.lastIndexOf("/") + 1, queryParamsIdx > 0 ? queryParamsIdx : undefined);
        },
        get fileType() {
            return app.utils.getFileType(data.filename);
        },
    });

    async function resolveUrlOrFactory() {
        let url = "";

        try {
            if (typeof urlOrFactory == "function") {
                url = await urlOrFactory(controller.signal);
            } else {
                // string or Promise
                url = await urlOrFactory;
            }
        } catch (err) {
            if (!controller.signal.aborted) data.error = err?.message || "无法加载此文件。";
            return "";
        }

        if (controller.signal.aborted) return "";

        if (url instanceof Blob) {
            imageURL = URL.createObjectURL(url);
            url = imageURL;
        }
        data.url = url;
        data.error = url ? "" : "无法加载此文件。";

        return url;
    }

    async function openFile() {
        if (imageURL) {
            app.utils.download(imageURL, data.filename);
            return;
        }

        // resolve again because it may have expired
        let url = await resolveUrlOrFactory();
        if (!url) {
            return;
        }

        window.open(url, "_blank", "noreferrer,noopener");
    }

    return t.div(
        {
            pbEvent: "filePreviewModal",
            className: () => `modal preview preview-${data.fileType}`,
            onbeforeopen: () => {
                resolveUrlOrFactory();
            },
            onafterclose: (el) => {
                controller.abort();
                if (imageURL) URL.revokeObjectURL(imageURL);
                el.remove();
            },
        },
        t.div({ className: "modal-content" }, () => {
            if (data.error) return t.p({ role: "alert" }, data.error);
            if (!data.url) {
                return t.span({ className: "loader" });
            }

            if (imageURL || data.fileType === "image") {
                return t.img({
                    src: () => data.url,
                    alt: () => `预览 ${data.filename}`,
                    onerror: () => data.error = "无法显示此图片。",
                });
            }

            return t.object(
                {
                    data: data.url, // note: the reactive value doesn't trigger reload of the object
                    title: () => data.filename,
                },
                "无法预览此文件。",
            );
        }),
        t.footer(
            { className: "modal-footer" },
            t.button(
                {
                    type: "button",
                    className: "link-hint filename-link",
                    ariaDescription: () =>
                        app.attrs.tooltip(data.url.startsWith("blob:") ? "下载原图" : "在新标签页中打开"),
                    disabled: () => !data.url || !!data.error,
                    onclick: openFile,
                },
                t.span({ className: "txt" }, () => data.filename),
            ),
            t.button(
                {
                    type: "button",
                    className: "btn transparent m-l-auto",
                    onclick: () => app.modals.close(),
                },
                t.span({ className: "txt" }, "关闭"),
            ),
        ),
    );
}
