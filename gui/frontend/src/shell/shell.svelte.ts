import { Events } from "@wailsio/runtime";
import { mount, tick, unmount } from "svelte";
import { App } from "../../bindings/github.com/catualus/spareshelf/gui";
import Skeleton from "./Skeleton.svelte";
import ViewError from "./ViewError.svelte";

// The window around the screens: the rail, the title, the dialogs, the toasts,
// the job bar, the schedule chip, and the router that swaps screens in and
// out. One Shell lives for the whole session; every screen borrows what it
// needs from it through a host object rather than reaching for globals.

export type Tone = "ok" | "warn" | "bad" | "";
export type ToastKind = "ok" | "bad" | "info";
export type Shape = "cards" | "table" | "form";
export type Choice = { value: string; label: string; hint?: string };
// aside is a figure shown at the right of a tick box's label, such as the
// share of a source one folder accounts for.
export type Check = { value: string; label: string; hint?: string; checked?: boolean; aside?: string };

// stays: it has no clock of its own, and is up until it is dismissed.
export type Toast = { id: number; msg: string; kind: ToastKind; stays: boolean; leaving: boolean };

type DialogCommon = { id: number; title: string; body: string; ok: string; danger: boolean; cancel: boolean };
// TextAsk is a short answer typed in: a time of day, an interval. check says
// what is wrong with an answer, or "" if nothing is; the dialog stays open and
// shows it under the field until the answer passes.
export type TextAsk = {
    label: string; ok: string; value?: string; placeholder?: string; hint?: string;
    check?: (v: string) => string;
};
export type DialogReq =
    | (DialogCommon & { kind: "ask" })
    | (DialogCommon & { kind: "secret" })
    | (DialogCommon & { kind: "text"; text: TextAsk })
    | (DialogCommon & { kind: "typed"; phrase: string })
    | (DialogCommon & { kind: "choice"; options: Choice[]; current: string })
    // check says what is wrong with what is ticked, as a TextAsk's does.
    | (DialogCommon & { kind: "checks"; options: Check[]; check?: (ticked: string[]) => string });
export type DialogResult = { ok: boolean; value?: string; values?: string[] };

// What a screen's run is handed besides its two mount points.
export type RunContext = {
    // waiting fills a screen that has not had its first answer yet with a
    // placeholder shaped like it, and says what it is waiting for.
    waiting(view: HTMLElement, shape: Shape, what: string): void;
};

export type ViewDef = {
    title: string;
    shape: Shape;
    // fill: the view manages its own scrolling edge to edge, as the file
    // browser does with its tree, list and details side by side.
    fill?: boolean;
    // refresh: how the view reloads in place, after a job or on F5, instead
    // of being rebuilt.
    refresh?: () => Promise<void>;
    // Settings only: what a refresh may still update while the form has
    // unsaved edits, which hold the rest of the screen back.
    whileEditing?: () => void;
    // parent: a page that belongs under another, as one folder's page is
    // under Folders. The title becomes a breadcrumb back to the parent, and
    // the parent stays marked in the navigation pane.
    parent?: string;
    // run mounts the screen and returns the function that unmounts it.
    run: (view: HTMLElement, actions: HTMLElement, ctx: RunContext) => Promise<void | (() => void)>;
};

// The navigation pane, in order: Ctrl+1–7 follow it. Items with a group are
// drawn indented under that group's heading, which expands and collapses.
export const NAV: { view: string; label: string; icon: string; group?: "protected" }[] = [
    { view: "dashboard", label: "Home", icon: "home" },
    { view: "sources", label: "Folders", icon: "sources", group: "protected" },
    { view: "snapshots", label: "Backups", icon: "snapshots", group: "protected" },
    { view: "files", label: "Files", icon: "files", group: "protected" },
    { view: "keys", label: "Keys", icon: "key", group: "protected" },
    { view: "activity", label: "Activity", icon: "activity" },
    { view: "settings", label: "Settings", icon: "settings" },
];

