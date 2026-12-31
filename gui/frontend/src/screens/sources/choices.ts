// What there is to decide about a folder: the rows that show it, and the questions behind them.
//
// Adding a folder was up to seven questions, one after the other, with no way back to the one
// before and nothing that showed them all. Some of them could never be asked again: what a
// folder is called, and which category it is in. Now they are rows, answered already, on the
// page that adds a folder (../add) and on the page of one that is on the list (../folder).

import { App } from "../../../bindings/github.com/catualus/spareshelf/gui";
import { sentence } from "../../format";
import { agreeToFewer, kept } from "../../keeps";
import { allGone, named, stoppedBy, tookBack, usable, type Goes } from "../../where";
import { canChangeStorage, categoryOf, changeImportance, changeSchedule, changeStorage } from "./flows";
import type { SourcesHost, SourcesModel } from "./model.svelte";
import { whatItSkips } from "./skips";

// Row is one of them: what it is about, how it is now, and what that means. Without change
// there is nothing to choose.
export type Row = { what: string; now: string; about: string; change?: () => unknown; button?: string };

// Decided is what has been decided, as gui/folders.go has it: whatever is empty comes from the
// category, cat, which may be gone. to is where the folder goes, keep how much is kept of it,
// and level its importance, by whichever of the two.
export type Decided = {
    name: string; cat: any; schedule: string; level: string; ownLevel: boolean; keep: any; to: Goes[]; ownTo: boolean;
};

// often is a schedule on its own, as "Hourly". What has none waits to be asked.
const often = (host: SourcesHost, schedule: string): string => {
    const words = host.scheduleWords(schedule);
    return words === "manual" ? "Only when you ask" : sentence(words);
};

// from says whose answer it is. A folder that has its own does not follow its category when
// that changes, which is the point of it, and easily forgotten.
const from = (own: boolean, cat: any): string => (own || !cat ? "Only for this folder." : `Like everything in ${cat.name}.`);

// rows is what both pages show of a folder. Each names what it asks when it is pressed; no
// question means there is no choice. more adds storage, for a folder that goes nowhere now
// and has none to choose.
export function rows(host: SourcesHost, d: Decided, ask: {
    name: () => unknown; category?: () => unknown; schedule?: () => unknown; importance?: () => unknown; storage?: () => unknown;
    more?: () => unknown;
}): Row[] {
    const gone = allGone(d.to) ? tookBack(d.to) : "", to = usable(d.to);
    // In nobody's storage but somebody else's, there is a second thing to know about it.
    const shut = stoppedBy(to), more = !ask.storage && to.every((g) => g.stopped) ? ask.more : undefined;
    const theirs = (to.length && to.every((g) => g.lentBy)
        ? ` ${to.length > 1 ? "All of that belongs to others" : `It belongs to ${to[0].lentBy}`}, so keep another copy of anything important.` : "")
        + (shut && ` ${shut}, so nothing more is backed up there for now.`);
    return [
        { what: "Name", now: d.name, about: "What Spareshelf calls it. The folder itself keeps its own.", change: ask.name },
        { what: "Category", now: d.cat?.name ?? "None", about: "Whatever you don't change below comes from it.", change: ask.category },
        { what: "How often", now: often(host, d.schedule || (d.cat?.schedule ?? "")), about: from(!!d.schedule, d.cat), change: ask.schedule },
        { what: "Importance", now: sentence(d.level), about: `Keeps ${kept(d.keep)}. ${from(d.ownLevel, d.cat)}`, change: ask.importance },
        { what: "Where to", now: named(to) || "Nowhere yet",
            about: gone ? `${gone}, so nothing backs it up for now.`
                : to.length ? from(d.ownTo, d.cat) + theirs : "It is backed up once there is storage to put it in.",
            change: ask.storage ?? more, button: more && "Add storage" },
    ];
}

// A name is only for whoever reads it, and as long as there is room for.
export const askName = (host: SourcesHost, now: string, title = `What should ${now} be called?`): Promise<string | null> =>
    host.askText(title, "Only its name in Spareshelf changes. The folder on this PC and its backups stay as they are.", {
        label: "Name", ok: "Save", value: now, check: nameWrong,
    });
export const nameWrong = (v: string): string =>
    !v.trim() ? "Type a name." : [...v.trim()].length > 80 ? "That is too long. A name can have 80 characters." : "";

const NEW = "\u0001new";

