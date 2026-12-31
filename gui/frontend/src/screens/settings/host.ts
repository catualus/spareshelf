import type { SchedulePick } from "../../shell/flows";
import type { Check, Choice, TextAsk } from "../../shell/shell.svelte";

// What the Settings screen borrows from the window around it. The dialogs,
// toasts, job bar and schedule chip belong to the shell (src/shell); the
// screen asks for them through this rather than reaching for globals.

export type SettingsHost = {
    toast(text: string, kind?: "ok" | "bad" | "info"): void;
    // What a wait is for, said for as long as it lasts.
    during<T>(msg: string, work: Promise<T>): Promise<T>;
    go(view: string): void;
    // The recovery sheet of a storage, on a page of its own.
    showSheet(name: string): void;
    // The page that gives somebody else a part of a storage.
    giveSpace(name: string): void;
    say(title: string, body: string): Promise<void>;
    ask(title: string, body: string, okLabel: string, danger?: boolean): Promise<boolean>;
    askSecret(title: string, body: string, okLabel: string): Promise<string | null>;
    askChoice(title: string, body: string, options: Choice[], current: string): Promise<string | null>;
    askChecks(title: string, body: string, options: Check[], okLabel: string, check?: (ticked: string[]) => string): Promise<string[] | null>;
    askText(title: string, body: string, text: TextAsk): Promise<string | null>;
    // The schedule question the Sources screen asks too.
    pickSchedule(p: SchedulePick): Promise<string | null>;
    // What there is to do about damaged storage: put back what there is a copy of, and give up
    // the rest.
    repairStorage(repo: string): Promise<boolean>;
    keepReadable(repo: string): Promise<boolean>;
    // The schedule chip at the foot of the rail.
    renderSchedule(schedule: any): void;
    // The job bar, after something was queued.
    showJob(): Promise<void>;
    // Reload this screen from the saved values.
    reload(): void;
    // Read the storage and the categories again, after a change, by the screen that is on
    // display then.
    reread(): Promise<void>;
    // Where the keyboard goes when the button that was pressed is gone.
    afterRemoval(next?: () => HTMLElement | null | undefined): Promise<void>;
    // Whether there are unsaved edits. The router asks before leaving, and
    // holds back automatic refreshes while there are.
    setDirty(dirty: boolean): void;
};

export type SettingsData = {
    view: any; // SettingsView
    maintenance: any[]; // []RepoMaintenance
    heartbeat: any | null; // HeartbeatView
};
