// How many copies there are of every folder, in words. gui/copies.go counts them: the folder
// itself is one, and two backups on one device are one, since what happens to the first
// happens to the second.

import { isAre, listed, plural } from "../../format";
import { quoted } from "../../where";

// Folder is one of them: its category decides where it goes, and where it has none here, that
// was chosen for it alone.
type Folder = { id: string; name: string; bytes: number; category?: string };
type In = { repo: string; lentBy?: string; away: boolean };
type Out = { repo: string; why: "none" | "gone" | "unread" | "late" | "part" | "damaged" | "here" | "with"; with?: string };

// Row is folders of which there are the same copies, as gui.CopiesRow says it. missing is
// folders that nobody archived and that are not on this PC all the same, or not all of them.
export type Row = {
    folders: Folder[]; archived?: boolean; bulk?: boolean; missing?: "some" | "all";
    count: number; away: boolean; once: number; onceAway: boolean;
    in: In[]; out: Out[]; more: In[];
};

// key tells the rows apart. Two folders can have one name, but no two rows have all of this.
export const key = (r: Row): string => JSON.stringify([r.archived, r.bulk, r.missing, r.in, r.out, r.more]);

// named is folders by their names, as many of them as asked for. One row for all of them
// needs none.
export const named = (some: Folder[], shown = 3): string => listed(some.map((f) => f.name), some.length, shown);
export const whose = (r: Row, rows: Row[]): string =>
    rows.length === 1 && r.folders.length > 3 ? plural(r.folders.length, "folder") : named(r.folders);

const names = (some: { repo: string }[]) => quoted(some.map((c) => c.repo));

// where says in which places the copies are, and of other storage why there is none in it
// that counts.
export function where(r: Row): string {
    const home = r.in.filter((c) => !c.away), away = r.in.filter((c) => c.away), many = r.folders.length > 1;
    const said = r.bulk ? ["Bulk."] : [], here = !r.archived && !r.missing, only = !here && r.in.length === 1;
    if (only) {
        said.push(`Only in ${names(r.in)}${away.length ? ", which is away from home" : ""}.`);
    } else if (here || r.in.length) {
        const at = [here && "On this PC", home.length && `${here ? "in" : "In"} ${names(home)}`,
            away.length && `${here || home.length ? "away" : "Away"} from home in ${names(away)}`].filter(Boolean) as string[];
        said.push(at.length === 1 ? `${at[0]}${here ? " only" : ""}.`
            : away.length ? `${at.slice(0, -1).join(", ")}, and ${at.at(-1)}.` : `${at.join(" and ")}.`);
    }
    if (r.archived && !only) said.push("Not on this PC any more.");
    if (r.missing) said.push(r.missing === "all" ? "Not on this PC now." : "Not all of it is on this PC now.");

    const why = (what: Out["why"]) => r.out.filter((o) => o.why === what);
    const none = why("none"), gone = why("gone"), unread = why("unread"), late = why("late"), part = why("part"), hurt = why("damaged");
    if (none.length) said.push(none.length > 1 ? `${names(none)} have none yet.` : `Not in ${names(none)} yet.`);
    if (gone.length) said.push(`${names(gone)} ${gone.length > 1 ? "don't" : "doesn't"} have ${many ? "them" : "it"} any more.`);
    if (unread.length) said.push(`Spareshelf hasn't looked into ${names(unread)} yet, so there may be one more.`);
    if (late.length) said.push(`${names(late)} only ${late.length > 1 ? "have" : "has"} ${many || late.length > 1 ? "older ones" : "an older one"}.`);
    if (part.length) said.push(`${names(part)} ${part.length > 1 ? "have" : "has"} only part of ${many ? "each" : "it"}.`);
    if (hurt.length) said.push(`Some of what is in ${names(hurt)} is damaged, so ${hurt.length > 1 ? "those don't" : "that one doesn't"} count.`);
    for (const o of r.out) {
        if (o.why === "here") said.push(`“${o.repo}” is on the same device as the ${many ? "folders themselves" : "folder itself"}, so it doesn't count.`);
        if (o.why === "with") said.push(`“${o.repo}” is on the same device as “${o.with}”, so the two count as one.`);
    }
    return said.join(" ");
}

