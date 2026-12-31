// How important a folder is and how much of its history that keeps, in the
// words Folders and Settings share, and the question asked before any of that
// history goes.
//
// "Deepest history" and "one copy kept" was all that was said about it, and
// neither was so: a folder kept what its category did, and a prune thinned
// everything in the storage to the deepest history any folder there had. Now
// that what is said is what happens, it is said with the numbers.

import { count, listed, plural } from "./format";
import type { Choice } from "./shell/shell.svelte";
import { quoted } from "./where";

// Keep is config.Retention, and Prune is gui/keeps.go's PrunePreview: fewer is the folders
// that keep less history somewhere after a change, and from the storage that it goes from.
export type Keep = { daily?: number; weekly?: number; monthly?: number };
export type Prune = {
    known: boolean; removes: number; folders: { name: string; count: number }[]; fewer: string[]; from: string[];
};

type Asks = {
    ask(title: string, body: string, okLabel: string, danger?: boolean): Promise<boolean>;
    askChoice(title: string, body: string, options: Choice[], current: string): Promise<string | null>;
};

// keepWords is the counts on their own: "14 daily, 8 weekly and 24 monthly".
export function keepWords(k?: Keep | null): string {
    const parts = [k?.daily && `${count(k.daily)} daily`, k?.weekly && `${count(k.weekly)} weekly`,
        k?.monthly && `${count(k.monthly)} monthly`].filter((p) => !!p) as string[];
    return parts.length ? listed(parts) : "everything";
}

// kept is what they come to, to follow "keeps": "14 daily, 8 weekly and 24
// monthly backups".
export function kept(k?: Keep | null): string {
    const n = (k?.daily ?? 0) + (k?.weekly ?? 0) + (k?.monthly ?? 0);
    return n === 1 ? "only the newest backup" : n ? `${keepWords(k)} backups` : "every backup";
}

// The importances there are, as config.Priority.
export const LEVELS: Choice[] = [
    { value: "critical", label: "Critical", hint: "data only you have: backed up first" },
    { value: "normal", label: "Normal", hint: "the usual choice" },
    { value: "bulk", label: "Bulk", hint: "large and replaceable: backed up last" },
];
const SAME = "\u0001same";

// askImportance asks how important a folder in category cat is, saying what it
// keeps there at each answer. It resolves to one of the levels, "" for the same
// as its category, or null when cancelled. now is the answer it has.
export async function askImportance(host: Asks, name: string, cat: any, now = "", note = ""): Promise<string | null> {
    const pick = await host.askChoice(`How important is ${name}?`,
        `This decides what is backed up first when several folders are due, and how much history is kept.${note && ` ${note}`}`,
        [
            { value: SAME, label: `Same as its category — ${cat.priority}`,
                hint: `keeps ${kept(cat.keeps[cat.priority])}, and follows ${cat.name} when that changes` },
            ...LEVELS.map((l) => ({ ...l, hint: `${l.hint}, keeps ${kept(cat.keeps[l.value])}` })),
        ], now || SAME);
    return pick === SAME ? "" : pick;
}

// ofWhom is the folders those backups are of, the most first: "12 of Docs and
// 3 of Work", or "12 of Docs, 3 of Work, 2 of Code and 9 in 5 other folders".
export function ofWhom(p: Prune): string {
    const parts = p.folders.slice(0, 3).map((f) => `${count(f.count)} of ${f.name}`);
    const rest = p.folders.slice(3);
    if (rest.length) parts.push(`${count(rest.reduce((n, f) => n + f.count, 0))} in ${plural(rest.length, "other folder")}`);
    return listed(parts, parts.length, 4);
}

// agreeToFewer asks before a change gives up history that is there. change is
// what it does, in a sentence, and p is what the next prune then removes, which
// is called a cleanup here. True when nothing stored is given up.
export async function agreeToFewer(host: Asks, name: string, change: string, p: Prune): Promise<boolean> {
    if (!p.fewer.length || (p.known && !p.removes)) return true;
    const only = p.folders.length === 1 && p.folders[0].name === name, from = quoted(p.from) || "storage";
    const goes = p.known
        ? `As things stand, the next cleanup then deletes ${plural(p.removes, "backup")} from ${from} that it would have left`
            + `${only ? "" : `: ${ofWhom(p)}`}. ${p.removes === 1 ? "It" : "They"} can't be brought back.`
        : `The next cleanup then deletes the backups past that from ${from}, and they can't be brought back. How many isn't `
            + "known yet: what is stored hasn't been listed since Spareshelf started.";
    return host.ask(`Keep fewer backups of ${name}?`, `${change}\n\n${goes} Until then, you can change this back.`, "Keep fewer", true);
}

// agreeToGoBack is the same for sending folders to storage that has backups of them from
// before. While they went elsewhere no prune touched those, and once they go there again it
// thins them like any other. name is what is sent, and keep what it keeps, where that is one
// folder.
export async function agreeToGoBack(host: Asks, name: string, p: Prune, keep?: Keep | null): Promise<boolean> {
    const one = p.fewer.length === 1;
    return agreeToFewer(host, one ? p.fewer[0] : name, `${quoted(p.from)} ${p.from.length === 1 ? "has" : "have"} backups of ${listed(p.fewer)} from before. `
        + `Once ${one ? "it goes" : "they go"} there again, ${one && keep ? `it keeps ${kept(keep)} there, as it does everywhere`
            : `${one ? "it keeps" : "each keeps"} only as much history there as it does elsewhere`}.`, p);
}
