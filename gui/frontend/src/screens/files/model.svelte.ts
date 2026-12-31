import { tick } from "svelte";
import { SvelteMap, SvelteSet } from "svelte/reactivity";
import { App } from "../../../bindings/github.com/catualus/spareshelf/gui";
import { copy } from "../../clipboard";
import { human } from "../../dom";
import { plural } from "../../format";
import type { RestoreAsk } from "../../shell/flows";
import { quoted, unplugged, whatStays } from "../../where";
import {
    APART, baseOf, count, join, type Loc, parentOf, progress, readPref, rid, type Row, type SortCol, sortRows, writePref,
} from "./kinds";

// The Files screen: everything in storage, browsed like a drive.
//
// It behaves like a file manager because that is the one interface everybody
// already knows how to use for "find that file": a folder tree, a sortable
// list, back and forward, a path you can click along, double-click to open,
// right-click for what you can do with it. The storage underneath is restic
// snapshots, and none of that vocabulary appears here: a saved folder is a
// folder, and an older backup is "an older backup".
//
// One model lives for the whole session, so coming back to the screen returns
// to the same folder, sort, selection and backup.

// What the shell lends this screen: the parts of the interface that belong to
// the whole window rather than to one view.
export type FilesHost = {
    toast: (msg: string, kind?: "ok" | "bad" | "info") => void;
    during: <T>(msg: string, work: Promise<T>) => Promise<T>;
    ask: (title: string, body: string, okLabel?: string, danger?: boolean) => Promise<boolean>;
    say: (title: string, body: string) => Promise<boolean>;
    askTyped: (title: string, body: string, phrase: string, okLabel: string) => Promise<boolean>;
    askChoice: (title: string, body: string,
        options: { value: string; label: string; hint?: string }[], current: string) => Promise<string | null>;
    statusFrom(fn: () => { tone: "ok" | "warn" | "bad" | ""; text: string }): void;
    start: (fn: () => Promise<string>) => Promise<boolean>;
    // restoreInPlace is the shell's one way of putting things back, which
    // Snapshots and Sources use too.
    restoreInPlace: (r: RestoreAsk) => Promise<void>;
    active: () => boolean;
};

export type MenuEntry = {
    label: string; hint?: string; icon?: string; run?: () => void;
    disabled?: boolean; sep?: boolean; danger?: boolean;
    // id keys the entry when its label is not unique: two backups can show
    // the same time.
    id?: string;
    // checked marks the one picked of a set (the backup on display), as a
    // radio item a screen reader announces; a "✓" in the label was visual.
    checked?: boolean;
};

// A menu open at a point on screen: the pointer for a right-click, under the
// row for the context-menu key, under the button for the backup picker.
export type MenuAt = { x: number; y: number; label: string; entries: MenuEntry[]; from?: Element | null };

export type TNode = {
    id: string; key: string; rel: string; name: string; depth: number; kids: boolean;
    kind: "top" | "root" | "dir"; root?: any;
};

export const TOP = "\u0001top";
export const ROW_H = 30;

// what reads an error thrown by a binding call: an Error's message, not
// "Error: …".
const what = (e: unknown) => (e instanceof Error ? e.message : String(e));

export class FilesModel {
    host: FilesHost;

    loc = $state.raw<Loc>({ key: "", rel: "" });
    // Which backup of each saved thing is being looked at; absent means the
    // newest.
    snapOf = new SvelteMap<string, string>();
    back = $state.raw<Loc[]>([]);
    fwd = $state.raw<Loc[]>([]);
    roots = $state.raw<any>(null);
    listing = $state.raw<any>(null);
    // The rows as they arrived; rows is them in the order shown.
    raw = $state.raw<Row[]>([]);
    sort = $state.raw<{ col: SortCol; dir: number }>({ col: "name", dir: 1 });
    // Search results arrive ranked, and sorting them by name would bury the
    // exact match under everything that merely contains it. They are sorted
    // only once a column heading is clicked.
    searchSorted = $state(false);
    query = $state("");
    // What is typed in the search box, searched for after a pause.
    searchText = $state("");
    results = $state.raw<any>(null);
    rows = $derived(this.results && !this.searchSorted ? this.raw : sortRows(this.raw, this.sort.col, this.sort.dir));
    index = $derived(new Map(this.rows.map((r, i) => [rid(r), i])));
    sel = $state.raw<Set<string>>(new Set());
    selected = $derived([...this.sel].map((id) => this.rows[this.index.get(id) ?? -1]).filter(Boolean));
    focus = $state<string | null>(null);
    anchor: string | null = null;
    error = $state("");
    busy = $state(false);
    details = $state(readPref("fx-details", "1") === "1");

    menu = $state.raw<MenuAt | null>(null);
    // The preview and versions dialogs, with what was read for them.
    preview = $state.raw<{ row: Row; snap: string; whenLabel?: string; data: any; error: string } | null>(null);
    versions = $state.raw<{ row: Row; data: any; error: string } | null>(null);
    private previewCall: any = null;
    private versionsCall: any = null;