// Advice is a line at the end of the copies, and Host what its button borrows from the window.
export type Advice = { title: string; text: string; act?: { label: string; run: () => void } };
export type Host = { go(view: string, at?: string): void; openFolder(id: string, name: string, edit?: boolean): void };

const RULE = "The usual rule for what can't be replaced is three copies, on two devices, one of them away from home.";

// spare is the storage that could keep one more copy of most of what is short of one, which
// folders these are, and the categories to tick for it: none where each is to be sent there
// alone. That comes before any new storage, since it takes a tick and no money.
//
// Folders go where their category goes, unless that was chosen for one alone. So a tick for a
// category sends all that is in it, and all of that has to fit. Where it doesn't, the small
// ones among them may.
type Spare = { repo: string; away: boolean; folders: Folder[]; cats: string[] };
type One = { f: Folder; r: Row };

function spare(rows: Row[], short: Row[], room: Map<string, number>): Spare | null {
    const all: One[] = rows.filter((r) => !r.archived).flatMap((r) => r.folders.map((f) => ({ f, r })));
    const catsOf = (some: One[]) => [...new Set(some.flatMap(({ f }) => f.category ?? []))];
    const together = catsOf(all).map((cat) => all.filter(({ f }) => f.category === cat));

    const could = [...new Map(short.flatMap((r) => r.more).map((c) => [c.repo, c])).values()].map((c) => {
        let left = room.get(c.repo) ?? Infinity;
        // To what has three copies, and none of them away, one more at home is of no use.
        const helped = ({ r }: One) => short.includes(r) && r.more.some((m) => m.repo === c.repo) && (r.onceAway || c.away || r.once < 3);
        const isThere = ({ r }: One) => [...r.in, ...r.out].some((o) => o.repo === c.repo);
        // What is small goes in first, so that most of it does.
        const fit = (groups: One[][]) => groups.filter((g) => g.some(helped))
            .map((g) => ({ g, bytes: g.reduce((n, one) => n + (isThere(one) ? 0 : one.f.bytes), 0) }))
            .sort((a, b) => a.bytes - b.bytes)
            .filter(({ bytes }) => bytes < left && ((left -= bytes), true)).flatMap(({ g }) => g.filter(helped));
        const along = new Set(fit(together));
        return { ...c, along: [...along], alone: fit(all.filter((one) => !along.has(one)).map((one) => [one])) };
    });

    // What has no copy away from home is better off with one there, if any storage has room.
    const far = new Set(could.filter((c) => c.away).flatMap((c) => [...c.along, ...c.alone]));
    for (const c of could.filter((c) => !c.away)) {
        const best = (one: One) => one.r.onceAway || !far.has(one);
        c.along = c.along.filter(best);
        c.alone = c.alone.filter(best);
    }
    const most = (c: (typeof could)[number]) => c.along.length + c.alone.length;
    const [best] = could.sort((a, b) => most(b) - most(a) || b.along.length - a.along.length);
    if (!best || !most(best)) return null;
    // One tick does it for a whole category, so those come before the ones that take one each.
    const these = best.along.length ? best.along : best.alone;
    return {
        // That it is away is news where one of them has no copy that is.
        repo: best.repo, away: best.away && these.some(({ r }) => !r.onceAway),
        folders: these.map(({ f }) => f), cats: catsOf(best.along),
    };
}

