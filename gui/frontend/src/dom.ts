// Formatting shared by every screen.

export function human(n: number): string {
    if (!n || n < 0) return "0\u00a0B";
    if (n < 1000) return `${n}\u00a0B`;
    const units = ["KiB", "MiB", "GiB", "TiB", "PiB"];
    let v = n / 1024, i = 0;
    // Up a unit from 1,000, not 1,024: "1024 GiB" reads as a typo for 1 TiB.
    while (v >= 1000 && i < units.length - 1) { v /= 1024; i++; }
    // A non-breaking space, so a wrapped line never leaves the unit alone.
    return `${v < 10 ? v.toFixed(1) : Math.round(v)}\u00a0${units[i]}`;
}

// stamp is a moment as the screens show it: "12 Oct, 14:07", with the year only
// when it is not this one. One format everywhere, matching what the backend
// writes, rather than the locale's "10/12/2026, 2:07:49 PM" in one table and
// "12 Oct 2026, 14:07" in the next.
const MONTHS = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];
export function stamp(t: string | number | Date): string {
    const d = t instanceof Date ? t : new Date(t);
    if (isNaN(d.getTime())) return "";
    const hm = `${String(d.getHours()).padStart(2, "0")}:${String(d.getMinutes()).padStart(2, "0")}`;
    const year = d.getFullYear() === new Date().getFullYear() ? "" : ` ${d.getFullYear()}`;
    return `${d.getDate()} ${MONTHS[d.getMonth()]}${year}, ${hm}`;
}
// day is stamp without the time, for what the hour of says nothing.
export const day = (t: string | number | Date): string => stamp(t).split(",")[0];

// collapseRuns folds repeats of the same failure into one row. A source that
// fails every half hour for the same reason is one problem, and a page of
// identical red rows buried everything else in Activity. Successes are never
// folded — each one has its own size and speed worth seeing — and a run with
// a different outcome breaks the sequence, so nothing is hidden across a change.
// What goes to two storages is two of them: the one can fail while the other works.
export type RunGroup = { run: any; count: number; oldest: any };
export function collapseRuns(runs: any[]): RunGroup[] {
    const out: RunGroup[] = [];
    const open = new Map<string, RunGroup>();
    for (const r of runs) { // newest first
        const who = `${r.action}|${r.sourceId || r.sourceName}|${r.repo ?? ""}`;
        const g = open.get(who);
        if (g && r.outcome !== "success" && r.outcome === g.run.outcome && (r.error ?? "") === (g.run.error ?? "")) {
            g.count++;
            g.oldest = r;
            continue;
        }
        const ng: RunGroup = { run: r, count: 1, oldest: r };
        out.push(ng);
        open.set(who, ng);
    }
    return out;
}