// A render that finishes quickly should not flash a skeleton: a placeholder
// that appears and vanishes inside 100 ms reads as a glitch, not as progress.
const SKELETON_DELAY = 110;
const TOAST_MAX = 4;

// place remembers which control in roots has the keyboard, if one does, and
// gives what finds it again once they have been drawn anew: the one of its kind
// with its name, and of several the same one.
function place(roots: Element[]): (() => HTMLElement | undefined) | null {
    const at = document.activeElement;
    if (!at || !roots.some((r) => r.contains(at))) return null;
    const name = (e: Element) => e.getAttribute("aria-label")
        || ((e as HTMLButtonElement).labels?.[0] ?? e).textContent?.trim();
    const own = name(at);
    const alike = () => roots.flatMap((r) => [...r.querySelectorAll<HTMLElement>(at.tagName)]).filter((e) => name(e) === own);
    const n = alike().indexOf(at as HTMLElement);
    return () => alike()[n];
}

// sameWords says whether typed is phrase to the eye. A name out of a ZIP from a Mac can have
// its "ü" as two characters, and of two spaces in a row a page shows one.
export function sameWords(typed: string, phrase: string): boolean {
    const plain = (s: string) => s.normalize("NFC").replace(/\s+/g, " ").trim();
    return plain(typed) === plain(phrase);
}

// How old what is on display may be when somebody comes back to the window.
const FRESH = 5 * 60_000;

function readFolder(): string {
    try { return localStorage.getItem("folder") ?? ""; } catch { return ""; }
}
function readView(): string {
    try { return localStorage.getItem("view") ?? "dashboard"; } catch { return "dashboard"; }
}

export class Shell {
    views: Record<string, ViewDef> = {};

    // ------------------------------------------------------------ state

    currentView = $state(readView());
    title = $state("");
    // The screen a sub-page is under, and the sub-page's own name in the
    // breadcrumb (a folder's name), which it sets once it has read it.
    parentView = $state("");
    crumb = $state("");
    // The folder whose page is open, kept so a restart reopens it.
    folderId = $state(readFolder());
    fill = $state(false);
    // The entry animation, restarted on each visit made with the mouse.
    entering = $state(false);
    status = $state.raw<{ tone: Tone; text: string }>({ tone: "", text: "—" });
    // A screen's own status line: a function of its state, handed over once
    // when it mounts, so the rail follows it without the screen pushing it
    // from an $effect. Adopted when that render wins; set aside while
    // another screen loads.
    private statusSource = $state.raw<(() => { tone: Tone; text: string }) | null>(null);
    private incomingStatus: (() => { tone: Tone; text: string }) | null = null;
    shownStatus = $derived(this.statusSource ? this.statusSource() : this.status);
    schedule = $state.raw<any>({});
    toasts = $state.raw<Toast[]>([]);
    dialog = $state.raw<DialogReq | null>(null);

    // The job in front, the ones running beside it, and what is waiting.
    job = $state.raw<any>(null);
    jobShown = $state(false);
    jobCancelling = $state(false);
    more = $state.raw<any[]>([]);
    queue = $state.raw<any[]>([]);

    // The navigation pane's search box, wired to the Files screen by views.ts.
    searchFiles: (q: string) => void = () => {};

    // Where screens mount, while the window is up.
    viewHost: HTMLElement | null = null;
    actionsHost: HTMLElement | null = null;

    // ---------------------------------------------------------- private

    private nextId = 1;
    private dialogResolve: ((r: DialogResult) => void) | null = null;
    // What had focus before a dialog opened, so closing it gives focus back
    // rather than dropping it on the page.
    dialogReturn: HTMLElement | null = null;

    // What was running at the last job update, by the job's number, so each job
    // finishing, not only the one in front, is announced once. A lane goes on
    // showing its last job. Told apart by folder and storage, a backup that ran
    // again in another lane was the same as the one from before, whose message
    // then came back at every step of the new one, and the new one's never.
    private jobsRunning = new Set<number>();
    // The newest job update drawn. Events can arrive out of order, and an
    // old "uploading" drawn after "done" put a finished job back on the bar.
    private lastJobSeq = 0;
    private jobHideTimer = 0;
    // Set by start(): the next finished job is one this window asked for.
    private jobStarted = false;

