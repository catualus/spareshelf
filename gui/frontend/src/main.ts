import { flushSync, mount } from "svelte";
import { App as Go } from "../bindings/github.com/catualus/spareshelf/gui";
import App from "./shell/App.svelte";
import { Shell } from "./shell/shell.svelte";
import { views } from "./shell/views";

// The window is Svelte throughout: src/shell is the frame around the screens,
// src/screens the screens, src/ui the controls they share.
// Windows' theme and accent, read from the registry by the Go side. WebView2
// follows the theme on its own, but only once it notices, and it never sees
// the accent; asking again on focus catches a change made in Settings while
// the window was in the background.
async function matchWindows() {
    try {
        const ap = await Go.Appearance();
        const root = document.documentElement;
        root.dataset.theme = ap.dark ? "dark" : "light";
        root.classList.toggle("mica", !!ap.mica);
        if (ap.accentLight && ap.accentDark) {
            root.style.setProperty("--accent-l", ap.accentLight);
            root.style.setProperty("--accent-d", ap.accentDark);
        }
    } catch { /* an older Go side: prefers-color-scheme and the default blue */ }
}
matchWindows();
addEventListener("focus", matchWindows);

const shell = new Shell();
shell.init(views(shell));
mount(App, { target: document.body, props: { shell } });
// The screen's mount points exist once the window has drawn.
flushSync();
shell.render(shell.currentView);
