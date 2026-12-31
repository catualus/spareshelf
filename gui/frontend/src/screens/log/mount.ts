import { mount, unmount } from "svelte";
import { App } from "../../../bindings/github.com/catualus/spareshelf/gui";
import Log from "./Log.svelte";
import LogActions from "./LogActions.svelte";
import { type LogHost, LogModel, type LogView } from "./model.svelte";

let current: LogModel | null = null;

// runLog is the Log entry in the shell's view table (src/shell/views.ts).
export async function runLog(view: HTMLElement, actions: HTMLElement, host: LogHost): Promise<() => void> {
    const m = new LogModel(host, (await App.LogTail()) as LogView);
    const header = mount(LogActions, { target: actions, props: { m } });
    const body = mount(Log, { target: view, props: { m } });
    current = m;
    return () => {
        if (current === m) current = null;
        unmount(body);
        unmount(header);
    };
}

// refreshLog is F5 and a finished job: the log read again in place.
export async function refreshLog(): Promise<void> {
    await current?.reload();
}
