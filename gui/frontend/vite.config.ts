import { fileURLToPath } from "node:url";
import { svelte } from "@sveltejs/vite-plugin-svelte";
import wails from "@wailsio/runtime/plugins/vite";
import { defineConfig } from "vite";

const here = (p: string) => fileURLToPath(new URL(p, import.meta.url));

// https://vitejs.dev/config/
export default defineConfig(({ mode }) => {
    // `npm run mock`: the whole app in an ordinary browser, on invented data,
    // with a switch for the worst case. The Go bindings and the Wails runtime
    // are swapped for stand-ins; nothing reaches the Go side or the network.
    const mock = mode === "mock";
    return {
        server: {
            host: "127.0.0.1",
            port: mock ? 5180 : Number(process.env.WAILS_VITE_PORT) || 9245,
            strictPort: true,
        },
        // Which packages are in the page, and their licences: for build/licences.
        build: { license: { fileName: "licences.json" } },
        plugins: [svelte(), ...(mock ? [] : [wails("./bindings")])],
        resolve: {
            alias: mock
                ? [
                    { find: /^(\.\.\/)+bindings\/github\.com\/catualus\/spareshelf\/gui$/, replacement: here("./src/mock/app.ts") },
                    { find: /^@wailsio\/runtime$/, replacement: here("./src/mock/runtime.ts") },
                ]
                : [],
        },
    };
});
