import { schemaDeploymentDrawer } from "./schemaDeploymentDrawer";

const PINNED_STORAGE_KEY = "pbPinnedCollections";

const compactThreshold = 12;

export function collectionsSidebar() {
    const data = store({
        search: "",
        pinned: app.utils.getLocalHistory(PINNED_STORAGE_KEY, []),
        systemTables: [],
        sharedSystemTables: [],
        get filteredSharedSystemTables() {
            const search = data.search.replaceAll(" ", "").toLowerCase();
            return data.sharedSystemTables.filter(row => !search || row.name.toLowerCase().includes(search));
        },
        get filteredCollections() {
            if (!data.search.length) {
                return app.store.collections;
            }

            const normalizedSearch = data.search.replaceAll(" ", "").toLowerCase();

            return app.store.collections.filter((c) => {
                return (c.name + c.id + c.type).toLowerCase().includes(normalizedSearch);
            });
        },
        get usersCollection() {
            return data.filteredCollections.find((c) => c.name === "users") || null;
        },
        get systemPublicCollections() {
            return data.filteredCollections.filter(
                (c) => c.name !== "users" && c.system && !data.pinned.includes(c.id),
            );
        },
        get regularCollections() {
            return data.filteredCollections.filter(
                (c) => c.name !== "users" && !c.system && !data.pinned.includes(c.id),
            );
        },
        get filteredSystemTables() {
            const search = data.search.replaceAll(" ", "").toLowerCase();
            return data.systemTables.filter(row => !search || row.name.toLowerCase().includes(search));
        },
        get pinnedCollections() {
            if (!data.pinned.length) {
                return [];
            }

            return data.filteredCollections.filter((c) => c.name !== "users" && data.pinned.includes(c.id));
        },
    });

    function clearSearch() {
        data.search = "";
    }

    const watchers = [];

    return app.components.pageSidebar(
        {
            className: () => `collections-sidebar ${data.responsiveShow ? "active" : ""}`,
            onmount: (el) => {
                app.pb.send("/api/auth/v1/admin/system/tables", { method: "GET" }).then(rows =>
                    data.systemTables = rows
                ).catch(err => {
                    if (!err.isAbort) console.warn("failed to load internal tables", err);
                });
                app.pb.send("/api/sync/v1/system/public-tables", { method: "GET" }).then(rows =>
                    data.sharedSystemTables = rows
                ).catch(err => {
                    if (!err.isAbort) console.warn("读取系统公共表失败", err);
                });
                // init and persist pinned changes
                watchers.push(watch(() => {
                    app.utils.saveLocalHistory(PINNED_STORAGE_KEY, JSON.stringify(data.pinned));
                }));

                // scroll to the active item
                watchers.push(watch(
                    () => app.store.activeCollection?.id,
                    async () => {
                        await new Promise((r) => setTimeout(r, 0));

                        const activeNavItem = el?.querySelector(".nav-item.active");
                        const details = activeNavItem?.closest("details");
                        if (details) {
                            details.open = true;
                            activeNavItem?.scrollIntoView({ block: "nearest" });
                        }
                    },
                ));
            },
            onunmount: () => {
                watchers.forEach((w) => w?.unwatch());
            },
        },
        t.div(
            { className: "sidebar-search" },
            t.div(
                { className: "fields" },
                t.div(
                    { className: "field" },
                    t.input({
                        className: "p-r-5",
                        type: "text",
                        placeholder: "搜索集合...",
                        value: () => data.search,
                        oninput: (e) => data.search = e.target.value,
                    }),
                ),
                t.div(
                    { className: "field addon p-l-0 p-r-5 gap-0" },
                    t.button(
                        {
                            hidden: () => !data.search.length,
                            type: "button",
                            className: "btn sm circle transparent secondary",
                            ariaDescription: app.attrs.tooltip("清除", "left"),
                            onclick: clearSearch,
                        },
                        t.i({ className: "ri-close-line", ariaHidden: true }),
                    ),
                    t.button(
                        {
                            type: "button",
                            disabled: () => app.store.isLoadingCollections,
                            className: () =>
                                `btn sm circle transparent secondary link-faded ${
                                    app.store.isLoadingCollections ? "loading" : ""
                                }`,
                            ariaDescription: app.attrs.tooltip("集合概览", "left"),
                            onclick: () => app.modals.openCollectionsOverview(),
                        },
                        t.i({ className: "ri-organization-chart", ariaHidden: true }),
                    ),
                ),
            ),
        ),
        () => {
            if (
                !data.search.length
                || !!data.filteredCollections.length
                || !!data.filteredSystemTables.length
                || app.store.isLoadingCollections
            ) {
                return;
            }

            return t.div(
                { className: "block p-t-base txt-center txt-hint" },
                t.p(null, "没有找到集合。"),
                t.button({
                    type: "button",
                    className: "btn sm secondary",
                    textContent: "清除搜索",
                    onclick: () => clearSearch(),
                }),
            );
        },
        // show the standalone loader only when there are no other collections loaded
        () => {
            if (app.store.isLoadingCollections && !data.filteredCollections.length) {
                return t.div({ className: "sidebar-content txt-center" }, t.span({ className: "loader sm" }));
            }
        },
        () => {
            return [
                t.nav(
                    {
                        className: () =>
                            `sidebar-content collections-list scrollable ${
                                data.regularCollections.length + data.pinnedCollections >= compactThreshold
                                    ? "compact"
                                    : ""
                            }`,
                    },
                    t.details(
                        {
                            hidden: () => !data.pinnedCollections.length,
                            className: () => `nav-group nav-group-pinned-collections`,
                            open: true,
                        },
                        t.summary(
                            { tabIndex: -1, onfocusout: () => false, onclick: () => false, onkeyup: () => false },
                            "已固定",
                        ),
                        () => data.pinnedCollections.map((c) => collectionItem(c, data)),
                    ),
                    t.details(
                        {
                            hidden: () => !data.regularCollections.length,
                            className: "nav-group nav-group-regular-collections",
                            open: true,
                        },
                        t.summary(
                            { tabIndex: -1, onfocusout: () => false, onclick: () => false, onkeyup: () => false },
                            () => data.pinnedCollections.length ? "其他" : "数据库",
                        ),
                        () => data.regularCollections.map((c) => collectionItem(c, data)),
                    ),
                    t.details(
                        {
                            hidden: () => !data.usersCollection,
                            className: "nav-group nav-group-system-users",
                            open: () => data.search.length > 0,
                        },
                        t.summary(null, "系统用户"),
                        () => data.usersCollection ? [collectionItem(data.usersCollection, data)] : [],
                    ),
                    t.details(
                        {
                            hidden: () => !data.systemPublicCollections.length && !data.filteredSystemTables.length,
                            className: "nav-group nav-group-system-collections",
                            open: () => data.search.length > 0,
                        },
                        t.summary(null, "系统功能"),
                        () => data.systemPublicCollections.map((c) => collectionItem(c, data)),
                        () => data.filteredSystemTables.map(row => systemTableItem(row, "environment")),
                    ),
                    t.details(
                        {
                            hidden: () => !data.filteredSharedSystemTables.length,
                            className: "nav-group nav-group-system-public",
                            open: () => data.search.length > 0,
                        },
                        t.summary(null, "系统公共"),
                        () => data.filteredSharedSystemTables.map(row => systemTableItem(row, "shared")),
                    ),
                ),
                t.div(
                    {
                        hidden: () => data.search.length && !data.filteredCollections.length,
                        className: "sidebar-content new-collection",
                    },
                    t.button(
                        {
                            type: "button",
                            className: "btn outline block",
                            onclick: () => {
                                app.modals.openCollectionUpsert({}, {
                                    onsave: (newCollection) => {
                                        app.store.activeCollection = newCollection.id;
                                    },
                                });
                            },
                        },
                        t.i({ className: "ri-add-line", ariaHidden: true }),
                        t.span({ textContent: "新建集合" }),
                    ),
                    schemaDeploymentDrawer(),
                ),
            ];
        },
    );
}

