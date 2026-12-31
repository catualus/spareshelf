import { Events } from "@wailsio/runtime";
import { mount, unmount } from "svelte";
import { App } from "../../../bindings/github.com/catualus/spareshelf/gui";
import { StorageModel, type StorageHost } from "./model.svelte";
import SheetPage from "./SheetPage.svelte";
import Storage from "./Storage.svelte";

// The form on the Add storage page, kept until the storage it was for has been
// seen to be there: see StorageModel.
let form: StorageModel | null = null;

// refreshStorage is how the page reloads after a job or on F5. Only the drives
// can have changed, and what was typed is not to be thrown away for them.
export async function refreshStorage() { await form?.readPlaces(); }

// runStorage is Add storage in the shell's view table (src/shell/views.ts).
export async function runStorage(view: HTMLElement, host: StorageHost): Promise<() => void> {
    if (!form || form.seen) form = new StorageModel(host);
    const m = form;
    await m.readPlaces();
    m.shown = true;
    if (m.ready) m.seen = true;
    const body = mount(Storage, { target: view, props: { m } });
    const off = Events.On("drives", () => { m.readPlaces(); });
    return () => {
        m.shown = false;
        m.stop();
        off();
        unmount(body);
    };
}

export type SheetHost = {
    toast(msg: string, kind?: "ok" | "bad" | "info"): void;
    go(view: string): void;
    // The storage to show the sheet of, and the way back from it.
    sheetOf(): string;
    back(): void;
};

// runSheet is the page with one storage's recovery sheet. After a restart
// nothing says which one it was, and the password on it is not something to
// open a window with: Settings has them all.
export async function runSheet(view: HTMLElement, host: SheetHost): Promise<void | (() => void)> {
    const name = host.sheetOf();
    if (!name) {
        host.go("settings");
        return;
    }
    const sheet = await App.StorageSheet(name);
    const body = mount(SheetPage, { target: view, props: { name, sheet, host } });
    return () => unmount(body);
}
