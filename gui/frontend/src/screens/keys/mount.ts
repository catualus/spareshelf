import { Events } from "@wailsio/runtime";
import { mount, unmount } from "svelte";
import { App } from "../../../bindings/github.com/catualus/spareshelf/gui";
import Keys from "./Keys.svelte";
import KeysActions from "./KeysActions.svelte";
import { type KeysHost, KeysModel } from "./model.svelte";

// The screen on display, for the shell to refresh in place, as Folders is.
let live: KeysModel | null = null;

export async function refreshKeys(): Promise<void> { await live?.reload(); }

// runKeys is the Keys entry in the shell's view table (src/shell/views.ts): it reads the vault's
// state, mounts the body and the header button on one shared model, and
// returns the function that unmounts both. While it is shown, a drive plugged
// in or removed (the Go side's "drives" event) reads it again, so the stick
// cards and the plugged-in sticks stay current.
export async function runKeys(view: HTMLElement, actions: HTMLElement, host: KeysHost): Promise<() => void> {
    const m = new KeysModel(host, await App.Keys());
    const body = mount(Keys, { target: view, props: { m } });
    const header = mount(KeysActions, { target: actions, props: { m } });
    const off = Events.On("drives", () => { m.reload(); });
    live = m;
    return () => {
        if (live === m) live = null;
        off();
        unmount(header);
        unmount(body);
    };
}
