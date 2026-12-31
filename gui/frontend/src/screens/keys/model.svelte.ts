import { App } from "../../../bindings/github.com/catualus/spareshelf/gui";
import type { TextAsk } from "../../shell/shell.svelte";

export type Choice = { value: string; label: string; hint?: string };
export type Check = { value: string; label: string; hint?: string; checked?: boolean };

// What the Keys screen borrows from the window: its dialogs, its toasts, and
// the delete of just those backups that hold a key by mistake.
export type KeysHost = {
    toast(msg: string, kind?: "ok" | "bad" | "info"): void;
    ask(title: string, body: string, okLabel?: string, danger?: boolean): Promise<boolean>;
    say(title: string, body: string): Promise<unknown>;
    askSecret(title: string, body: string, okLabel: string): Promise<string | null>;
    askChoice(title: string, body: string, options: Choice[], current: string): Promise<string | null>;
    askChecks(title: string, body: string, options: Check[], okLabel: string): Promise<string[] | null>;
    askText(title: string, body: string, text: TextAsk): Promise<string | null>;
    confirmKeyDelete(leak: { itemId: string; itemName: string; sourceId: string; sourceName: string; repo: string }): Promise<boolean>;
    // For a button that goes with what it does: the keyboard goes on to the page.
    afterRemoval(): Promise<void>;
};

// KeysModel is the screen's state, shared by the body and the Restore button
// in the header, which are mounted in different places.
//
// After an operation the data is read again in place. The old screen rebuilt
// itself from scratch instead, twice per operation (once to show "working",
// once after), which threw away the scroll position each time.
export class KeysModel {
    data = $state.raw<any>(null);
    // The operation running now. They take seconds to minutes — a first USB
    // copy carries restic.exe across — and a second click meanwhile would only
    // be refused by the Go side, so the buttons say so instead.
    busy = $state("");

    readonly host: KeysHost;

    constructor(host: KeysHost, data: any) {
        this.host = host;
        this.data = data;
    }

    async reload() {
        this.data = await App.Keys();
    }

    // drives reads the screen again and returns the drives plugged in now. A
    // flow that picks a stick starts here rather than from the list the screen
    // opened with, which did not have a stick plugged in since.
    async drives(): Promise<any[]> {
        await this.reload();
        return this.data?.drives ?? [];
    }

    async working<T>(what: string, fn: () => Promise<T>): Promise<T> {
        this.busy = what;
        try {
            return await fn();
        } finally {
            this.busy = "";
            await this.reload();
        }
    }
}
