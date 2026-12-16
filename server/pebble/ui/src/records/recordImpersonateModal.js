import { httpExamples } from "../apiPreview/httpExamples";
window.app = window.app || {};
window.app.modals = window.app.modals || {};

// @todo events for the generated token
/**
 * Opens an auth record impersonate token generation modal.
 *
 * @example
 * ```js
 * app.modals.openRecordImpersontate(record)
 * ```
 *
 * @param {Object} record
 */
window.app.modals.openRecordImpersontate = function(record) {
    const modal = recordImpersonateModal(record);

    document.body.appendChild(modal);

    app.modals.open(modal);
};

function recordImpersonateModal(record) {
    const uniqueId = "impersonate_" + app.utils.randomString();

    const data = store({
        isLoading: false,
        token: "",
        duration: 0,
        get collection() {
            return app.store.collections.find((c) => {
                return c.id == record.collectionId || c.name == record.collectionName;
            });
        },
    });

    async function createToken() {
        if (data.isLoading) {
            return;
        }

        data.isLoading = true;

        try {
            const impersonateClient = await app.pb
                .collection(data.collection.name)
                .impersonate(record.id, data.duration);

            data.token = impersonateClient.authStore.token;
        } catch (err) {
            app.checkApiError(err);
        }

        data.isLoading = false;
    }

    function reset() {
        data.token = "";
        data.duration = 0;
    }

    return t.div(
        {
            className: "modal popup record-impersonate-auth-modal",
            onbeforeclose: () => {
                return !data.isLoading;
            },
            onafterclose: (el) => {
                el?.remove();
            },
        },
        t.header(
            { className: "modal-header" },
            t.h6(
                null,
                "生成不可续期的认证令牌：",
                t.strong(null, () => record.email || record.id),
            ),
        ),
        t.div(
            { className: "modal-content" },
            t.form(
                {
                    id: uniqueId + "_form",
                    hidden: () => data.token,
                    className: "block",
                    onsubmit: (e) => {
                        e.preventDefault();
                        createToken();
                    },
                },
                t.div(
                    { className: "field" },
                    t.label({ htmlFor: uniqueId + "_duration" }, "令牌有效期（秒）"),
                    t.input({
                        id: uniqueId + "_duration",
                        type: "number",
                        name: "duration",
                        min: 0,
                        step: 1,
                        placeholder: () => `使用集合的默认有效期（${data.collection?.authToken?.duration || 0} 秒）`,
                        value: (e) => data.duration || "",
                        oninput: (e) => (data.duration = parseInt(e.target.value, 10)),
                    }),
                ),
            ),
            t.div(
                {
                    hidden: () => !data.token,
                    className: "alert success impersonate-success",
                },
                t.strong(null, () => data.token),
                " ",
                app.components.copyButton(() => data.token),
            ),
            httpExamples(
                [{ path: `/api/collections/${data.collection.name}/records/${record.id}`, auth: true }],
                { hidden: () => !data.token, className: "sdk-examples m-t-base" },
            ),
        ),
        t.footer(
            { className: "modal-footer" },
            t.button(
                {
                    type: "button",
                    className: "btn transparent m-r-auto",
                    disabled: () => data.isLoading,
                    onclick: () => app.modals.close(),
                },
                t.span({ className: "txt" }, "关闭"),
            ),
            t.button(
                {
                    "hidden": () => data.token,
                    "type": "submit",
                    "html-form": uniqueId + "_form",
                    "className": () => `btn expanded-lg ${data.isLoading ? "loading" : ""}`,
                    "disabled": () => data.isLoading,
                },
                t.span({ className: "txt" }, "生成令牌"),
            ),
            t.button(
                {
                    hidden: () => !data.token,
                    type: "button",
                    className: () => `btn secondary expanded-lg ${data.isLoading ? "loading" : ""}`,
                    onclick: () => reset(),
                },
                t.span({ className: "txt" }, "重新生成"),
            ),
        ),
    );
}
