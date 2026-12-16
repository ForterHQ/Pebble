import { defineConfig } from "vite";

const clientStrings = [
    ["pocketbase_auth", "pebble_auth"],
    [
        "The request was aborted (most likely autocancelled; you can find more info in https://github.com/pocketbase/js-sdk#auto-cancellation).",
        "The request was cancelled.",
    ],
    [
        "Failed to connect to the PocketBase server. Try changing the SDK URL from localhost to 127.0.0.1 (https://github.com/pocketbase/js-sdk/issues/21).",
        "Failed to connect to the Pebble server. Try replacing localhost with 127.0.0.1.",
    ],
    [
        "PocketBase: This form of authWithOAuth2() is deprecated and may get removed in the future. Please replace with authWithOAuth2Code() OR use the authWithOAuth2() realtime form as shown in https://pocketbase.io/docs/authentication/#oauth2-integration.",
        "Use authWithOAuth2Code() for an OAuth2 authorization code or pass an options object to authWithOAuth2().",
    ],
];

export default defineConfig({
    optimizeDeps: {
        exclude: ["pebble-client"],
    },
    plugins: [{
        name: "pebble-client-strings",
        enforce: "pre",
        transform(code, id) {
            if (!id.includes("/node_modules/pebble-client/dist/")) return;
            // Preserve the client behavior while using Pebble names in shipped assets.
            for (const [original, message] of clientStrings) {
                code = code.replace(original, message);
            }
            return { code, map: null };
        },
    }],
    envPrefix: "PB",
    base: "./",
    build: {
        chunkSizeWarningLimit: 1000,
        reportCompressedSize: false,
    },
    resolve: {
        alias: {
            "@": import.meta.dirname + "/src",
        },
    },
});
