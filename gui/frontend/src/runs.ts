// What a run was and how it ended, in words, shared by the Dashboard's recent
// activity and the Activity screen so the two never disagree.

import { plural, sentence } from "./format";

// The log's own words, where people use others.
const ACTION_WORDS: Record<string, string> = { offload: "archive", prune: "cleanup" };

// runAction is what a run did, in a word: "backup", "archive". Of backups that stayed behind
// when their storage moved, nobody deleted any.
export const runAction = (r: any): string => (behind(r) ? "move" : ACTION_WORDS[r.action] ?? r.action);

// Two deletions took no folder's backups but a whole space. One was given away here and
// is taken back. The other was somebody else's all along, and whoever it belongs to did
// that: here it was only found out.
const tookBack = (r: any) => r.action === "delete" && (r.sourceId ?? "").startsWith("space:");
const lost = (r: any) => r.action === "delete" && (r.sourceId ?? "").startsWith("repo:");
// A folder's backups can be found to be gone as well: another PC deletes them, or a NAS is
// set back to what it was a week ago.
const gone = (r: any) => r.action === "delete" && !!r.found;
// And they stay behind when storage is moved, in a copy that was made before them.
const behind = (r: any) => r.action === "delete" && !!r.leftBehind;

// noticed is what is no work that anything did, but news about a folder's backups.
export const noticed = (r: any): boolean => gone(r) || behind(r);

// runName tells runs of different kinds apart: "Photos" is its backup, and any other says
// what it was, "Check: personal".
export function runName(r: any): string {
    const of = r.sourceName || "Everything";
    return r.action === "backup" || lost(r) || noticed(r) ? of : `${tookBack(r) ? "Take back" : sentence(runAction(r))}: ${of}`;
}

// runWhere is the storage that a run put something into or got it from, for a list with runs
// in more than one (manyPlaces): two backups of a folder look the same without. What a check
// is named after is the storage already.
const WAYS: Record<string, string> = { backup: "to", offload: "to", restore: "from", delete: "from" };
export const runWhere = (r: any): string =>
    WAYS[r.action] && r.repo && !tookBack(r) && !lost(r) ? `${behind(r) ? "in" : WAYS[r.action]} “${r.repo}”` : "";
export const manyPlaces = (runs: any[]): boolean => new Set(runs.map((r) => r.repo).filter(Boolean)).size > 1;

// runTitle is the same as a heading.
export function runTitle(r: any): string {
    if (lost(r)) return `${r.sourceName} was taken back`;
    if (tookBack(r)) return `Taking back ${r.sourceName}`;
    if (noticed(r)) return `${r.emptied ? "The backups" : "The newest backups"} of ${r.sourceName} ${behind(r) ? "didn't come along" : "are gone"}`;
    return sentence(runAction(r)) + (r.sourceName ? ` of ${r.sourceName}` : "");
}

// runBytes is how much went through a run, or, of one that only deletes, how much went.
// 0 is one that has no size to tell.
export const runBytes = (r: any): number => r.unchanged ? 0 : r.bytesStored || r.bytesTotal || r.bytesFreed || 0;

// runFreed is what a run made room for, and where: an archive on this PC, and a space that
// was taken back where it was.
export const runFreed = (r: any): string => (tookBack(r) ? "Deleted" : "Freed here");

// runSaid is what the text is that a run left behind.
export function runSaid(r: any): string {
    if (lost(r) || behind(r) || r.found) return "What happened";
    return r.outcome === "cancelled" || r.interrupted ? "Why it stopped" : r.outcome === "failed" ? "What went wrong" : "What it reported";
}

// outcomeTone is the colour of a run's outcome. A cancel is grey: someone
// chose it, so it is neither a success nor something to worry about.
export function outcomeTone(outcome: string): string {
    switch (outcome) {
        case "success": return "ok";
        case "partial": return "warn";
        case "cancelled": case "skipped": return "muted";
        default: return "bad";
    }
}

// runOutcome is the pill a run gets. A scheduled backup that found nothing
// changed and so never ran restic says so, rather than posing as a backup of 0 B.
// note is said under the pill: as a tooltip, the keyboard and screen readers
// never reached it.
// Pills are labels, so sentence case, and in words people use: the log's
// "success" is a state, not something a run did.
const OUTCOME_WORDS: Record<string, string> = {
    success: "Succeeded", partial: "Partly done", failed: "Failed", cancelled: "Cancelled", running: "Running",
};

export function runOutcome(r: any): { text: string; tone: string; note?: string } {
    // To whoever had their backups there it was no success.
    if (lost(r)) return { text: "Taken back", tone: "bad" };
    if (gone(r)) return { text: "Gone from storage", tone: r.emptied ? "bad" : "warn" };
    if (behind(r)) return { text: "Left behind", tone: "warn" };
    // No run of this PC: it was set up in the place of another, and came upon that one's. Or
    // one that was gone is back, which it says itself.
    if (r.found) return { text: "Found in storage", tone: "muted", note: r.error ? undefined : "from before this PC kept a record" };
    if (r.unchanged) {
        return { text: "Unchanged", tone: "muted", note: "nothing new to store" };
    }
    // Stopped by Spareshelf quitting, or the PC sleeping or going off: not done, not
    // failed, and due again. An archive or a deletion waits for somebody to ask.
    if (r.interrupted) {
        return { text: "Interrupted", tone: "muted", note: ["backup", "check", "prune"].includes(r.action) ? "runs again" : undefined };
    }
    // A prune deletes backups on its own once a month, so it says how many. What a run that
    // went well has to say besides is among its details, where nobody looks for nothing.
    const said = r.outcome === "success" ? (r.warnings?.length ?? 0) : 0;
    return { text: OUTCOME_WORDS[r.outcome] ?? r.outcome, tone: outcomeTone(r.outcome),
        note: r.removed ? `${plural(r.removed, "old backup")} removed` : said ? plural(said, "warning") : undefined };
}

// runKey tells one run from every other.
export function runKey(r: any): string {
    return [r.started, r.action, r.sourceId ?? "", r.repo ?? "", r.snapshotId ?? ""].join("|");
}

// runRate is a run's upload rate, or "—". Below a megabyte the transfer is
// over before a rate means anything, and "0 Mbit/s" read as a stalled link.
export function runRate(r: any): string {
    const secs = (r.duration ?? 0) / 1e9;
    const mbit = secs > 0 && r.bytesStored ? (r.bytesStored * 8) / 1e6 / secs : 0;
    return mbit >= 1 && r.bytesStored >= 1 << 20 ? `${Math.round(mbit)} Mbit/s` : "—";
}