    private renderToken = 0;
    private rendering = false;
    // When what is on display was last read.
    private drawnAt = Date.now();
    private disposeCurrent: (() => void) | null = null;
    // A screen whose "updated" event arrived mid-render. Dropping those left
    // stale figures and an "Updating…" chip until a manual refresh.
    private staleView: string | null = null;
    // The screen on display couldn't be read, and says so. There is nothing on it to refresh in
    // place, which is what F5 then did, although it is what the message asks for.
    private unread = false;
    // A render started from the keyboard gets no entry animation: a shortcut
    // pressed many times a day should feel instant.
    navByKey = false;

    // An edit on the Settings screen that has not been saved.
    //
    // The screen used to be rebuilt from the saved values whenever any job
    // ended: an hourly backup finishing while someone typed a ping URL replaced
    // it, and Save then stored the old one. While there are unsaved edits an
    // automatic refresh is held back instead, and settingsStale remembers that
    // one was, so the screen catches up once the edits are saved.
    settingsDirty = false;
    private settingsStale = false;

    private lastUnhandled = { msg: "", at: 0 };

    // ------------------------------------------------------------ setup

    // init subscribes to the Go side's events, once, and reads what is
    // already going on: a backup started before the window was reopened may
    // still be running, and showing nothing would suggest otherwise.
    init(views: Record<string, ViewDef>) {
        this.views = views;
        Events.On("job", (ev: any) => this.showJob(ev?.data?.[0] ?? ev?.data ?? ev));
        Events.On("schedule", (ev: any) => this.setSchedule(ev?.data?.[0] ?? ev?.data ?? ev));
        // The coverage scan finishes after the first render, so it says so
        // when it does rather than waiting to be asked again.
        Events.On("coverage", () => this.refreshIfShown("dashboard"));
        // The two expensive screens serve what they already know and reload
        // behind the call, so they say when the real numbers have arrived.
        Events.On("dashboard-updated", () => this.refreshIfShown("dashboard"));
        Events.On("snapshots-updated", () => this.refreshIfShown("snapshots"));
        // With the drive back that some of them are on, that list is out of date, and asking
        // for it is what has it read again.
        Events.On("drives", () => this.refreshIfShown("snapshots"));
        // Closed, the window is only hidden, and what it showed is still there days later.
        Events.On("shown", this.catchUp);
        addEventListener("focus", this.catchUp);
        App.Job().then((j: any) => this.showJob(j)).catch(() => {});
        App.ScheduleStatus().then((s: any) => this.setSchedule(s)).catch(() => {});
    }

    statusFrom = (fn: () => { tone: Tone; text: string }) => { this.incomingStatus = fn; };

    setStatus = (tone: Tone, text: string) => {
        this.status = { tone, text };
    };

    // ---------------------------------------------------------- toasts

    // toast shows a short message in a stack at the bottom right. They stack,
    // the newest at the bottom; an error stays long enough to read and waits
    // while the pointer or focus is on it; each has a close button; and the
    // stack is a live region.
    toast = (msg: string, kind: ToastKind = "ok") => { this.addToast(msg, kind, false); };

    // during says what a wait is for, once it has lasted long enough to need
    // saying, and until it is over. Said by an ordinary message, a long one
    // outlived it: after six seconds nothing showed that anything was still
    // going on, and what had been asked for then opened out of nowhere.
    during = async <T>(msg: string, work: Promise<T>): Promise<T> => {
        let id = 0;
        const slow = setTimeout(() => { id = this.addToast(msg, "info", true); }, 400);
        try {
            return await work;
        } finally {
            clearTimeout(slow);
            this.dismissToast(id);
        }
    };

