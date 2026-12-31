// Where folders are backed up to: the words that every page has for it, and the question
// that changes it, for a category in Settings and for one folder in Folders.
//
// The usual rule for what can't be replaced is three copies, on two devices, one of them
// away from home. So a folder can go to more than one storage, and wherever some storage is
// named, what keeps it from being one copy more is said beside it: whose it is, and what
// else is on the same device.

import { listed, plural, sentence } from "./format";
import type { Check } from "./shell/shell.svelte";

// Goes is one of the storages that something goes to, and Target one that it could go to:
// GoesTo in gui/app.go, and Target in gui/copies.go. absent is the drive it is on, while that
// isn't plugged in, damaged is storage in which something turned out to be damaged, in a
// check or when it was to come back, and stopped that whoever lent it lets nothing more in.
export type Goes = { repo: string; lentBy?: string; stopped?: boolean; takenBack?: boolean; with?: string; absent?: string };
export type Target = { repo: string; where: string; lentBy?: string; stopped?: boolean; away: boolean; with: string[]; absent?: string; damaged?: boolean };

// quoted is storages by their names, for a sentence: “BACKUP” and “personal”.
export const quoted = (names: string[]): string => listed(names.map((n) => `“${n}”`));
export const named = (to: { repo: string }[]): string => quoted(to.map((g) => g.repo));

// usable leaves out what was taken back, where nothing goes any more, and allGone is that
// nothing else is left.
export const usable = <T extends Goes>(to?: T[] | null): T[] => (to ?? []).filter((g) => g.repo && !g.takenBack);
export const allGone = (to?: Goes[] | null): boolean => !!to?.length && to.every((g) => g.takenBack);

// unplugged says which storage is on a drive that isn't there, and what a list has of it:
// what it had the last time, or nothing.
export function unplugged(names: string[], kept = true): string {
    if (!names.length) return "";
    const one = names.length === 1;
    return kept
        ? `${quoted(names)} ${one ? "isn't" : "aren't"} plugged in. What is listed of ${one ? "it is what it" : "them is what they"} had the last time ${one ? "it was" : "they were"}.`
        : `${quoted(names)} ${one ? "isn't" : "aren't"} plugged in, so what ${one ? "it has" : "they have"} is missing here.`;
}

// plugIn says which drive a folder has to wait for before its space can be freed. Nothing is
// deleted from this PC until every storage it goes to has all of it.
export function plugIn(to?: Goes[] | null): string {
    const away = usable(to).filter((g) => g.absent);
    return away.length ? `${named(away)} ${away.length === 1 ? "has" : "have"} to be plugged in for that` : "";
}

// tookBack says who has taken back what of it.
export const tookBack = (to?: Goes[] | null): string =>
    listed((to ?? []).filter((g) => g.takenBack).map((g) => `${g.lentBy} has taken back “${g.repo}”`));

// stoppedBy says who lets nothing more into what of it.
export const stoppedBy = (to?: Goes[] | null): string =>
    listed((to ?? []).filter((g) => g.stopped).map((g) => `${g.lentBy} has stopped “${g.repo}”`));

// onlyCopy is said before a folder's space is freed, which leaves the copies in storage and
// no other. In somebody else's storage one is not even one's own to look after.
export function onlyCopy(to: Goes[]): string {
    const one = to[0];
    if (to.length < 2) {
        return one?.lentBy
            ? `The copy in “${one.repo}” is then the only one, and that storage belongs to ${one.lentBy}. It can break, and `
                + `${one.lentBy} can delete what is in it. Keep another copy of anything you can't replace.`
            : `The copy in ${one ? `“${one.repo}”` : "your storage"} is then the only one, unless you keep another. `
                + "Do that for anything you can't replace.";
    }
    const together = to.filter((g) => g.with);
    return [
        `The copies in ${named(to)} are then the only ones.`,
        ...together.map((g) => `“${g.repo}” is on the same device as “${g.with}”, so whatever happens to one happens to both.`),
        ...to.filter((g) => g.lentBy).map((g) => `“${g.repo}” belongs to ${g.lentBy}, who can delete what is in it.`),
        to.length - together.length < 3 ? "The usual rule for what you can't replace is three copies." : "",
    ].filter(Boolean).join(" ");
}

