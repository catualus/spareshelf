import { App } from "../../../bindings/github.com/catualus/spareshelf/gui";
import type { SchedulePick } from "../../shell/flows";
import type { Check, TextAsk } from "../../shell/shell.svelte";

export type Choice = { value: string; label: string; hint?: string };

// What the Sources screen borrows from the window: dialogs, toasts, the job
// bar, the status line in the rail, and flows other screens share (freeing a
// source's space, reviewing it, browsing it in Files, deleting its backups).
export type SourcesHost = {
    toast(msg: string, kind?: "ok" | "bad" | "info"): void;
    during<T>(msg: string, work: Promise<T>): Promise<T>;
    say(title: string, body: string): Promise<unknown>;
    ask(title: string, body: string, okLabel?: string, danger?: boolean): Promise<boolean>;
    askText(title: string, body: string, text: TextAsk): Promise<string | null>;
    askChoice(title: string, body: string, options: Choice[], current: string): Promise<string | null>;
    askChecks(title: string, body: string, options: Check[], okLabel: string, check?: (ticked: string[]) => string): Promise<string[] | null>;
    statusFrom(fn: () => { tone: "ok" | "warn" | "bad" | ""; text: string }): void;
    start(fn: () => Promise<string>): Promise<boolean>;
    showJob(): Promise<void>;
    confirmArchive(id: string, name: string): Promise<boolean>;
    confirmArchiveRest(id: string, name: string): Promise<boolean>;
    reviewSource(id: string, name: string): Promise<void>;
    browseSource(id: string, name: string): Promise<void>;
    confirmRemoteDelete(kind: "source", id: string, name: string): Promise<boolean>;
    scheduleWords(v: string): string;
    pickSchedule(p: SchedulePick): Promise<string | null>;
    restoreAsOf(id: string, name: string): Promise<void>;
    restoreArchived(id: string, name: string, paths: string[], archivedIn: string[]): Promise<void>;
    // edit opens the folder's page with all there is to change on it.
    openFolder(id: string, name: string, edit?: boolean): Promise<void>;
    // The page where a folder that was picked is added.
    addPicked(pick: any): void;
    // Where the keyboard goes when the row it was in is gone.
    afterRemoval(): Promise<void>;
    go(view: string): void;
};

// bare is a folder without a backup that nothing went wrong with: a new one, or
// one whose backups someone deleted. It is told apart from one that is late, and from
// one that may have a backup in storage which nobody has looked into yet.
export const bare = (s: any): boolean => s.neverRun && !s.unread && !s.missing && !s.archived;

// SourcesModel is the screen's data, shared by the table and the header's
// buttons, which are mounted in different places. A change is followed by a
// read in place, rather than rebuilding the screen and losing the scroll
// position in a long list.
export class SourcesModel {
    data = $state.raw<any>(null);
    readonly host: SourcesHost;
    // The toolbar's choices: kept here, beside the data, so a reload after a
    // change keeps what you were looking at.
    filter = $state("");
    category = $state("");
    order = $state<"attention" | "name" | "category">("attention");

    constructor(host: SourcesHost, data: any) {
        this.host = host;
        this.data = data;
    }

    // Of two readings at once the later one counts: a backup can end while something is
    // being changed.
    #reads = 0;
    async reload() {
        const mine = ++this.#reads, data = await App.Sources();
        if (mine === this.#reads) this.data = data;
    }
}
