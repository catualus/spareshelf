import { Events } from "@wailsio/runtime";
import { mount, unmount } from "svelte";
import { App } from "../../../bindings/github.com/catualus/spareshelf/gui";
import { SourcesModel, type SourcesHost } from "../sources/model.svelte";
import Folder from "./Folder.svelte";

// What one folder's page borrows beyond what Folders does: which folder,
// the breadcrumb, and opening Files at one of its backups to pick files.
export type FolderHost = SourcesHost & {
    folderId(): string;
    // Whether it opens with all there is to change about the folder.
    edits(): boolean;
    setCrumb(name: string): void;
    pickFiles(key: string, snapshotID: string): void;
};

// How the page on display is refreshed in place, by the shell after a job or on F5.
let live: (() => Promise<void>) | null = null;

export async function refreshFolder(): Promise<void> { await live?.(); }

// runFolder is the folder page in the shell's view table (src/shell/views.ts).
// It reads Folders' own listing and shares its model, so every action on the
// page is the same act as on the folder's row there.
export async function runFolder(view: HTMLElement, _actions: HTMLElement, host: FolderHost): Promise<() => void> {
    const id = host.folderId();
    const m = new SourcesModel(host, await App.Sources());
    const s = (m.data?.sources ?? []).find((x: any) => x.id === id);
    if (s) host.setCrumb(s.name);
    const body = mount(Folder, { target: view, props: { m, id, host } });
    const off = [
        // The versions are those in Files, whose list is read again some time after a backup.
        Events.On("files-roots", () => { void body.reread(false); }),
        Events.On("drives", async () => { await m.reload(); await body.reread(false); }),
    ];
    const refresh = async () => { await m.reload(); await body.reread(true); };
    live = refresh;
    return () => {
        if (live === refresh) live = null;
        for (const quit of off) quit();
        unmount(body);
    };
}