function systemTableItem(row, scope) {
    return t.button(
        {
            type: "button",
            className: () =>
                `nav-item responsive-close ${
                    app.store.activeSystemTable === row.name && app.store.activeSystemTableScope === scope
                        ? "active"
                        : ""
                }`,
            title: row.name,
            onclick: e => {
                e.preventDefault();
                app.store.openSystemTable?.(row.name, scope);
            },
        },
        t.i({ className: "ri-table-line", ariaHidden: true }),
        t.span({ className: "txt" }, row.name),
    );
}

function collectionItem(collection, data) {
    return t.button(
        {
            "html-data-collection-id": () => collection.id,
            type: "button",
            className: () =>
                `nav-item responsive-close ${collection.id == app.store.activeCollection?.id ? "active" : ""}`,
            title: () => collection.name,
            onauxclick: (e) => {
                e.preventDefault();
                window.open(`#/collections?collection=${collection.name}`, "_blank", "noreferrer,noopener");
            },
            onclick: (e) => {
                e.preventDefault();
                app.store.activeSystemTable = "";
                app.store.activeSystemTableScope = "environment";
                app.store.activeCollection = collection.name;
            },
        },
        t.i({
            className: () => app.collectionTypes[collection.type]?.icon || app.utils.fallbackCollectionIcon,
            ariaHidden: true,
        }),
        t.span({ className: "txt" }, () => collection.name),
        () => {
            if (
                collection.type != "auth"
                || !collection.oauth2?.enabled
                || collection.oauth2?.providers?.length > 0
            ) {
                return;
            }

            return t.i({
                ariaHidden: true,
                className: "ri-alert-line txt-hint txt-sm",
                ariaDescription: app.attrs.tooltip(
                    "已启用 OAuth2 认证，但该集合尚未配置任何提供方",
                ),
            });
        },
        () => {
            const pinnedIndex = data.pinned.indexOf(collection.id);

            return t.span(
                {
                    tabIndex: -1,
                    role: "button",
                    className: "pin",
                    title: () => pinnedIndex >= 0 ? "取消固定" : "固定",
                    onclick: (e) => {
                        e.preventDefault();
                        e.stopPropagation();
                        if (pinnedIndex >= 0) {
                            data.pinned.splice(pinnedIndex, 1);
                        } else {
                            data.pinned.push(collection.id);
                        }
                    },
                },
                t.i({
                    ariaHidden: false,
                    className: () => pinnedIndex >= 0 ? "ri-unpin-line" : "ri-pushpin-line",
                }),
            );
        },
    );
}
