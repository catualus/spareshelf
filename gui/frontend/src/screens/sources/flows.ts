// The Sources screen's flows: choosing a folder to add, rescheduling, and the row menu.

import { App } from "../../../bindings/github.com/catualus/spareshelf/gui";
import { agreeToFewer, agreeToGoBack, askImportance, kept } from "../../keeps";
import type { MenuItem } from "../../ui/RowMenu.svelte";
import { askWhere, named, quoted, standing, stoppedBy, tookBack, usable, type Copy } from "../../where";
import type { SourcesHost, SourcesModel } from "./model.svelte";

// What Add folder borrows from the shell.
export type AddingHost = Pick<SourcesHost, "say" | "ask" | "openFolder" | "addPicked">;

// pickFolder has a folder chosen that can be added, and resolves to it, or to null once it was
// said why there is none. One that is on the list already can be opened instead.
export async function pickFolder(host: AddingHost): Promise<any> {
    return addable(host, await App.PickFolder());
}

// addable is that folder, or null.
async function addable(host: AddingHost, pick: any): Promise<any> {
    if (pick?.error) { await host.say("Could not open the folder chooser", pick.error); return null; }
    if (!pick?.path) return null; // cancelled

    if (pick.listed) {
        if (await host.ask(`${pick.name} is on the list already`, pick.path, "Open it")) await host.openFolder(pick.listed, pick.name);
        return null;
    }
    if (pick.refused) { await host.say(`${pick.name} can't be added`, pick.refused); return null; }
    return pick;
}

// addFolder is Add folder: one is chosen, and the rest is on a page of its own (../add).
export async function addFolder(host: AddingHost) {
    const pick = await pickFolder(host);
    if (pick) host.addPicked(pick);
}

// addThat is the same with a folder that is known already: Home names what is in no backup.
export async function addThat(host: AddingHost, path: string) {
    const pick = await addable(host, await App.PickThat(path));
    if (pick) host.addPicked(pick);
}

// The schedule is edited in place. Leaving it as a read-only string meant
// the only way to schedule a source was to hand-edit config.json. Any time of
// day or interval can be set, and a source that has its own can go back to
// its category's.
export async function changeSchedule(m: SourcesModel, s: any) {
    const own = s.inherits ? "" : (s.schedule || "manual");
    const at = await m.host.pickSchedule({
        title: `How often should ${s.name} be backed up?`,
        body: "A run missed while the machine was asleep or switched off happens at the next opportunity, not the next day.",
        current: own,
        inherit: s.catName ? s.catScheduleLabel || "manual" : undefined,
    });
    if (at === null || at === own) return;
    const err = await App.SetSourceSchedule(s.id, at);
    if (err) { m.host.toast(err, "bad"); return; }
    await m.reload();
}

// How important a folder is was asked once, when it was added, and nothing in
// the app could change the answer or say what it kept.
export async function changeImportance(m: SourcesModel, s: any) {
    const { host } = m;
    const cat = categoryOf(m, s);
    const p = await askImportance(host, s.name, cat, s.ownPriority,
        s.ownKeep ? `${s.name} has a history of its own in config.json, ${kept(s.keep)}, and this replaces it.` : "");
    if (p === null || (p === s.ownPriority && !s.ownKeep)) return;

    const keep = kept(cat.keeps[p || cat.priority]);
    const goes: any = await App.PreviewSourcePriority(s.id, p);
    if (!await agreeToFewer(host, s.name, `It keeps ${kept(s.keep)} now, and would keep ${keep}.`, goes)) return;
    const err = await App.SetSourcePriority(s.id, p);
    if (err) { host.toast(err, "bad"); return; }
    host.toast(`${s.name} is ${p || cat.priority} now, and keeps ${keep}`);
    await m.reload();
}

// categoryOf is a folder's category, or nothing when the settings name one that
// is not there: then there is nothing for its importance to be measured by.
export function categoryOf(m: SourcesModel, s: any): any {
    return (m.data?.categories ?? []).find((c: any) => c.id === s.category);
}

// canChangeStorage is whether there is a choice of where a folder goes. An archived one has
// nothing here to back up anywhere else.
export const canChangeStorage = (m: SourcesModel, s: any): boolean => !s.archived && (m.data?.targets ?? []).length > 1;

// changeStorage sends one folder somewhere else than the rest of its category goes, or to
// one place more. Ticked the same as the category it follows that again, which Go sees to.
export async function changeStorage(m: SourcesModel, s: any) {
    const { host } = m;
    const cat = categoryOf(m, s), now = usable<Copy>(s.copies).map((c) => c.repo);
    const follows = !cat ? "" : s.ownStorage
        ? `Its category, ${cat.name}, goes to ${named(usable(cat.to)) || "no storage"}. Tick the same, and this folder follows it again.\n\n`
        : `It goes where its category, ${cat.name}, goes. Change it here, and this folder doesn't follow that any more.\n\n`;
    const to = await askWhere(host, `Where should ${s.name} be backed up to?`,
        `${follows}A change counts from its next backup on. What is stored already stays where it is.`, m.data.targets, now);
    if (!to) return;
    const goes: any = await host.during(`Looking at what is in ${quoted(to)} already…`, App.PreviewSourceStorage(s.id, to));
    if (!await agreeToGoBack(host, s.name, goes, s.keep)) return;
    const err = await App.SetSourceStorage(s.id, to);
    if (err) { host.toast(err, "bad"); return; }
    host.toast(`${s.name} goes to ${quoted(to)} from now on`);
    await m.reload();
}