    // The folder tree: which nodes are open, the subfolders listed so far,
    // which are being listed, and why a listing failed.
    open = new SvelteSet<string>([TOP]);
    kids = new SvelteMap<string, { name: string; hasDirs: boolean }[]>();
    loadingKids = new SvelteSet<string>();
    failed = new SvelteMap<string, string>();
    // Bumped per saved thing when its tree is dropped (another backup was
    // picked), so a listing of the old backup that lands late is discarded.
    private treeGen = new Map<string, number>();

    // Elements the model scrolls and focuses, while the screen is shown.
    list: HTMLElement | null = null;
    searchBox: HTMLInputElement | null = null;
    // Set by the navigation pane's search box when it was empty.
    focusSearch = false;
    asof: HTMLElement | null = null;

    private token = 0;
    private typed = "";
    private typedAt = 0;

    constructor(host: FilesHost) {
        this.host = host;
    }

    // ------------------------------------------------------------- derived

    rootOf(key: string): any {
        return (this.roots?.roots ?? []).find((r: any) => r.key === key);
    }

    rootName(key: string): string {
        return this.rootOf(key)?.name ?? this.listing?.group ?? "";
    }

    current = $derived(this.results ? "" : this.loc.key ? rid(this.loc) : TOP);

    crumbs = $derived.by(() => {
        const out: { label: string; to: Loc | null; icon?: string }[] = [];
        const atTop = !this.loc.key && !this.results;
        out.push({ label: "Storage", to: atTop ? null : { key: "", rel: "" }, icon: "cloud" });
        if (this.results) {
            out.push({ label: `Search results for “${this.query}”`, to: null });
        } else if (this.loc.key) {
            const cs: any[] = this.listing?.crumbs ?? [{ label: this.rootName(this.loc.key), rel: "" }];
            cs.forEach((c, i) => out.push({ label: c.label, to: i === cs.length - 1 ? null : { key: this.loc.key, rel: c.rel } }));
        }
        return out;
    });

    // asofLabel is which backup the listing is from, on the picker button.
    asofLabel = $derived.by(() => {
        const v = this.listing;
        const apart = APART[v?.kind];
        if (!v?.snapshotId) return apart?.all ?? "Newest backup";
        if (apart) return v.latest ? apart.all : `Archived ${v.when}`;
        return v.latest ? `Newest backup · ${v.when}` : `Backup from ${v.when}`;
    });

    // note is the line above the list that says what you are looking at when
    // it is not simply the newest backup of something still on disk.
    note = $derived.by((): { text: string; tone: "info" | "warn" | "bad"; action?: { label: string; run: () => void } } | null => {
        if (this.results) {
            const p = this.results.pending ?? [];
            return p.length ? { text: `Not searched yet, because they are still being indexed: ${p.join(", ")}.`, tone: "info" } : null;
        }
        if (!this.loc.key) {
            if (this.roots?.error) return { text: `Could not check storage: ${this.roots.error}`, tone: "bad" };
            const text = unplugged(this.roots?.unplugged ?? []);
            return text ? { text, tone: "info" } : null;
        }
        const v = this.listing;
        if (!v) return null;
        const root = this.rootOf(this.loc.key);
        if (v.mode === "live") {
            return { text: `${v.group} is being indexed${progress(v.build)}. Until then folders open one at a time `
                + "and folder sizes are not shown.", tone: "info" };
        }
        if (v.build && v.build.snapshotId !== v.snapshotId && v.latest === false && !this.snapOf.get(this.loc.key)) {
            return { text: `Showing the backup from ${v.when}. The newest one, from ${v.build.when}, is being indexed`
                + `${progress(v.build)} and will replace it when ready.`, tone: "info" };
        }
        if (!v.latest && v.snapshotId) {
            const apart = APART[v.kind];
            return {
                text: apart ? `Showing only what was archived ${v.when}.` : `You are looking at the backup from ${v.when}, not the newest.`,
                tone: "warn",
                action: { label: apart ? "Show all" : "Show the newest", run: () => this.showNewest() },
            };
        }
        if (root?.pc) {
            return root.archived
                ? { text: `${root.pc} archived this and deleted it there, so this may be the only copy.`, tone: "warn" }
                : { text: `${root.pc} made these backups, not this PC.`, tone: "info" };
        }
        if (root?.archived) {
            // The same thing in other storage, by its key there.
            const thing = root.key.slice(root.repo.length);
            const also = quoted((this.roots?.roots ?? []).filter((r: any) => r.repo !== root.repo && r.key === r.repo + thing)
                .map((r: any) => r.repo));
            const apart = APART[root.kind];
            const [gone, only, too] = apart
                ? [apart.gone, ", so this is the only copy.", `. There are ${apart.too} in ${also} as well.`]
                // It can have files in it again: see SourceView.InUse.
                : ["This folder was archived, and then deleted from this disk", ", so this may be the only copy.", `. There are backups of it in ${also} as well.`];
            return { text: gone + (also ? too : only), tone: "warn" };
        }
        if (root?.kind === "rest" && !root.gone) {
            return { text: "These files were archived after the rest of their folder. The folder has been restored since, and is backed up as before.", tone: "info" };
        }
        if (root?.gone) return { text: "This is no longer backed up. It is what was stored before it was removed.", tone: "warn" };
        return null;
    });

