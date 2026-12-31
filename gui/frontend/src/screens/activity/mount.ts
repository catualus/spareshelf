import { mount, unmount } from "svelte";
import Activity from "./Activity.svelte";
import ActivityActions from "./ActivityActions.svelte";
import { type ActivityHost, ActivityModel } from "./model.svelte";

// How the page on display is read again in place, by the shell after a job or on F5. Built
// anew, it closed the details that somebody was reading, and dropped the older runs.
let live: ActivityModel | null = null;

export async function refreshActivity(): Promise<void> { await live?.reread(); }

// runActivity is the Activity entry in the shell's view table. The header and
// the body share one model, so the filters stay put while pages load.
export async function runActivity(view: HTMLElement, actions: HTMLElement, host: ActivityHost): Promise<() => void> {
    const m = new ActivityModel(host);
    await m.load();
    const header = mount(ActivityActions, { target: actions, props: { onlog: host.onlog } });
    const app = mount(Activity, { target: view, props: { m } });
    live = m;
    return () => {
        if (live === m) live = null;
        unmount(app);
        unmount(header);
    };
}
