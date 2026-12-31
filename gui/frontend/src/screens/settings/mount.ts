import { mount, unmount } from "svelte";
import { App } from "../../../bindings/github.com/catualus/spareshelf/gui";
import type { SettingsHost } from "./host";
import Settings from "./Settings.svelte";

// The screen on display, so a finished job can update its repository table
// while unsaved edits hold the rest of it back.
let live: { rereadRepos(): Promise<void> } | null = null;

// refreshSettingsRepos is also how the screen catches up with what was changed on it. The
// one that asked for a change may be gone by the time that it is answered: a job that ends
// meanwhile draws the screen anew, and that one went on showing how things had been.
export async function refreshSettingsRepos(): Promise<void> { await live?.rereadRepos(); }

// runSettings is the Settings entry in the shell's view table (src/shell/views.ts). It loads
// everything the screen shows before mounting, so the router's skeleton and
// "a newer render won" logic work as they do for every other screen, and
// returns the function that unmounts it.
//
// The three reads go out together. The old screen fetched the maintenance
// table only after building the form, and the monitor's status after that.
export async function runSettings(target: HTMLElement, host: SettingsHost): Promise<() => void> {
    const [view, maintenance, heartbeat] = await Promise.all([
        App.Settings(),
        App.Maintenance().catch(() => []),
        App.HeartbeatStatus().catch(() => null),
    ]);
    host.renderSchedule((view as any)?.schedule ?? {});
    const app = mount(Settings, { target, props: { data: { view, maintenance: maintenance ?? [], heartbeat }, host } });
    live = app as any;
    return () => { if (live === (app as any)) live = null; unmount(app); };
}