    private addToast(msg: string, kind: ToastKind, stays: boolean): number {
        const t: Toast = { id: this.nextId++, msg, kind, stays, leaving: false };
        const live = [...this.toasts, t].filter((x) => !x.leaving && !x.stays);
        // Oldest out first, so a burst cannot cover the window.
        const drop = new Set(live.slice(0, Math.max(0, live.length - TOAST_MAX)).map((x) => x.id));
        this.toasts = [...this.toasts.map((x) => (drop.has(x.id) ? { ...x, leaving: true } : x)), t];
        for (const id of drop) setTimeout(() => this.removeToast(id), 200);
        return t.id;
    }

    dismissToast(id: number) {
        const t = this.toasts.find((x) => x.id === id);
        if (!t || t.leaving) return;
        this.toasts = this.toasts.map((x) => (x.id === id ? { ...x, leaving: true } : x));
        setTimeout(() => this.removeToast(id), 200);
    }

    private removeToast(id: number) {
        this.toasts = this.toasts.filter((x) => x.id !== id);
    }

    // A call into Go that throws and is not caught where it was made used to
    // fail silently: a button that did nothing. Say so instead. Repeats of one
    // message within a few seconds are one toast.
    unhandled(reason: any) {
        const msg = String(reason?.message ?? reason ?? "unknown error");
        console.error("unhandled", reason);
        const now = Date.now();
        if (msg === this.lastUnhandled.msg && now - this.lastUnhandled.at < 5000) return;
        this.lastUnhandled = { msg, at: now };
        this.toast(`That did not work: ${msg}`, "bad");
    }

    // --------------------------------------------------------- dialogs

    private openDialog(req: Omit<DialogCommon, "id"> & Record<string, any>): Promise<DialogResult> {
        // One dialog at a time: a new question cancels the one before it.
        this.closeDialog({ ok: false });
        let active = document.activeElement;
        // A dialog opened from a row's "…" menu: the menu item is about to be
        // gone, so focus goes back to the button that opened the menu.
        const menu = active?.closest('[role="menu"]');
        if (menu) {
            active = (menu.id && document.querySelector(`[aria-controls="${CSS.escape(menu.id)}"]`))
                || document.querySelector('[aria-haspopup="menu"][aria-expanded="true"]');
        }
        if (active instanceof HTMLElement && active !== document.body && !active.closest(".dialog")) this.dialogReturn = active;
        this.dialog = { ...req, id: this.nextId++ } as DialogReq;
        return new Promise((res) => { this.dialogResolve = res; });
    }

    closeDialog(r: DialogResult) {
        const res = this.dialogResolve;
        if (!res) return;
        this.dialogResolve = null;
        this.dialog = null;
        res(r);
        // Focus goes back where it was, unless the answer led straight to
        // another question.
        setTimeout(() => {
            if (this.dialog) return;
            const back = this.dialogReturn;
            this.dialogReturn = null;
            if (back?.isConnected) back.focus();
            // What it came from went with the answer (a source removed, its
            // row with it): the screen's title, not the top of the window.
            else this.rescueFocus();
        }, 0);
    }

    // rescueFocus puts focus on the screen's title when what had it is gone,
    // so the next Tab carries on from the screen rather than the title bar.
    rescueFocus() {
        const a = document.activeElement;
        if (a && a !== document.body && a.isConnected) return;
        document.getElementById("view-title")?.focus();
    }

    // afterRemoval is for a control that removes itself (Dismiss, ×), or a row
    // that goes with its buttons: once the DOM has caught up, focus goes to
    // next(), or the screen's title.
    afterRemoval = async (next?: () => HTMLElement | null | undefined): Promise<void> => {
        await tick();
        const a = document.activeElement;
        if (a && a !== document.body && a.isConnected) return;
        const el = next?.();
        if (el) el.focus();
        else this.rescueFocus();
    };

    // ask replaces window.confirm, which renders a stock light-grey Windows
    // message box in a dark application and blocks the event loop, so job
    // progress stops updating behind it. A danger dialog takes no Enter and
    // opens with Cancel focused: the one case where a stray keystroke would
    // do something that cannot be taken back.
    ask = async (title: string, body: string, okLabel = "Continue", danger = false): Promise<boolean> =>
        (await this.openDialog({ kind: "ask", title, body, ok: okLabel, danger, cancel: true })).ok;

