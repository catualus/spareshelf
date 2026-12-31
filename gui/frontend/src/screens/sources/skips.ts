// What a folder leaves out of its backups, as boxes to tick: when it is added,
// and on its own page afterwards.
//
// It used to be one yes or no about "build output and caches", with the first
// four names shown, and then a list in config.json that no screen mentioned
// again. A folder of someone's own called build or coverage went with it.

import { App } from "../../../bindings/github.com/catualus/spareshelf/gui";
import { human } from "../../dom";
import { count, isAre, listed, plural } from "../../format";
import type { Check } from "../../shell/shell.svelte";
import type { SourcesHost, SourcesModel } from "./model.svelte";

// SkipItem is one of gui/skips.go's, as the binding returns it.
export type SkipItem = {
    name: string;
    patterns: string[];
    folder: boolean;
    skipped: boolean;
    ordinary: boolean;
    system: boolean;
    custom: boolean;
    online: boolean;
    folders: number;
    files: number;
    bytes: number;
    projects: number;
    where: string[];
};

const found = (it: SkipItem) => it.folders > 0 || it.files > 0;

export const filesIn = (items: SkipItem[]) => items.reduce((n, it) => n + it.files, 0);
export const bytesIn = (items: SkipItem[]) => items.reduce((n, it) => n + it.bytes, 0);

// onlyOnline is what in a folder that is being added is only online, in OneDrive or a service
// like it, or undefined.
export const onlyOnline = (pick: any): SkipItem | undefined => (pick.skips ?? []).find((it: SkipItem) => it.online && found(it));

// What is said when a folder's space is freed and all it skips is what Windows
// keeps in folders by itself. Not a question: left behind, those files would
// hold an otherwise empty folder on disk.
export const WINDOWS_FILES_GO = "The thumbnails and folder settings Windows keeps in it go too. They are in no backup.";

// What is said when the folder whose space is freed is in OneDrive, or has OneDrive in it.
export const GOES_FROM_ONEDRIVE = "It is in OneDrive. What is deleted here is deleted from OneDrive too, and from your other devices.";

// onlineToo is what is said of the files that are only online when a folder's space is freed.
export function onlineToo(files: number, bytes: number, stay: boolean): string {
    const them = `${plural(files, "file")} (${human(bytes)}) ${isAre(files)} only online`, one = files === 1;
    return stay ? `${them} and ${one ? "stays as it is" : "stay as they are"}, in no new backup.`
        : `${them}. ${one ? "It takes" : "They take"} up no space here, and ${one ? "is" : "are"} downloaded first to be stored.`;
}

// Measured is the folder an item was measured in: where it is, and whether only
// part of it was measured. Then a name that was not come across may be there
// all the same.
type Measured = { paths: string[]; partial: boolean };

// inFolder is a path from its folder on, which is how every row says where
// something is. Skipped by its own full path, it was told from the drive down.
function inFolder(path: string, paths: string[]): string {
    if (paths.length !== 1) return path;
    const root = `${paths[0].replace(/\\+$/, "")}\\`;
    return path.toLowerCase().startsWith(root.toLowerCase()) ? path.slice(root.length) : path;
}

// labelOf is an item on its own line, and inText the same inside a sentence.
function labelOf(it: SkipItem, paths: string[] = []): string {
    if (it.folder) return `“${it.name}” folders`;
    return it.name.startsWith("*.") ? `${it.name.slice(1)} files` : inFolder(it.name, paths);
}
export function inText(it: SkipItem): string {
    if (it.folder) return `“${it.name}”`;
    if (it.custom || it.name.startsWith("*.")) return labelOf(it);
    return it.name[0].toLowerCase() + it.name.slice(1);
}

// whose says what an ordinary name probably is here, from what sits beside it.
// The person decides; this is what there is to go on.
function whose(it: SkipItem): string {
    if (!it.folder) return "Compiled code, or 3D models if you make those.";
    if (it.projects === it.folders) return `${it.folders === 1 ? "It is" : "They are"} beside a code project, so probably build output.`;
    if (!it.projects) return `${it.folders === 1 ? "It is" : "They are"} not beside a code project, so probably yours.`;
    return `${count(it.projects)} of the ${count(it.folders)} ${it.projects === 1 ? "is" : "are"} beside a code project. The rest may be yours.`;
}

function row(it: SkipItem, m: Measured): Check {
    const label = labelOf(it, m.paths);
    if (!found(it)) {
        return {
            value: it.name, label, checked: it.skipped,
            hint: m.partial ? "Nothing in the part measured matches it." : "Nothing here matches it now.",
        };
    }
    // One folder skipped by its path has said where it is.
    const places = (it.where ?? []).filter((p) => p !== label);
    const where = places.length ? ` in ${listed(places, it.folders)}` : "";
    if (it.online) {
        return {
            value: it.name, label, aside: human(it.bytes), checked: it.skipped,
            hint: `${plural(it.files, "file")}. Unless this is ticked, a backup downloads all of that to this PC first. If it is, `
                + "those that no backup has yet stay out, and the others stay in for as long as they don't change.",
        };
    }
    return {
        value: it.name, label, aside: human(it.bytes), checked: it.skipped,
        hint: `${plural(it.files, "file")}${where}.${it.ordinary ? ` ${whose(it)}` : ""}`,
    };
}

// SkipAnswer is what was ticked, as patterns to add to the folder's list and to
// take out of it, and what its backups then leave out.
export type SkipAnswer = { add: string[]; remove: string[]; out: SkipItem[] };