// inOne is what is to be done about folders that are archived in one place and in no other.
// They have to come back before they can go anywhere else. That is a lot to ask, so whatever
// takes less comes first. Where the one place is damaged there are more urgent things to say,
// and they stand at the top of the page.
function inOne(rows: Row[], host: Host): Advice | null {
    const of = rows.filter((r) => r.archived && !r.bulk && r.count === 1 && r.once === 1), folders = of.flatMap((r) => r.folders);
    if (!folders.length) return null;
    const at = [...new Set(of.flatMap((r) => r.in.map((c) => c.repo)))], [first] = folders;
    return folders.length === 1
        ? { title: `${first.name} has only one copy`,
            text: `It is archived, so nothing is left of it if ${quoted(at)} breaks. To have another, bring it back, send it to a second `
                + "storage as well, and free the space again.",
            act: { label: "Show the folder", run: () => host.openFolder(first.id, first.name) } }
        : { title: `${folders.length > 3 ? plural(folders.length, "folder") : named(folders)} have only one copy each`,
            text: `They are archived, so nothing is left of them if ${at.length > 1 ? "the storage they are in" : quoted(at)} breaks. To have `
                + "another, bring them back, send them to a second storage as well, and free the space again.",
            act: { label: "Open Folders", run: () => host.go("sources") } };
}

// advice is what would make most of it safer, or that nothing has to. Whatever is only bulk
// can be had again some other way, and what isn't on this PC can't be sent anywhere, so
// neither counts. room is how much more fits in a storage, as far as anybody knows.
export function advice(rows: Row[], room: Map<string, number>, host: Host): Advice | null {
    const notHere = (r: Row) => r.archived || r.missing === "all", good = (r: Row) => r.count >= 3 && r.away;
    const real = rows.filter((r) => !r.bulk && !notHere(r));
    const short = real.filter((r) => r.once < 3 || !r.onceAway);
    if (!short.length) {
        const later = inOne(rows, host);
        if (later || !real.length) return later;
        const behind = real.filter((r) => !good(r)), out = behind.flatMap((r) => r.out);
        if (!behind.length) {
            const rest = rows.filter((r) => !good(r));
            const but = [rest.some(notHere) && "is on this PC", rest.some((r) => !notHere(r)) && "isn't bulk"].filter(Boolean);
            return { title: "Three copies, one of them away from home",
                text: `That is the usual rule for what can't be replaced, and every folder${but.length ? ` that ${but.join(" and ")}` : ""} follows it.` };
        }
        const hurt = [...new Set(out.filter((o) => o.why === "damaged").map((o) => o.repo))];
        const once = hurt.length ? `${quoted(hurt)} ${isAre(hurt.length)} sound again`
            : out.some((o) => o.why !== "here" && o.why !== "with") ? "every backup is up to date" : "all of it is on this PC again";
        return { title: `Three copies, once ${once}`, text: RULE };
    }

    const best = spare(rows, short, room);
    if (best) {
        const { repo, away, folders, cats } = best, [first] = folders, one = folders.length === 1;
        const how = cats.length ? `Tick it for the ${cats.length > 1 ? "categories" : "category"} ${listed(cats)}, and it does.`
            : one ? "" : "Where each of them goes is under “Edit” in its menu in Folders.";
        return { title: `“${repo}” could keep one more copy of ${folders.length > 3 ? plural(folders.length, "folder") : named(folders)}`,
            text: [away && "It is away from home.", how, RULE].filter(Boolean).join(" "),
            act: cats.length ? { label: `Choose where ${one ? "it goes" : "they go"}`, run: () => host.go("settings", "categories") }
                : one ? { label: "Choose where it goes", run: () => host.openFolder(first.id, first.name, true) }
                : { label: "Open Folders", run: () => host.go("sources") } };
    }

    const add = { label: "Add storage", run: () => host.go("storage") };
    const bare = short.filter((r) => !r.onceAway).flatMap((r) => r.folders);
    if (bare.length) {
        return { title: bare.length === real.flatMap((r) => r.folders).length ? "No copy is away from home"
                : `${plural(bare.length, "folder has", "folders have")} no copy away from home`,
            text: `A fire or a burglar would take them all. Back up online as well, or to a drive that you keep somewhere else. ${RULE}`,
            act: add };
    }
    return { title: "A second backup would make it three copies",
        text: `On a USB drive or a NAS at home, it also comes back faster than over the internet. ${RULE}`, act: add };
}