    say = async (title: string, body: string): Promise<boolean> =>
        (await this.openDialog({ kind: "ask", title, body, ok: "OK", danger: false, cancel: false })).ok;

    // askSecret is ask with a password field. It resolves to what was typed,
    // or null if cancelled. The value goes straight on to the Go side.
    askSecret = async (title: string, body: string, okLabel: string): Promise<string | null> => {
        const r = await this.openDialog({ kind: "secret", title, body, ok: okLabel, danger: false, cancel: true });
        return r.ok ? r.value ?? "" : null;
    };

    // askTyped requires a name to be typed out before the button works. Used
    // only where the data being destroyed exists in exactly one place: a
    // click is too cheap for that.
    askTyped = async (title: string, body: string, phrase: string, okLabel: string): Promise<boolean> => {
        // An empty phrase would be matched by an empty field: no gate at all.
        phrase = phrase.trim() || "DELETE";
        const r = await this.openDialog({ kind: "typed", title, body, ok: okLabel, danger: true, cancel: true, phrase });
        return r.ok && sameWords(r.value ?? "", phrase);
    };

    // askText is ask with one short text field, checked before the dialog
    // closes. It resolves to what was typed, trimmed, or null if cancelled.
    askText = async (title: string, body: string, text: TextAsk): Promise<string | null> => {
        const r = await this.openDialog({ kind: "text", title, body, ok: text.ok, danger: false, cancel: true, text });
        return r.ok ? (r.value ?? "").trim() : null;
    };

    // askChoice presents a short list of options rather than a text field: a
    // schedule is chosen from a handful of sensible values, not composed.
    askChoice = async (title: string, body: string, options: Choice[], current: string): Promise<string | null> => {
        const r = await this.openDialog({ kind: "choice", title, body, ok: "", danger: false, cancel: true, options, current });
        return r.ok ? r.value ?? null : null;
    };

    // askChecks is ask with a list of tick boxes. It resolves to the values
    // ticked, in the order they are in, or null if cancelled.
    askChecks = async (title: string, body: string, options: Check[], okLabel: string,
        check?: (ticked: string[]) => string): Promise<string[] | null> => {
        const r = await this.openDialog({ kind: "checks", title, body, ok: okLabel, danger: false, cancel: true, options, check });
        return r.ok ? r.values ?? [] : null;
    };

    // ---------------------------------------------------------- job bar

    showJobNow = async () => this.showJob(await App.Job());

    // start begins an operation and reports a refusal at once. The backend
    // returns a reason rather than throwing, because "already running" is a
    // normal answer the user needs to read, not an exception.
    //
    // No reason is not proof that a job began: closing the folder picker of a
    // restore gives none either. The job in front is then an earlier one, and
    // showing it as this one's brought an old failure back as if it were new.
    start = async (fn: () => Promise<string>): Promise<boolean> => {
        const before = (await App.Job())?.jobId;
        const err = await fn();
        if (err) { this.toast(err, "bad"); return false; }
        const now: any = await App.Job();
        this.jobStarted = now?.jobId !== before;
        this.showJob(now);
        return true;
    };

