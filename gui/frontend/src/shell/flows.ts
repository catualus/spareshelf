import { App } from "../../bindings/github.com/catualus/spareshelf/gui";
import { human } from "../dom";
import { count, isAre, listed, plural, sentence } from "../format";
import { openFilesAt } from "../screens/files/mount";
import { GOES_FROM_ONEDRIVE, onlineToo, WINDOWS_FILES_GO } from "../screens/sources/skips";
import { asOfOlder, named, onlyCopy, quoted, storedHint, whatStays } from "../where";
import type { Choice, Shell } from "./shell.svelte";

// Flows more than one screen starts: reviewing what a source stores,
// archiving it, deleting what is stored, opening the Files screen on
// something another screen is showing, putting things back where they came
// from, and choosing a schedule.

// scheduleWords mirrors schedule.Describe for the few values the UI offers.
// The authoritative rendering is the Go one, which is what rows display; this
// is only for describing a category's default inside the add dialog.
export function scheduleWords(v: string): string {
    if (!v || v === "manual") return "manual";
    if (v.includes(":")) return `daily at ${v}`;
    if (v === "1h") return "hourly";
    if (v.endsWith("h")) return `every ${v.slice(0, -1)} hours`;
    return `every ${v.slice(0, -1)} min`;
}

// ------------------------------------------------------------- schedules

// The schedules most sources want, offered first. Anything else is typed in.
const SCHEDULES: Choice[] = [
    { value: "15m", label: "Every 15 minutes", hint: "for work in progress" },
    { value: "1h", label: "Hourly", hint: "recommended — an hour is the most you can lose" },
    { value: "6h", label: "Every 6 hours" },
    { value: "04:00", label: "Daily at 04:00", hint: "for large folders that rarely change" },
];
const INHERIT = "\u0001inherit";
const AT_TIME = "\u0001at";
const EVERY = "\u0001every";

// readTime reads a time of day as the schedule stores it, "HH:MM", or says
// what is wrong with it.
export function readTime(v: string): { value: string; error: string } {
    const m = /^(\d{1,2})[:.](\d{2})$/.exec(v.trim());
    if (!m) return { value: "", error: v.trim() ? `“${v.trim()}” is not a time. Use the 24-hour clock, as in 02:30 or 18:00.` : "Enter a time, as in 02:30." };
    const h = Number(m[1]), min = Number(m[2]);
    if (h > 23 || min > 59) return { value: "", error: `“${v.trim()}” is not a time of day. Hours go up to 23 and minutes up to 59.` };
    return { value: `${String(h).padStart(2, "0")}:${m[2]}`, error: "" };
}

// readInterval reads "30m", "2h", "90 min" or "1.5 hours" as the schedule
// stores an interval, in whole minutes or whole hours. The floor is the Go
// side's MinInterval; the ceiling is a month, past which "daily at" is meant.
export function readInterval(v: string): { value: string; error: string } {
    const t = v.trim().toLowerCase();
    const m = /^(\d+(?:\.\d+)?)\s*(m|mins?|minutes?|h|hrs?|hours?)$/.exec(t);
    if (!m) return { value: "", error: t ? `“${v.trim()}” is not an interval. Write a number and a unit, as in 30m, 2h or 90 min.` : "Enter an interval, as in 30m or 2h." };
    const minutes = Number(m[1]) * (m[2].startsWith("h") ? 60 : 1);
    if (!Number.isInteger(minutes)) return { value: "", error: "Use whole minutes, as in 90m rather than 1.25h." };
    if (minutes < 5) return { value: "", error: "Every 5 minutes is the most often a folder can be backed up." };
    if (minutes > 30 * 24 * 60) return { value: "", error: "That is longer than a month. Use “Daily at…”, or Manual." };
    return { value: minutes % 60 === 0 ? `${minutes / 60}h` : `${minutes}m`, error: "" };
}

// scheduleKnown is whether a schedule is one of the offered presets.
const scheduleKnown = (v: string) => SCHEDULES.some((o) => o.value === v);

export type SchedulePick = {
    title: string;
    body: string;
    // current is the schedule as stored: "" when it inherits (a source),
    // "manual", an interval or a time of day.
    current: string;
    // inherit, for a source, is its category's schedule in words: offered as
    // the way back to it. A category has nothing to inherit from.
    inherit?: string;
};

// --------------------------------------------------------------- restore

// What to do with a file that is on disk and differs from the backup.
const CONFLICTS: Choice[] = [
    { value: "keep-both", label: "Keep both",
        hint: "The backed-up version is saved beside the current one, with “(from backup …)” in its name." },
    { value: "replace", label: "Replace them with the backed-up version",
        hint: "What is on disk now is overwritten." },
    { value: "skip", label: "Skip them", hint: "Only files missing from disk are brought back." },
];
const NEWER: Choice = { value: "newer", label: "Keep whichever is newer",
    hint: "A file changed since it was archived stays as it is; an older one is replaced by the archived copy." };

