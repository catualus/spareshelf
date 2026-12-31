import { Events } from "@wailsio/runtime";
import { mount, unmount } from "svelte";
import { App } from "../../../bindings/github.com/catualus/spareshelf/gui";
import { type SourcesHost, SourcesModel } from "./model.svelte";
import Sources from "./Sources.svelte";
import SourcesActions from "./SourcesActions.svelte";

// The screen on display, for the shell to refresh in place. Built anew after each job, it
// lost what had been typed into the filter, and an answer to a question that a job had ended
// under went to the screen before: the row went on showing how things had been.
let live: SourcesModel | null = null;

export async function refreshSources(): Promise<void> { await live?.reload(); }

// runSources is the Sources entry in the shell's view table (src/shell/views.ts): it reads the
// sources, mounts the table and the header's buttons on one shared model, and
// returns the function that unmounts both. A drive that is plugged in or removed changes what
// a row says about the storage on it.
export async function runSources(view: HTMLElement, actions: HTMLElement, host: SourcesHost): Promise<() => void> {
    const m = new SourcesModel(host, await App.Sources());
    const header = mount(SourcesActions, { target: actions, props: { m } });
    const body = mount(Sources, { target: view, props: { m } });
    const off = Events.On("drives", () => { void m.reload(); });
    live = m;
    return () => {
        if (live === m) live = null;
        off();
        unmount(body);
        unmount(header);
    };
}