// askCategory asks which category a folder is in, or makes one for it. It resolves to the
// category's ID, or null when nothing changes.
export async function askCategory(m: SourcesModel, name: string, now: string): Promise<string | null> {
    const { host } = m;
    const several = (m.data?.targets ?? []).length > 1;
    const goesTo = (c: any) => (allGone(c.to) ? ` · not backed up for now: ${tookBack(c.to)}` : several ? ` · goes to ${named(usable(c.to))}` : "");
    const pick = await host.askChoice(`Which category is ${name} in?`,
        "A category says when its folders are backed up, how much is kept of them and where they go. "
        + "Any of that can be different for one folder.",
        [
            ...(m.data?.categories ?? []).map((c: any) => ({ value: c.id, label: c.name,
                hint: `${often(host, c.schedule)} · ${c.priority} · keeps ${kept(c.keeps[c.priority])}${goesTo(c)}` })),
            { value: NEW, label: "A new category…", hint: "of normal importance, backed up hourly. Settings has the rest" },
        ], now);
    if (pick !== NEW) return pick === now ? null : pick;
    const made = await addCategory(host, m.data?.categories ?? []);
    if (made) await m.reload();
    return made;
}

// freeName is what is wrong with a name for a category, where others are has.
export const freeName = (has: { name: string }[]) => (v: string): string => {
    const same = has.find((c) => c.name.toLowerCase() === v.trim().toLowerCase());
    return nameWrong(v) || (same ? `There is a category called ${same.name} already.` : "");
};

// addCategory makes a category besides those there are, and resolves to its ID, or to null.
// change is where what its folders do can be changed.
export async function addCategory(host: Pick<SourcesHost, "askText" | "toast">, has: { name: string }[],
    change = "in Settings, under Categories"): Promise<string | null> {
    const name = await host.askText("What should the new category be called?",
        `Its folders are backed up every hour${has[0] ? `, and go wherever those in ${has[0].name} do` : ""}. You can change that ${change}.`,
        { label: "Name", ok: "Add category", check: freeName(has) });
    if (name === null) return null;
    const got: any = await App.AddCategory(name);
    if (got.error) { host.toast(got.error, "bad"); return null; }
    return got.id;
}

// ------------------------------------------------------- one that is on the list

// editable is the rows for one that is, each saved as soon as it is answered. renamed is told
// the new name, which is in the page's title as well.
export function editable(m: SourcesModel, s: any, renamed: (name: string) => void): Row[] {
    const all = rows(m.host, {
        name: s.name, cat: categoryOf(m, s), schedule: s.inherits ? "" : s.schedule || "manual", level: s.priority || "normal",
        ownLevel: !!s.ownPriority || !!s.ownKeep, keep: s.keep, to: s.copies ?? [], ownTo: !!s.ownStorage,
    }, {
        name: async () => {
            const name = await rename(m, s);
            if (name) renamed(name);
        },
        category: () => changeCategory(m, s),
        schedule: () => changeSchedule(m, s),
        importance: categoryOf(m, s) ? () => changeImportance(m, s) : undefined,
        storage: canChangeStorage(m, s) ? () => changeStorage(m, s) : undefined, more: () => m.host.go("storage"),
    });
    // Nothing backs up an archived one, so there is no way of doing that to choose.
    if (s.archived) return all.filter((r) => r.what === "Name" || r.what === "Category");
    return [...all, {
        what: "Left out", now: "", about: "What programs can make again is in none of its backups, nor is what you chose to skip.",
        change: () => whatItSkips(m, s), button: "Show",
    }];
}

async function rename(m: SourcesModel, s: any): Promise<string | null> {
    const name = await askName(m.host, s.name);
    if (name === null || name === s.name) return null;
    const err = await App.RenameFolder(s.id, name);
    if (err) { m.host.toast(err, "bad"); return null; }
    await m.reload();
    return name;
}

// changeCategory puts a folder into another category. That can have it go elsewhere, and keep
// less, which is said before; an answer the folder has of its own goes along with it.
async function changeCategory(m: SourcesModel, s: any) {
    const { host } = m;
    const id = await askCategory(m, s.name, s.category);
    if (id === null) return;
    const cat = (m.data?.categories ?? []).find((c: any) => c.id === id);
    if (!cat) return;
    if (!s.archived) {
        const keep = s.ownKeep ? s.keep : cat.keeps[s.ownPriority || cat.priority];
        const moves = !s.ownStorage && named(usable(cat.to)) !== named(usable(s.copies)) ? ` and go to ${named(usable(cat.to)) || "no storage"}` : "";
        const goes: any = await host.during(`Looking at the backups of ${s.name}…`, App.PreviewMoveFolder(s.id, id));
        if (!await agreeToFewer(host, s.name, `It keeps ${kept(s.keep)} now. In ${cat.name} it would keep ${kept(keep)}${moves}.`, goes)) return;
    }
    const err = await App.MoveFolder(s.id, id);
    if (err) { host.toast(err, "bad"); return; }
    host.toast(`${s.name} is in ${cat.name} now`);
    await m.reload();
}
