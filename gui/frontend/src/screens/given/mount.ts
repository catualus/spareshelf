import { Events } from "@wailsio/runtime";
import { mount, unmount } from "svelte";
import { App } from "../../../bindings/github.com/catualus/spareshelf/gui";
import { GivenModel, type GivenHost } from "./model.svelte";
import Spaces from "./Spaces.svelte";
import SpacesActions from "./SpacesActions.svelte";

// The page on display, for the shell to refresh in place.
let live: GivenModel | null = null;

export async function refreshGiven(): Promise<void> { await live?.refresh(); }

// runGiven is Spaces you gave in the shell's view table (src/shell/views.ts). What was
// found in each space the last time is there at once, and looking into them again goes
// on while the page is up. While it is, it hears what runs and waits: a space that is
// to be taken back can be dropped from the queue, and no job ends with that. And it
// hears when Spareshelf changed or found out something about a space by itself.
export async function runGiven(view: HTMLElement, actions: HTMLElement, host: GivenHost): Promise<() => void> {
    const m = new GivenModel(host, await App.Spaces());
    const header = mount(SpacesActions, { target: actions, props: { m } });
    const body = mount(Spaces, { target: view, props: { m } });
    const off = [
        Events.On("job", (ev: any) => m.jobs(ev?.data?.[0] ?? ev?.data ?? ev)),
        Events.On("spaces", () => { void m.reload(); }),
    ];
    live = m;
    m.look();
    return () => {
        if (live === m) live = null;
        for (const quit of off) quit();
        m.stop();
        unmount(body);
        unmount(header);
    };
}