    columns = $derived.by((): { col: SortCol; label: string; cls?: string }[] => this.results
        ? [
            { col: "name", label: "Name" },
            { col: "where", label: "In", cls: "fx-col-where" },
            { col: "mtime", label: "Date modified", cls: "fx-col-date" },
            { col: "size", label: "Size", cls: "fx-col-size" },
        ]
        : [
            { col: "name", label: "Name" },
            { col: "mtime", label: this.loc.key ? "Date modified" : "Last backup", cls: "fx-col-date" },
            { col: "type", label: "Type", cls: "fx-col-type" },
            { col: "size", label: "Size", cls: "fx-col-size" },
        ]);

    statusLeft = $derived.by(() => {
        const n = this.rows.length;
        let left = plural(n, "item");
        if (this.results && this.results.total > n) {
            left = `${count(n)} of ${count(this.results.total)} results — type more of the name to narrow it`;
        }
        if (this.selected.length) {
            const bytes = this.selected.reduce((s, r) => s + Math.max(0, r.size), 0);
            left += `   ·   ${count(this.selected.length)} selected, ${human(bytes)}`;
        }
        return left;
    });

    statusRight = $derived.by(() => {
        const v = this.listing;
        if (this.results) return `Searched in ${this.results.took}`;
        if (!this.loc.key) {
            const total = (this.roots?.roots ?? []).reduce((s: number, r: any) => s + (r.bytes || 0), 0);
            return total ? `${human(total)} stored in total` : "";
        }
        if (!v?.snapshotId) return "";
        const apart = APART[v.kind];
        let right = apart
            ? (v.latest ? apart.all : `Archived ${v.when}`)
            : `${v.latest ? "Newest backup" : "Backup"} · ${v.when}`;
        if (v.mode === "live") right += " · indexing";
        return right;
    });

    // ---------------------------------------------------------- navigation

    async navigate(to: Loc, opts: { push?: boolean; select?: string } = {}) {
        if ((opts.push ?? true) && (to.key !== this.loc.key || to.rel !== this.loc.rel)) {
            this.back = [...this.back, this.loc];
            this.fwd = [];
        }
        this.loc = { ...to };
        if (this.results) {
            this.query = this.searchText = "";
            this.results = null;
        }
        this.sel = new Set();
        this.focus = this.anchor = null;
        await this.load({ select: opts.select, scrollTop: true });
        this.revealInTree();
    }

    goBack() {
        const to = this.back.at(-1);
        if (!to) return;
        this.back = this.back.slice(0, -1);
        this.fwd = [...this.fwd, this.loc];
        const from = this.loc;
        // Returning to a folder selects the one you came out of, the way every
        // file manager does, so the place you were is the place you are looking.
        const select = from.key === to.key && parentOf(from.rel) === to.rel && from.rel ? baseOf(from.rel)
            : !to.key && from.key ? from.key : undefined;
        this.navigate(to, { push: false, select });
    }

    goForward() {
        const to = this.fwd.at(-1);
        if (!to) return;
        this.fwd = this.fwd.slice(0, -1);
        this.back = [...this.back, this.loc];
        this.navigate(to, { push: false });
    }

    goUp() {
        if (this.results) { this.clearSearch(); return; }
        const { key, rel } = this.loc;
        if (!key) return;
        if (!rel) { this.navigate({ key: "", rel: "" }, { select: key }); return; }
        this.navigate({ key, rel: parentOf(rel) }, { select: baseOf(rel) });
    }

    // openAt opens the screen on one saved thing, from another screen.
    openAt(key: string, snapshotID = "", rel = "") {
        if (!key) return;
        if (snapshotID) this.snapOf.set(key, snapshotID);
        else this.snapOf.delete(key);
        this.back = [...this.back, this.loc];
        this.fwd = [];
        this.loc = { key, rel };
        this.query = this.searchText = "";
        this.results = null;
        this.sel = new Set();
        this.focus = this.anchor = null;
    }

    showNewest() {
        this.snapOf.delete(this.loc.key);
        this.dropTree(this.loc.key);
        this.load({ keepSelection: true });
    }

    // refresh is F5 and a finished job: the same place, read again in place.
    async refresh(askBox = false) {
        if (askBox) App.FilesRefresh();
        this.roots = await App.FilesRoots();
        if (this.results) await this.runSearch(this.query, true);
        else await this.load({ keepSelection: true });
    }

