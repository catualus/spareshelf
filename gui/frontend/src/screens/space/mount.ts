import { Events } from "@wailsio/runtime";
import { mount, unmount } from "svelte";
import { App } from "../../../bindings/github.com/catualus/spareshelf/gui";
import { SourcesModel, type SourcesHost } from "../sources/model.svelte";
import Space from "./Space.svelte";

// The page on display, for the shell to refresh in place, as Folders is.
let live: SourcesModel | null = null;

export async function refreshSpace(): Promise<void> { await live?.reload(); }

// runSpace is "Free up space" in the shell's view table (src/shell/views.ts).
// It is Folders' own listing seen by size, so freeing a folder here is the
// same act, with the same confirmation, as from its row there. It says which drive has to be
// plugged in first, so it hears when one was.
export async function runSpace(view: HTMLElement, _actions: HTMLElement, host: SourcesHost): Promise<() => void> {
    const m = new SourcesModel(host, await App.Sources());
    const body = mount(Space, { target: view, props: { m } });
    const off = Events.On("drives", () => { void m.reload(); });
    live = m;
    return () => {
        if (live === m) live = null;
        off();
        unmount(body);
    };
}
