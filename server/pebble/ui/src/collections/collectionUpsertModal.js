import { toDeleteProp } from "@/base/fieldSettings";
import { selectOptionIssue } from "@/fields/select/options";
import { collectionAuthOptionsTab } from "./collectionAuthOptionsTab";
import { createdByIndexName, isCreatedByField } from "./collectionFields";
import { collectionFieldsTab } from "./collectionFieldsTab";
import { collectionRulesTab } from "./collectionRulesTab";
import { createCollectionSyncRules, supportsCollectionSync } from "./collectionSyncRules";
import { collectionViewQueryTab } from "./collectionViewQueryTab";

window.app = window.app || {};
window.app.modals = window.app.modals || {};

// @todo consider adding an option for setting the initial open tab
window.app.modals.openCollectionUpsert = async function(collection = {}, modalSettings = {
    // base modal events
    onbeforeopen: null, // function(el) {},
    onafteropen: null, // function(el) {},
    onbeforeclose: null, // function(el) {},
    onafterclose: null, // function(el) {},
    // collection specific events
    onsave: null, // function(collection, isNew) {},
    ondelete: null, // function(collection) {},
    onduplicate: null, // function(collection) {},
    ontruncate: null, // function(collection) {},
}) {
    app.store.errors = null; // reset
    if (app.utils.isEmpty(collection) && !app.store.collectionScaffolds.base) {
        try {
            app.store.collectionScaffolds = await app.pb.collections.getScaffolds({ requestKey: null });
        } catch (err) {
            app.checkApiError(err);
            return;
        }
    }

    const modal = collectionUpsertModal(collection || {}, modalSettings || {});

    document.body.appendChild(modal);

    app.modals.open(modal);
};

window.app.collectionTypes = {
    "base": {
        "icon": "ri-folder-2-line",
        "tabs": {
            "Fields": collectionFieldsTab,
            "API rules": collectionRulesTab,
        },
    },
    "view": {
        "icon": "ri-table-line",
        "tabs": {
            "Query": collectionViewQueryTab,
            "API rules": collectionRulesTab,
        },
    },
    "auth": {
        "icon": "ri-group-line",
        "tabs": {
            "Fields": collectionFieldsTab,
            "API rules": collectionRulesTab,
            "Options": collectionAuthOptionsTab,
        },
    },
};

