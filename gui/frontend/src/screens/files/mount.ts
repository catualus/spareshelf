import { Events } from "@wailsio/runtime";
import { mount, unmount } from "svelte";
import { App } from "../../../bindings/github.com/catualus/spareshelf/gui";
import Files from "./Files.svelte";
import FilesActions from "./FilesActions.svelte";
import { type FilesHost, FilesModel } from "./model.svelte";

// One model for the whole session, so coming back to Files returns to the
// same folder, sort, selection and backup.
let model: FilesModel | null = null;

// initFiles is called once at startup. The indexing events are subscribed
// here, once, rather than by the screen, because they also keep the model's
// view of what is stored current while another screen is shown.
export function initFiles(host: FilesHost) {
    model = new FilesModel(host);
    const m = model;
    Events.On("files-index", (ev: any) => m.onIndex(ev?.data?.[0] ?? ev?.data ?? ev));
    Events.On("files-roots", () => { m.onRoots(); });
    // Which storage isn't plugged in is said above the list.
    Events.On("drives", () => { m.onRoots(); });
}

// openFilesAt opens the screen on one saved thing, from another screen.
export function openFilesAt(key: string, snapshotID = "", rel = "") {
    model?.openAt(key, snapshotID, rel);
}

// searchFilesFor is the navigation pane's search box: the query is handed to
// the Files model and run when the screen mounts, as a search left open is.
// It reports whether Files was already on display and has run it.
export function searchFilesFor(q: string): boolean {
    const m = model;
    if (!m) return false;
    if (m.host.active()) {
        if (q) { m.searchText = q; void m.runSearch(q); } else m.searchBox?.focus();
        return true;
    }
    m.query = m.searchText = q;
    if (!q) m.focusSearch = true;
    return false;
}

// refreshFiles is what a finished job and F5 call: the same folder, read
// again in place rather than rebuilt.
export async function refreshFiles(): Promise<void> {
    if (model?.host.active()) await model.refresh();
}

// runFiles is the Files entry in the shell's view table (src/shell/views.ts). The first data is read
// before the screen is shown, so it appears whole rather than assembling
// itself in front of you.
export async function runFiles(view: HTMLElement, actions: HTMLElement): Promise<() => void> {
    const m = model!;
    m.roots = await App.FilesRoots();
    if (m.query) await m.runSearch(m.query, true);
    else await m.load({ keepSelection: true });
    const header = mount(FilesActions, { target: actions, props: { m } });
    const body = mount(Files, { target: view, props: { m } });
    m.revealInTree();
    // Until the view is in the document the list has no height.
    requestAnimationFrame(() => {
        if (m.focus) m.ensureVisible(m.index.get(m.focus) ?? 0);
        // An empty search from the navigation pane means "let me type it here".
        if (m.focusSearch) { m.focusSearch = false; m.searchBox?.focus(); } else m.list?.focus();
    });
    return () => {
        m.menu = null;
        m.closePreview();
        m.closeVersions();
        unmount(body);
        unmount(header);
    };
}
