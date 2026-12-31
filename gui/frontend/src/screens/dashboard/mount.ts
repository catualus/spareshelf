import { Events } from "@wailsio/runtime";
import { mount, unmount } from "svelte";
import { App } from "../../../bindings/github.com/catualus/spareshelf/gui";
import Dashboard, { type DashboardHost } from "./Dashboard.svelte";
import DashboardActions from "./DashboardActions.svelte";
import Setup, { type SetupHost } from "./Setup.svelte";

// runDashboard is the Dashboard entry in the shell's view table (src/shell/views.ts).
//
// Until the storage has answered there is no figure to show and none to
// invent, so the skeleton stays up and the "dashboard-updated" event redraws
// the screen. The coverage and key checks are read alongside, not after.
export async function runDashboard(
    view: HTMLElement, actions: HTMLElement, host: DashboardHost & SetupHost & { schedule(): any; refresh(): void },
    waiting: (view: HTMLElement) => void,
): Promise<void | (() => void)> {
    // A PC that has never finished a backup gets the setup checklist in
    // place of Home: there is no verdict to give yet, and there may be no
    // storage, or none that opens without the keys the checklist brings. A
    // stick plugged in or pulled out redraws it, so its button appears.
    const setup = await App.Setup().catch(() => null);
    if (setup) {
        const body = mount(Setup, { target: view, props: { s: setup, host } });
        const off = Events.On("drives", () => host.refresh());
        return () => {
            off();
            unmount(body);
        };
    }
    const [d, gaps, keys] = await Promise.all([
        App.Dashboard(),
        App.CoverageGaps().catch(() => []),
        App.KeysSummary().catch(() => null),
    ]);
    const header = mount(DashboardActions, { target: actions, props: { loading: !!(d as any)?.loading, onrefresh: host.refresh } });
    if (!(d as any)?.loaded) {
        waiting(view);
        return () => unmount(header);
    }
    const body = mount(Dashboard, {
        target: view,
        props: { data: { d, gaps: gaps ?? [], keys, schedule: host.schedule() }, host },
    });
    return () => {
        unmount(body);
        unmount(header);
    };
}