function collectionUpsertModal(rawCollection, modalSettings) {
    let modal;

    const uniqueId = "collection_upsert_" + app.utils.randomString();
    const syncRules = createCollectionSyncRules(() => data.collection);

    const data = store({
        syncRules,
        isSaving: false,
        originalCollection: {},
        collection: {},
        selectedTab: "",
        errorTabs: {},
        get activeTab() {
            if (!app.collectionTypes[data.collection.type]?.tabs) {
                return data.selectedTab;
            }

            if (
                !data.selectedTab
                || !app.collectionTypes[data.collection.type].tabs?.[data.selectedTab]
            ) {
                return Object.keys(app.collectionTypes[data.collection.type].tabs)?.[0] || "";
            }

            return data.selectedTab;
        },
        get isNew() {
            return app.utils.isEmpty(data.originalCollection?.id);
        },
        get collectionTypeOptions() {
            return Object.keys(app.collectionTypes).map((type) => {
                return {
                    value: type,
                    label: ({ base: "基础集合", view: "视图集合", auth: "认证集合" })[type] || type,
                };
            });
        },
        get collectionHash() {
            Object.keys(data.collection).length;
            return JSON.stringify(data.collection);
        },
        get originalCollectionHash() {
            return JSON.stringify(data.originalCollection);
        },
        get hasCollectionChanges() {
            return data.originalCollectionHash != data.collectionHash;
        },
        get hasChanges() {
            return data.hasCollectionChanges || data.hasSyncChanges;
        },
        get hasSyncChanges() {
            return supportsCollectionSync(data.collection) && syncRules.state.dirty;
        },
        get canSave() {
            return !data.isSaving && (data.isNew || data.hasChanges)
                && (data.isNew || !data.hasSyncChanges || syncRules.state.canSave);
        },
    });

    async function initCollection(collection) {
        if (app.utils.isEmpty(collection)) {
            collection = JSON.parse(JSON.stringify(app.store.collectionScaffolds.base));

            // add commonly used timestamp fields
            collection.fields.push({
                type: "autodate",
                name: "_created",
                onCreate: true,
            });
            collection.fields.push({
                type: "autodate",
                name: "_updated",
                onCreate: true,
                onUpdate: true,
            });
        }

        data.originalCollection = JSON.parse(JSON.stringify(collection));
        data.collection = JSON.parse(JSON.stringify(collection));
        syncRules.open(data.originalCollection);
    }

    async function confirmSave(close = true) {
        if (!data.canSave) {
            return;
        }

        if (data.isNew && data.hasSyncChanges && !syncRules.state.canSave) {
            if (syncRules.state.useDefaultQuery && !data.collection.name) {
                modal.querySelector("input[name=\"name\"]")?.focus();
                return;
            }
            await showSyncQueryError("请输入同步查询后再创建。");
            return;
        }

        if (!data.isNew && !data.hasCollectionChanges) {
            return save(close);
        }

        if (data.collection.type !== "view" && !await validateSelectOptions()) {
            return;
        }

        data.isSaving = true;

        app.modals.openCollectionChangesConfirmation(
            data.originalCollection,
            data.collection,
            () => save(close),
            () => {
                data.isSaving = false;
            },
        );
    }

    async function validateSelectOptions() {
        for (const [fieldIndex, field] of (data.collection.fields ?? []).entries()) {
            if (field.type !== "select" || field[toDeleteProp]) {
                continue;
            }
            const original = data.originalCollection.fields?.find((old) =>
                field.id && old.id === field.id && old.valueType === field.valueType
            );
            const options = field.options ?? [];
            const index = options.findIndex((_, index) => selectOptionIssue(field, original, index));
            if (index < 0 && (!field.required || options.length > 0)) {
                continue;
            }

            const error = index < 0
                ? { message: "必填的 Select 字段至少需要一个选项。" }
                : { [index]: { code: { message: selectOptionIssue(field, original, index) } } };
            app.store.errors = { fields: { [fieldIndex]: { options: error } } };
            await changeTab("Fields");
            const trigger = modal.querySelector(`button[name="fields.${fieldIndex}.options"]`);
            trigger?.scrollIntoView({ block: "nearest" });
            const dropdown = trigger?.popoverTargetElement;
            if (dropdown && !dropdown.matches(":popover-open")) {
                dropdown.showPopover({ source: trigger });
            }
            if (index >= 0) {
                const row = dropdown?.querySelectorAll(".select-option-row")[index];
                row?.scrollIntoView({ block: "nearest" });
                row?.querySelector("input:not(:disabled)")?.focus({ preventScroll: true });
            }
            return false;
        }
        return true;
    }

    function exportPayload() {
        const payload = JSON.parse(JSON.stringify(data.collection));
        payload.fields = payload.fields || [];

        // remove fields marked for deletion
        for (let i = payload.fields.length - 1; i >= 0; i--) {
            const field = payload.fields[i];

            if (field[toDeleteProp]) {
                payload.fields.splice(i, 1);
                continue;
            }
        }

        return payload;
    }

    async function save(close = true) {
        const saveCollection = data.isNew || data.hasCollectionChanges;
        const saveRules = !data.isNew && data.hasSyncChanges && syncRules.state.canSave;
        let publishingRules = false;
        data.isSaving = true;

        try {
            if (saveCollection) {
                await persistCollection();
            }

            if (saveRules) {
                publishingRules = true;
                const config = await syncRules.save();
                app.toasts.success(config.pending ? "同步规则已保存，正在发布。" : "同步规则已保存。", {
                    key: "collectionSyncRulesSave",
                });
            }

            app.store.errors = null;
            if (close) {
                app.modals.close(modal, true);
            }
        } catch (err) {
            if (!err?.isAbort) {
                const syncError = err.response?.data?.syncRules?.message;
                if (syncError && data.isNew) {
                    data.isSaving = false;
                    await showSyncQueryError(syncError);
                } else if (publishingRules) {
                    await changeTab("API rules");
                } else {
                    app.checkApiError(err, false);
                    app.toasts.error(err.message || "保存集合失败。", { key: "collectionSave" });
                }
            }
        } finally {
            data.isSaving = false;
        }
    }

    async function showSyncQueryError(message) {
        syncRules.state.error = message;
        await changeTab("API rules");
        modal.querySelector(".sync-rules-editor .editor-content")?.focus();
    }

    async function persistCollection() {
        const payload = exportPayload();
        const isNew = data.isNew;
        if (isNew && data.hasSyncChanges) {
            payload.syncRules = syncRules.state.payload;
        }
        const collection = isNew
            ? await app.pb.collections.create(payload)
            : await app.pb.collections.update(data.originalCollection.id, payload);
        const rawCollection = JSON.stringify(collection);
        data.originalCollection = JSON.parse(rawCollection);
        data.collection = JSON.parse(rawCollection);
        app.store.addOrUpdateCollection(collection);
        if (isNew) {
            syncRules.open(data.originalCollection);
        }
        app.store.errors = null;
        modalSettings?.onsave?.(JSON.parse(rawCollection), isNew);
        const message = isNew ? `已创建集合「${collection.name}」。` : `已更新集合「${collection.name}」。`;
        app.toasts.success(
            payload.syncRules?.enabled ? message + "同步规则已提交发布。" : message,
            { key: "collectionSave" },
        );

        // Refresh scaffolds for subsequent collection creation.
        app.pb.collections.getScaffolds({ requestKey: "save.reloadScaffolds" })
            .then((scaffolds) => app.store.collectionScaffolds = scaffolds)
            .catch((err) => {
                if (!err?.isAbort) console.warn("Failed to reload collection scaffolds", err);
            });
    }

    function resetForm() {
        data.collection = JSON.parse(JSON.stringify(data.originalCollection));
        syncRules.reset();

        // reset all errors
        app.store.errors = null;
    }

    async function duplicate() {
        const clone = data.originalCollection ? JSON.parse(JSON.stringify(data.originalCollection)) : {};
        clone.id = "";
        clone.system = false;
        clone.name = clone.name + "_duplicate";
        clone.created = "";
        clone.updated = "";

        if (clone.fields?.some(isCreatedByField)) {
            const creatorIndex = createdByIndexName(data.originalCollection.name).toLowerCase();
            clone.indexes = clone.indexes?.filter((idx) =>
                app.utils.parseIndex(idx).indexName.toLowerCase() !== creatorIndex
            );
        }

        // reset field ids
        // (in case the field relies on the id to dinstinguish new vs old)
        clone.fields?.forEach((field) => {
            delete field.id;
        });

        // updated indexes ids
        clone.indexes = clone.indexes?.map((idx) => {
            return app.utils.replaceIndexFields(idx, (parsed) => {
                return {
                    indexName: parsed.indexName + app.utils.randomString(3),
                    tableName: clone.name,
                };
            });
        }) || [];

        await modalSettings.onduplicate?.(clone);

        return initCollection(clone);
    }

    async function changeTab(tabName) {
        data.selectedTab = tabName;

        // ui tick
        await new Promise((r) => setTimeout(r, 0));

        // refresh errors in case to retrigger validations
        if (app.store.errors) {
            app.store.errors = JSON.parse(JSON.stringify(app.store.errors));
        }
    }

    modal = t.div(
        {
            pbEvent: "collectionUpsertModal",
            "html-data-collectionId": () => data.originalCollection?.id,
            "html-data-collectionName": () => data.originalCollection?.name,
            className: "modal collection-upsert-modal",
            inert: () => data.isSaving,
            onkeydown: (e) => {
                if (
                    (e.ctrlKey || e.metaKey)
                    && e.code == "KeyS"
                    && app.modals.getTop() === modal
                ) {
                    e.preventDefault();

                    // temp blur any active input to make sure that onchange/blur events are fired
                    const input = document.activeElement;
                    input?.blur();

                    confirmSave(false);

                    // restore previous active input
                    input?.focus();
                }
            },
            onbeforeopen: (el) => {
                initCollection(rawCollection);

                return modalSettings.onbeforeopen?.(el);
            },
            onafteropen: (el) => {
                modalSettings.onafteropen?.(el);
            },
            onbeforeclose: (el, forceClosed) => {
                if (forceClosed) {
                    return modalSettings.onbeforeclose?.(el);
                }

                if (data.isSaving) {
                    return false;
                }

                if (!data.hasChanges) {
                    return modalSettings.onbeforeclose?.(el);
                }

                return new Promise((r) => {
                    app.modals.confirm(
                        "存在未保存的更改，确定要放弃吗？",
                        () => r(modalSettings.onbeforeclose?.(el)),
                        () => r(false),
                    );
                });
            },
            onafterclose: (el) => {
                modalSettings.onafterclose?.(el);
                el?.remove();
            },
            onmount: (el) => {
                el._watchers?.forEach((w) => w?.unwatch());
                el._watchers = [
                    watch(
                        () => data.collection.type,
                        (newType, oldType) => {
                            if (!oldType || newType == oldType || !app.store.collectionScaffolds[newType]) {
                                return;
                            }

                            // reset fields list errors on type change
                            app.utils.deleteByPath(app.store.errors, "fields");

                            // merge with the scaffold to ensure that the minimal props are set
                            const scaffold = JSON.parse(JSON.stringify(app.store.collectionScaffolds[newType]));
                            data.collection = Object.assign(
                                structuredClone(scaffold),
                                JSON.parse(JSON.stringify(data.collection)),
                            );
                            data.originalCollection = scaffold;
                            syncFieldsAndIndexesWithScaffold(data.collection);
                        },
                    ),

                    // collection rename
                    watch(
                        () => data.collection.name,
                        (newName, oldName) => {
                            newName = app.utils.slugify(newName || "");
                            data.collection.name = newName;

                            if (typeof oldName == "undefined" || !newName || newName == oldName) {
                                return;
                            }

                            // update indexes with the latest collection name as table name
                            clearTimeout(el.__collectionRenameTimeoutId);
                            el.__collectionRenameTimeoutId = setTimeout(() => {
                                data.collection.indexes = data.collection.indexes?.map((idx) => {
                                    return app.utils.replaceIndexFields(idx, { tableName: data.collection.name });
                                });
                            }, 150);
                        },
                    ),

                    // check for tab errors
                    watch(
                        () => JSON.stringify(app.store.errors),
                        async (errors) => {
                            if (!errors) {
                                data.errorTabs = {};
                                return;
                            }

                            // ui tick
                            await new Promise((r) => setTimeout(r, 0));

                            data.errorTabs = {}; // reset after the tick to minimize flickering

                            const errorElems = modal?.querySelectorAll(".modal-content [data-tab] .error");
                            for (let el of errorElems) {
                                const tabName = el.closest("[data-tab]")?.dataset?.tab;
                                if (tabName) {
                                    data.errorTabs[tabName] = true;
                                }
                            }
                        },
                    ),
                ];
            },
            onunmount: (el) => {
                syncRules.dispose();
                clearTimeout(el?.__collectionRenameTimeoutId);
                el?._watchers?.forEach((w) => w?.unwatch());
            },
        },
        t.header(
            { className: "modal-header isolated" },
            t.div(
                { className: "grid sm" },
                t.div(
                    { className: "col-12 flex" },
                    t.h6(
                        { className: "modal-title" },
                        t.span(null, () => (data.isNew ? "创建" : "编辑")),
                        t.strong(
                            {
                                hidden: () => data.isNew,
                                className: "txt-ellipsis collection-name",
                            },
                            () => data.originalCollection?.name,
                        ),
                        t.span(null, "集合"),
                    ),
                    t.div({ className: "flex-fill" }),
                    () => {
                        if (app.utils.isEmpty(data.originalCollection?.id)) {
                            return;
                        }

                        return [
                            t.button(
                                {
                                    type: "button",
                                    className: "btn sm circle transparent",
                                    title: "更多选项",
                                    "html-popovertarget": uniqueId + "modal-header-dropdown",
                                },
                                t.i({ className: "ri-more-line", ariaHidden: true }),
                            ),
                            t.div(
                                {
                                    id: uniqueId + "modal-header-dropdown",
                                    className: "dropdown nowrap modal-header-dropdown",
                                    popover: "auto",
                                },
                                t.button(
                                    {
                                        type: "button",
                                        className: "dropdown-item",
                                        onclick: (e) => {
                                            e.target.closest(".dropdown").hidePopover();
                                            app.utils.copyToClipboard(
                                                JSON.stringify(data.originalCollection, null, 2),
                                            );
                                            app.toasts.success("集合配置已复制到剪贴板！");
                                        },
                                    },
                                    t.i({ className: "ri-braces-line", ariaHidden: true }),
                                    t.span({ className: "txt" }, "复制 JSON"),
                                ),
                                t.button(
                                    {
                                        type: "button",
                                        className: "dropdown-item",
                                        onclick: (e) => {
                                            e.target.closest(".dropdown").hidePopover();

                                            if (data.hasChanges) {
                                                app.modals.confirm(
                                                    "存在未保存的更改，确定要放弃吗？",
                                                    duplicate,
                                                    null,
                                                    { yesButton: "确认放弃" },
                                                );
                                            } else {
                                                duplicate();
                                            }
                                        },
                                    },
                                    t.i({ className: "ri-file-copy-line", ariaHidden: true }),
                                    t.span({ className: "txt" }, "复制"),
                                ),
                                t.hr(),
                                () => {
                                    if (data.collection.type == "view") {
                                        return; // view don't have their own records
                                    }
                                    return truncateDropdownItem(data, modalSettings);
                                },
                                () => {
                                    if (data.collection.system) {
                                        return; // system collections cannot be deleted
                                    }
                                    return deleteDropdownItem(data, modalSettings);
                                },
                            ),
                        ];
                    },
                ),
                t.div(
                    { className: "col-12" },
                    t.div(
                        { className: "fields" },
                        t.div(
                            { className: "field" },
                            t.label({
                                htmlFor: uniqueId + "col_name",
                                textContent: () => {
                                    return `名称${data.collection?.system ? "（系统）" : ""}`;
                                },
                            }),
                            t.input({
                                id: uniqueId + "col_name",
                                type: "text",
                                name: "name",
                                required: true,
                                spellcheck: false,
                                placeholder: "例如：posts",
                                autofocus: () => data.isNew,
                                disabled: () => !data.isNew && data.collection?.system,
                                value: () => data.collection.name || "",
                                onmount: (el) => {
                                    el.addEventListener("compositionend", (e) => {
                                        data.collection.name = e.target.value;
                                    });
                                },
                                oninput: (e) => {
                                    if (e.isComposing) {
                                        return;
                                    }
                                    data.collection.name = e.target.value;
                                },
                            }),
                        ),
                        t.div(
                            { className: "field addon" },
                            t.button(
                                {
                                    type: "button",
                                    disabled: () => !data.isNew,
                                    className: () =>
                                        `btn sm collection-type-select ${data.isNew ? "outline" : "transparent"}`,
                                    "html-popovertarget": uniqueId + "col_type_dropdown",
                                },
                                t.span(
                                    { className: "txt" },
                                    "类型：",
                                    () =>
                                        ({ base: "基础集合", view: "视图集合", auth: "认证集合" })[
                                            data.collection.type
                                        ] || "无",
                                ),
                                t.i({
                                    hidden: () => !data.isNew,
                                    ariaHidden: true,
                                    className: "ri-arrow-drop-down-line m-l-auto",
                                }),
                            ),
                            t.div(
                                {
                                    id: uniqueId + "col_type_dropdown",
                                    className: "dropdown nowrap collection-type-dropdown",
                                    popover: "auto",
                                },
                                () => {
                                    let options = [];

                                    for (const opt of data.collectionTypeOptions) {
                                        options.push(
                                            t.button(
                                                {
                                                    type: "button",
                                                    className: () =>
                                                        `dropdown-item ${
                                                            opt.value == data.collection.type ? "active" : ""
                                                        }`,
                                                    onclick: (e) => {
                                                        e.target.closest(".dropdown").hidePopover();
                                                        data.collection.type = opt.value;
                                                    },
                                                },
                                                t.i({
                                                    ariaHidden: true,
                                                    className: app.collectionTypes[opt.value]?.icon
                                                        || app.utils.fallbackCollectionIcon,
                                                }),
                                                t.span({ className: "txt" }, opt.label || opt.value),
                                            ),
                                        );
                                    }

                                    return options;
                                },
                            ),
                        ),
                    ),
                ),
                t.div(
                    { className: "col-12" },
                    t.nav(
                        { className: "tabs-header equal-width" },
                        () => {
                            const tabHeaderItems = [];

                            const tabs = app.collectionTypes[data.collection.type]?.tabs || {};
                            for (let tabName in tabs) {
                                tabHeaderItems.push(
                                    t.button(
                                        {
                                            type: "button",
                                            "html-data-tab": tabName,
                                            disabled: () => data.isSaving,
                                            className: () => `tab-item ${data.activeTab == tabName ? "active" : ""}`,
                                            onclick: () => changeTab(tabName),
                                        },
                                        t.span(
                                            { className: "txt" },
                                            ({
                                                Fields: "字段",
                                                "API rules": "API 规则",
                                                Query: "查询",
                                                Options: "选项",
                                            })[
                                                tabName
                                            ] || tabName,
                                        ),
                                        () => {
                                            if (!data.errorTabs[tabName]) {
                                                return;
                                            }

                                            return t.i({
                                                className: "ri-error-warning-fill txt-danger txt-base",
                                                ariaDescription: app.attrs.tooltip("存在错误"),
                                            });
                                        },
                                    ),
                                );
                            }

                            return tabHeaderItems;
                        },
                    ),
                ),
            ),
        ),
        t.div(
            { className: "modal-content" },
            () => {
                const tabContentItems = [];

                const tabs = app.collectionTypes[data.collection.type]?.tabs || {};
                for (let tabName in tabs) {
                    tabContentItems.push(
                        t.div(
                            {
                                "html-data-tab": tabName,
                                hidden: () => data.activeTab != tabName,
                                className: "tab-content-wrapper block",
                            },
                            () => app.collectionTypes[data.collection.type]?.tabs?.[tabName]?.(data),
                        ),
                    );
                }

                return tabContentItems;
            },
        ),
        t.footer(
            { className: "modal-footer" },
            t.button(
                {
                    type: "button",
                    className: "btn transparent m-r-auto",
                    disabled: () => data.isSaving,
                    onclick: () => app.modals.close(modal),
                },
                t.span({ className: "txt" }, "关闭"),
            ),
            () => {
                const rawErrors = JSON.stringify(app.store.errors, null, 2);
                if (rawErrors == "" || rawErrors == "null" || rawErrors == "{}" || rawErrors == "[]") {
                    return;
                }

                return t.i({
                    className: "ri-error-warning-line txt-danger",
                    ariaDescription: app.attrs.tooltip(() => "原始错误：\n" + rawErrors, "top", "code"),
                });
            },
            t.div(
                { className: "btns" },
                t.button(
                    {
                        type: "button",
                        className: () => `btn expanded-lg ${data.isSaving ? "loading" : ""}`,
                        disabled: () => !data.canSave,
                        onclick: () => confirmSave(true),
                    },
                    t.span({ className: "txt" }, () => (data.isNew ? "创建" : "保存更改")),
                ),
                t.button(
                    {
                        type: "button",
                        title: "保存选项",
                        className: () => `btn p-5`,
                        disabled: () => !data.canSave,
                        "html-popovertarget": uniqueId + "save_options",
                    },
                    t.i({ className: "ri-arrow-up-s-line", ariaHidden: true }),
                ),
                t.div(
                    { id: uniqueId + "save_options", className: "dropdown nowrap", popover: "auto" },
                    t.button(
                        {
                            type: "button",
                            className: "dropdown-item",
                            onclick: (e) => {
                                e.target.closest(".dropdown").hidePopover();
                                confirmSave(false);
                            },
                        },
                        t.span({ className: "txt" }, "保存并继续"),
                        t.small({ className: "txt-hint" }, "(Ctrl+S)"),
                    ),
                    t.hr(),
                    t.button(
                        {
                            type: "button",
                            className: "dropdown-item",
                            onclick: (e) => {
                                e.target.closest(".dropdown").hidePopover();
                                resetForm();
                            },
                        },
                        t.span({ className: "txt" }, "重置表单"),
                    ),
                ),
            ),
        ),
    );

    return modal;
}

