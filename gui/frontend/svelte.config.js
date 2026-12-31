import { vitePreprocess } from "@sveltejs/vite-plugin-svelte";

export default {
    // TypeScript in <script lang="ts">.
    preprocess: vitePreprocess(),
    compilerOptions: {
        // Runes everywhere: no component may fall back to legacy reactivity.
        runes: true,
    },
};
