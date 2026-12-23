window.app = window.app || {};
window.app.components = window.app.components || {};

// rudimentary semaphore to resolve the images url on batches to prevent
// overhelming and freezing the browser tab with rendering too many images at once
const semaphore = {
    max: 10,
    pending: new Set(),
    processing: new Set(),
};

function semaphoreAdd(fn) {
    semaphore.pending.add(fn);

    if (semaphore.processing.size < semaphore.max) {
        semaphoreProcess();
    }

    // release func that must be called manually after done with the loading
    return () => {
        semaphore.pending.delete(fn);
        semaphore.processing.delete(fn);

        if (semaphore.processing.size < semaphore.max) {
            semaphoreProcess();
        }
    };
}

function semaphoreProcess() {
    for (const fn of semaphore.pending) {
        semaphore.pending.delete(fn);
        semaphore.processing.add(fn);
        fn();
        return;
    }
}

/**
 * Creates a record file thumb element.
 *
 * @example
 * ```js
 * app.components.recordFileThumb({
 *     record: () => data.record,
 *     filename: () => data.record.myFile,
 * })
 * ```
 *
 * @param  {Object} propsArg
 * @return {Element}
 */
window.app.components.recordFileThumb = function(propsArg = {}) {
    const props = store({
        rid: undefined,
        id: undefined,
        hidden: undefined,
        inert: undefined,
        record: {},
        filename: "",
        extraClasses: "sm", // any .thumb related classes
    });

    const watchers = app.utils.extendStore(props, propsArg);

    const data = store({
        isPreviewLoading: false,
        failedFilename: "",
        get fileType() {
            return app.utils.getFileType(props.filename);
        },
        get hasPreview() {
            return ["image", "audio", "video"].includes(data.fileType) || props.filename.endsWith(".pdf");
        },
    });

    return t.button(
        {
            rid: props.rid,
            id: () => props.id,
            hidden: () => props.hidden,
            inert: () => props.inert,
            type: "button",
            draggable: false,
            className: () => `thumb ${props.extraClasses} ${data.isPreviewLoading ? "loading" : ""}`,
            title: () => (data.hasPreview ? "预览" : "下载") + " " + props.filename,
            onclick: async (e) => {
                e.stopPropagation();

                if (data.fileType === "image") {
                    const { record, filename } = props;
                    app.modals.openFilePreview(signal => app.fetchRecordImage(record, filename, { signal }), filename);
                    return;
                }

                async function resolveURL() {
                    const token = await app.getFileToken(props.record.collectionId);
                    return app.pb.files.getURL(props.record, props.filename, { token });
                }

                if (data.hasPreview) {
                    app.modals.openFilePreview(resolveURL);
                } else {
                    const url = await resolveURL();
                    app.utils.download(url, props.filename);
                }
            },
            onunmount: () => {
                watchers.forEach((w) => w?.unwatch());
            },
        },
        () => {
            const { filename, record } = props;
            if (data.fileType !== "image" || data.failedFilename === filename) {
                return t.i({ className: app.utils.fileTypeIcons[data.fileType] || "ri-file-line", ariaHidden: true });
            }

            const controller = new AbortController();
            let imageURL;
            let release;

            function finish() {
                data.isPreviewLoading = false;
                release?.();
                release = undefined;
            }

            function showUnavailable() {
                finish();
                data.failedFilename = filename;
            }

            return t.img({
                draggable: false,
                alt: "",
                onerror: showUnavailable,
                onload: finish,
                onmount: el => {
                    data.isPreviewLoading = true;
                    release = semaphoreAdd(async () => {
                        try {
                            const image = await app.fetchRecordImage(record, filename, {
                                thumb: "100x100",
                                signal: controller.signal,
                            });
                            if (controller.signal.aborted) return;
                            imageURL = URL.createObjectURL(image);
                            el.src = imageURL;
                        } catch {
                            if (!controller.signal.aborted) showUnavailable();
                        }
                    });
                },
                onunmount: () => {
                    controller.abort();
                    if (imageURL) URL.revokeObjectURL(imageURL);
                    finish();
                },
            });
        },
    );
};
