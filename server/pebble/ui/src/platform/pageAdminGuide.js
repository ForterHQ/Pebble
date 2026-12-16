import MarkdownIt from "markdown-it";
import guide from "../../../../../docs/管理后台使用手册.md?raw";
import "./cloudMethodGuide.css";

const markdown = new MarkdownIt({ html: false });
const topicIds = ["mfa", "rules", "files", "fields", "admin-access", "collections", "jobs"];
const sections = guide.trim().split(/\n(?=## )/);
const title = sections.shift().replace(/^# /, "").trim();

export function pageAdminGuide({ params }) {
    app.store.title = title;
    const index = topicIds.indexOf(params?.topic);
    const content = index < 0 ? sections.join("\n") : sections[index];
    return t.div(
        { className: "page" },
        t.div(
            { className: "page-content" },
            t.main(
                { className: "cm-guide cm-guide-layout" },
                t.article(
                    { className: "cm-guide-article" },
                    t.h1(null, title),
                    t.div({ innerHTML: markdown.render(content) }),
                ),
                t.nav(
                    { className: "cm-guide-nav", ariaLabel: "手册目录" },
                    t.strong(null, "手册目录"),
                    ...topicIds.map((id, i) =>
                        t.a({
                            href: "#/help/" + id,
                            ariaCurrent: i === index ? "page" : undefined,
                        }, sections[i].split("\n", 1)[0].slice(3))
                    ),
                ),
            ),
        ),
    );
}