function syncFieldsAndIndexesWithScaffold(collection) {
    const newScaffold = JSON.parse(JSON.stringify(app.store.collectionScaffolds[collection.type]));

    // merge fields
    // -----------------------------------------------------------
    const oldFields = JSON.parse(JSON.stringify(collection.fields)) || [];
    const nonSystemFields = oldFields.filter((f) => !f.system);

    collection.fields = newScaffold.fields || [];

    for (const oldField of oldFields) {
        if (!oldField.system) {
            continue;
        }

        const field = collection.fields.find((f) => f.name == oldField.name);
        if (!field) {
            continue;
        }

        // merge the default field with the existing one
        Object.assign(field, oldField);
    }

    for (const field of nonSystemFields) {
        collection.fields.push(field);
    }

    // merge indexes
    // -----------------------------------------------------------
    collection.indexes = collection.indexes || [];

    if (collection.indexes.length) {
        const scaffoldIndexes = newScaffold?.indexes || [];

        indexesLoop: for (let i = collection.indexes.length - 1; i >= 0; i--) {
            const parsed = app.utils.parseIndex(collection.indexes[i]);
            const parsedName = parsed.indexName.toLowerCase();

            // remove old scaffold indexes
            for (const idx of scaffoldIndexes) {
                const oldScaffoldName = app.utils.parseIndex(idx).indexName.toLowerCase();
                if (parsedName == oldScaffoldName) {
                    collection.indexes.splice(i, 1);
                    continue indexesLoop;
                }
            }

            // remove indexes to nonexisting fields
            for (const column of parsed.columns) {
                const hasFieldWithName = !!collection.fields.find(
                    (f) => f.name.toLowerCase() == column.name.toLowerCase(),
                );
                if (!hasFieldWithName) {
                    collection.indexes.splice(i, 1);
                    continue indexesLoop;
                }
            }
        }
    }

    // merge new scaffold indexes
    app.utils.mergeUnique(collection.indexes, newScaffold.indexes);

    // ensure that all indexes reference the latest colection name
    collection.indexes = collection.indexes?.map((idx) => {
        return app.utils.replaceIndexFields(idx, { tableName: collection.name || "" });
    });
}