    showJob(j: any) {
        if (j?.seq) {
            if (j.seq < this.lastJobSeq) return;
            this.lastJobSeq = j.seq;
        }
        // The queue outlives the job it is behind, so it is set before the
        // early return: a finished job must not hide everything still to come.
        this.queue = j?.waiting ?? [];

        // Announce every job that has finished since the last update,
        // whichever lane it ran in.
        const lanes: any[] = j?.lanes?.length ? j.lanes : j ? [j] : [];
        let ended = false;
        for (const l of lanes) {
            if (l.running) { this.jobsRunning.add(l.jobId); continue; }
            if (l.done && this.jobsRunning.delete(l.jobId)) {
                ended = true;
                this.toast(l.message || (l.failed ? "Failed" : l.cancelled ? "Cancelled" : "Finished"),
                    l.failed ? "bad" : l.cancelled ? "info" : "ok");
            }
        }
        // Counts, statuses and history catch up without anyone having to work
        // out that they should press Refresh.
        if (ended) this.reloadView();

        this.more = lanes.filter((l) => l.running && l.jobId !== j?.jobId);
        if (!j || (!j.running && !j.done)) { this.jobShown = false; return; }

        // When nothing runs, Go reports the last job that finished. That bar
        // is news only to a window that saw it end, or that has just started
        // a job. Otherwise yesterday's "Done" came back on opening the window,
        // and again after being dismissed, and then never hid.
        const started = this.jobStarted;
        this.jobStarted = false;
        if (!j.running && !ended && !started
            && !(this.jobShown && this.job?.jobId === j.jobId)) {
            this.jobShown = false;
            return;
        }

        this.job = j;
        this.jobShown = true;
        this.jobCancelling = false;

        // The hide timer is dropped when a job is running again, or the next
        // queued job's bar was hidden nine seconds after the previous ended.
        if (j.running && this.jobHideTimer) { clearTimeout(this.jobHideTimer); this.jobHideTimer = 0; }
        if ((ended || started) && !j.running) {
            clearTimeout(this.jobHideTimer);
            this.jobHideTimer = window.setTimeout(() => {
                this.jobHideTimer = 0;
                // A failure stays until it is dismissed.
                if (!this.job?.failed) this.jobShown = false;
            }, 9000);
        }
    }

    // The same button cancels a running job and dismisses a finished one.
    async cancelOrDismiss() {
        if (!this.job?.running) { this.jobShown = false; return; }
        this.jobCancelling = true;
        const err = await App.CancelJobID(this.job.jobId ?? 0);
        if (err) { this.toast(err, "bad"); this.jobCancelling = false; }
    }

    async cancelLane(jobId: number): Promise<boolean> {
        const err = await App.CancelJobID(jobId);
        if (err) { this.toast(err, "bad"); return false; }
        return true;
    }

    // Each queued entry can be dropped, because queueing changes what a
    // mistake costs: a wrong click is accepted, and runs in ten minutes'
    // time unless there is a way to take it back.
    async dropQueued(id: number) {
        const err = await App.CancelQueuedJob(id);
        if (err) { this.toast(err, "bad"); return; }
        await this.showJobNow();
    }

    // ------------------------------------------------------ schedule chip

    // The chip is always in the rail, because the failure that matters is a
    // schedule that has quietly stopped.
    setSchedule = (st: any) => {
        // The dashboard's "will not start at sign-in" banner is drawn from
        // this state, which often arrives after the dashboard has drawn. The
        // banner is for someone who opened the window because Spareshelf did
        // not start, so it cannot wait for them to press Refresh.
        const was = this.schedule;
        const now = st ?? {};
        this.schedule = now;
        if (!!was.autoStartStale !== !!now.autoStartStale
            || (was.signInFailedAt ?? "") !== (now.signInFailedAt ?? "")) {
            this.refreshIfShown("dashboard");
        }
    };

    // ----------------------------------------------------------- router

    // openFolder shows one folder's page: its versions, and getting files
    // back from any of them. edit opens what can be changed about it as well.
    folderEdit = false;
    openFolder = (id: string, name = "", edit = false): Promise<void> => {
        this.folderId = id;
        this.folderEdit = edit;
        try { localStorage.setItem("folder", id); } catch { /* private mode */ }
        const done = this.render("folder");
        // After render, which clears the crumb: the name is known already,
        // so the breadcrumb need not wait for the page to read it.
        if (name) this.crumb = name;
        return done;
    };

