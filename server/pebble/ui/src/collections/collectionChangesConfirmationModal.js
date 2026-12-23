import { toDeleteProp } from "@/base/fieldSettings";

window.app = window.app || {};
window.app.modals = window.app.modals || {};

window.app.modals.openCollectionChangesConfirmation = async function(
    oldCollection,
    newCollection,
    yesCallback,
    noCallback,
) {
    const data = store({
        isLoadingConflictingOIDCProviders: false,
        conflictingOIDCProviders: [],
        // ---
        get isCollectionRenamed() {
            return oldCollection?.name != newCollection?.name;
        },
        get isNewCollectionAuth() {
            return newCollection?.type === "auth";
        },
        get isNewCollectionView() {
            return newCollection?.type === "view";
        },
        get renamedFields() {
            if (data.isNewCollectionView) {
                return [];
            }

            return newCollection?.fields?.filter?.((f) => {
                let oldField;
                if (f.id && !f[toDeleteProp]) {
                    oldField = oldCollection.fields?.find?.((old) => old.id == f.id);
                }

                return oldField && oldField.name != f.name;
            }) || [];
        },
        get deletedFields() {
            if (data.isNewCollectionView) {
                return [];
            }

            return newCollection?.fields?.filter?.((f) => {
                return f.id && f[toDeleteProp];
            }) || [];
        },
        get multipleToSingleFields() {
            if (data.isNewCollectionView) {
                return [];
            }

            return newCollection?.fields?.filter?.((newField) => {
                const oldField = oldCollection?.fields?.find?.((f) => f.id == newField.id);
                if (!oldField || newField.type === "select" || typeof oldField.maxSelect == "undefined") {
                    return false;
                }

                // normalize
                const oldMaxSelect = oldField.maxSelect || 1;
                const newMaxSelect = newField.maxSelect || 1;

                return oldMaxSelect > 1 && newMaxSelect == 1;
            }) || [];
        },
        get resetSelectFields() {
            if (data.isNewCollectionView) {
                return [];
            }

            return newCollection?.fields?.filter((field) => {
                if (field.type !== "select" || !field.id || field[toDeleteProp]) {
                    return false;
                }
                const old = oldCollection?.fields?.find((previous) => previous.id === field.id);
                return old?.type === "select" && (
                    old.valueType !== field.valueType || (old.maxSelect > 1) !== (field.maxSelect > 1)
                );
            }) || [];
        },
        get changedRules() {
            // for now enable only for "production"
            if (window.location.protocol != "https:") {
                return [];
            }

            const result = [];

            const ruleProps = ["listRule", "viewRule"];
            if (!data.isNewCollectionView) {
                ruleProps.push("createRule", "updateRule", "deleteRule");
            }
            if (data.isNewCollectionAuth) {
                ruleProps.push("manageRule", "authRule");
            }

            let oldRule, newRule;
            for (let prop of ruleProps) {
                oldRule = oldCollection?.[prop];
                newRule = newCollection?.[prop];
                if (oldRule === newRule) {
                    continue;
                }

                result.push({ prop, oldRule, newRule });
            }

            return result;
        },
        get needConfirmation() {
            return !app.utils.isEmpty(oldCollection?.id) && (
                data.isCollectionRenamed
                || data.renamedFields.length
                || data.deletedFields.length
                || data.multipleToSingleFields.length
                || data.resetSelectFields.length
                || data.changedRules.length
                || data.conflictingOIDCProviders.length
            );
        },
    });

    const knownOIDCProviders = ["oidc", "oidc2", "oidc3"];

    async function detectConflictingOIDCProviders() {
        if (app.utils.isEmpty(oldCollection?.id) || !data.isNewCollectionAuth) {
            return;
        }

        data.isLoadingConflictingOIDCProviders = true;

        try {
            data.conflictingOIDCProviders = [];

            for (const name of knownOIDCProviders) {
                const oldProvider = oldCollection?.oauth2?.providers?.find?.((p) => p.name == name);
                const newProvider = newCollection?.oauth2?.providers?.find?.((p) => p.name == name);

                if (!oldProvider || !newProvider) {
                    continue;
                }

                const oldHost = new URL(oldProvider.authURL).host;
                const newHost = new URL(newProvider.authURL).host;
                if (oldHost == newHost) {
                    continue;
                }

                // check if there are existing externalAuths
                const haveExternalAuths = await app.pb.collection("_externalAuths").getFirstListItem(
                    app.pb.filter("collectionRef={:collectionId} && provider={:provider}", {
                        collectionId: newCollection?.id,
                        provider: name,
                    }),
                    {
                        requestKey: null,
                    },
                );
                if (haveExternalAuths) {
                    data.conflictingOIDCProviders.push({ name, oldHost, newHost });
                }
            }

            data.isLoadingConflictingOIDCProviders = false;
        } catch (err) {
            if (!err?.isAbort) {
                data.isLoadingConflictingOIDCProviders = false;
                app.checkApiError(err);
            }
        }
    }

    await detectConflictingOIDCProviders();

    if (!data.needConfirmation) {
        return yesCallback();
    }

    app.modals.confirm(
        t.div(
            { className: "dangerous-collection-changes-list" },
            t.h5({ className: "block txt-center m-b-base" }, "确定要保存对集合的更改吗？"),
            // general collection warning
            () => {
                if (!data.isCollectionRenamed && !data.deletedFields.length && !data.renamedFields.length) {
                    return;
                }

                return t.div(
                    { className: "alert warning m-b-base" },
                    t.p(
                        null,
                        "如果其他集合规则、筛选条件或视图查询引用了此集合，你需要手动更新这些内容！",
                    ),
                    () => {
                        if (data.deletedFields.length) {
                            return t.p(
                                null,
                                "与已移除字段关联的所有数据都将被永久删除！",
                            );
                        }
                    },
                );
            },
            // renamed collection
            () => {
                if (!data.isCollectionRenamed) {
                    return;
                }

                return t.ul(
                    { className: "collection-changes-list changes-renamed-collection" },
                    t.li(
                        { className: "list-item" },
                        "重命名集合：",
                        t.strong({ className: "label warning" }, oldCollection?.name),
                        t.i({ className: "ri-arrow-right-line txt-sm", ariaHidden: true }),
                        t.strong({ className: "label success" }, newCollection?.name || "N/A"),
                    ),
                );
            },
            // renamed fields
            () => {
                if (!data.renamedFields.length) {
                    return;
                }

                return t.ul(
                    { className: "collection-changes-list changes-renamed-fields" },
                    () => {
                        return data.renamedFields.map((newField) => {
                            const oldField = oldCollection?.fields?.find?.((f) => f.id == newField.id);
                            return t.li(
                                { className: "list-item" },
                                "重命名字段 ",
                                t.strong({ className: "label warning" }, oldField?.name),
                                t.i({ className: "ri-arrow-right-line txt-sm", ariaHidden: true }),
                                t.strong({ className: "label success" }, newField.name || "N/A"),
                            );
                        });
                    },
                );
            },
            // deleted fields
            () => {
                if (!data.deletedFields.length) {
                    return;
                }

                return t.ul(
                    { className: "collection-changes-list changes-deleted-fields" },
                    () => {
                        return data.deletedFields.map((field) => {
                            return t.li(
                                { className: "list-item" },
                                "删除字段 ",
                                t.strong({ className: "label danger" }, field.name || "N/A"),
                            );
                        });
                    },
                );
            },
            // multiple->single fields
            () => {
                if (!data.multipleToSingleFields.length) {
                    return;
                }

                return t.ul(
                    { className: "collection-changes-list changes-multiple-to-single-fields" },
                    () => {
                        return data.multipleToSingleFields.map((field) => {
                            return t.li(
                                { className: "list-item" },
                                "将字段从多值改为单值：",
                                t.strong({ className: "label warning" }, field.name || field.id),
                                t.em({ className: "txt-sm" }, "（只保留数组中的最后一项）"),
                            );
                        });
                    },
                );
            },
            () =>
                data.resetSelectFields.length
                    ? t.ul(
                        { className: "collection-changes-list" },
                        data.resetSelectFields.map((field) =>
                            t.li(
                                { className: "list-item" },
                                "清空所有已有记录在此字段中的值 ",
                                t.strong({ className: "label danger" }, field.name || field.id),
                            )
                        ),
                    )
                    : null,
            // API rule changes
            () => {
                if (!data.changedRules.length) {
                    return;
                }

                return t.ul(
                    { className: "collection-changes-list changes-api-rules" },
                    () => {
                        return data.changedRules.map((ruleChange) => {
                            return t.li(
                                { className: "list-item" },
                                t.div(
                                    { className: "content" },
                                    t.span({ className: "txt" }, "已更改 API 规则："),
                                    t.code(null, ruleChange.prop),
                                ),
                                t.small({ className: "txt-bold" }, "原规则："),
                                t.div(
                                    { className: "rule-content old-rule" },
                                    ruleChange.oldRule === null
                                        ? "null（仅超级用户）"
                                        : (ruleChange.oldRule || "\"\""),
                                ),
                                t.small({ className: "txt-bold" }, "新规则："),
                                t.div(
                                    { className: "rule-content new-rule" },
                                    ruleChange.newRule === null
                                        ? "null（仅超级用户）"
                                        : (ruleChange.newRule || "\"\""),
                                ),
                            );
                        });
                    },
                );
            },
            // Conflicting OIDC changes
            () => {
                if (!data.conflictingOIDCProviders.length) {
                    return;
                }

                return t.ul(
                    { className: "collection-changes-list changes-api-rules" },
                    () => {
                        return data.conflictingOIDCProviders.map((oidc) => {
                            return t.li(
                                { className: "list-item" },
                                "OIDC 配置已更改：",
                                oidc.name,
                                " 主机地址 ",
                                t.strong({ className: "label warning" }, oidc.oldHost),
                                t.i({ className: "ri-arrow-right-line txt-sm", ariaHidden: true }),
                                t.strong({ className: "label success" }, oidc.newHost),
                                t.br(),
                                t.span(
                                    { className: "txt-hint" },
                                    "如果新旧 OIDC 配置指向不同的提供方，请考虑删除当前集合和提供方关联的旧 _externalAuths 记录，",
                                    "否则可能导致账户关联错误。",
                                ),
                                " ",
                                t.a({
                                    rel: "noopenener noreferrer",
                                    target: "_blank",
                                    href: () => {
                                        return `#/collections?collection=_externalAuths&filter=collectionRef%3D%22${newCollection?.id}%22+%26%26+provider%3D%22${oidc.name}%22`;
                                    },
                                    textContent: "查看现有 _externalAuths 记录",
                                }),
                            );
                        });
                    },
                );
            },
        ),
        yesCallback,
        noCallback,
        {
            className: "collection-changes-confirm-modal",
            yesButton: "确认保存更改",
        },
    );
};