// comesFrom is the storage that an archived folder can be brought back from, and isIn the one
// that any folder's files are in, or go to.
export const comesFrom = (s: any): string[] =>
    !s.lost ? s.archivedIn ?? [] : [...s.lost.in, ...s.lost.from.filter((f: any) => f.when).map((f: any) => f.repo)];
const isIn = (s: any): string => (s.archived ? quoted(comesFrom(s)) : named(usable<Copy>(s.copies))) || "storage";

// behind is the storage in which a folder's backups are worse than the best that it has,
// which is all that the rest of its row speaks of, or in which no new one is stored for now.
// A first one that is still to come is only news; see standing for the tone.
export function behind(s: any): (Copy & ReturnType<typeof standing>)[] {
    if (!s.enabled || s.archived || !s.lastOk || s.overdue || s.missing) return [];
    return usable<Copy>(s.copies).filter((c) => c.neverRun || !c.lastOk || c.overdue || c.stopped || c.partial && !s.partial)
        .map((c) => ({ ...c, ...standing(c) }));
}

// swept is the rest of the storage from which backups are gone that this PC didn't delete.
export function swept(s: any): (Copy & ReturnType<typeof standing>)[] {
    if (!s.enabled || s.archived) return [];
    const said = behind(s).map((c) => c.repo);
    return usable<Copy>(s.copies).filter((c) => c.vanished && !said.includes(c.repo)).map((c) => ({ ...c, ...standing(c) }));
}

// noArchive is that nothing is left of an archived folder that it could come back from, and
// archiveGone what is said of one whose archive is gone from anywhere it was moved to.
export const noArchive = (s: any): boolean => !!s.lost && !comesFrom(s).length;
export function archiveGone(s: any): string {
    if (!s.lost) return "";
    const from = quoted(s.lost.from.map((f: any) => f.repo)), older = s.lost.from.find((f: any) => f.when);
    return `Its archive is gone from ${from}. ` + (s.lost.in.length ? `It is still in ${quoted(s.lost.in)}, and comes back from there.`
        : older ? `An older backup of it, from ${older.when}, is still in “${older.repo}”, and that one comes back instead.`
        : "No older backup of it is left either.");
}

// has is the storage that a folder has a backup in, hurt that of it in which something is
// damaged, and inDoubt that there is no other. Which files that is nobody knows, so it goes
// for every folder that is in there, and most of all for an archived one.
const has = (s: any): Copy[] =>
    usable<Copy>(s.copies).filter((c) => (s.archived ? comesFrom(s).includes(c.repo) : !c.neverRun));
export const hurt = (s: any): Copy[] => has(s).filter((c) => c.damaged);
export const inDoubt = (s: any): boolean => hurt(s).length > 0 && hurt(s).length === has(s).length;

// atRisk is what is said of an archived folder that no storage has but some that whoever lent
// it has stopped. What they do next can be that they take it back, and the archive goes with it.
export function atRisk(s: any): string {
    const at = s.archived ? has(s) : [];
    return at.length && at.every((c) => c.stopped) ? `${stoppedBy(at)}, and this is archived nowhere else. Bring it back while you can.` : "";
}

// mayNotCome is what is said of a folder for that.
export const mayNotCome = (in_: { repo: string }[]): string =>
    `Some of what is stored in ${named(in_)} is damaged, so some of its files may not come back from there.`;

export async function restoreArchived(m: SourcesModel, s: any) {
    await m.host.restoreArchived(s.id, s.name, s.paths ?? [], s.archivedIn ?? []);
    await m.reload();
}

// backUpAgain takes a folder off the archived ones with whatever is in it here now.
export async function backUpAgain(m: SourcesModel, s: any) {
    if (!await m.host.ask(`Back up ${s.name} again?`,
        "What is in it on this PC now is backed up from now on, and nothing is brought back.\n\n"
        + "What was archived of it stays in storage. Files shows it, and can bring back any of it.",
        "Back it up again")) return;
    const err = await App.StartBackingUpAgain(s.id);
    if (err) m.host.toast(err, "bad");
    await m.reload();
}

