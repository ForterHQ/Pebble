import { strToU8, zipSync } from "fflate";
import jsconfig from "../../../../../business/cloud-methods/jsconfig.json?raw";
import runtimeTypes from "../../../../../business/cloud-methods/pebble-cloud.d.ts?raw";
import runScript from "../../../../../business/cloud-methods/run.mjs?raw";
import guide from "../../../../../docs/云方法开发手册.md?raw";
import { inputRules, methodDeclarations, requestsWrite, requiredSample } from "./cloudMethodAPI.js";

const vsCodeTasks = {
    version: "2.0.0",
    tasks: [{
        label: "Pebble: 试跑云方法（回滚）",
        type: "process",
        command: "node",
        args: ["run.mjs", "--user", "${input:testUser}", "--url", "${input:pebbleURL}"],
        options: { cwd: "${workspaceFolder}" },
        problemMatcher: [],
    }],
    inputs: [
        { id: "testUser", type: "promptString", description: "开发环境测试用户 ID" },
        { id: "pebbleURL", type: "promptString", description: "Pebble 服务地址", default: window.location.origin },
    ],
};

function download(name, payload, type) {
    const url = URL.createObjectURL(new Blob([payload], { type }));
    const anchor = document.createElement("a");
    anchor.href = url;
    anchor.download = name;
    anchor.click();
    setTimeout(() => URL.revokeObjectURL(url), 5000);
}

function template(source) {
    if (/\bfunction\s+handle\s*\(/.test(source) && !/import\(["']\.\/method-types/.test(source)) {
        return source.replace(
            /^([ \t]*)(function\s+handle\s*\()/m,
            "$1/**\n$1 * @param {import(\"./method-types\").MethodInput} input\n"
                + "$1 * @param {import(\"./method-types\").MethodContext} ctx\n$1 */\n$1$2",
        );
    }
    return source;
}

export function downloadDevKit(editor, tables) {
    const name = editor.name.trim() || "module.action";
    const fileName = /^[a-z][a-z0-9_.-]{0,99}$/.test(name) ? name : "module.action";
    const trigger = editor.trigger;
    function describeInput({ name, type, label, required, maxLength, minItems, maxItems, unique, nested, item }) {
        return {
            name: name?.trim() || undefined,
            type,
            label: label || undefined,
            required: !!required,
            maxLength: type === "string" ? Number(maxLength) || undefined : undefined,
            minItems: type === "array" ? Number(minItems) || undefined : undefined,
            maxItems: type === "array" ? Number(maxItems) || undefined : undefined,
            unique: type === "array" && unique ? true : undefined,
            fields: type === "object" ? nested.map(describeInput) : undefined,
            items: type === "array" && item ? describeInput(item) : undefined,
        };
    }
    const context = {
        method: name,
        trigger,
        description: editor.description.trim() || undefined,
        requestIdRequiredForClientCalls: requestsWrite(editor),
        input: inputRules(editor).map(describeInput),
        tables,
    };
    const ai = [
        "# Pebble 云方法编写上下文",
        "",
        "按 pebble-cloud.d.ts 和 method-types.d.ts 的契约实现同步 function handle(input, ctx)，返回 JSON。",
        "使用本文件给出的触发方式、参数和表权限。请根据业务方提供的集合规则补齐校验。",
        "ctx.db.from(table) 的查询和写入链以 execute() 结束。跨表写入共享同一事务。",
        "select() 或 select(\"*\") 读取当前方法授权的所有可读字段。select([\"id\"]) 指定返回字段。",
        "select().expand(\"project.workspace\") 把关联对象放进结果字段。省略 fields 时返回授权字段，可用 as 配置别名。",
        "反向路径用 collection_via_field。单值关系可能为 null，多值关系返回数组。关联目标应用 View Rule。",
        "用 where(f => f.or(f.and(...), f.and(...))) 组合条件。链上的筛选按 AND 合并，最多 8 个比较条件。",
        "select().single() 和 select().maybeSingle() 执行后返回 {row}。count() 可继续筛选，执行后返回 {count}。",
        "按组合条件批量修改或删除时先查询目标 ID，再通过 in(\"id\", ids) 写入。",
        "用 throw ctx.error(\"BUSINESS_ERROR\", \"错误原因\") 中止。禁止原始 SQL、Node 模块和网络请求。",
        "客户端用 MethodCallInput 构造正式请求。写入方法必填 requestId。脚本和回滚试跑使用 MethodInput。",
        "",
        "在 VS Code 编辑 method.js，修改 input.json 后运行 node run.mjs --user USER_ID。",
        "先在开发环境保存草稿配置，并设置环境变量 PEBBLE_CLOUD_ADMIN_TOKEN。运行仅回滚。",
        "",
        "```json",
        JSON.stringify(context, null, 2),
        "```",
        "",
    ].join("\n");
    const configuredRunner = runScript.replace(
        "name: { type: \"string\" }",
        () => `name: { type: "string", default: ${JSON.stringify(name)} }`,
    );
    const files = {
        "method.js": template(editor.source),
        "method-types.d.ts": methodDeclarations(editor, tables),
        "pebble-cloud.d.ts": runtimeTypes,
        "jsconfig.json": jsconfig,
        ".vscode/tasks.json": JSON.stringify(vsCodeTasks, null, 2) + "\n",
        "input.json": JSON.stringify(requiredSample(inputRules(editor)), null, 2) + "\n",
        "run.mjs": configuredRunner,
        "AI-CONTEXT.md": ai,
        "GUIDE.md": guide,
    };
    const archive = zipSync(
        Object.fromEntries(Object.entries(files).map(([path, content]) => [path, strToU8(content)])),
    );
    download(`${fileName}.pebble-cloud.zip`, archive, "application/zip");
}
