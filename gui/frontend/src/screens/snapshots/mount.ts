import { mount, unmount } from "svelte";
import { App } from "../../../bindings/github.com/catualus/spareshelf/gui";
import { type SnapshotsHost, SnapshotsModel } from "./model.svelte";
import Snapshots from "./Snapshots.svelte";
import SnapshotsActions from "./SnapshotsActions.svelte";

// runSnapshots is the Snapshots entry in the shell's view table (src/shell/views.ts).
//
// "No snapshots yet" is a statement about the repository, so it is not made
// before the repository has answered: until the first listing arrives the
// skeleton stays up, and the "snapshots-updated" event redraws the screen.
// So it is with an empty listing that is being read again: it can be from
// before the storage was added, or before the first backup.
export async function runSnapshots(view: HTMLElement, actions: HTMLElement, host: SnapshotsHost,
    waiting: (view: HTMLElement) => void): Promise<void | (() => void)> {
    const data: any = await App.Snapshots();
    const nothing = !data?.snapshots?.length && !data?.errors?.length;
    if (!data?.loaded || (nothing && data.loading)) {
        waiting(view);
        return;
    }
    const m = new SnapshotsModel(host, data);
    const header = mount(SnapshotsActions, { target: actions, props: { m } });
    const body = mount(Snapshots, { target: view, props: { m } });
    return () => {
        unmount(body);
        unmount(header);
    };
}