    // render shows a screen.
    //
    // Each render builds into its own detached container and only swaps it in
    // once it has won. A view used to write straight into the live window the
    // moment its data arrived: open the dashboard, switch to Sources before it
    // finished, and the dashboard landed afterwards on top of Sources.
    //
    // keep is a refresh of the screen already showing rather than a visit:
    // the old body stays up until the new one is ready, and the scroll
    // position and the field being typed into survive the swap.
    render = async (name: string, keep = false): Promise<void> => {
        const host = this.viewHost, actionsHost = this.actionsHost;
        if (!host || !actionsHost) return;
        const byKey = this.navByKey;
        this.navByKey = false;
        if (!this.views[name]) name = "dashboard";
        const v = this.views[name];
        keep = keep && name === this.currentView;
        // Leaving Settings with edits that were never saved used to throw
        // them away without a word. Every way out comes through here,
        // including Settings itself in the rail, which rebuilds it.
        if (!keep && this.currentView === "settings" && this.settingsDirty) {
            if (!await this.discardSettings(name !== "settings")) return;
        }
        const token = ++this.renderToken;
        this.rendering = true;
        this.drawnAt = Date.now();
        this.incomingStatus = null;
        if (!keep) this.statusSource = null;
        this.currentView = name;
        // Reopen where you left off rather than always on the dashboard.
        try { localStorage.setItem("view", name); } catch { /* private mode */ }
        this.title = v.title;
        if (!keep) this.crumb = "";
        this.parentView = v.parent ?? "";
        this.fill = !!v.fill;

        const stage = document.createElement("div");
        const stageActions = document.createElement("div");
        // Placeholders mounted by this render, unmounted with what it drew.
        const extras: (() => void)[] = [];
        const ctx: RunContext = {
            waiting: (view, shape, what) => {
                const s = mount(Skeleton, { target: view, props: { shape } });
                extras.push(() => unmount(s));
                this.setStatus("", what);
            },
        };

        const scrollTop = host.scrollTop;
        const focused = document.activeElement instanceof HTMLInputElement ? document.activeElement : null;
        const focusKey = keep ? focused?.dataset.keep : undefined;
        const caret = focusKey ? [focused!.selectionStart, focused!.selectionEnd] : null;

        // The title and the rail have already changed, so the old body is now
        // the wrong body. Clear it at once.
        const leaving = !keep && !!this.disposeCurrent;
        if (!keep) {
            this.disposeView();
            host.replaceChildren();
            actionsHost.replaceChildren();
        }

        let placeholder: (() => void) | null = null;
        const timer = setTimeout(() => {
            if (token !== this.renderToken || keep) return;
            this.disposeView();
            host.replaceChildren();
            const s = mount(Skeleton, { target: host, props: { shape: v.shape } });
            placeholder = () => unmount(s);
            this.disposeCurrent = placeholder;
        }, SKELETON_DELAY);

        let unmountNew: void | (() => void);
        try {
            unmountNew = await v.run(stage, stageActions, ctx);
        } catch (e) {
            clearTimeout(timer);
            for (const x of extras) x();
            if (token !== this.renderToken) return;
            this.rendering = false;
            this.disposeView();
            host.replaceChildren();
            const err = mount(ViewError, { target: host, props: { text: `${v.title} could not load: ${e instanceof Error ? e.message : e}\nPress F5 to try again.` } });
            this.disposeCurrent = () => unmount(err);
            this.unread = true;
            this.statusSource = null;
            this.setStatus("bad", `${v.title} did not load`);
            return;
        }
        clearTimeout(timer);
        if (token === this.renderToken) this.rendering = false;
        const drop = () => { unmountNew?.(); for (const x of extras) x(); };
        if (token !== this.renderToken) { drop(); return; } // a newer render won
        // A refresh keeps the old body up while it loads, so Settings can be
        // edited meanwhile; those edits are newer than what this drew.
        if (keep && name === "settings" && this.settingsDirty) { this.settingsStale = true; drop(); return; }
        if (name === "settings") this.settingsDirty = this.settingsStale = false;
        this.statusSource = this.incomingStatus;
        this.incomingStatus = null;

        const held = keep ? place([host, actionsHost]) : null;
        this.disposeView();
        this.unread = false;
        this.disposeCurrent = drop;
        host.replaceChildren(...stage.childNodes);
        actionsHost.replaceChildren(...stageActions.childNodes);

        if (keep) {
            host.scrollTop = scrollTop;
            if (focusKey) {
                const again = document.querySelector<HTMLInputElement>(`input[data-keep="${focusKey}"]`);
                if (again) {
                    again.focus();
                    try { again.setSelectionRange(caret![0], caret![1]); } catch { /* not a text field */ }
                }
            } else if (held) {
                held()?.focus({ preventScroll: true });
                this.rescueFocus();
            }
        } else {
            host.scrollTop = 0;
            this.entering = false;
            // A button that led here went with the page it was on.
            if (leaving) this.rescueFocus();
            if (!byKey) {
                // The class has to come off and go back on in separate frames,
                // or the animation does not restart.
                await tick();
                void host.offsetWidth;
                this.entering = true;
            }
        }

        // An update that arrived while this render waited on its data may
        // have been newer than what it drew.
        if (this.staleView === name) {
            this.staleView = null;
            this.refreshShown();
        }
    };

