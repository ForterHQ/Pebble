const quoteShell = (value) => "'" + value.replaceAll("'", "'\\''") + "'";
const quoteDart = (value) => JSON.stringify(value).replaceAll("$", "\\$");

function requestHeaders(request, environment) {
    return {
        "X-Sync-Environment": environment,
        ...(request.auth ? { Authorization: "TOKEN" } : {}),
        ...(request.body !== undefined ? { "Content-Type": "application/json" } : {}),
    };
}

function javascript(baseURL, environment, requests) {
    return requests.map((request, index) => {
        const suffix = requests.length === 1 ? "" : index + 1;
        const response = "response" + suffix;
        return [
            request.label && "// " + request.label,
            `const ${response} = await fetch(${JSON.stringify(baseURL + request.path)}, {`,
            `  method: ${JSON.stringify(request.method || "GET")},`,
            `  headers: ${JSON.stringify(requestHeaders(request, environment))},`,
            request.body !== undefined
            && `  body: JSON.stringify(${JSON.stringify(request.body, null, 2).replaceAll("\n", "\n  ")}),`,
            "});",
            `if (!${response}.ok) throw new Error(await ${response}.text());`,
            `const text${suffix} = await ${response}.text();`,
            `if (text${suffix}) console.log(JSON.parse(text${suffix}));`,
        ].filter(Boolean).join("\n");
    }).join("\n\n");
}

function dart(baseURL, environment, requests) {
    const lines = [
        "import 'dart:convert';",
        "import 'package:http/http.dart' as http; // dart pub add http",
        "",
        "Future<void> main() async {",
        "  final client = http.Client();",
        "  try {",
    ];
    for (const [index, request] of requests.entries()) {
        const suffix = requests.length === 1 ? "" : index + 1;
        const name = "request" + suffix;
        const response = "response" + suffix;
        if (index) lines.push("");
        if (request.label) lines.push("    // " + request.label);
        lines.push(
            `    final ${name} = http.Request(${quoteDart(request.method || "GET")},`,
            `        Uri.parse(${quoteDart(baseURL + request.path)}));`,
            `    ${name}.headers.addAll({`,
            ...Object.entries(requestHeaders(request, environment)).map(([key, value]) =>
                `      ${quoteDart(key)}: ${quoteDart(value)},`
            ),
            "    });",
        );
        if (request.body !== undefined) {
            lines.push(`    ${name}.body = ${quoteDart(JSON.stringify(request.body))};`);
        }
        lines.push(
            `    final ${response} = await http.Response.fromStream(await client.send(${name}));`,
            `    if (${response}.statusCode >= 300) throw StateError(${response}.body);`,
            `    if (${response}.bodyBytes.isNotEmpty) print(jsonDecode(utf8.decode(${response}.bodyBytes)));`,
        );
    }
    return [...lines, "  } finally {", "    client.close();", "  }", "}"].join("\n");
}

function curl(baseURL, environment, requests) {
    return requests.map((request) => {
        const parts = [
            "curl --fail-with-body" + (request.method ? " -X " + request.method : ""),
            ...Object.entries(requestHeaders(request, environment)).map(([key, value]) =>
                "-H " + quoteShell(key + ": " + value)
            ),
            ...(request.body === undefined ? [] : ["--data " + quoteShell(JSON.stringify(request.body))]),
            quoteShell(baseURL + request.path),
        ];
        const command = parts.join(" " + "\\" + "\n  ");
        return request.label ? "# " + request.label + "\n" + command : command;
    }).join("\n\n");
}

export function httpExamples(requests, props = {}) {
    const baseURL = app.utils.getApiExampleURL().replace(/\/$/, "");
    const environment = app.store.environment === "production" ? "production" : "development";
    return app.components.codeBlockTabs({
        className: "sdk-examples m-t-sm",
        historyKey: "pebbleHttpExample",
        ...props,
        tabs: [
            { title: "JavaScript", language: "js", value: javascript(baseURL, environment, requests) },
            { title: "Dart HTTP", language: "dart", value: dart(baseURL, environment, requests) },
            { title: "curl", language: "bash", value: curl(baseURL, environment, requests) },
        ],
    });
}