function answerOf(items: SkipItem[], isTicked: (it: SkipItem) => boolean): SkipAnswer {
    const a: SkipAnswer = { add: [], remove: [], out: [] };
    for (const it of items) {
        const on = isTicked(it);
        if (on !== it.skipped) (on ? a.add : a.remove).push(...it.patterns);
        if (on) a.out.push(it);
    }
    return a;
}

// skippable is what in a folder that is being added there is to decide about:
// whatever has a name Spareshelf knows. The thumbnails and folder settings that
// Windows leaves everywhere are nothing to ask anybody.
const known = (pick: any): SkipItem[] => (pick.skips ?? []).filter(found);
export const skippable = (pick: any): SkipItem[] => known(pick).filter((it) => !it.system);

// usualSkips is the answer to begin with.
export const usualSkips = (pick: any): SkipAnswer => answerOf(known(pick), (it) => it.skipped);

// askWhatToSkip asks for another answer than now, for a folder called name.
export async function askWhatToSkip(host: SourcesHost, name: string, pick: any, now: SkipAnswer): Promise<SkipAnswer | null> {
    const asked = skippable(pick), tools = asked.filter((it) => it.skipped && !it.online);
    const lines = [`It holds ${pick.partial ? "at least " : ""}${plural(pick.files, "file")}, ${human(pick.bytes)}. `
        + "What is ticked stays out of its backups."];
    if (tools.length) lines.push(`Programs can make ${listed(tools.map(inText))} again.`);
    if (asked.some((it) => it.ordinary)) {
        const theirs = listed(asked.filter((it) => it.ordinary).map(inText));
        lines.push(`People use names like ${theirs} too. Tick one of those only if nothing in it is yours.`);
    }
    const measured = { paths: [pick.path], partial: !!pick.partial };
    const ticked = await host.askChecks(`What should ${name} leave out?`, lines.join("\n"),
        asked.map((it) => ({ ...row(it, measured), checked: now.out.includes(it) })), "Save");
    if (ticked === null) return null;
    const on = new Set(ticked);
    return answerOf(known(pick), (it) => (it.system ? it.skipped : on.has(it.name)));
}

// The names people use too that are skipped though nothing here has them now,
// as one line: folders added before Spareshelf asked about them carry them all.
const UNUSED = "\u0001unused";

// whatItSkips shows what a folder's backups leave out, and changes it.
export async function whatItSkips(m: SourcesModel, s: any) {
    const { host } = m;
    // Measuring a large folder takes a while, and nothing else says so.
    let v: any;
    try {
        v = await host.during(`Measuring what ${s.name} skips…`, App.SourceSkips(s.id));
    } catch (e) {
        host.toast(`Could not measure ${s.name}: ${e instanceof Error ? e.message : e}`, "bad");
        return;
    }
    if (v.error) { host.toast(v.error, "bad"); return; }
    const measured = { paths: s.paths ?? [], partial: !!v.partial };

    const items: SkipItem[] = (v.items ?? []).filter((it: SkipItem) => !it.system);
    const own = (it: SkipItem) => found(it) || it.custom || (it.online && it.skipped);
    const shown = items.filter(own);
    const unused = items.filter((it) => !own(it) && it.ordinary);
    const tools = items.filter((it) => !own(it) && !it.ordinary && !it.online);

    const rows = shown.map((it) => row(it, measured));
    if (unused.length) {
        rows.push({
            value: UNUSED, label: `Names people use too: ${listed(unused.map(inText), unused.length, 12)}`, checked: true,
            hint: measured.partial
                ? "Nothing in the part measured has these names. A folder named like one of them is in no backup."
                : "Nothing here has these names now. A folder you name like one of them would be in no backup.",
        });
    }
    // Of what is only online, a backup may have some already, and then the next ones have it too.
    const out: SkipItem[] = (v.items ?? []).filter((it: SkipItem) => it.skipped && !it.online);
    const holds = `${plural(v.files, "file")}, ${human(v.bytes)}`;
    const away: SkipItem[] = (v.items ?? []).filter((it: SkipItem) => it.skipped && it.online);
    const left = filesIn(out), gone = filesIn(away);
    const leaves = left || !gone ? ` ${measured.partial ? "Of that, its" : "Its"} backups leave out ${plural(left, "file")}, ${human(bytesIn(out))}.` : "";
    const others = gone ? ` ${plural(gone, "file")} of it, ${human(bytesIn(away))}, ${isAre(gone)} only online. What no backup has of that yet stays out.` : "";
    const lines = [(measured.partial ? `There is a lot in it, so only part was measured: ${holds}.` : `It holds ${holds}.`) + leaves + others];
    if (tools.length) {
        lines.push(`It also skips ${plural(tools.length, "thing")} only programs make, such as ${listed(tools.map(inText).slice(0, 2))}. `
            + (measured.partial ? "None of that was in the part measured." : "None of that is in it now."));
    }
    if (!rows.length) {
        await host.say(`What ${s.name} skips`, lines.join("\n"));
        return;
    }
    lines.push("What is ticked stays out of its backups, from the next one on. Backups already made keep what they hold.");

    const ticked = await host.askChecks(`What ${s.name} skips`, lines.join("\n"), rows, "Save");
    if (ticked === null) return;
    const on = new Set(ticked);
    const a = answerOf([...shown, ...unused], (it) => on.has(own(it) ? it.name : UNUSED));
    if (!a.add.length && !a.remove.length) { host.toast("Nothing changed", "info"); return; }
    const err = await App.ChangeSkips(s.id, a.add, a.remove);
    if (err) { host.toast(err, "bad"); return; }
    host.toast(`Saved. It applies from ${s.name}'s next backup.`);
    await m.reload();
}