    // load fetches the current location.
    async load(opts: { select?: string; keepSelection?: boolean; scrollTop?: boolean } = {}): Promise<void> {
        const t = ++this.token;
        const slow = window.setTimeout(() => { if (t === this.token) this.busy = true; }, 160);
        try {
            const { key, rel } = this.loc;
            let rows: Row[];
            let select = opts.select;
            this.error = "";
            if (!key) {
                const r: any = await App.FilesRoots();
                if (t !== this.token) return;
                this.roots = r;
                this.listing = null;
                rows = (r.roots ?? []).map((x: any): Row => ({
                    name: x.name, kind: "root", size: x.bytes || -1, files: x.files || -1,
                    mtime: x.whenUnix, hasDirs: true, key: x.key, rel: "", root: x,
                }));
            } else {
                const v: any = await App.FilesList(key, this.snapOf.get(key) ?? "", rel);
                if (t !== this.token) return;
                switch (v.mode) {
                    case "wait":
                        this.listing = v;
                        rows = [];
                        break;
                    case "gone":
                        this.host.toast("That is no longer in storage.", "bad");
                        this.loc = { key: "", rel: "" };
                        return this.load();
                    case "missing": {
                        const snapWhen = v.when ? ` from ${v.when}` : "";
                        this.host.toast(`“${baseOf(rel) || v.group}” is not in the backup${snapWhen}. Showing the nearest folder that is.`, "bad");
                        this.loc = { key, rel: v.fallback ?? "" };
                        return this.load();
                    }
                    default:
                        this.listing = v;
                        if (v.mode === "error") this.error = v.error || "This folder could not be read.";
                        // A path that named a file lists its folder, with the
                        // file selected.
                        if (v.rel !== rel) this.loc = { key, rel: v.rel };
                        if (v.select) select = v.select;
                        rows = (v.rows ?? []).map((x: any): Row => ({
                            name: x.name, kind: x.kind, size: x.size, files: x.files, mtime: x.mtime,
                            hasDirs: x.hasDirs, key, rel: join(v.rel, x.name),
                        }));
                }
            }
            this.results = null;
            this.raw = rows;

            if (select !== undefined) {
                const id = !key ? rid({ key: select, rel: "" }) : rid({ key, rel: join(this.loc.rel, select) });
                const has = this.index.has(id);
                this.sel = new Set(has ? [id] : []);
                this.focus = this.anchor = has ? id : null;
            } else if (opts.keepSelection) {
                this.sel = new Set([...this.sel].filter((id) => this.index.has(id)));
                if (this.focus && !this.index.has(this.focus)) this.focus = null;
            } else {
                this.sel = new Set();
                this.focus = this.anchor = null;
            }
            await tick();
            if (this.list && opts.scrollTop) this.list.scrollTop = 0;
            if (this.focus) this.ensureVisible(this.index.get(this.focus) ?? 0);
        } catch (e) {
            if (t !== this.token) return;
            this.error = String(e);
            this.raw = [];
        } finally {
            clearTimeout(slow);
            if (t === this.token) this.busy = false;
        }
    }

    setSort(col: SortCol) {
        if (this.sort.col === col) this.sort = { col, dir: -this.sort.dir };
        else this.sort = { col, dir: col === "mtime" || col === "size" ? -1 : 1 };
        if (this.results) this.searchSorted = true;
    }

    // ----------------------------------------------------------- selection

    clickRow(i: number, e: { shiftKey: boolean; ctrlKey: boolean }) {
        const id = rid(this.rows[i]);
        const sel = new Set(this.sel);
        if (e.shiftKey && this.anchor && this.index.has(this.anchor)) {
            const a = this.index.get(this.anchor)!;
            const [lo, hi] = a < i ? [a, i] : [i, a];
            if (!e.ctrlKey) sel.clear();
            for (let k = lo; k <= hi; k++) sel.add(rid(this.rows[k]));
        } else if (e.ctrlKey) {
            if (sel.has(id)) sel.delete(id); else sel.add(id);
            this.anchor = id;
        } else {
            sel.clear();
            sel.add(id);
            this.anchor = id;
        }
        this.sel = sel;
        this.focus = id;
    }

    // selectForMenu makes a right-clicked row part of the selection, as
    // Explorer does, so the menu acts on what it was opened on.
    selectForMenu(i: number) {
        const id = rid(this.rows[i]);
        if (!this.sel.has(id)) { this.sel = new Set([id]); this.anchor = id; }
        this.focus = id;
    }

    clearSelection() {
        this.sel = new Set();
        this.focus = null;
    }

    selectAll() {
        this.sel = new Set(this.rows.map(rid));
    }

    setFocus(i: number, extend: boolean, keepSel: boolean) {
        if (!this.rows.length) return;
        i = Math.max(0, Math.min(this.rows.length - 1, i));
        const id = rid(this.rows[i]);
        if (extend && this.anchor && this.index.has(this.anchor)) {
            const a = this.index.get(this.anchor)!;
            const [lo, hi] = a < i ? [a, i] : [i, a];
            const sel = new Set<string>();
            for (let k = lo; k <= hi; k++) sel.add(rid(this.rows[k]));
            this.sel = sel;
        } else if (!keepSel) {
            this.sel = new Set([id]);
            this.anchor = id;
        }
        this.focus = id;
        this.ensureVisible(i);
    }

    ensureVisible(i: number) {
        const l = this.list;
        if (!l) return;
        const top = i * ROW_H, bottom = top + ROW_H;
        if (top < l.scrollTop) l.scrollTop = top;
        else if (bottom > l.scrollTop + l.clientHeight) l.scrollTop = bottom - l.clientHeight;
    }

