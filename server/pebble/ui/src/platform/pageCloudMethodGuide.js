import MarkdownIt from "markdown-it";
import guide from "../../../../../docs/云方法开发手册.md?raw";
import "./cloudMethodGuide.css";

const guideHTML = new MarkdownIt({ html: false }).render(guide);

export function pageCloudMethodGuide() {
    app.store.title = "云方法开发手册";
    const article = t.article({ className: "cm-guide-article", innerHTML: guideHTML });
    const sections = [...article.querySelectorAll("h2")];
    for (const heading of sections) heading.tabIndex = -1;
    for (const table of article.querySelectorAll("table")) {
        const wrapper = t.div({
            className: "cm-guide-table",
            role: "region",
            ariaLabel: table.querySelector("th").textContent,
            tabIndex: 0,
        });
        table.before(wrapper);
        wrapper.append(table);
    }

    return t.div(
        { className: "page" },
        t.div(
            { className: "page-content" },
            t.main(
                { className: "cm-guide" },
                t.a(
                    { className: "btn sm secondary cm-guide-back", href: "#/platform/functions" },
                    t.i({ className: "ri-arrow-left-line", ariaHidden: "true" }),
                    "返回云方法",
                ),
                t.div(
                    { className: "cm-guide-layout" },
                    article,
                    t.nav(
                        { className: "cm-guide-nav", ariaLabel: "手册目录" },
                        t.strong(null, "目录"),
                        ...sections.map((heading) =>
                            t.button({
                                type: "button",
                                onclick: () => {
                                    heading.focus({ preventScroll: true });
                                    heading.scrollIntoView({ block: "start" });
                                },
                            }, heading.textContent)
                        ),
                    ),
                ),
            ),
        ),
    );
}