function truncateDropdownItem(data, modalSettings) {
    const uniqueId = "truncate_" + app.utils.randomString();

    const local = store({
        isSubmitting: false,
        nameConfirm: "",
    });

    async function truncateCollection() {
        if (
            local.isSubmitting
            || !data.originalCollection?.name
            || data.originalCollection.name != local.nameConfirm
        ) {
            return false;
        }

        local.isSubmitting = true;

        try {
            await app.pb.collections.truncate(data.originalCollection.name);

            modalSettings.ontruncate?.(JSON.parse(JSON.stringify(data.originalCollection)));

            app.toasts.success(`已清空集合「${data.originalCollection.name}」。`);

            local.isSubmitting = false;

            return true;
        } catch (err) {
            local.isSubmitting = false;
            app.checkApiError(err);
        }

        return false;
    }

    return t.button(
        {
            type: "button",
            className: "dropdown-item txt-danger",
            disabled: () => local.isSubmitting,
            onclick: (e) => {
                e.target.closest(".dropdown").hidePopover();
                app.modals.confirm(
                    t.div(
                        null,
                        t.h6(
                            { className: "block txt-center" },
                            "确定要删除此集合中的所有记录吗？",
                        ),
                        t.div(
                            { className: "confirm-collection-label txt-bold m-t-sm m-b-sm" },
                            "请输入集合名称",
                            t.div(
                                { className: "label" },
                                () => data.originalCollection.name,
                                app.components.copyButton(() => data.originalCollection?.name),
                            ),
                            "以确认操作：",
                        ),
                        t.div(
                            { className: "field" },
                            t.label({ htmlFor: uniqueId + ".confirm_name" }, "集合名称"),
                            t.input({
                                id: uniqueId + ".confirm_name",
                                type: "text",
                                required: true,
                                pattern: () => RegExp.escape(data.originalCollection.name),
                                value: () => local.nameConfirm,
                                oninput: (e) => local.nameConfirm = e.target.value,
                            }),
                        ),
                    ),
                    async () => {
                        document.getElementById(uniqueId + ".confirm_name")?.reportValidity();

                        const truncated = await truncateCollection();
                        if (!truncated) {
                            return false;
                        }

                        app.modals.close(e.target.closest(".modal"));
                    },
                    () => {
                        local.nameConfirm = "";
                    },
                );
            },
        },
        t.i({ className: "ri-eraser-line", ariaHidden: true }),
        t.span({ className: "txt" }, "清空集合"),
    );
}