// about is what there is to know of storage before a folder is sent there.
function about(t: Target): string {
    const all = [`${t.away ? "Away from home" : "At home"}: ${t.where}.`];
    // restic goes by its list of what is there already, and sends none of that again.
    if (t.damaged) all.push("Some of what is stored there is damaged, so what is backed up there now may not come back either.");
    if (t.absent) all.push(`${sentence(t.absent)} isn't plugged in now, and what goes there waits until it is.`);
    if (t.with.length) all.push(`On the same device as ${quoted(t.with)}, so a fault there takes ${t.with.length === 1 ? "both" : "them all"}.`);
    if (t.lentBy) all.push(`It belongs to ${t.lentBy}. Don't keep the only copy of anything important there.`);
    if (t.stopped) all.push(`${t.lentBy} has stopped it, so nothing more can be stored there for now.`);
    return all.join(" ");
}

type Asks = {
    askChecks(title: string, body: string, options: Check[], okLabel: string, check?: (ticked: string[]) => string): Promise<string[] | null>;
};

// askWhere asks where something is backed up to. It resolves to the storages it is to go
// to, or to null when that is no change. None is no answer: whatever is not to be backed
// up is switched off in Folders, and says there that it is.
export async function askWhere(host: Asks, title: string, body: string, targets: Target[], now: string[]): Promise<string[] | null> {
    const ticked = await host.askChecks(title, body,
        targets.map((t) => ({ value: t.repo, label: t.repo, checked: now.includes(t.repo), hint: about(t) })),
        "Save", (some) => (some.length ? "" : "Choose at least one storage."));
    return !ticked || sameAs(ticked, now) ? null : ticked;
}

// sameAs is whether two lists name the same storage, in whatever order.
export const sameAs = (a: string[], b: string[]): boolean => a.length === b.length && a.every((n) => b.includes(n));

// Copy is what CopyView in gui/app.go says of one of a folder's backups.
export type Copy = Goes & {
    lastRun: string; lastOk: boolean; neverRun: boolean; unread?: boolean; deleted?: boolean; leftBehind?: boolean;
    vanished?: boolean; overdue: boolean; lastError?: string; lastSuccess?: string; partial: boolean; skipped?: number; damaged?: boolean;
};
type Tone = "" | "warn" | "bad";

// HURT goes on from the name of storage in which something is damaged. Which files that is
// nobody knows, so it is said of every folder that is in there.
const HURT = "Some of what is stored there is damaged.";

// NOT_HERE is said of backups that turned out to be gone: another PC with the same storage
// can delete them, or whoever sets a NAS back to what it was a week ago.
export const NOT_HERE = "Spareshelf on this PC didn't delete them";

// whyNone goes on from "its backups", of a folder that has none left: somebody deleted them here,
// or its storage is somewhere else now and they stayed behind.
export const whyNone = (s: { leftBehind?: boolean }): string =>
    s.leftBehind ? "didn't come along when the storage moved" : "were deleted from storage";

// voided is a folder that has no backup left for that.
export const voided = (s: { vanished?: boolean; lastOk: boolean; lastSuccess?: string }): boolean =>
    !!s.vanished && !s.lastOk && (!s.lastSuccess || s.lastSuccess === "never");

// standing is how the backup in one storage stands, in a sentence that goes on from the
// storage's name. tone is what it asks of anybody: nothing, for a drive that is in a drawer
// with a good backup on it, and for a first backup that is still to come.
export function standing(c: Copy): { text: string; tone: Tone } {
    if (c.takenBack) return { text: `${c.lentBy} has taken it back, and the backups in it are deleted.`, tone: "" };
    const [text, tone] = lastOne(c);
    return {
        text: [text, c.absent && `${sentence(c.absent)} isn't plugged in.`, c.damaged && HURT,
            c.stopped && `${c.lentBy} has stopped it, so nothing more is backed up there for now.`].filter(Boolean).join(" "),
        tone: c.damaged ? "bad" : c.stopped ? tone || "warn" : tone,
    };
}
function lastOne(c: Copy): [string, Tone] {
    const last = c.lastSuccess && c.lastSuccess !== "never" ? c.lastSuccess : c.lastOk ? c.lastRun : "";
    if (!c.neverRun && !c.lastOk) {
        return [`the last backup failed${last ? `, and the newest there is from ${last}` : c.deleted ? ", and there is no other any more" : ", and none has worked yet"}.`, "bad"];
    }
    if (c.vanished) {
        return last ? [`the newest backups are gone from there, and ${NOT_HERE}. The last one left is from ${last}.`, "warn"]
            : [`its backups are gone from there, and ${NOT_HERE}.`, "bad"];
    }
    if (c.neverRun) {
        return [c.unread ? "Spareshelf hasn't looked yet whether there is a backup in it."
            : c.leftBehind ? "its backups didn't come along when that moved."
            : c.deleted ? "its backups there were deleted." : "not backed up there yet.", ""];
    }
    if (c.overdue) return [`the newest there is from ${last}, which is longer ago than its schedule allows.`, "warn"];
    if (c.partial) return [`last backed up ${last}, with ${c.skipped ? plural(c.skipped, "item") : "some of it"} left out.`, "warn"];
    return [`last backed up ${last}.`, ""];
}