    listKey(e: KeyboardEvent) {
        // Keys pressed on a control inside the list (the empty state's "Try
        // again") are that control's: Enter used to be swallowed here.
        if (e.target !== e.currentTarget) return;
        const cur = this.focus ? this.index.get(this.focus) ?? -1 : -1;
        const page = this.list ? Math.max(1, Math.floor(this.list.clientHeight / ROW_H) - 1) : 10;
        const move = (to: number) => { e.preventDefault(); this.setFocus(to, e.shiftKey, e.ctrlKey && !e.shiftKey); };
        switch (e.key) {
            case "ArrowDown": return move(cur + 1);
            case "ArrowUp": if (e.altKey) return; return move(cur < 0 ? 0 : cur - 1);
            case "PageDown": return move(cur + page);
            case "PageUp": return move(cur - page);
            case "Home": return move(0);
            case "End": return move(this.rows.length - 1);
            case " ":
                if (e.ctrlKey && cur >= 0) {
                    e.preventDefault();
                    const id = rid(this.rows[cur]);
                    const sel = new Set(this.sel);
                    if (sel.has(id)) sel.delete(id); else sel.add(id);
                    this.sel = sel;
                    this.anchor = id;
                }
                return;
            case "Enter": {
                e.preventDefault();
                if (this.selected.length === 1) this.openRow(this.selected[0]);
                else if (cur >= 0) this.openRow(this.rows[cur]);
                return;
            }
            case "Backspace": e.preventDefault(); this.goUp(); return;
            case "Delete":
                if (this.selected.length === 1 && this.selected[0].kind === "root") {
                    e.preventDefault();
                    this.deleteStored(this.selected[0]);
                }
                return;
            case "Escape":
                if (this.sel.size) { e.preventDefault(); this.sel = new Set(); }
                else if (this.results) { e.preventDefault(); this.clearSearch(); }
                return;
        }
        if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === "a") {
            e.preventDefault();
            this.selectAll();
            return;
        }
        if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === "c") {
            e.preventDefault();
            this.copyPaths();
            return;
        }
        // Type the start of a name to jump to it.
        if (e.key.length === 1 && !e.ctrlKey && !e.altKey && !e.metaKey) {
            const now = Date.now();
            this.typed = now - this.typedAt > 800 ? e.key.toLowerCase() : this.typed + e.key.toLowerCase();
            this.typedAt = now;
            const n = this.rows.length;
            const from = this.typed.length === 1 ? cur + 1 : Math.max(cur, 0);
            for (let k = 0; k < n; k++) {
                const i = (from + k) % n;
                if (this.rows[i].name.toLowerCase().startsWith(this.typed)) { this.setFocus(i, false, false); break; }
            }
        }
    }

    toggleDetails() {
        this.details = !this.details;
        writePref("fx-details", this.details ? "1" : "0");
    }

    // ---------------------------------------------------------------- open

    openRow(r: Row) {
        if (r.kind === "root") { this.navigate({ key: r.key, rel: "" }); return; }
        if (r.kind === "dir") { this.navigate({ key: r.key, rel: r.rel }); return; }
        this.openPreview(r, this.snapOfRow(r));
    }

    // openPreview reads a file from storage for the preview dialog. Closing
    // the dialog cancels the call, which cancels its context in Go and stops
    // restic, instead of leaving it to run out its timeout.
    openPreview(row: Row, snap: string, whenLabel?: string) {
        this.closePreview();
        const call: any = App.FilePreview(row.key, snap, row.rel);
        this.previewCall = call;
        this.preview = { row, snap, whenLabel, data: null, error: "" };
        call.then(
            (data: any) => { if (this.previewCall === call) this.preview = { ...this.preview!, data }; },
            (e: unknown) => { if (this.previewCall === call) this.preview = { ...this.preview!, error: String(e) }; },
        );
    }

    closePreview() {
        this.previewCall?.cancel?.();
        this.previewCall = null;
        this.preview = null;
    }

    showVersions(row: Row) {
        this.closeVersions();
        const call: any = App.FileVersions(row.key, this.snapOfRow(row), row.rel);
        this.versionsCall = call;
        this.versions = { row, data: null, error: "" };
        call.then(
            (data: any) => { if (this.versionsCall === call) this.versions = { ...this.versions!, data }; },
            (e: unknown) => { if (this.versionsCall === call) this.versions = { ...this.versions!, error: String(e) }; },
        );
    }

    closeVersions() {
        this.versionsCall?.cancel?.();
        this.versionsCall = null;
        this.versions = null;
    }

    // snapOfRow is the backup a row was shown from: a search hit's own, else
    // the one on screen, else whichever was chosen for that saved thing.
    snapOfRow(r: Row): string {
        if (r.snap) return r.snap;
        if (this.listing?.key === r.key && this.listing?.snapshotId) return this.listing.snapshotId;
        return this.snapOf.get(r.key) ?? "";
    }

    // localPathOf is where a row was backed up from, when that is known.
    localPathOf(r: Row): string {
        if (r.kind === "root") return (r.root?.paths ?? [])[0] ?? "";
        // Only known for the folder being listed; a search result's own path
        // is worked out when it is opened.
        const v = this.listing;
        if (!v?.local || this.results) return "";
        return `${v.local.replace(/\\$/, "")}\\${r.name}`;
    }

    // --------------------------------------------------------------- menus

    rowMenu(x: number, y: number) {
        const sel = this.selected;
        if (!sel.length) return;
        const one = sel.length === 1 ? sel[0] : null;
        const entries: MenuEntry[] = [];
        if (one?.kind === "root" || one?.kind === "dir") entries.push({ label: "Open", icon: "folder", run: () => this.openRow(one) });
        if (one?.kind === "file" || one?.kind === "link") {
            entries.push({ label: "Preview", icon: "eye", run: () => this.openRow(one) });
            entries.push({ label: "Versions…", icon: "history", hint: "Every backed-up version of this file", run: () => this.showVersions(one) });
        }
        if (this.results && one && one.kind !== "root") {
            entries.push({ label: "Open file location", icon: "folder",
                run: () => this.navigate({ key: one.key, rel: parentOf(one.rel) }, { select: one.name }) });
        }
        if (one?.kind === "root") {
            entries.push({ label: "Older backups…", icon: "clock",
                run: async () => { await this.navigate({ key: one.key, rel: "" }); this.pickBackup(); } });
        }
        entries.push({ sep: true, label: "s1" });
        entries.push({ label: "Save a copy…", icon: "download", hint: "Into a folder you choose", run: () => this.saveSelection() });
        entries.push({ label: "Restore to original location", icon: "putback", hint: "Back where it was backed up from", run: () => this.restoreSelection() });
        entries.push({ sep: true, label: "s2" });
        entries.push({ label: sel.length > 1 ? "Copy original paths" : "Copy original path", icon: "copy", run: () => this.copyPaths() });
        // Last, and set apart, so the pointer never crosses it on the way to
        // anything else.
        if (one?.kind === "root") {
            entries.push({ sep: true, label: "s3" });
            entries.push({ label: "Delete from storage…", icon: "trash", danger: true,
                hint: "Every backup of it, permanently", run: () => this.deleteStored(one) });
        }
        this.menu = { x, y, label: one ? one.name : plural(sel.length, "item"), entries };
    }

    backgroundMenu(x: number, y: number) {
        this.menu = { x, y, label: "Folder", entries: [
            { label: "Refresh", icon: "refresh", run: () => this.refresh(true) },
            { label: "Select all", run: () => this.selectAll(), disabled: !this.rows.length },
            { sep: true, label: "s1" },
            { label: this.details ? "Hide details pane" : "Show details pane", icon: "panel", run: () => this.toggleDetails() },
            ...(this.loc.key ? [{ label: "Choose backup…", icon: "clock", run: () => this.pickBackup() }] : []),
        ] };
    }

    async copyPaths() {
        if (!this.selected.length) return;
        const paths = this.selected.map((r) => this.localPathOf(r) || r.rel).filter(Boolean);
        await copy(paths.join("\r\n"), this.host.toast, paths.length === 1 ? "Path" : plural(paths.length, "path"));
    }

    // pickBackup lists every backup of the saved thing on screen, under the
    // button that names the one shown.
    async pickBackup() {
        const key = this.loc.key;
        if (!key) return;
        let list: any[];
        try {
            list = (await App.FilesBackups(key)) ?? [];
        } catch (e) {
            this.host.toast(`Could not list the backups: ${what(e)}`, "bad");
            return;
        }
        // The button used to do nothing at all here, and looked broken.
        if (!list.length) { this.host.toast("No backups of this are listed", "info"); return; }
        const shown = this.listing?.snapshotId;
        const r = this.asof?.getBoundingClientRect();
        this.menu = {
            x: r?.left ?? 200, y: (r?.bottom ?? 100) + 6, label: "Backups",
            // Escape goes back to the button that opened it, not to the list.
            from: document.activeElement,
            entries: list.map((b) => ({
                id: b.id, checked: b.id === shown,
                label: b.label || ((b.latest ? "Newest — " : "") + b.when),
                hint: [b.bytes ? human(b.bytes) : "", b.files ? plural(b.files, "file") : "", b.ago,
                    b.indexed ? "" : "opens more slowly the first time"].filter(Boolean).join(" · "),
                icon: "clock",
                run: () => {
                    if (b.latest) this.snapOf.delete(key); else this.snapOf.set(key, b.id);
                    this.dropTree(key);
                    this.load({ keepSelection: true }).then(() => this.revealInTree());
                },
            })),
        };
    }

    // -------------------------------------------------------------- search

    // keyMenu opens the row menu for the focused row, under it, for the Menu
    // key and Shift+F10. The browser sends both as a contextmenu event on the
    // list itself, since the rows are never focused, and that used to open
    // the background menu: no way to reach a row's actions without a mouse.
    keyMenu() {
        if (!this.rows.length || !this.list) return;
        const cur = this.focus ? this.index.get(this.focus) ?? -1 : -1;
        const i = cur >= 0 ? cur : 0;
        if (!this.sel.size || cur < 0) this.setFocus(i, false, false);
        const r = this.list.getBoundingClientRect();
        this.rowMenu(r.left + 60, r.top + (i * ROW_H - this.list.scrollTop) + ROW_H);
    }

    async runSearch(q: string, keep = false) {
        q = q.trim();
        this.query = q;
        if (!q) { this.clearSearch(); return; }
        const t = ++this.token;
        const key = this.results ? this.results.scopeKey : this.loc.key;
        const snap = key ? (this.listing?.key === key ? this.listing?.snapshotId ?? "" : this.snapOf.get(key) ?? "") : "";
        // A slow search shows the same busy state as a slow folder, and a
        // failed one says so: it used to leave the old folder up in silence.
        const slow = window.setTimeout(() => { if (t === this.token) this.busy = true; }, 160);
        let r: any;
        try {
            r = await App.FilesSearch(q, key, snap);
        } catch (e) {
            if (t === this.token) this.host.toast(`Search failed: ${what(e)}`, "bad");
            return;
        } finally {
            clearTimeout(slow);
            if (t === this.token) this.busy = false;
        }
        if (t !== this.token) return;
        r.scopeKey = key;
        this.results = r;
        this.raw = (r.hits ?? []).map((h: any): Row => ({
            name: h.name, kind: h.kind, size: h.size, files: h.kind === "dir" ? h.files : -1, mtime: h.mtime,
            hasDirs: false, key: h.key, rel: h.rel, group: h.group, snap: h.snapshotId,
        }));
        if (!keep) {
            this.searchSorted = false;
            this.sel = new Set();
            this.focus = this.anchor = null;
            if (this.list) this.list.scrollTop = 0;
        } else {
            this.sel = new Set([...this.sel].filter((id) => this.index.has(id)));
        }
    }

    clearSearch() {
        this.query = this.searchText = "";
        const had = !!this.results;
        this.results = null;
        // A search still on its way must not land after this: with no
        // results on screen yet there is no load to supersede it, so the
        // token moves on its own.
        if (had) this.load({ keepSelection: false });
        else { ++this.token; this.busy = false; }
    }

    // ---------------------------------------------------------------- tree

    nodes = $derived.by((): TNode[] => {
        const out: TNode[] = [{ id: TOP, key: "", rel: "", name: "Storage", depth: 0, kids: true, kind: "top" }];
        if (!this.open.has(TOP)) return out;
        const walk = (key: string, rel: string, depth: number) => {
            for (const k of this.kids.get(rid({ key, rel })) ?? []) {
                const krel = join(rel, k.name);
                const id = rid({ key, rel: krel });
                out.push({ id, key, rel: krel, name: k.name, depth, kids: k.hasDirs, kind: "dir" });
                if (this.open.has(id)) walk(key, krel, depth + 1);
            }
        };
        for (const r of this.roots?.roots ?? []) {
            const id = rid({ key: r.key, rel: "" });
            out.push({ id, key: r.key, rel: "", name: r.name, depth: 1, kids: true, kind: "root", root: r });
            if (this.open.has(id)) walk(r.key, "", 2);
        }
        return out;
    });

    dropTree(key: string) {
        this.treeGen.set(key, (this.treeGen.get(key) ?? 0) + 1);
        for (const id of [...this.loadingKids]) if (id.startsWith(`${key}\u0000`)) this.loadingKids.delete(id);
        for (const id of [...this.kids.keys()]) if (id.startsWith(`${key}\u0000`)) this.kids.delete(id);
        for (const id of [...this.failed.keys()]) if (id.startsWith(`${key}\u0000`)) this.failed.delete(id);
    }

    openNode(n: TNode) {
        if (n.kind === "top") this.navigate({ key: "", rel: "" });
        else this.navigate({ key: n.key, rel: n.rel });
    }

    async toggleNode(n: TNode) {
        if (this.open.has(n.id)) { this.open.delete(n.id); return; }
        this.open.add(n.id);
        if (n.kind === "top") return;
        await this.loadKids(n.key, n.rel);
        // Opened on purpose, so a failure is said out loud: the hover text
        // reached no one using the keyboard or a screen reader.
        const why = this.failed.get(n.id);
        if (why) this.host.toast(`${n.name}: its folders could not be listed. ${why}`, "bad");
    }

    // loadKids lists a folder's subfolders for the tree.
    //
    // A failure is remembered only as a failure: the node is closed again,
    // says why on hover, and opening it tries again. Cached as an empty
    // listing, a folder that could not be read looked as though it had no
    // subfolders and was never asked again.
    async loadKids(key: string, rel: string) {
        const id = rid({ key, rel });
        if (this.kids.has(id) || this.loadingKids.has(id)) return;
        this.loadingKids.add(id);
        const gen = this.treeGen.get(key) ?? 0;
        const current = () => (this.treeGen.get(key) ?? 0) === gen;
        let failed = "";
        try {
            const r: any = await App.FilesFolders(key, this.snapOf.get(key) ?? "", rel);
            if (!current()) return; // another backup was picked meanwhile
            if (r?.error) failed = r.error;
            else this.kids.set(id, r?.folders ?? []);
        } catch (e) {
            if (!current()) return;
            failed = what(e);
        } finally {
            if (current()) this.loadingKids.delete(id);
        }
        if (failed) {
            this.failed.set(id, failed);
            this.open.delete(id);
        } else {
            this.failed.delete(id);
        }
    }

    // revealInTree opens the tree down to where you are, the way Explorer
    // keeps the current folder visible in its navigation pane.
    async revealInTree() {
        if (this.results) return;
        const { key, rel } = this.loc;
        this.open.add(TOP);
        if (!key) return;
        // The saved thing, each folder on the way down, and the folder you
        // are in, so its own subfolders show beneath it.
        const parts = rel ? rel.split("/") : [];
        const chain = [""];
        for (let i = 1; i <= parts.length; i++) chain.push(parts.slice(0, i).join("/"));
        for (const r of chain) {
            this.open.add(rid({ key, rel: r }));
            await this.loadKids(key, r);
            if (key !== this.loc.key) return; // moved on meanwhile
            // A level that could not be listed has nothing to open beneath it.
            if (!this.kids.has(rid({ key, rel: r }))) break;
        }
    }

    // -------------------------------------------------------------- events

    // onIndex is progress on indexing one saved thing's newest backup.
    onIndex(st: any) {
        if (!st?.key || !this.roots) return;
        this.roots = { ...this.roots, roots: (this.roots.roots ?? []).map((r: any) => (r.key === st.key ? { ...r, index: st } : r)) };
        if (!this.host.active()) return;
        const v = this.listing;
        if (this.loc.key !== st.key || !v || v.build?.snapshotId !== st.snapshotId) return;
        this.listing = { ...v, build: st };
        if (st.state === "ready") {
            // The index being waited for has arrived: read the folder again
            // from it, keeping your place, and let the tree pick up real
            // folder information.
            this.dropTree(st.key);
            this.load({ keepSelection: true }).then(() => this.revealInTree());
        }
    }

    // onRoots is the list of saved things changing.
    async onRoots() {
        if (!this.host.active()) return;
        const r: any = await App.FilesRoots();
        this.roots = r;
        if (this.loc.key && r.loaded && !r.saved && !this.rootOf(this.loc.key)) {
            this.host.toast("What you were looking at is no longer in storage.", "bad");
            this.navigate({ key: "", rel: "" }, { push: false });
            return;
        }
        if (!this.loc.key && !this.results) await this.load({ keepSelection: true });
    }

    // ------------------------------------------------------------- restore

    private selectionTarget(): { key: string; snap: string; rels: string[]; label: string } | null {
        const sel = this.selected;
        if (!sel.length) return null;
        const key = sel[0].key;
        if (sel.some((r) => r.key !== key)) {
            this.host.toast("Choose items from one place at a time.", "bad");
            return null;
        }
        return { key, snap: this.snapOfRow(sel[0]), rels: sel.map((r) => r.rel),
            label: sel.length === 1 ? sel[0].name : plural(sel.length, "item") };
    }

    saveSelection() {
        const t = this.selectionTarget();
        if (t) this.saveItems(t.key, t.snap, t.rels);
    }

    restoreSelection() {
        const t = this.selectionTarget();
        if (t) this.restoreItems(t.key, t.snap, t.rels, t.label);
    }

    saveItems(key: string, snap: string, rels: string[]) {
        this.host.start(() => App.FilesSaveTo(key, snap, rels));
    }

    // restoreItems puts things back where they came from, after saying
    // exactly what that will do.
    async restoreItems(key: string, snap: string, rels: string[], label: string) {
        await this.host.restoreInPlace({ key, snap, rels, label });
    }

    // deleteStored removes one saved thing from storage: every backup
    // of it. This is the only place that can do it for something no longer
    // set up to be backed up: a removed source is listed nowhere else, so its
    // backups would otherwise sit in storage for ever.
    //
    // The backups named in the confirmation are the ones deleted: the list is
    // fetched fresh, shown, and the same IDs are passed on, so a backup made
    // in the meantime is never swept up in it. What it knew of an archive is
    // passed on as well, since one can end in the meantime.
    private counting = false;
    async deleteStored(r: Row) {
        const h = this.host;
        if (this.counting) { h.toast("Still looking for the last one…", "info"); return; }
        this.counting = true;
        let p: any;
        try {
            p = await h.during(`Looking for ${r.name} in storage…`, App.PreviewDeleteStored(r.key));
        } catch (e) {
            await h.say("Could not read what is stored", what(e));
            return;
        } finally {
            this.counting = false;
        }
        if (!h.active()) return; // somebody has moved on, and it is no question for another page
        if (p?.error) { await h.say("Could not read what is stored", p.error); return; }
        if (p?.blocker) { await h.say(`Nothing to delete for ${r.name}`, p.blocker); return; }

        const size = p.bytes ? ` (${human(p.bytes)})` : "";
        const span = p.count > 1 ? `\nOldest ${p.oldest}, newest ${p.newest}.` : `\nMade ${p.newest}.`;
        const head = `${plural(p.count, "backup")}${size} in “${p.repo}” will be permanently deleted.${span}${p.finishes ? `\n\n${p.finishes}` : ""}`;
        // Two different acts under one label: with the files still on disk
        // this throws away the backup; without them it throws away the data.
        // Which of the two it is can't always be seen from here: not for
        // another PC's, nor for a folder that can't be read. The row may have
        // the storage in its name, and both questions say it anyway.
        const ok = p.lastCopy
            ? await h.askTyped(`Permanently delete ${p.name}?`,
                `${head}\n\n${p.why}. ${p.unsure ? "This can't be undone."
                    : "Deleting this destroys it: there is no other copy and no undo."}`,
                p.name, "Delete permanently")
            : await h.ask(`Delete ${p.name} from “${p.repo}”?`,
                `${head}\n\n${whatStays(p)}${p.again ? `\n\n${p.again}` : ""}`, "Delete from storage", true);
        if (!ok) return;
        h.start(() => App.StartDeleteStored(r.key, p.snapshotIds, p.archivedAs ?? "", !!p.lastCopy));
    }
}
