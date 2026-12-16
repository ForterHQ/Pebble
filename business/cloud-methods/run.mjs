import { readFile } from "node:fs/promises";
import { parseArgs } from "node:util";

async function main() {
    const { values } = parseArgs({
        options: {
            url: { type: "string", default: process.env.PEBBLE_CLOUD_URL || "http://127.0.0.1:8090" },
            name: { type: "string" },
            user: { type: "string" },
            source: { type: "string", default: "method.js" },
            input: { type: "string", default: "input.json" },
            help: { type: "boolean" },
        },
    });
    if (values.help) {
        console.log("node run.mjs --name module.action --user USER_ID [--url URL] [--source method.js] [--input input.json]");
        return;
    }
    const token = process.env.PEBBLE_CLOUD_ADMIN_TOKEN;
    if (!token || !values.name || !values.user) {
        throw new Error("请设置 PEBBLE_CLOUD_ADMIN_TOKEN，并传入 --name 和 --user。");
    }
    const base = new URL(values.url);
    if (base.protocol !== "https:" && !(base.protocol === "http:" && ["127.0.0.1", "localhost", "[::1]"].includes(base.hostname))) {
        throw new Error("远程管理地址必须使用 HTTPS。");
    }
    const method = new URL("/api/admin/v1/cloud-methods/" + encodeURIComponent(values.name), base);
    const headers = {
        Authorization: token,
        "Content-Type": "application/json",
        "X-Sync-Environment": "development",
    };
    async function request(url, options) {
        const response = await fetch(url, { headers, redirect: "error", signal: AbortSignal.timeout(15000), ...options });
        const result = await response.json();
        if (!response.ok) {
            console.error(JSON.stringify(result, null, 2));
            throw new Error("HTTP " + response.status);
        }
        return result;
    }

    const [detail, source, raw] = await Promise.all([
        request(method),
        readFile(values.source, "utf8"),
        readFile(values.input, "utf8"),
    ]);
    if (!detail.draft) throw new Error("请先在开发环境保存方法的入参规则和数据权限。");
    const input = JSON.parse(raw);
    const output = await request(method.href + "/test", {
        method: "POST",
        body: JSON.stringify({ revision: detail.draft.revision, userId: values.user, source, input }),
    });
    console.log(JSON.stringify(output, null, 2));
    if (output.error) process.exitCode = 1;
}

main().catch((error) => {
    console.error(error.message);
    process.exitCode = 1;
});