export async function stopBackingUp(m: SourcesModel, s: any) {
    // Spelled out, because someone reaching for this may well mean "get rid of
    // it", and the difference is every snapshot in storage.
    if (!await m.host.ask(`Stop backing up ${s.name}?`,
        "It is removed from this list and stops being backed up from now on.\n\n"
        + (s.canDelete && !noArchive(s) ? `Nothing is deleted: every backup it has stays in ${isIn(s)} `
            + "and still takes up space there. To delete those too, use "
            + "“Delete from storage” instead."
            : "Nothing is deleted."),
        "Stop backing up", true)) return;
    const err = await App.RemoveSource(s.id);
    if (err) m.host.toast(err, "bad");
    await m.reload();
    await m.host.afterRemoval();
}

const NOWHERE = "No storage has been set up yet, so there is nowhere to back it up to.";

// cannotBackUp is why a folder can't be backed up when it is asked for, or "".
export function cannotBackUp(m: SourcesModel, s: any): string {
    if (s.takenBack) return `${tookBack(s.copies)}, so there is nowhere to back it up to.`;
    if (!s.enabled) return "It is paused. Switch it on at the start of its row in Folders first.";
    if (!s.paths?.length) return "It has no folder set, so there is nothing to back up.";
    if (m.data?.noStorage) return NOWHERE;
    return "";
}

export async function backUp(m: SourcesModel, s: any) {
    const why = cannotBackUp(m, s);
    if (!why) { await m.host.start(() => App.StartBackup(s.id)); return; }
    const title = `${s.name} can't be backed up yet`;
    if (s.takenBack && !m.data?.noStorage) {
        if (await m.host.ask(title, `${why} Remove ${named(s.copies)} in Settings, and this folder is backed up to your other storage from then on.`,
            "Open Settings")) m.host.go("settings");
    } else if (s.takenBack || why === NOWHERE) {
        if (await m.host.ask(title, why, "Add storage")) m.host.go("storage");
    } else await m.host.say(title, why);
}

export async function runDueNow(m: SourcesModel) {
    const err = await App.RunDueNow();
    if (err) { m.host.toast(err, "bad"); return; }
    await m.host.showJob();
}

// menu is everything a folder's ⋯ button offers, on its row in Folders and
// on its own page.
export function menu(m: SourcesModel, s: any, onPage = false): MenuItem[] {
    const items: MenuItem[] = [];
    // "Is my stuff actually in there?" is the question a backup tool most
    // needs to be able to answer, and this row is where it gets asked.
    if (!onPage) {
        items.push({ label: "Open", hint: "its versions, and getting files back", run: () => m.host.openFolder(s.id, s.name) });
    }
    items.push({ label: "Browse backup", hint: "every file it has stored, in Files",
        run: () => m.host.browseSource(s.id, s.name) });
    // Going back to how the folder was at a given backup: the commonest
    // restore there is, and it used to mean finding that snapshot by
    // its date on another screen.
    if (!s.archived) {
        items.push({ label: "Restore an earlier version", hint: "put it back as it was at a backup you choose",
            run: () => m.host.restoreAsOf(s.id, s.name) });
    }
    // Its files can be here again without having been brought back from storage, and
    // whatever changes in them is in no backup while it counts as archived.
    if (s.archived && s.inUse) {
        items.push({ label: "Back it up again", hint: "as it is on this PC now, without bringing anything back",
            run: () => backUpAgain(m, s) });
        // Beside an archive that is gone it would be all there is, and look like the folder.
        if (!noArchive(s)) {
            items.push({ label: "Archive the rest", hint: `store what is in it here in ${quoted(s.archivedIn) || "storage"} too, then delete it here`,
                run: () => { m.host.confirmArchiveRest(s.id, s.name); } });
        }
    }
    // Archiving is offered for any source. Keeping data without keeping it
    // here is half of what this is for.
    if (!s.archived && s.canArchive) {
        items.push({ label: "Free space", hint: `back it up to ${isIn(s)}, then delete the local copy`,
            run: () => { m.host.confirmArchive(s.id, s.name); } });
    }
    // All there is to decide about it is on its page, behind the button there.
    if (!onPage) {
        items.push({ label: "Edit", hint: s.archived ? "its name and category" : "its name, category, schedule, importance and storage, and what it leaves out",
            run: () => { void m.host.openFolder(s.id, s.name, true); } });
    }
    // Offered on every source: a source can have the whole default list and
    // still be mostly someone else's git clones.
    items.push({ label: "Review what it backs up", hint: "find the biggest folders, and skip any of them",
        run: () => { m.host.reviewSource(s.id, s.name); } });
    items.push({ label: "Stop backing up", hint: `take it off this list${noArchive(s) ? "" : ", and keep every backup it has"}`,
        run: () => stopBackingUp(m, s) });
    // Deleting the stored copy is its own action, because "Stop backing up"
    // is not it.
    if (s.canDelete) {
        // Where there is more than one, it is asked about: it can have backups in
        // storage that it doesn't go to any more, too.
        items.push({ label: "Delete from storage",
            hint: `permanently delete its backups in ${(m.data?.targets ?? []).length > 1 ? "a storage you choose" : isIn(s)}`,
            danger: true, run: () => { m.host.confirmRemoteDelete("source", s.id, s.name); } });
    }
    return items;
}