    // openAt shows a screen at one of its headings rather than from its top, for a button
    // elsewhere that is about that part of it.
    openAt = async (name: string, id: string): Promise<void> => {
        await this.render(name);
        const at = this.currentView === name ? document.getElementById(id) : null;
        at?.scrollIntoView();
        at?.focus({ preventScroll: true });
    };

    private disposeView() {
        const d = this.disposeCurrent;
        this.disposeCurrent = null;
        d?.();
    }

    refreshIfShown(name: string) {
        if (this.currentView === name) this.refreshShown();
    }

    // refreshShown refreshes the screen on display, in place where it knows how. One that is
    // still being read is left to finish first.
    private refreshShown() {
        const v = this.views[this.currentView];
        this.drawnAt = Date.now();
        if (this.rendering) this.staleView = this.currentView;
        else if (v?.refresh && !this.unread) void v.refresh();
        else void this.render(this.currentView, true);
    }

    // catchUp is for somebody who comes back to the window: what is on display is read again
    // if it is from before.
    private catchUp = () => {
        if (Date.now() - this.drawnAt > FRESH) void this.reloadView();
    };

    // reloadView is for after a job, a change or F5. manual is F5: asked for, so it reloads
    // Settings even over unsaved edits.
    reloadView = async (manual = false) => {
        if (this.currentView === "settings" && this.settingsDirty) {
            if (!manual) { this.settingsStale = true; this.views.settings?.whileEditing?.(); return; }
            if (!await this.discardSettings(false)) return;
        }
        this.refreshShown();
    };

    // discardSettings asks before unsaved settings are thrown away. It is
    // destructive, so Cancel has the focus: Enter, pressed to finish typing,
    // must not be the answer.
    private async discardSettings(leaving: boolean): Promise<boolean> {
        const ok = await this.ask("Discard unsaved settings?",
            "You changed settings that have not been saved. "
            + (leaving ? "Leaving now throws those changes away." : "Reloading throws those changes away."),
            "Discard changes", true);
        if (ok) this.settingsDirty = this.settingsStale = false;
        return ok;
    }

    setSettingsDirty = (dirty: boolean) => {
        const was = this.settingsDirty;
        this.settingsDirty = dirty;
        // Saved: catch up with a refresh held back while there were edits.
        if (was && !dirty && this.settingsStale && this.currentView === "settings") {
            this.settingsStale = false;
            this.render("settings", true);
        }
    };

    // shortcut is the window's own keys: Ctrl+1–7 jump to a screen in the
    // navigation pane's order, and F5 reloads the one on display, which is what anyone
    // who uses a file manager tries first.
    shortcut = (e: KeyboardEvent) => {
        if (this.dialog) return;
        if (e.key === "F5" || ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === "r")) {
            e.preventDefault();
            this.reloadView(true);
            return;
        }
        if ((e.ctrlKey || e.metaKey) && e.key >= "1" && e.key <= "9") {
            const target = NAV[Number(e.key) - 1];
            if (target) { e.preventDefault(); this.navByKey = true; this.render(target.view); }
        }
    };
}
