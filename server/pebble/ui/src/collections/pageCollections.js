import { recordSearchFields } from "./collectionFields";
import { collectionsSidebar } from "./collectionsSidebar";

const SORT_QUERY_KEY = "sort";
const FILTER_QUERY_KEY = "filter";
const COLLECTION_QUERY_KEY = "collection";
const RECORD_QUERY_KEY = "record";

export function pageCollections(route) {
    const uniqueId = "page_collections_" + app.utils.randomString();

    app.store.activeCollection = route.query[COLLECTION_QUERY_KEY]?.[0] || "users";
    app.store.activeSystemTable = "";
    app.store.activeSystemTableScope = "environment";

    const pageData = store({
        reset: null,
        suggestReset: false,
        activeRecordIdOrModel: route.query[RECORD_QUERY_KEY]?.[0] || "",
        sort: route.query[SORT_QUERY_KEY]?.[0] || "",
        filter: route.query[FILTER_QUERY_KEY]?.[0] || "",
        totalCount: 0,
        isTotalCountLoading: false,
        systemTable: null,
        systemTableLoading: false,
        systemTablePage: 1,
    });

    async function loadTotalCount() {
        if (!app.store.activeCollection?.id) {
            return;
        }

        pageData.isTotalCountLoading = true;

        try {
            const normalizedFilter = app.utils.normalizeSearchFilter(
                pageData.filter,
                recordSearchFields(app.store.activeCollection),
            );

            const result = await app.pb.collection(app.store.activeCollection.name).getList(1, 1, {
                // use a per page unique id and not a global constant to prevent race issues with the async unmount
                requestKey: uniqueId,
                filter: normalizedFilter,
                fields: "id",
            });

            pageData.totalCount = result.totalItems;
        } catch (err) {
            if (!err.isAbort) {
                pageData.totalCount = 0;
                console.warn("failed to load total count:", err);
            }
        }

        pageData.isTotalCountLoading = false;
    }

    function refreshRecordsList() {
        pageData.reset = Date.now();
    }
    async function openSystemTable(name, scope = "environment", page = 1) {
        app.store.activeCollection = null;
        app.store.activeSystemTable = name;
        app.store.activeSystemTableScope = scope;
        pageData.systemTablePage = page;
        pageData.systemTableLoading = true;
        try {
            const endpoint = scope === "shared"
                ? `/api/sync/v1/system/public-tables/${encodeURIComponent(name)}?page=${page}`
                : `/api/auth/v1/admin/system/tables/${encodeURIComponent(name)}?page=${page}`;
            pageData.systemTable = await app.pb.send(endpoint, { method: "GET" });
        } catch (err) {
            pageData.systemTable = null;
            if (!err.isAbort) app.checkApiError(err);
        } finally {
            pageData.systemTableLoading = false;
        }
    }
    app.store.openSystemTable = (name, scope = "environment") => openSystemTable(name, scope);
    function systemTableContent() {
        if (pageData.systemTableLoading) {
            return t.div({ className: "block txt-center p-base" }, t.span({ className: "loader lg" }));
        }
        if (!pageData.systemTable) return t.p({ className: "block p-base" }, "请选择系统表查看记录。");
        const detail = pageData.systemTable;
        return t.div(
            { className: "p-base" },
            t.p({ className: "txt-hint" }, "系统内部数据只读查看。敏感凭证字段已隐藏。"),
            t.div(
                { style: "overflow:auto" },
                t.table(
                    { className: "table" },
                    t.thead(null, t.tr(null, ...detail.columns.map(column => t.th(null, column)))),
                    t.tbody(
                        null,
                        ...detail.rows.map(row =>
                            t.tr(
                                null,
                                ...detail.columns.map(column => {
                                    const value = row[column];
                                    return t.td(
                                        null,
                                        typeof value === "object" && value !== null
                                            ? JSON.stringify(value)
                                            : String(value ?? ""),
                                    );
                                }),
                            )
                        ),
                    ),
                ),
            ),
            t.div(
                { className: "flex gap-10 m-t-sm" },
                t.button({
                    type: "button",
                    className: "btn secondary",
                    disabled: () => pageData.systemTablePage <= 1,
                    onclick: () =>
                        openSystemTable(detail.name, app.store.activeSystemTableScope, pageData.systemTablePage - 1),
                }, "上一页"),
                t.span(null, `第 ${detail.page} 页`),
                t.button({
                    type: "button",
                    className: "btn secondary",
                    disabled: () => detail.rows.length < detail.page_size,
                    onclick: () =>
                        openSystemTable(detail.name, app.store.activeSystemTableScope, pageData.systemTablePage + 1),
                }, "下一页"),
            ),
        );
    }

    const watchers = [
        watch(
            () => (app.store.activeCollection?.name || "") + (app.store.activeCollection?.updated || ""),
            (newVal, oldVal) => {
                app.store.title = app.store.activeSystemTable || app.store.activeCollection?.name || "数据库";

                const hasChanged = oldVal && oldVal != newVal;

                // reset filter and sort params on collection change
                if (hasChanged) {
                    pageData.filter = "";
                    pageData.sort = "";
                }

                app.utils.replaceHashQueryParams({
                    [COLLECTION_QUERY_KEY]: app.store.activeCollection?.name,
                    [FILTER_QUERY_KEY]: pageData.filter || null,
                    [SORT_QUERY_KEY]: pageData.sort || null,
                }, hasChanged ? true : null);
            },
        ),
        watch(
            () => [pageData.filter, pageData.sort],
            (newVal, oldVal) => {
                if (!oldVal) {
                    return;
                }

                app.utils.replaceHashQueryParams({
                    [FILTER_QUERY_KEY]: pageData.filter || null,
                    [SORT_QUERY_KEY]: pageData.sort || null,
                });
            },
        ),
        watch(
            () => (pageData.activeRecordIdOrModel || "") + (app.store.activeCollection?.id || ""),
            (newVal, oldVal) => {
                if (!pageData.activeRecordIdOrModel) {
                    app.utils.replaceHashQueryParams({
                        [RECORD_QUERY_KEY]: null,
                    });
                    return;
                }

                // no change or the collection model is still loading
                if (newVal == oldVal || !app.store.activeCollection?.id) {
                    return;
                }

                const recordData = typeof pageData.activeRecordIdOrModel == "string"
                    ? {
                        id: pageData.activeRecordIdOrModel,
                        collectionId: app.store.activeCollection?.id,
                        collectionName: app.store.activeCollection?.name,
                    }
                    : pageData.activeRecordIdOrModel;

                app.utils.replaceHashQueryParams({
                    [RECORD_QUERY_KEY]: recordData.id || null,
                });

                // force close any previous modal
                app.modals.close(null, true);

                if (app.store.activeCollection?.type == "view") {
                    app.modals.openRecordPreview(recordData, {
                        onafterclose: () => {
                            pageData.activeRecordIdOrModel = "";
                        },
                    });
                } else {
                    app.modals.openRecordUpsert(app.store.activeCollection, recordData, {
                        onafterclose: () => {
                            pageData.activeRecordIdOrModel = "";
                        },
                    });
                }
            },
        ),
        watch(
            () => [app.store.activeCollection?.id, pageData.filter, pageData.reset],
            () => loadTotalCount(),
        ),
    ];

    const documentEvents = {
        "record:create": (e) => {
            if (e.detail.collectionId != app.store.activeCollection?.id) {
                return;
            }

            pageData.totalCount++;
        },
        "record:delete": (e) => {
            if (
                // check both because for delete we don't know which one was assigned to
                e.detail.collectionId != app.store.activeCollection?.id
                && e.detail.collectionName != app.store.activeCollection?.name
            ) {
                return;
            }

            pageData.totalCount--;
        },
    };

    return t.div(
        {
            pbEvent: "pageCollections",
            className: "page",
            onmount: () => {
                // refresh if necesser the cached collections in the background
                if (!app.store.isLoadingCollections) {
                    app.store.silentlyReloadCollections();
                }

                for (let event in documentEvents) {
                    document.addEventListener(event, documentEvents[event]);
                }
            },
            onunmount: () => {
                app.pb.cancelRequest(uniqueId);

                watchers.forEach((w) => w?.unwatch());

                for (let event in documentEvents) {
                    document.removeEventListener(event, documentEvents[event]);
                }
            },
        },
        () => collectionsSidebar(),
        t.div(
            { className: "page-content full-height" },
            t.header(
                { className: "page-header flex-nowrap" },
                t.nav(
                    { className: "breadcrumbs" },
                    t.div(null, "数据库"),
                    () => {
                        if (app.store.activeCollection?.name) {
                            return t.div({
                                title: app.store.activeCollection.name,
                                textContent: app.store.activeCollection.name,
                            });
                        }
                        if (app.store.activeSystemTable) {
                            return t.div({
                                title: app.store.activeSystemTable,
                                textContent: app.store.activeSystemTable,
                            });
                        }
                    },
                ),
                t.div(
                    {
                        hidden: () => !app.store.activeCollection?.id || !!app.store.activeSystemTable,
                        pbEvent: "pageHeaderSecondaryBtns",
                        className: "page-header-secondary-btns",
                    },
                    t.button(
                        {
                            type: "button",
                            className: "btn circle transparent secondary tooltip-bottom btn-collection-settings",
                            ariaLabel: app.attrs.tooltip("集合设置"),
                            onclick: () => {
                                app.modals.openCollectionUpsert(app.store.activeCollection, {
                                    ontruncate: () => refreshRecordsList(),
                                    onsave: (collection, isNew) => {
                                        if (isNew) {
                                            // e.g. in case of a duplicate or modal state reset
                                            app.store.activeCollection = collection.id;
                                        } else {
                                            refreshRecordsList();
                                        }
                                    },
                                });
                            },
                        },
                        t.i({ className: "ri-settings-3-line", ariaHidden: true }),
                    ),
                    app.components.refreshButton({
                        onclick: () => refreshRecordsList(),
                        className: () =>
                            `btn transparent circle rotate-btn ${pageData.suggestReset ? "warning" : "secondary"}`,
                        tooltip: () => `刷新${pageData.suggestReset ? "\n（列表已更改）" : ""}`,
                    }),
                ),
                t.div(
                    {
                        hidden: () => !app.store.activeCollection?.id || !!app.store.activeSystemTable,
                        pbEvent: "pageHeaderPrimaryBtns",
                        className: "page-header-primary-btns",
                    },
                    t.button(
                        {
                            type: "button",
                            className: "btn outline api-preview-btn",
                            onclick: () => app.modals.openApiPreview(app.store.activeCollection),
                        },
                        t.i({ className: "ri-code-s-slash-line", ariaHidden: true }),
                        t.span({ className: "txt", textContent: "API 预览" }),
                    ),
                    () => {
                        if (app.store.activeCollection?.type == "view") {
                            return;
                        }

                        return t.button(
                            {
                                type: "button",
                                className: "btn new-record-btn",
                                onclick: () => app.modals.openRecordUpsert(app.store.activeCollection),
                            },
                            t.i({ className: "ri-add-line", ariaHidden: true }),
                            t.span({ className: "txt", textContent: "新建记录" }),
                        );
                    },
                ),
            ),
            // page loader
            t.div(
                {
                    hidden: () =>
                        !app.store.isLoadingCollections || app.store.activeCollection?.id
                        || app.store.activeSystemTable,
                    className: "block txt-center p-base",
                },
                t.span({ className: "loader lg" }),
            ),
            // no selected collection
            t.div(
                {
                    hidden: () =>
                        app.store.isLoadingCollections || app.store.activeCollection?.id || app.store.activeSystemTable,
                    className: "block txt-center p-base",
                },
                t.h6(
                    { className: "txt" },
                    () => {
                        if (app.store.collections?.length) {
                            return "请从侧边栏选择集合。";
                        }
                        return "没有找到集合。";
                    },
                ),
            ),
            () => app.store.activeSystemTable ? systemTableContent() : null,
            // records list
            app.components.recordsSearchbar({
                hidden: () => !app.store.activeCollection?.id || !!app.store.activeSystemTable,
                collection: () => app.store.activeCollection,
                value: () => pageData.filter,
                onsubmit: (newFilter) => (pageData.filter = newFilter),
            }),
            () => {
                // not using "hidden" attr to force clear the records list and to
                // minimize the flickering when navigating between collections
                if (!app.store.activeCollection?.id || app.store.activeSystemTable) {
                    return;
                }

                return app.components.recordsList({
                    className: "m-t-sm",
                    reset: () => pageData.reset,
                    collection: () => app.store.activeCollection,
                    filter: () => pageData.filter,
                    sort: () => pageData.sort,
                    onselect: (record) => {
                        pageData.activeRecordIdOrModel = record;
                    },
                    onchange: (newFilter, newSort) => {
                        pageData.filter = newFilter;
                        pageData.sort = newSort;
                    },
                    suggestReset: () => pageData.suggestReset,
                    onSuggestResetChange: (suggestReset) => {
                        pageData.suggestReset = !!suggestReset;
                    },
                });
            },
            t.footer(
                { className: "page-footer" },
                t.span(
                    {
                        hidden: () => !!app.store.activeSystemTable,
                        className: () => `total-count ${pageData.isTotalCountLoading ? "faded" : ""}`,
                    },
                    "总数：",
                    () => pageData.totalCount,
                ),
                app.components.credits(),
            ),
        ),
    );
}
