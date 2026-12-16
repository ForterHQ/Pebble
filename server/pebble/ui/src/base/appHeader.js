export function appHeader() {
    return () => {
        if (!app.store._ready || !app.store.showHeader) {
            return;
        }

        return t.header(
            {
                pbEvent: "appHeader",
                rid: "appHeader",
                className: "app-header accent-surface",
            },
            t.a(
                { href: "#/", className: "logo" },
                t.img({ src: () => app.store.headerLogo, alt: "应用标志" }),
            ),
            () => app.store.superuser?.id ? environmentPicker() : null,
            t.div({ className: "flex-fill app-header-separator" }),
            colorSchemeButton(),
            () =>
                app.store.superuser?.id
                    ? [
                        t.button(
                            {
                                type: "button",
                                className: "header-link logged-user txt-normal",
                                "html-popovertarget": "logged-user-dropdown",
                            },
                            t.span({ className: "superuser-name txt-ellipsis" }, () => app.store.superuser?.email),
                            t.i({ className: "ri-arrow-drop-down-line", ariaHidden: true }),
                        ),
                        t.div(
                            {
                                pbEvent: "loggedUserDropdown",
                                id: "logged-user-dropdown",
                                className: "dropdown sm nowrap logged-user-dropdown",
                                popover: "auto",
                            },
                            t.a(
                                {
                                    className: "dropdown-item dropdown-item-manage",
                                    href: "#/collections?collection=_superusers",
                                    onclick: (e) => {
                                        e.target.closest(".dropdown").hidePopover();
                                    },
                                },
                                t.i({ className: "ri-group-line", ariaHidden: true }),
                                t.span({ className: "txt" }, "管理超级管理员"),
                            ),
                            t.hr(),
                            t.button(
                                {
                                    type: "button",
                                    className: "dropdown-item txt-danger dropdown-item-logout",
                                    onclick: () => app.pb.authStore.clear(),
                                },
                                t.i({ className: "ri-logout-circle-line", ariaHidden: true }),
                                t.span({ className: "txt" }, "退出登录"),
                            ),
                        ),
                    ]
                    : null,
        );
    };
}

function colorSchemeButton() {
    const options = [
        { value: "light", icon: "ri-sun-line", label: "浅色" },
        { value: "dark", icon: "ri-moon-line", label: "深色" },
        { value: "", icon: "ri-subtract-line", label: "跟随系统" },
    ];

    return [
        t.button(
            {
                type: "button",
                className: "header-link color-scheme-picker",
                "html-popovertarget": "color-scheme-dropdown",
                title: "主题",
            },
            t.i({
                className: () => app.store.activeColorScheme == "dark" ? "ri-moon-line" : "ri-sun-line",
                ariaHidden: true,
            }),
        ),
        t.div(
            {
                pbEvent: "colorSchemeDropdown",
                id: "color-scheme-dropdown",
                className: "dropdown sm nowrap color-scheme-dropdown",
                popover: "auto",
            },
            () => {
                return options.map((opt) => {
                    return t.button(
                        {
                            type: "button",
                            className: () =>
                                `dropdown-item dropdown-item-light ${
                                    app.store.userColorScheme == opt.value ? "active" : ""
                                }`,
                            onclick: (e) => {
                                e.target.closest(".dropdown").hidePopover();
                                app.store.userColorScheme = opt.value;
                            },
                        },
                        t.i({ className: opt.icon, ariaHidden: true }),
                        t.span({ className: "txt" }, opt.label),
                    );
                });
            },
        ),
    ];
}

function environmentPicker() {
    const options = [
        { value: "development", label: "开发环境" },
        { value: "production", label: "生产环境" },
    ];
    return [
        t.button(
            {
                type: "button",
                className: () =>
                    `header-link sync-environment-picker ${
                        app.store.environment === "production" ? "production" : "development"
                    }`,
                "html-popovertarget": "sync-environment-dropdown",
                title: "切换环境",
            },
            t.i({ className: "ri-git-branch-line", ariaHidden: true }),
            t.span({ className: "txt" }, () => app.store.environment === "production" ? "生产环境" : "开发环境"),
            t.i({ className: "ri-arrow-down-s-line", ariaHidden: true }),
        ),
        t.div(
            {
                pbEvent: "syncEnvironmentDropdown",
                id: "sync-environment-dropdown",
                className: "dropdown sm nowrap",
                popover: "auto",
            },
            ...options.map((option) =>
                t.button(
                    {
                        type: "button",
                        className: () => `dropdown-item ${app.store.environment === option.value ? "active" : ""}`,
                        onclick: (e) => {
                            e.target.closest(".dropdown").hidePopover();
                            if (app.store.environment === option.value) return;
                            window.localStorage.setItem("syncPlatformEnvironment", option.value);
                            window.location.reload();
                        },
                    },
                    t.i({
                        className: option.value === "production" ? "ri-shield-check-line" : "ri-tools-line",
                        ariaHidden: true,
                    }),
                    t.span({ className: "txt" }, option.label),
                )
            ),
        ),
    ];
}
