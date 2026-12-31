import { mount, unmount } from "svelte";
import { App } from "../../../bindings/github.com/catualus/spareshelf/gui";
import Give from "./Give.svelte";
import { GiveModel, type GiveHost } from "./model.svelte";

// The form of the page, kept until what came of it has been dealt with. The login
// is made in another window, or on another computer, and the code of an invitation
// is shown only once: neither may be lost to a look at another page.
let form: GiveModel | null = null;

// showInvitation has the page show an invitation to a space that somebody has already,
// in place of a form for another one.
export function showInvitation(host: GiveHost, storage: string, given: NonNullable<GiveModel["given"]>) {
    form = new GiveModel(host, storage, {});
    form.given = given;
    host.go("give");
}

// runGive is Give someone space in the shell's view table (src/shell/views.ts).
// After a restart nothing says which storage it was about, and Settings has them.
export async function runGive(view: HTMLElement, host: GiveHost): Promise<void | (() => void)> {
    const name = host.spaceOf();
    if (!name) {
        host.go("settings");
        return;
    }
    if (form?.storage !== name || form.done || form.start.error) form = new GiveModel(host, name, await App.SpaceFor(name));
    const m = form;
    m.shown = true;
    const body = mount(Give, { target: view, props: { m } });
    return () => {
        m.shown = false;
        m.stop();
        unmount(body);
    };
}