function deleteDropdownItem(data, modalSettings) {
    const uniqueId = "delete_" + app.utils.randomString();

    const local = store({
        isSubmitting: false,
        nameConfirm: "",
    });

    async function deleteCollection() {
        if (
            local.isSubmitting
            || !data.originalCollection?.name
            || data.originalCollection.name != local.nameConfirm
        ) {
            return false;
        }

        local.isSubmitting = true;

        try {
            await app.pb.collections.delete(data.originalCollection.name);

            modalSettings?.ondelete?.(JSON.parse(JSON.stringify(data.originalCollection)));

            app.utils.removeByKey(app.store.collections, "id", data.originalCollection.id);

            app.toasts.success(`已删除集合「${data.originalCollection.name}」。`);

            local.isSubmitting = false;

            return true;
        } catch (err) {
            local.isSubmitting = false;
            app.checkApiError(err);
        }

        return false;
    }

    return t.button(
        {
            type: "button",
            className: "dropdown-item txt-danger",
            disabled: () => local.isSubmitting,
            onclick: (e) => {
                e.target.closest(".dropdown").hidePopover();

                const collectionModal = e.target.closest(".modal");

                app.modals.confirm(
                    t.div(
                        { className: "block" },
                        t.h6(
                            { className: "block txt-center" },
                            () => {
                                if (data.originalCollection.type == "view") {
                                    return "确定要删除所选集合吗？";
                                }

                                return "确定要删除所选集合及其全部记录吗？";
                            },
                        ),
                        t.div(
                            { className: "confirm-collection-label txt-bold m-t-sm m-b-sm" },
                            "请输入集合名称",
                            t.div(
                                { className: "label" },
                                () => data.originalCollection.name,
                                app.components.copyButton(() => data.originalCollection?.name),
                            ),
                            "以确认操作：",
                        ),
                        t.div(
                            { className: "field" },
                            t.label({ htmlFor: uniqueId + ".confirm_name" }, "集合名称"),
                            t.input({
                                id: uniqueId + ".confirm_name",
                                type: "text",
                                required: true,
                                pattern: () => RegExp.escape(data.originalCollection.name),
                                value: () => local.nameConfirm,
                                oninput: (e) => local.nameConfirm = e.target.value,
                            }),
                        ),
                    ),
                    async () => {
                        document.getElementById(uniqueId + ".confirm_name")?.reportValidity();

                        const deleted = await deleteCollection();
                        if (!deleted) {
                            return false;
                        }

                        app.modals.close(collectionModal, true);
                    },
                    () => {
                        local.nameConfirm = "";
                    },
                );
            },
        },
        t.i({ className: "ri-delete-bin-7-line", ariaHidden: true }),
        t.span({ className: "txt" }, "删除"),
    );
}
