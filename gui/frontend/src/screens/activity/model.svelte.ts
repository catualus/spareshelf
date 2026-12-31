import { App } from "../../../bindings/github.com/catualus/spareshelf/gui";
import { runKey } from "../../runs";

// What the Activity screen borrows from the window.
export type ActivityHost = {
    toast(msg: string, kind?: "ok" | "bad" | "info"): void;
    browseSnapshot(repo: string, snapshotID: string): Promise<void>;
    onlog(): void;
};

export type Filter = { source: string; action: string; outcome: string };

// The filters outlive the screen, as the Snapshots filter does: Activity is
// rebuilt after every job, and "every failure of Documents" emptying itself
// each time something finished would be no filter at all.
let saved: Filter = { source: "", action: "", outcome: "" };

// How many runs each page asks for. The backend's own default, said here so
// the next page starts where this one ended.
const PAGE = 200;

// ActivityModel is one view of the run history: what is being asked for, the
// runs that answered, and the one open in detail.
export class ActivityModel {
    readonly host: ActivityHost;

    filter = $state.raw<Filter>(saved);
    runs = $state.raw<any[]>([]);
    total = $state(0);
    sources = $state.raw<any[]>([]);
    error = $state("");
    loading = $state(false);
    // The run shown in detail, with how many times it repeated.
    detail = $state.raw<{ run: any; count: number; oldest: any } | null>(null);

    // Each load is numbered, and an answer to one that has since been
    // replaced is dropped: picking two filters quickly must not end with the
    // first one's runs under the second one's chips.
    #seq = 0;

    constructor(host: ActivityHost) {
        this.host = host;
    }

    get more(): number {
        return Math.max(0, this.total - this.runs.length);
    }

    // reread asks once more for as many runs as are on the page.
    reread(): Promise<void> {
        return this.load(false, Math.max(PAGE, this.runs.length));
    }

    // load asks for the first page again, or with more, the next one.
    async load(more = false, limit = PAGE): Promise<void> {
        const seq = ++this.#seq;
        this.loading = true;
        try {
            const v: any = await App.Activity({
                ...this.filter, offset: more ? this.runs.length : 0, limit,
            });
            if (seq !== this.#seq) return;
            this.error = v?.error ?? "";
            this.sources = v?.sources ?? [];
            this.total = v?.total ?? 0;
            // The page is counted from the newest run. Where some were written down since the
            // last one was read, it begins with runs that are here already.
            const got: any[] = v?.runs ?? [], here = new Set(more ? this.runs.map(runKey) : []);
            this.runs = more ? [...this.runs, ...got.filter((r) => !here.has(runKey(r)))] : got;
        } catch (e) {
            if (seq !== this.#seq) return;
            if (more) this.host.toast(`Older runs could not be read: ${e}`, "bad");
            else this.error = String(e);
        } finally {
            if (seq === this.#seq) this.loading = false;
        }
    }

    set(change: Partial<Filter>): void {
        this.filter = { ...this.filter, ...change };
        saved = this.filter;
        void this.load();
    }

    clear(): void {
        this.set({ source: "", action: "", outcome: "" });
    }

    get filtered(): boolean {
        return !!(this.filter.source || this.filter.action || this.filter.outcome);
    }
}
