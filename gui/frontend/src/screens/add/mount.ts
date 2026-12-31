import { mount, unmount } from "svelte";
import { App } from "../../../bindings/github.com/catualus/spareshelf/gui";
import { SourcesModel } from "../sources/model.svelte";
import Add from "./Add.svelte";
import { AddModel, type AddHost } from "./model.svelte";

// The page on display. After a job, or on F5, it reads again what there is to choose from, and
// leaves alone what was chosen.
let live: SourcesModel | null = null;

export async function refreshAdd(): Promise<void> { await live?.reload(); }

// runAdd is Add folder in the shell's view table (src/shell/views.ts). The folder is chosen
// before the page opens, and after a restart there is none.
export async function runAdd(view: HTMLElement, host: AddHost): Promise<void | (() => void)> {
    const pick = host.picked();
    if (!pick) {
        host.go("sources");
        return;
    }
    const m = new SourcesModel(host, await App.Sources());
    const body = mount(Add, { target: view, props: { m: new AddModel(m, pick) } });
    live = m;
    return () => {
        if (live === m) live = null;
        unmount(body);
    };
}