// storedHint is what there is to know of a storage that has backups of a folder (StoredIn in
// gui/files_api.go), where one of several is to be chosen.
export function storedHint(st: any): string {
    return [
        `The newest is from ${st.when}, ${st.ago}.`,
        st.absent ? `${sentence(st.absent)} isn't plugged in.` : st.unread ? "It couldn't be read just now." : "",
        st.damaged ? HURT : "",
        st.former ? "The folder isn't backed up there any more." : "",
        st.lentBy ? `It belongs to ${st.lentBy}.` : "",
    ].filter(Boolean).join(" ");
}

// notPutBack says what a repair could not put back (history.Missing), and what may still bring
// a copy of it. The first of these stands by itself where there is no room for all.
export function notPutBack(l: any): string[] {
    const one = l.unasked?.length === 1, it = l.folders === 1;
    const whole = l.folderIn?.length ? `, but ${quoted(l.folderIn)} ${l.folderIn.length === 1 ? "has" : "have"} ${it ? "it" : "some of them"} whole` : "";
    return [
        l.files ? `No copy was found of ${plural(l.files, "file")}.` : "",
        l.folders ? `What was in ${plural(l.folders, "folder")} can't be read there any more${whole}.` : "",
        l.backups ? `${plural(l.backups, "backup")} can't be read at all.` : "",
        l.refused ? `This PC could not read or write a copy of ${l.refused === 1 && l.refusedNames?.length ? `“${l.refusedNames[0].split(/[\\/]/).pop()}”` : plural(l.refused, "file")}: `
            + `${sentence(l.refusedWhy)}. Close what has ${l.refused === 1 ? "it" : "them"} `
            + `open, or have your virus scanner leave ${l.refused === 1 ? "it" : "them"} alone, and repair again.` : "",
        l.unasked?.length ? `${quoted(l.unasked)} could not be asked. Connect ${one ? "it" : "them"} and repair again.` : "",
        l.noRoomHere ? `${plural(l.noRoomHere, "file")} ${l.noRoomHere === 1 ? "has a copy" : "have copies"} that this PC has no room for on the way. `
            + "Make some and repair again." : "",
    ].filter(Boolean);
}

// asOfOlder is what an archived folder comes back from once its archive is deleted, if that is
// an older backup.
export const asOfOlder = (p: any): string => p.older
    ? `${p.name} comes back from the backup of ${p.older} then, without what was added or changed after that.` : "";

// whatStays says of a delete that isn't of the last copy (DeletePreview in gui/delete.go)
// where the files still are: on this disk, or in other storage that has them as they were last.
export function whatStays(p: any): string {
    // Only some of the backups go.
    if (p.stay && !p.notHere) return "The files on this disk stay as they are.";
    if (p.stay && !p.elsewhere?.length) {
        const keeps = p.stay === 1 ? "The backup that stays keeps" : "The backups that stay keep";
        return `The files aren't on this disk any more. ${asOfOlder(p) || `${keeps} what is in ${p.stay === 1 ? "it" : "them"}.`}`;
    }
    if (!p.elsewhere?.length) {
        return "The files stay on this disk — this deletes the backup of them, so nothing could be restored from there any more.";
    }
    return `The files aren't on this disk any more, but ${quoted(p.elsewhere)} ${p.elsewhere.length === 1 ? "has" : "have"} them as well, `
        + "and that stays.";
}