export type RestoreAsk = {
    // The saved thing in Files, the backup in it, and what in it to put back
    // ("" is all of it).
    key: string;
    snap: string;
    rels: string[];
    // label names what is restored, in the question, and from the storage it comes
    // from, where there was more than one to choose from. note is what there is to
    // know of that storage first.
    label: string;
    from?: string;
    note?: string;
    // items: things chosen in Files. version: a whole backup, gone back to on
    // purpose. archive: an archived source coming home, where a file on disk
    // that is newer is kept unless asked otherwise.
    mode?: "items" | "version" | "archive";
    // start queues the restore with the answer for files that differ. It is
    // FilesPutBack unless said otherwise. compared is when what is on disk was looked at.
    start?: (conflict: string, compared: number) => Promise<string>;
};

export function flows(shell: Shell) {
    const { ask, say, askChoice, askChecks, askTyped, askText, toast, during } = shell;

    // reviewSource shows the biggest folders a source is backing up, and lets
    // any of them be skipped. A fixed list of noise folder names will never
    // be complete; the largest things actually being stored is the only
    // approach that does not depend on having guessed the name in advance.
    async function reviewSource(id: string, name: string) {
        const r: any = await measure(name, () => App.AnalyseSource(id));
        if (!r) return;
        if (r.error) { await say(`Could not review ${name}`, r.error); return; }

        const basis = r.basis === "backup"
            ? `From the last backup: ${plural(r.files, "file")}, ${human(r.bytes)} stored.`
            : `There is no backup to go by, so this is measured from the folder on disk: `
              + `${plural(r.files, "file")}, ${human(r.bytes)}.`
              + (r.partial ? " That took too long to finish, so there is more in it." : "");

        if (!r.folders?.length) {
            await say(r.partial ? `Nothing large was found in ${name} so far` : `${name} looks lean`,
                `${basis}\n\nNo single folder accounts for more than a twentieth of it, `
                + "so there is nothing obvious left to skip.");
            return;
        }

        const picked = await askChecks(`What ${name} is backing up`,
            `${basis}\n\nTick anything that does not need backing up. It goes by name, so every folder in ${name} `
            + "called the same is left out as well.",
            r.folders.map((f: any) => ({
                value: f.pattern,
                label: f.name,
                aside: `${Math.round(f.share * 100)}%`,
                hint: `${plural(f.files, "file")} · ${human(f.bytes)}${f.hint ? ` · ${f.hint}` : ""}`,
            })),
            "Skip what's ticked");
        if (picked === null) return;
        if (!picked.length) { toast("Nothing ticked — left unchanged"); return; }

        const err = await App.ChangeSkips(id, picked, []);
        if (err) { toast(err, "bad"); return; }
        const names = r.folders.filter((f: any) => picked.includes(f.pattern)).map((f: any) => `“${f.name}”`);
        toast(`${name} skips ${listed(names)} from its next backup. “Edit” in its menu undoes it.`);
        shell.reloadView();
    }

    // confirmArchive measures the folder, shows the two halves separately,
    // and archives it. The two figures must not be added together at the
    // moment of confirming: one is moving data to the storage, where a
    // restore can bring it back, and the other is deleting what is in no
    // backup at all. That half is named, and leaving it is where the question
    // starts: it was called build output whatever it was, and deleting it was
    // the answer already chosen.
    async function confirmArchive(id: string, name: string): Promise<boolean> {
        const p: any = await measure(name, () => App.PreviewArchive(id));
        if (!p) return false;
        if (p.error) { await say(`Could not measure ${name}`, p.error); return false; }
        if (p.blocker) { await say(`${name} can't leave this PC right now`, p.blocker); return false; }

        let body = `${plural(p.storedFiles, "file")} (${human(p.storedBytes)}) will be stored in ${named(p.to)} `
            + "and then deleted from here. Spareshelf checks first that all of it has arrived, and only files "
            + `confirmed to be ${p.to.length === 1 ? "there" : p.to.length === 2 ? "in both" : "in each of them"} are deleted.\n\n`;
        if (p.linkedFiles) {
            body += `${plural(p.linkedFiles, "file")} (${human(p.linkedBytes)}) in folders it links to ${isAre(p.linkedFiles)} stored as well, `
                + `and ${p.linkedFiles === 1 ? "stays" : "stay"} where ${p.linkedFiles === 1 ? "it is" : "they are"}.`;
            // Nobody else has them on the list, so with this folder their backups end as well.
            const alone: string[] = p.linkedAlone ?? [], one = alone.length === 1;
            if (alone.length) {
                body += ` After that, nothing backs up ${listed(alone)}. Add ${one ? "it as a folder of its own" : "them as folders of their own"} `
                    + `to keep ${one ? "it" : "them"} backed up.`;
            }
            body += "\n\n";
        }

        // What is only online takes up nothing here, so there is none of it to free.
        if (p.onlineFiles) body += `${onlineToo(p.onlineFiles, p.onlineBytes, p.onlineStays)}\n\n`;
        const freed = p.storedBytes - (p.onlineStays ? 0 : p.onlineBytes ?? 0);

        // What it skips goes only where that was asked about, by the patterns that it is
        // skipped for. Whatever else turns up meanwhile stays on disk, and is named.
        let free: string[] = [];
        const everything = (p.leftOut ?? []).map((l: any) => l.pattern);
        const left: any[] = (p.leftOut ?? []).filter((l: any) => !l.system);
        if (left.length) {
            // Asked rather than assumed: these are in no backup, so a restore
            // cannot bring them back.
            const files = left.reduce((n, l) => n + l.files, 0);
            const what = `${plural(files, "file")} (${human(left.reduce((n, l) => n + l.bytes, 0))}) `
                + `in ${listed(left.map((l) => `“${l.name}”`), left.length, 5)}`;
            const ordinary = left.filter((l) => l.ordinary).map((l) => `“${l.name}”`);
            const answer = await askChoice(
                `Delete what ${name} skips too?`,
                `${what} ${isAre(files)} in no backup, because ${name} skips ${files === 1 ? "it" : "them"}.`
                + (ordinary.length ? `\n\nPeople use ${listed(ordinary, ordinary.length, 5)} for folders of their own too, `
                    + "so check that nothing of yours is in there first." : ""),
                [
                    {
                        value: "keep", label: "Leave them on disk",
                        hint: `only frees ${human(freed)}; the folder stays, with only those in it`,
                    },
                    {
                        value: "free", label: "Delete those too",
                        hint: `frees the full ${human(freed + p.excludedBytes)}. Nothing can bring them back`,
                    },
                ], "keep");
            if (answer === null) return false;
            if (answer === "free") free = everything;

            body += answer === "free"
                ? `Plus ${what}, deleted outright: none of that is in a backup.\n\n`
                  + `Total freed: ${human(freed + p.excludedBytes)}.\n\n`
                : `${what} ${files === 1 ? "stays" : "stay"} on disk.\n\n`;
        } else if (p.excludedFiles > 0) {
            free = everything;
            body += `${WINDOWS_FILES_GO}\n\n`;
        }
        if (p.unreadable?.length) {
            const n = p.unreadable.length;
            body += `${count(n)} of the things it skips could not be looked up here, `
                + `so whatever ${n === 1 ? "it matches" : "they match"} is left on disk.\n\n`;
        }
        if (p.oneDrive) body += `${GOES_FROM_ONEDRIVE}\n\n`;
        body += `${onlyCopy(p.to)}\n\nYou can bring it back from this screen afterwards.`;

        if (!await ask(`Archive ${name} and free the space?`, body, "Store and free the space", true)) {
            return false;
        }
        return shell.start(() => App.StartArchiveSource(id, free));
    }

    // confirmArchiveRest is that for what is in an archived folder on this PC all the same.
    // What the folder skips stays without being asked about.
    async function confirmArchiveRest(id: string, name: string): Promise<boolean> {
        const p: any = await measure(name, () => App.PreviewArchiveRest(id));
        if (!p) return false;
        if (p.error) { await say(`Could not measure ${name}`, p.error); return false; }
        if (p.blocker) { await say(`What is left of ${name} can't leave this PC right now`, p.blocker); return false; }

        const one = p.storedFiles === 1;
        let body = `${plural(p.storedFiles, "file")} (${human(p.storedBytes)}) of ${name} ${isAre(p.storedFiles)} on this PC. `
            + `${one ? "It" : "They"} will be stored in ${named(p.to)} beside what was archived already, and then deleted from here. `
            + `A file that is still open stays.\n\n`
            + `“Restore” brings back both. Where both have the same file, you get the one that is here now.\n\n`;
        if (p.onlineFiles) body += `${onlineToo(p.onlineFiles, p.onlineBytes, p.onlineStays)}\n\n`;
        if (p.excludedFiles > 0) body += `${plural(p.excludedFiles, "file")} (${human(p.excludedBytes)}) that ${name} skips ${p.excludedFiles === 1 ? "stays" : "stay"} on disk.\n\n`;
        if (p.oneDrive) body += `${GOES_FROM_ONEDRIVE}\n\n`;
        body += onlyCopy(p.to);
        if (!await ask(`Archive the rest of ${name} and free the space?`, body, "Store and free the space", true)) return false;
        return shell.start(() => App.StartArchiveRest(id));
    }

    // repairStorage says where a damaged storage is put right from, and what that takes, and has
    // it done.
    async function repairStorage(repo: string): Promise<boolean> {
        const p: any = await lookUp(`Looking at what is known of ${repo}…`, `Could not look at ${repo}`, () => App.PreviewRepair(repo));
        if (!p) return false;
        if (p.error) { await say(`${repo} can't be repaired from here`, sentence(p.error)); return false; }

        const from: string[] = p.from ?? [], away: string[] = p.away ?? [], one = away.length === 1;
        let body = `What is damaged in there is taken out, and stored once more from a copy that is whole. Spareshelf looks for one on this PC`
            + `${from.length ? ` first, and then in ${quoted(from)}` : ""}. Everything else in there stays as it is.\n\n`;
        if (away.length) {
            body += `${quoted(away)} can't be reached right now. ${one ? "Connect it" : "Connect them"} first if you can: `
                + `what only ${one ? "that one has" : "they have"} can't be put back without ${one ? "it" : "them"}.\n\n`;
        } else if (!from.length) {
            body += "No other storage has backups of yours, so only what is still on this PC can be put back.\n\n";
        }
        if (p.reads) {
            body += `To find out what is damaged, it reads ${p.reads >= p.parts ? "everything that" : `about ${Math.round(100 * p.reads / p.parts)}% of what`} `
                + "is stored there first. That can take hours over the internet.\n\n";
        }
        body += `It is checked afterwards. Until that is through, keep everything you still have on this PC.`;
        if (!await ask(`Repair ${repo}?`, body, "Repair")) return false;
        return shell.start(() => App.StartRepair(repo));
    }

    // keepReadable gives up what a repair found no copy of. It names what goes, since nothing
    // brings that back.
    async function keepReadable(repo: string): Promise<boolean> {
        const p: any = await lookUp(`Looking at what is known of ${repo}…`, `Could not look at ${repo}`, () => App.PreviewRepair(repo));
        if (!p) return false;
        const m = p.lost;
        if (p.error || !m) {
            await say(`Nothing to give up in ${repo}`, p.error ? sentence(p.error) : "The last repair found a copy of everything.");
            return false;
        }

        const files = m.files ?? 0, folders = m.folders ?? 0, backups = m.backups ?? 0;
        const called = (all: string[] | undefined, n: number) =>
            all?.length ? `: ${listed(all.map((p) => `“${p.split(/[\\/]/).pop()}”`), n, 5)}` : "";
        let body = "";
        if (files) {
            body += `The last repair found no whole copy of ${plural(files, "file")}${called(m.names, files)}. `
                + `In the backups, ${files === 1 ? "it" : "each of them"} becomes only what can still be read of it. `
                + "That can be nothing at all, and most programs can't open a file with a part missing.\n\n";
        }
        if (folders) {
            const one = folders === 1;
            body += `What was in ${plural(folders, "folder")} can't be read any more${called(m.folderNames, folders)}. `
                + `${one ? "It is" : "They are"} empty in the backups from then on.`
                + (m.folderIn?.length ? ` ${quoted(m.folderIn)} ${m.folderIn.length === 1 ? "has" : "have"} ${one ? "it" : "some of them"} whole, in ${m.folderIn.length === 1 ? "its" : "their"} own backups.` : "")
                + "\n\n";
        }
        if (backups) body += `${plural(backups, "backup")} can't be read at all, and ${isAre(backups)} deleted.\n\n`;
        if (m.others?.length) {
            const one = m.others.length === 1;
            body += `Some of these backups are of ${listed(m.others)}. ${one ? "That PC" : "Those PCs"} may still have the files. `
                + `Check ${repo} in Spareshelf there, and repair it from there first.\n\n`;
        }
        if (m.unasked?.length) {
            body += `${quoted(m.unasked)} could not be asked for a copy. Connect ${m.unasked.length === 1 ? "it" : "them"} and repair ${repo} again first, `
                + "if what is missing could be there.\n\n";
        }
        // There is a copy of these. Going on now cuts them all the same.
        const cutToo = (n: number) => `If you go on now, ${n === 1 ? "it becomes" : "they become"} only what can still be read as well.\n\n`;
        if (m.noRoomHere) {
            body += `${plural(m.noRoomHere, "file")} could still be put back whole${called(m.noRoomNames, m.noRoomHere)}. There is a copy, but this PC `
                + `has no room for it on the way. Make some and repair ${repo} again first. ${cutToo(m.noRoomHere)}`;
        }
        if (m.refused) {
            body += `${plural(m.refused, "file")} could still be put back whole${called(m.refusedNames, m.refused)}. There is a copy, but this PC `
                + `could not read or write it: ${sentence(m.refusedWhy)}. See to that and repair ${repo} again first. ${cutToo(m.refused)}`;
        }
        body += `After that, everything left in ${repo} can be read. This can't be undone.`;
        if (!await ask(`Give up what can't be read in ${repo}?`, body, "Keep the rest", true)) return false;
        return shell.start(() => App.StartKeepReadable(repo));
    }

    // deleteFrom is which storage a folder's backups are to be deleted from, asked where
    // several have some. null is none of them. "" leaves it to Go, which asks the one that
    // the folder goes to: nothing is known to be stored for it, and the storage says why.
    async function deleteFrom(id: string, name: string): Promise<string | null> {
        const all: any[] | null = await locate(name, async () => (await App.FilesStored(id)).in ?? []);
        if (!all || all.length < 2) return all && (all[0]?.repo ?? "");
        return askChoice(`Delete the backups of ${name} from which storage?`,
            "Only those in the one you choose go. What is in the others stays.",
            all.map((st) => ({ value: st.repo, label: st.repo, hint: storedHint(st) })), "");
    }

    // confirmRemoteDelete resolves what is stored, shows it, and deletes it.
    // The snapshots are counted first, the confirmation quotes those exact
    // numbers, and the IDs that were shown are the IDs that get destroyed.
    // What the question knew of an archive goes back with the answer, and
    // whether it was asked as one about the last copy: an archive that ends
    // while it is open, or another copy that is lost, makes something else
    // of it.
    // from is the storage, where the page has shown just that one.
    async function confirmRemoteDelete(kind: "source", id: string, name: string, from = ""): Promise<boolean> {
        const repo = from || await deleteFrom(id, name);
        return repo !== null && confirmDelete(kind, id, name, () => App.PreviewRemoteDelete(kind, id, repo));
    }

    // confirmKeyDelete is that for only the backups that have a key in them, which a warning
    // on the Keys page is about. The storage says which those are.
    const confirmKeyDelete = (l: { itemId: string; itemName: string; sourceId: string; sourceName: string; repo: string }): Promise<boolean> =>
        confirmDelete("source", l.sourceId, l.sourceName, () => App.PreviewKeyDelete(l.itemId, l.sourceId, l.repo), l.itemName);

    async function confirmDelete(kind: "source", id: string, name: string, preview: () => Promise<any>, key = ""): Promise<boolean> {
        const p: any = await locate(name, preview);
        if (!p) return false;
        if (p.error) { await say("Could not read what is stored", p.error); return false; }
        if (p.blocker) { await say(`Nothing to delete for ${name}`, p.blocker); return false; }

        const size = p.bytes ? ` (${human(p.bytes)})` : "";
        const span = p.count > 1 ? `\nOldest ${p.oldest}, newest ${p.newest}.` : `\nTaken ${p.newest}.`;
        const holds = key ? ` with ${key} in ${p.count === 1 ? "it" : "them"}` : "";
        const rest = p.stay ? `\n\n${p.stay === 1 ? "The other backup of it there stays" : `The other ${p.stay} backups of it there stay`}. `
            + `A file or a version that only ${p.count === 1 ? "this one has" : "these have"} goes with ${p.count === 1 ? "it" : "them"}.` : "";
        // The key can be in more than these, which are not known or not deleted here.
        const more = [
            p.later && `${plural(p.later, "backup")} under “${p.laterIn}” ${p.later === 1 ? "has" : "have"} ${key} too, and ${p.later === 1 ? "stays" : "stay"}. `
                + `Delete ${p.later === 1 ? "it" : "those"} in Files.`,
            p.unread && sentence(p.unread),
        ].filter(Boolean).map((l) => `\n\n${l}`).join("");
        const head = `${plural(p.count, "backup")}${holds}${size} in “${p.repo}” will be permanently deleted.${span}${rest}${more}${p.finishes ? `\n\n${p.finishes}` : ""}`;

        // Two different acts wearing one label. With the files still on disk
        // this throws away the backup; without them it throws away the data.
        // Which of the two it is can't always be seen from here.
        const ok = p.lastCopy
            ? await askTyped(`Permanently delete ${name}?`,
                `${head}\n\n${p.why}. ${p.older ? `${asOfOlder(p)} ` : ""}` + (p.unsure ? "This can't be undone."
                    : "Deleting this destroys it: there is no other copy and no undo. If the storage keeps "
                        + "snapshots of its own, those still hold it until they expire."),
                name, "Delete permanently")
            : await ask(`Delete ${name} from “${p.repo}”?`,
                `${head}\n\n${whatStays(p)}${p.again ? `\n\n${p.again}` : ""}`,
                "Delete from storage", true);
        if (!ok) return false;
        return shell.start(() => App.StartDeleteRemote(kind, id, p.repo, p.snapshotIds, p.archivedAs ?? "", !!p.lastCopy));
    }

    // Other screens open the Files screen on the thing they are showing,
    // rather than keeping a second, lesser browser of their own.
    //
    // Finding it can mean waiting for the storage to be listed, up to a
    // minute and a half on a cold start, and the click used to look as though
    // it had done nothing. Clicking again queued more lookups, each of which
    // then switched screens in turn. So one lookup runs at a time, a slow one
    // says what it is doing, and if you have moved on by the time it answers
    // it does not drag you back.
    //
    // Measuring a folder before a question about it takes as long, and goes the same way.
    let looking = false;

    async function lookUp<T>(says: string, failed: string, find: () => Promise<T>): Promise<T | null> {
        if (looking) { toast("Still looking for the last one…", "info"); return null; }
        looking = true;
        const from = shell.currentView;
        try {
            const found = await during(says, find());
            return shell.currentView === from ? found : null;
        } catch (e) {
            toast(`${failed}: ${e instanceof Error ? e.message : e}`, "bad");
            return null;
        } finally {
            looking = false;
        }
    }
    const locate = <T>(what: string, find: () => Promise<T>): Promise<T | null> =>
        lookUp(`Looking for ${what} in storage…`, `Could not look for ${what}`, find);
    const measure = <T>(name: string, find: () => Promise<T>): Promise<T | null> =>
        lookUp(`Measuring ${name}…`, `Could not measure ${name}`, find);

    // whereStored is each storage with backups of a folder, the one to go by first, or null
    // once it was said why there is none to browse or restore.
    async function whereStored(id: string, name: string, act: "browse" | "restore"): Promise<any[] | null> {
        const found: any = await locate(name, () => App.FilesStored(id));
        if (found && !found.in?.length) {
            await say(`Cannot ${act} ${name}${found.error ? " right now" : ""}`, found.error || "Nothing is stored for it.");
        }
        return found?.in?.length ? found.in : null;
    }

    // inFiles is what in Files a backup belongs to, or null once it was said why there is
    // nothing.
    async function inFiles(repo: string, snapshotID: string): Promise<string | null> {
        const at: any = await locate("that backup", () => App.FilesLocate(repo, snapshotID));
        if (at && !at.key) {
            toast(at.error ? `“${repo}” can't be read right now: ${at.error}` : "That backup is no longer in storage.", "bad");
        }
        return at?.key || null;
    }

    async function browseSource(id: string, name: string) {
        const all = await whereStored(id, name, "browse");
        if (!all) return;
        openFilesAt(all[0].key);
        shell.render("files");
    }

    async function browseSnapshot(repo: string, snapshotID: string) {
        const key = await inFiles(repo, snapshotID);
        if (!key) return;
        openFilesAt(key, snapshotID);
        shell.render("files");
    }

    // pickSchedule asks how often something should run, and resolves to the
    // schedule to store: "" to inherit the category's, "manual", an interval
    // or a time of day; or null if cancelled. The presets cover most of it;
    // a time or an interval of your own is typed in and checked as you
    // confirm it, so the Go side never sees one it would refuse.
    async function pickSchedule(p: SchedulePick): Promise<string | null> {
        const options: Choice[] = [];
        if (p.inherit !== undefined) {
            options.push({ value: INHERIT, label: `Same as its category — ${p.inherit}`,
                hint: "follows the category when that changes" });
        }
        options.push(...SCHEDULES);
        const own = p.current && p.current !== "manual" && !scheduleKnown(p.current);
        if (own) options.push({ value: p.current, label: cap(scheduleWords(p.current)), hint: "as it is now" });
        options.push(
            { value: AT_TIME, label: "Daily at a time you choose…" },
            { value: EVERY, label: "At an interval you choose…" },
            { value: "manual", label: "Manual", hint: "only when you ask" },
        );
        const current = p.inherit !== undefined && !p.current ? INHERIT : p.current || "manual";
        const at = await askChoice(p.title, p.body, options, current);
        if (at === null) return null;
        if (at === INHERIT) return "";
        if (at === AT_TIME) {
            return askText("Back up daily at what time?",
                "Local time, on the 24-hour clock. A run missed while the PC is asleep or off happens "
                + "as soon as it is back, not the next day.",
                { label: "Time of day", placeholder: "02:30", ok: "Set time",
                    value: p.current.includes(":") ? p.current : "",
                    check: (v) => readTime(v).error })
                .then((v) => (v === null ? null : readTime(v).value));
        }
        if (at === EVERY) {
            return askText("Back up how often?",
                "A number and a unit: minutes or hours. Every 5 minutes is the most often; "
                + "a scan that finds nothing changed uploads nothing.",
                { label: "Every", placeholder: "30m, 2h, 90 min", ok: "Set interval",
                    value: /^\d+[mh]$/.test(p.current) ? p.current : "",
                    check: (v) => readInterval(v).error })
                .then((v) => (v === null ? null : readInterval(v).value));
        }
        return at;
    }

    // restoreInPlace puts things back where they came from, after saying
    // exactly what that will do — what comes back, what already matches,
    // what differs and how much of that changed since the backup, and what
    // is on disk that the backup does not hold — and asking about files that
    // differ only when there are some. Files, Snapshots and Sources all
    // restore through this, so there is one way of putting things back and
    // one set of promises about it, not one per screen.
    async function restoreInPlace(r: RestoreAsk): Promise<void> {
        const mode = r.mode ?? "items";
        const start = r.start ?? ((conflict: string, compared: number) => App.FilesPutBack(r.key, r.snap, r.rels, conflict, compared));
        // Comparing with what is on disk can take a while for a big folder,
        // longer still the first time a backup's file list is read, and
        // nothing showed that anything was happening.
        let c: any;
        try {
            c = await during(`Comparing ${r.label} with what is on disk…`, App.FilesRestoreCheck(r.key, r.snap, r.rels));
        } catch (e) {
            toast(`Could not compare with what is on disk: ${e instanceof Error ? e.message : e}`, "bad");
            return;
        }
        if (c.error) { toast(c.error, "bad"); return; }

        const where = (c.where ?? []).length === 1 ? c.where[0] : plural((c.where ?? []).length, "place");
        // Another PC's files were never on this one, so "back" would be wrong
        // and what is there now is something else.
        const goes = c.pc
            ? `These are ${c.pc}'s files. They go to the same place on this PC: ${where}. “Save a copy…” in Files puts them `
                + "in a folder you choose instead."
            : r.from ? `From “${r.from}”, back to ${where}.` : `Back to ${where}.`;
        // Put back in part, or as it was before, an archived folder goes on counting as
        // archived. Its page says what it is to be brought back with, and does it as a whole.
        const then = mode === "archive" || !c.archived ? ""
            : c.back ? `${c.archived} is then no longer archived, and is backed up as before.`
            : `${c.archived} stays archived with this, so nothing in it is backed up until you bring it back in Folders.`;
        const to = [goes, r.note, then].filter(Boolean).join(" ");
        const title = `Restore ${r.label}?`;
        // Replacing is the point of going back to a version, and the one
        // answer that can lose work: say how much of what it overwrites was
        // changed after the backup.
        const replace = c.newer
            ? { ...CONFLICTS[1], hint: `What is on disk now is overwritten, including ${plural(c.newer, "file")} `
                + "changed since the backup was taken." }
            : CONFLICTS[1];
        const choices = mode === "archive" ? [NEWER, CONFLICTS[0], replace, CONFLICTS[2]] : [CONFLICTS[0], replace, CONFLICTS[2]];
        const go = async (conflict: string) => { await shell.start(() => start(conflict, c.at)); };
        const choose = async (body: string) => {
            const pick = await askChoice(title, body, choices, mode === "archive" ? "newer" : "");
            if (pick) await go(pick);
        };

        if (!c.known) {
            await choose(`${to}\n\nThe backup's list of files could not be read just now, so it was not `
                + "compared with what is on disk. Nothing on disk is deleted. If a file there now differs from the backup:");
            return;
        }

        const lines = [to, ""];
        if (c.missing) lines.push(`${plural(c.missing, "file")} (${human(c.missingBytes)}) missing from disk will be brought back.`);
        if (c.same) lines.push(`${plural(c.same, "file")} already match${c.same === 1 ? "es" : ""} and will be left alone.`);
        if (c.differ) {
            const ex = c.examples?.length ? `: ${c.examples.join(", ")}${c.differ > c.examples.length ? ", …" : ""}` : "";
            lines.push(`${plural(c.differ, "file")} differ${c.differ === 1 ? "s" : ""} from the backup${ex}.`);
            if (c.newer) {
                lines.push(c.newer === c.differ
                    ? `${c.differ === 1 ? "It was" : "All of them were"} changed after the backup was taken.`
                    : `${count(c.newer)} of them ${c.newer === 1 ? "was" : "were"} changed after the backup was taken.`);
            }
        }
        if (c.extra) lines.push(`${plural(c.extra, "file")} on disk ${isAre(c.extra)} not in the backup and will be left alone.`);
        if (c.partial) {
            // A partial check has compared only the first part. "Every file
            // already matches" and "only the missing ones will come back" are
            // both claims about the whole of it, so the question is asked.
            lines.push("Only the first part was checked — there are a great many files — "
                + "so the rest may be missing or differ too.");
        }
        if (c.differ > 0 || c.partial) {
            lines.push("", c.differ ? "What should happen to the ones that differ?" : "If a file there differs from the backup:");
            await choose(lines.join("\n"));
            return;
        }
        // An archived source is restored even when everything is already
        // there: the restore is also what marks it as back, so its backups
        // start again.
        if (c.missing === 0 && mode !== "archive" && !c.back) {
            await say("Nothing to restore", `Every file in ${r.label} already matches the backup at ${where}.`);
            return;
        }
        lines.push("", "Nothing on disk is replaced or deleted.");
        if (!await ask(title, lines.join("\n"), "Restore")) return;
        await go(mode === "archive" ? "newer" : "skip");
    }

    // restoreSnapshot puts one snapshot back where it came from, through the
    // Files screen's comparison.
    async function restoreSnapshot(repo: string, snapshotID: string, name: string, when: string) {
        const key = await inFiles(repo, snapshotID);
        if (key) await restoreInPlace({ key, snap: snapshotID, rels: [""], label: `${name} as of ${when}`, mode: "version" });
    }

    // restoreAsOf puts a source back as it was at a backup you choose: the
    // newest of each of the last few days it was backed up, and the rest in
    // Files, whose backup picker has every one. They are those in the storage to go
    // by, and each other one that has some is a choice below them.
    async function restoreAsOf(id: string, name: string) {
        const all = await whereStored(id, name, "restore");
        if (!all) return;
        for (let from = all[0]; from;) from = await restoreFrom(from, all, name);
    }

    // restoreFrom is restoreAsOf with the backups in one storage, at. It resolves to the
    // other one that was chosen instead, if any.
    async function restoreFrom(at: any, all: any[], name: string): Promise<any> {
        const { key } = at;
        let points: any[];
        try {
            points = ((await App.FilesBackups(key)) ?? []).filter((p: any) => !p.label);
        } catch (e) {
            toast(`Could not list the backups of ${name}: ${e instanceof Error ? e.message : e}`, "bad");
            return;
        }
        if (!points.length) { await say(`Cannot restore ${name}`, "Nothing is stored for it."); return; }

        const days = new Set<string>();
        const picks: any[] = [];
        for (const p of points) {
            const day = new Date(p.whenUnix * 1000).toDateString();
            if (days.has(day)) continue;
            days.add(day);
            picks.push(p);
            if (picks.length === 8) break;
        }
        const MORE = "\u0001more", INSTEAD = "\u0001from ";
        const others = all.filter((st) => st.repo !== at.repo);
        const options: Choice[] = picks.map((p) => ({
            value: p.id, label: p.when,
            hint: [p.latest ? "the newest" : p.ago, p.files && plural(p.files, "file"), p.bytes && human(p.bytes)]
                .filter(Boolean).join(" · "),
        }));
        if (points.length > picks.length) {
            options.push({ value: MORE, label: "Another backup…",
                hint: `all ${plural(points.length, "backup")} are in Files, under its backup picker` });
        }
        for (const st of others) {
            options.push({ value: INSTEAD + st.repo, label: `One from “${st.repo}” instead…`, hint: storedHint(st) });
        }
        const snap = await askChoice(`Restore ${name} as it was when?`,
            `Choose a backup${others.length ? ` in “${at.repo}”` : ""}. What is on disk is compared with it before anything changes, `
            + "and nothing on disk is deleted.", options, "");
        if (snap === null) return;
        if (snap.startsWith(INSTEAD)) return others.find((st) => INSTEAD + st.repo === snap);
        if (snap === MORE) {
            openFilesAt(key);
            shell.render("files");
            return;
        }
        const p = picks.find((x) => x.id === snap);
        await restoreInPlace({ key, snap, rels: [""], label: `${name} as of ${p?.when ?? "that backup"}`, mode: "version",
            from: others.length ? at.repo : "" });
    }

    // restoreArchived brings an archived source back where it came from,
    // compared first with what is there now. Of the storage it is archived in, Go
    // picks the one that has all of it back soonest, and the backup there to go by.
    async function restoreArchived(id: string, name: string, paths: string[], archivedIn: string[]) {
        const best: any = await locate(name, () => App.ArchiveCopy(id));
        if (!best) return;
        if (best.gone || !best.repo) {
            await say(`${name} can't be restored`, (best.gone ? "Its archive is no longer in storage, and neither is any backup of it "
                + "from before it was archived. Files shows what backups of it remain."
                : "Spareshelf has no note of an archive of it. Files shows what is stored of it.")
                + "\n\nIf its files are on this PC again already, choose “Back it up again” in its menu.");
            return;
        }
        // The best one can be on a drive in a drawer. There may be something to take in its
        // place, but nothing that is as good.
        const copy: any = best.away ? best.instead : best;
        const shut = `“${best.repo}”, which can't be opened right now: ${best.away}.`;
        if (!copy) {
            const others = archivedIn.filter((n) => n !== best.repo);
            await say(`${name} can't be restored right now`, `It is archived in ${shut} `
                + (others.length ? `${quoted(others)} can't give it back either. ` : "")
                + `Restore it once “${best.repo}” can be opened again.`);
            return;
        }
        const start = (conflict: string, compared: number) => App.StartRestoreSource(id, copy.repo ?? "", conflict, compared);
        const hurt = copy.damaged ? `Some of what is stored in “${copy.repo}” is damaged, so some of its files may not come back.`
            : copy.partly ? `Some of its files could not be read in “${copy.repo}” any more. They were taken out of the backup there, and don't come back.` : "";
        // Whatever is not the archive itself, or not all of it, is only taken by somebody
        // who knows that.
        if (copy.fallback) {
            // The archive's own snapshot can be gone from storage while older backups of
            // the folder remain.
            const earlier = `from ${copy.when}, the last one from before it was archived`;
            if (!await ask(`Restore ${name} from an earlier backup?`, [best.away
                ? `The copy made when it was archived is in ${shut}\n\n“${copy.repo}” has a backup ${earlier}. `
                    + `What changed after that is only in “${best.repo}”.`
                : `The copy made when it was archived is no longer in storage. The backup ${earlier}, holds the same folder, `
                    + "apart from anything that changed in between.", hurt].filter(Boolean).join(" "), "Use the earlier one")) return;
        } else if (best.away && !await ask(`Restore ${name} from “${copy.repo}”?`,
            `${hurt} “${best.repo}” has all of them, but can't be opened right now: ${best.away}.`, "Restore anyway")) return;
        const note = copy.fallback || best.away ? "" : hurt;
        if (!copy.key) {
            // Nobody has looked into the storage since it was archived, so there is nothing
            // to compare with. It can still be brought back, keeping anything newer.
            if (!await ask(`Restore ${name}?`,
                `The files are brought back to ${paths.join(", ")}.${note && ` ${note}`}\n\n`
                + `Spareshelf could not look into “${copy.repo}” just now, so they were not compared with what is on disk. `
                + "A file there that is newer than the archived copy is kept, and nothing on disk is deleted.", "Restore")) return;
            await shell.start(() => start("newer", 0));
            return;
        }
        await restoreInPlace({ key: copy.key, snap: copy.snapshot, rels: copy.rels?.length ? copy.rels : [""], label: name, mode: "archive", start,
            from: archivedIn.length > 1 ? copy.repo : "", note });
    }

    return {
        reviewSource, confirmArchive, confirmArchiveRest, confirmRemoteDelete, confirmKeyDelete, browseSource, browseSnapshot,
        repairStorage, keepReadable, pickSchedule, restoreInPlace, restoreSnapshot, restoreAsOf, restoreArchived,
    };
}

function cap(s: string): string {
    return s ? s[0].toUpperCase() + s.slice(1) : s;
}
