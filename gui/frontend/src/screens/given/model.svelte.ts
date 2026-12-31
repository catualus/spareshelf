import { App } from "../../../bindings/github.com/catualus/spareshelf/gui";
import { human } from "../../dom";
import type { Choice, TextAsk } from "../../shell/shell.svelte";

// What the page borrows from the window around it.
export type GivenHost = {
    go(view: string): void;
    toast(msg: string, kind?: "ok" | "bad" | "info"): void;
    // What a wait is for, said for as long as it lasts.
    during<T>(msg: string, work: Promise<T>): Promise<T>;
    // Starts a job, and says why where it doesn't.
    start(fn: () => Promise<string>): Promise<boolean>;
    say(title: string, body: string): Promise<unknown>;
    ask(title: string, body: string, okLabel: string, danger?: boolean): Promise<boolean>;
    askSecret(title: string, body: string, okLabel: string): Promise<string | null>;
    askText(title: string, body: string, text: TextAsk): Promise<string | null>;
    askTyped(title: string, body: string, phrase: string, okLabel: string): Promise<boolean>;
    askChoice(title: string, body: string, options: Choice[], current: string): Promise<string | null>;
    // The page that gives somebody a part of a storage, and the same page with what
    // to send somebody who has one already.
    giveSpace(storage: string): void;
    showInvitation(storage: string, given: Invitation): void;
    // Where the keyboard goes when the button that was pressed is gone.
    afterRemoval(next?: () => HTMLElement | null | undefined): Promise<void>;
};

// Invitation is what somebody is sent for a space: a code for the file that is
// still to be saved, or for a folder on a NAS what to write to them.
export type Invitation = { to: string; code?: string; until?: string; tell?: string };

// Space is gui.SpaceView: a space that somebody was given.
export type Space = {
    id: string; to: string; storage: string; where: string; limitBytes: number;
    givenAt: string; until?: string; stoppedAt?: string; backAt?: string;
    login: { kind: string; user?: string; keyId?: string; bucket?: string; path?: string };
    // "" while it is not known whether anybody is in it.
    state: "" | "invited" | "expired" | "used" | "stopped" | "ending" | "keeping" | "cut" | "back";
    seen?: string;
    use: {
        // part is that there is more in it than could be counted.
        held: number; files: number; part: boolean; beside: number; atLeast: boolean; movedIn: boolean; backups: number; newest?: string; gone: boolean;
        // What lies in a recycle bin there, which is in none of the other figures, and whether
        // there is more in that than could be counted.
        binned: number; binnedMore: boolean;
        // binnedIn is what of that lies in the space itself, and is deleted with it.
        binnedIn: number;
        says?: { limitBytes: number; stopped?: boolean; takenBack?: boolean };
    };
    used: number; over: number; other: boolean; note: "" | "missing" | "other";
    // Whether something in it is deleted already, and whether it was taken back from
    // somewhere else than here.
    cleared: boolean; elsewhere: boolean;
    noLogin: boolean; refused: boolean; error?: string;
};

// lost is a space that is not there any more. What was found in its place is nobody's room.
export const lost = (v: Space) => v.other || v.use.gone;

// binned is how much of what was deleted is still in a recycle bin there, in words, or "" where
// that is next to nothing. The file that Spareshelf tries a place with ends up in one as well.
export const binned = ({ use }: Space): string =>
    (use.binned < 10 * 1024 ** 2 ? "" : `${use.binnedMore ? "more than " : ""}${human(use.binned)}`);

// How many are looked into at the same time. Each takes a connection or two, a
// Storage Box has ten for everybody, and backups want some of them.
const AT_ONCE = 3;
// What was found this short a while ago is as good as new.
const LATELY = 5 * 60_000;

// GivenModel is the page of the spaces that others were given. What was found in each
// the last time is there at once, and Spareshelf then looks into them again while the
// page is up.
export class GivenModel {
    readonly host: GivenHost;
    list = $state.raw<Space[]>([]);
    // The storage that a part of can be given.
    canGive = $state.raw<string[]>([]);
    error = $state("");
    // The spaces that are being looked into now, and the one that is being changed.
    looking = $state.raw<ReadonlySet<string>>(new Set());
    busy = $state("");
    // Whether the page is still up. A question that is asked late is none any more.
    shown = true;

    private calls = new Map<string, { call: any; done: Promise<void> }>();
    private waits: string[] = [];

    constructor(host: GivenHost, view: any) {
        this.host = host;
        this.take(view);
    }

    // take has the page show what the Go side knows by now. Why a space could not be
    // looked into only the look itself says, so that stays until the next one.
    private take(view: any) {
        const had = new Map(this.list.map((v) => [v.id, v]));
        this.error = view?.error ?? "";
        this.canGive = view?.canGive ?? [];
        this.list = ((view?.spaces ?? []) as Space[]).map((v) => {
            const was = had.get(v.id);
            return was?.error && was.seen === v.seen && !v.noLogin ? { ...v, error: was.error, refused: was.refused } : v;
        });
    }

    reload = async () => { this.take(await App.Spaces()); };

    // refresh is after a job, and F5.
    refresh = async () => {
        await this.reload();
        this.look();
    };

    // jobs hears of every change to what runs and waits. A space that was waiting to
    // be taken back and was dropped from the queue is what it was before.
    jobs = (job: any) => {
        const about = new Set<string>([job, ...(job?.lanes ?? []), ...(job?.waiting ?? [])]
            .filter((j) => j && !j.done).map((j) => j.targetId));
        if (this.list.some((v) => v.state === "ending" && !about.has(`space:${v.id}`))) void this.reload();
    };

    // put shows a space as it is after something was done with it.
    put(v: Space | null | undefined) {
        if (v?.id) this.list = this.list.map((o) => (o.id === v.id ? v : o));
    }

    // old is a space whose figures are from another time.
    old = (v: Space) => !!v.seen && Date.now() - Date.parse(v.seen) > LATELY;

    // look goes through the spaces that were not looked into lately, and those that
    // somebody may have moved into just now, or through all.
    look = (all = false) => {
        for (const v of this.list) {
            const over = v.state === "ending" || v.state === "keeping" || v.state === "back";
            if (over || v.noLogin || this.calls.has(v.id) || this.waits.includes(v.id)) continue;
            if (all || !v.seen || v.state === "invited" || this.old(v) || v.error) this.waits.push(v.id);
        }
        this.next();
    };

    // now is a space as it is at this moment, for a question that yesterday's figures
    // are not good enough for. Where it can't be looked into it is as it was.
    now = async (id: string): Promise<Space | undefined> => {
        const v = () => this.list.find((o) => o.id === id);
        if (v()?.noLogin === false) {
            this.waits = this.waits.filter((w) => w !== id);
            await this.lookInto(id);
        }
        return v();
    };

    private next() {
        while (this.calls.size < AT_ONCE && this.waits.length) void this.lookInto(this.waits.shift()!);
    }

    private lookInto(id: string): Promise<void> {
        const going = this.calls.get(id);
        if (going) return going.done;
        const call: any = App.LookAtSpace(id);
        const done = this.answer(id, call);
        this.calls.set(id, { call, done });
        this.looking = new Set(this.calls.keys());
        return done;
    }

    private async answer(id: string, call: any) {
        let v: any = null;
        try {
            v = await call;
        } catch { /* the page was left */ }
        if (this.calls.get(id)?.call !== call) return;
        this.calls.delete(id);
        this.looking = new Set(this.calls.keys());
        if (v && !v.id) await this.reload(); // it is not on the list any more
        this.put(v);
        this.next();
    }

    // stop is for leaving the page: nobody waits for the answers any more.
    stop = () => {
        this.shown = false;
        this.waits = [];
        const calls = [...this.calls.values()];
        this.calls.clear();
        this.looking = new Set();
        for (const c of calls) c.call.cancel?.();
    };
}
