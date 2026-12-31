// Synthetic data for the browser preview. Nothing here is anyone's real
// configuration: names, paths and numbers are invented, in the shapes the Go
// views return (see the struct of the same name in gui/*.go).

import { human } from "../dom";
import { count } from "../format";
import { NOT_HERE, quoted } from "../where";
import { withoutStorage, type Scenario } from "./scenario";

const GiB = 1024 ** 3;
const MiB = 1024 ** 2;
const now = Date.now();
const iso = (msAgo: number) => new Date(now - msAgo).toISOString();
const H = 3600_000;
const D = 24 * H;

function ago(ms: number): string {
    if (ms < H) return `${Math.max(1, Math.round(ms / 60000))} min ago`;
    if (ms < D) return `${Math.round(ms / H)} h ago`;
    return ms < 2 * D ? "yesterday" : `${Math.round(ms / D)} days ago`;
}
// when is humanTime in gui/app.go: "3 Dec 2026, 04:00". stamp is how Backups has it, where
// a column of them reads as one: "2026-12-03 04:00".
function when(ms: number): string {
    const at = new Date(now - ms);
    return `${at.getDate()} ${at.toLocaleString("en-US", { month: "short" })} ${at.getFullYear()}, ${stamp(ms).slice(11)}`;
}
function stamp(ms: number): string {
    const at = new Date(now - ms);
    return new Date(at.getTime() - at.getTimezoneOffset() * 60000).toISOString().slice(0, 16).replace("T", " ");
}

type Src = {
    id: string; name: string; path: string; cat: string; prio: string; sched: string; lastAgo: number; ok: boolean; bytes: number; files: number;
    archived?: boolean; missing?: boolean; partial?: number; error?: string; tags?: string[]; deleted?: boolean; isNew?: boolean; off?: boolean;
    // unread is one that this PC never backed up, with storage that nobody has looked into yet,
    // found one whose backups turned up there, and inUse an archived one with files in it here.
    unread?: boolean; found?: boolean; inUse?: boolean;
    // Whether it goes by its category's schedule, once that was chosen here.
    follows?: boolean;
    // The storage that it goes to, where that is not its category's, and what has backups of it from before.
    to?: string[]; was?: string[];
    // How the backup in one storage stands, where that is not how it is above. part is one that
    // was made while one of the folder's paths was not there, and vanished is that there were
    // newer ones, which something else than this PC deleted. left is that those didn't come along
    // when the storage moved.
    at?: Record<string, { lastAgo?: number; ok?: boolean; error?: string; partial?: number; never?: boolean; part?: boolean; vanished?: boolean; left?: boolean }>;
};

type Keep = { daily: number; weekly: number; monthly: number };
type Cat = { id: string; name: string; colour: string; priority: string; sched: string; keep: Keep; to: string[] };

// Store is a place backups go to, as Settings, Home and upkeep each show it.
type Store = {
    name: string;
    url: string;
    where?: string; // what people call the place, where that is not its address
    host?: string; // a server that says itself how full it is
    capacity?: number; free?: number; total?: number;
    signIn?: string; keyId?: string; needs?: string; password?: string;
    guarded?: boolean; external?: boolean; sheetDue?: boolean; sheetAmiss?: "here" | "old"; isNew?: boolean;
    absent?: string; error?: string; remembered?: boolean;
    notFound?: boolean; // nothing answered where it should be
    damaged?: boolean; // some of what is stored there
    // What became of a repair of that: checks go on, or no copy was found of some of it.
    // ?repair=checking, mended (no check comes by itself) or lost is that from the start, and
    // ?repair=partly what the next one ends with.
    mended?: "checking" | "mended" | "lost";
    unchecked?: "never" | "lately"; // no check has got through it for weeks, or ever
    // Whose it is, where somebody gave this PC a part of theirs, and how much. They can
    // have stopped it, or taken it back, with what was archived in it.
    lentBy?: string; limitBytes?: number;
    stopped?: boolean; takenBack?: string; lost?: string[];
    holds?: number; // what is in it, where that is not up to the folders here
    kept?: string; // "home" or "away", where somebody has said so
    moved?: boolean; // it goes on in another place than it was in: see moveStorage
};

// movable is storage that Spareshelf can go on with somewhere else, as in gui/moved.go.
const movable = (r: Store) => !r.external && !r.takenBack && /^([a-z]:|\\\\|sftp:|s3:)/i.test(r.url);

// device is what storage is on, a drive, a NAS or a server, and isAway whether that is away
// from home: deviceOf and away in gui.
const device = (url: string) => (/^[a-z]:/i.test(url) ? url[0]
    : /^\\\\([^\\]+)/.exec(url)?.[1] ?? /^(?:sftp|rest|s3):(?:https?:)?(?:\/\/)?(?:[^@/]*@)?([^:/]+)/.exec(url)?.[1] ?? url).toLowerCase();
const isAway = (r: Store) => (r.kept ? r.kept === "away" : !/^([a-z]|nas(\.local)?)$/.test(device(r.url)));
const overInternet = (r: Store) => isAway(r) && device(r.url).length > 1; // and no drive kept somewhere else

// Space is a part of the storage here that somebody else was given, as config.Space and
// seenSpace in gui/given.go have it.
type Space = {
    id: string; to: string; storage: string; where: string; login: Record<string, string>;
    limitBytes: number; keptBytes?: number; givenAt: string; until?: string; stoppedAt?: string;
    // When it was to be taken back, when the first of it was deleted, and when nothing was left.
    backAt?: string; clearedAt?: string; emptyAt?: string;
    seen?: string; use: Record<string, any>; noLogin?: boolean; ending?: boolean; keeping?: boolean;
    // What comes of looking into it, where that is not what is known already.
    finds?: { error?: string; refused?: boolean };
};

// What each importance keeps, as config.DefaultFor.
const KEEP: Record<string, Keep> = {
    critical: { daily: 14, weekly: 8, monthly: 24 }, normal: { daily: 7, weekly: 4, monthly: 12 }, bulk: { daily: 1, weekly: 0, monthly: 0 },
};
const CATS: Omit<Cat, "to">[] = [
    { id: "docs", name: "Documents", colour: "#6aa9ff", priority: "normal", sched: "daily at 04:00", keep: KEEP.normal },
    { id: "irreplaceable", name: "Irreplaceable", colour: "#f2b84b", priority: "critical", sched: "daily at 04:00", keep: KEEP.critical },
    { id: "projects", name: "Projects", colour: "#4cc38a", priority: "normal", sched: "every 6 hours", keep: KEEP.normal },
    { id: "media", name: "Media", colour: "#b58cff", priority: "bulk", sched: "manual", keep: KEEP.bulk },
];

// A server that was set up by hand, where backups can only be added, a drive
// that was added on the page for it, and a part of a friend's server.
const BOX: Store = { name: "personal", url: "sftp:storagebox:personal", host: "storagebox", capacity: 1024 * GiB, guarded: true };
const USB: Store = { name: "BACKUP", url: "E:\\Spareshelf backups", free: 1370 * GiB, total: 1863 * GiB };
// ?second=here has a folder on the PC's own disk in place of that drive, in Demo and in One.
const HERE: Store = { name: "This PC", url: "C:\\Spareshelf backups", free: 204 * GiB, total: 953 * GiB };
const LENT: Store = {
    name: "Your space from Cat", url: "sftp://demo@203.0.113.5:22/spareshelf", where: "spareshelf on demo@203.0.113.5", signIn: "sign-in password",
    lentBy: "Cat", limitBytes: 100 * GiB,
};
const MENDED: Record<string, Store["mended"]> = { checking: "checking", mended: "mended", lost: "lost" };
// Where an invitation leads to.
const INVITED = "sftp://demo@203.0.113.7:22/spareshelf";

// What is wrong with a recovery sheet that was kept, in the words of gui/addstorage.go.
const SHEET = {
    here: "It is only on this PC, and it is for when this PC is gone. Print it, or copy it to a USB stick or your phone.",
    old: "The one you kept is out of date: where the storage is, or what opens it, has changed since. Save it again, and throw the old one away.",
};

// A name can be 60 long, and nothing in it has to break.
const LONG_NAME = "Wolfeschlegelsteinhausenbergerdorff-Featherstonehaugh-Smythe";

// storesFor is where each scenario backs up to: the three above in Demo, only the
// drive in One, every kind there is in 2,000 rows, and in Worst case one of
// everything that can be the matter.
function storesFor(sc: Scenario): Store[] {
    if (withoutStorage()) return [];
    switch (sc) {
        case "demo": {
            // ?lent=here, stopped or back is a PC with nothing but a space from a friend, and
            // ?lent=two one that has its own as well, from when the friend took theirs back.
            const lent = ask("lent"), back = { takenBack: iso(2 * D), holds: 0 };
            if (lent === "two") return [BOX, USB, { ...LENT, ...back }];
            if (lent) return [{ ...LENT, stopped: lent === "stopped", ...(lent === "back" ? { ...back, lost: ["Old laptop"] } : {}) }];
            // ?second=drawer or away is a drive that is not plugged in, and damaged one on which
            // something is damaged: see SECOND. For ?archive= see archiveCopy. ?checks=lately or
            // never is a server that no check gets through any more, or ever did. ?sheet=here or old
            // is what is wrong with the recovery sheet of that server and of the friend's.
            const second = ask("second") ?? "", unchecked = (ask("checks") ?? undefined) as Store["unchecked"];
            const sheetAmiss = (ask("sheet") ?? undefined) as Store["sheetAmiss"];
            // ?silent=today or days is that nobody has answered at the server and at the friend's.
            const silent = ask("silent") ? { error: "The storage could not be found on the network.", notFound: true, remembered: true } : {};
            const box = { ...BOX, damaged: ask("archive") === "hurt", unchecked, sheetAmiss, ...silent };
            return [box, /drawer|away/.test(second) ? { ...USB, remembered: true, absent: "the drive BACKUP",
                error: "The drive BACKUP is not plugged in. Plug it in, and unlock it if it is encrypted." }
                : second === "here" ? HERE : { ...USB, damaged: second === "damaged", mended: MENDED[ask("repair") ?? ""] }, { ...LENT, sheetAmiss, ...silent }];
        }
        case "pictures": return [{ ...BOX, name: "Online" }, { ...USB, name: "USB" }];
        case "one": return [{ ...(ask("second") === "here" ? HERE : USB), sheetDue: true }];
        case "many": return [
            BOX,
            ...Array.from({ length: 11 }, (_, i) => ({
                ...USB, name: `Storage ${i + 2}`, free: (i + 1) * 640 * GiB, total: 28 * 1024 * GiB,
                url: i % 2 ? `\\\\nas\\backups-${i + 2}\\Spareshelf backups` : `${"EFGHIJKLMNO"[i]}:\\Spareshelf backups`,
            })),
            { name: "My server", url: "sftp://me@203.0.113.5:2222/spareshelf", where: "spareshelf on me@203.0.113.5, port 2222", signIn: "sign-in password" },
            { name: "my-bucket", url: "s3:https://s3.eu-central-1.provider.example/my-bucket/spareshelf", where: "my-bucket/spareshelf at s3.eu-central-1.provider.example",
                signIn: "secret access key", keyId: "INVENTED-KEY-ID" },
            { name: "Set up by hand", url: "rest:https://backups.example/me/" },
        ];
        case "worst": {
            const label = "The big one in the bottom drawer of my desk"; // a name can be 40 long
            const drive = label.slice(0, 40), bucket = "a-bucket-name-that-goes-on-for-as-long-as-one-is-allowed-to-63c";
            return [
                { ...BOX, error: "The storage took too long to answer, so Spareshelf stopped waiting.", notFound: true, remembered: true },
                { name: "bulk", url: "sftp:storagebox:bulk", host: "storagebox", guarded: true, damaged: true, mended: MENDED[ask("repair") ?? ""],
                    error: "The Storage Box took the sign-in and then hung up. It does that while “External reachability” is switched off for a login. Whoever the box belongs to can switch it on at Hetzner. If it is on, a scheduled run tries again by itself." },
                { name: drive, url: "H:\\Spareshelf backups", free: 12 * GiB, total: 1863 * GiB, remembered: true, sheetDue: true,
                    absent: `the drive ${drive}`, error: `The drive ${drive} is not plugged in. Plug it in, and unlock it if it is encrypted.` },
                { name: bucket.slice(0, 40), url: `s3:https://s3.dualstack.ap-southeast-2.provider.example/${bucket}/spareshelf`,
                    where: `${bucket}/spareshelf at s3.dualstack.ap-southeast-2.provider.example`, signIn: "secret access key", keyId: "INVENTED-KEY-ID",
                    needs: "secret access key", error: `no stored secret access key for ${bucket.slice(0, 40)} — set it on its row in Settings` },
                { name: "This PC", url: `C:\\Users\\${"a-user-name-that-goes-on-".repeat(4)}\\Spareshelf backups`, free: 2 * GiB, total: 953 * GiB, sheetDue: true },
                { name: "server", url: "sftp:storagebox:server", external: true },
                { ...LENT, name: `Your space from ${LONG_NAME}`.slice(0, 40), lentBy: LONG_NAME, holds: 99.4 * GiB, sheetDue: true, unchecked: "never",
                    url: `sftp://a-login@${"a-long-name-for-a-server.".repeat(3)}example:22/spareshelf`, where: `spareshelf on a-login@${"a-long-name-for-a-server.".repeat(3)}example` },
                { ...LENT, name: "Your space from Ann", lentBy: "Ann", holds: 41 * GiB, stopped: true, url: "sftp://ann@203.0.113.9:22/spareshelf", where: "spareshelf on ann@203.0.113.9" },
                { ...LENT, name: `The other one from ${LONG_NAME}`.slice(0, 40), lentBy: LONG_NAME, takenBack: iso(2 * D), holds: 0,
                    url: "sftp://b@203.0.113.9:22/spareshelf", where: "spareshelf on b@203.0.113.9",
                    lost: ["Recordings from before 2020", `${LONG_NAME} and everything that was ever recorded of them`, "Old laptop", "Old phone", "Scans"] },
                { name: "NAS", url: "\\\\nas.local\\backups\\Spareshelf backups", free: 640 * GiB, total: 7452 * GiB, sheetAmiss: "old" },
                { name: "The same drive again", url: "H:\\More backups", absent: `the drive ${drive}`, sheetAmiss: "here",
                    error: `The drive ${drive} is not plugged in. Plug it in, and unlock it if it is encrypted.` },
            ];
        }
        default: return [];
    }
}

// spacesFor is what others were given of that: somebody who has moved in and somebody who
// still can in Demo, forty people in 2,000 rows, and in Worst case a space for everything
// that can be the matter with one.
function spacesFor(sc: Scenario): Space[] {
    if (withoutStorage()) return [];
    let n = 0;
    const space = (to: string, limit: number, held: number, { use, ...more }: Partial<Space> = {}): Space => {
        n++;
        return {
            id: `space-${n}`, to, storage: BOX.name, limitBytes: limit * GiB, givenAt: iso(n * 41 * D), seen: iso(9 * H),
            where: `spareshelf on u123456-sub${n}@u123456-sub${n}.your-storagebox.de`, login: { kind: "hetzner", user: `u123456-sub${n}` }, ...more,
            use: {
                held: held * GiB, files: held ? 180 * n : 0, part: false, beside: 0, atLeast: false, movedIn: held > 0, backups: held ? 30 + n : 0,
                newest: held ? iso(n * 5 * H) : undefined, gone: false, theirs: true, says: { limitBytes: limit * GiB, stopped: !!more.stoppedAt },
                binned: 0, binnedMore: false, binnedIn: 0, ...use,
            },
        };
    };
    switch (sc) {
        case "demo": return [space("Ann", 100, 42), space("Ben", 50, 0, { givenAt: iso(3 * D), until: iso(-4 * D) })];
        case "many": return Array.from({ length: 40 }, (_, i) => space(`Friend ${i + 1}`, (i + 1) * 10, ((i * 37) % 104) / 100 * (i + 1) * 10));
        case "worst": {
            const PiB = 1024 ** 2, who = () => `${LONG_NAME.slice(0, -2)}${n + 11}`, bucket = "a-bucket-name-that-goes-on-for-as-long-as-one-is-allowed-to-63c";
            const s3 = (): Partial<Space> => ({
                storage: bucket.slice(0, 40), where: `${bucket}/spareshelf at s3.dualstack.ap-southeast-2.provider.example`,
                login: { kind: "s3", keyId: "AN-INVENTED-KEY-ID-THAT-IS-AS-LONG-AS-THEY-COME", bucket },
            });
            const nas: Partial<Space> = { storage: "NAS", where: `\\\\nas.local\\${"a-share-without-breaks-".repeat(4)}\\Spareshelf backups`,
                login: { kind: "nas", path: `\\\\nas.local\\${"a-share-without-breaks-".repeat(4)}` } };
            const server: Partial<Space> = { where: `spareshelf on a-login@${"a-long-name-for-a-server.".repeat(3)}example, port 2222`, login: { kind: "sftp", user: "a-login" } };
            const nothing = { files: 0, held: 0, movedIn: false, backups: 0, newest: undefined };
            const back = { backAt: iso(2 * D), clearedAt: iso(2 * D), emptyAt: iso(2 * D), use: nothing };
            const cut = { backAt: iso(5 * H), clearedAt: iso(5 * H) }, elsewhere = { limitBytes: 300 * GiB, takenBack: true };
            return [
                space(who(), PiB, 1.3 * PiB, { use: { beside: 0.2 * PiB * GiB, atLeast: true, backups: 12345, newest: iso(400 * D) } }),
                space(who(), PiB, 0.97 * PiB),
                space(who(), 1, 0.2, { stoppedAt: iso(12 * D) }),
                space(who(), 300, 0, { seen: undefined, finds: { error: "The storage gave no answer in time. Try again later." } }),
                space(who(), 300, 120, { noLogin: true, ...server }),
                space(who(), 300, 120, { finds: { refused: true, error: "The server refused the sign-in. Check the user name and the password, and at Hetzner that “Allow external reachability” is on for that login." } }),
                space(who(), 300, 120, { use: { theirs: false } }),
                space(who(), 300, 120, { use: { gone: true, held: 0, files: 0, movedIn: false } }),
                space(who(), 300, 120, { use: { says: undefined, beside: 40 * GiB } }),
                space(who(), 300, 120, { use: { says: { limitBytes: 250 * GiB } } }),
                space(who(), 300, 120, { use: { says: { limitBytes: 300 * GiB, stopped: true } } }),
                space(who(), 300, 0, { until: iso(3 * D) }),
                space(who(), 300, 0, { until: iso(-3 * D) }),
                space(who(), 1023, 1022.4, { use: { part: true } }),
                space(who(), 300, 0, { use: { part: true } }),
                space(who(), 300, 120, { seen: iso(9 * D), finds: { error: "The storage gave no answer in time. Try again later." } }),
                space(who(), 300, 120, { backAt: iso(5 * H) }),
                space(who(), 300, 70, { ...cut, seen: iso(4 * H), use: { movedIn: false, backups: 0 } }),
                space(who(), 300, 120, { ...cut, finds: { error: "The connection dropped. Spareshelf tries again later." } }),
                space(who(), 300, 120, { ...cut, seen: iso(4 * H), use: { theirs: false } }),
                space(who(), 300, 120, { use: { says: elsewhere } }),
                space(who(), 300, 0, { use: { says: elsewhere } }),
                space(who(), 300, 120, { backAt: iso(1 * H), ending: true }),
                space(who(), 300, 120, { backAt: iso(1 * H), keeping: true }),
                space(who(), 300, 0, back),
                space(who(), 300, 0, { ...server, ...back }),
                space(who(), 4096, 3000, s3()),
                space(who(), 300, 0, { ...s3(), ...back }),
                space(who(), 300, 90, { ...nas, use: { binned: 512 * GiB, binnedMore: true } }),
                space("X", 1, 0, { ...nas, use: { binned: 90 * 1024 ** 2, binnedIn: 90 * 1024 ** 2 } }),
                space(who(), 300, 0, { ...nas, ...back }),
            ];
        }
        default: return [];
    }
}

// viewSpace is what the page shows of a space, as the function of that name in
// gui/given.go. tried is what came of looking into it just now.
function viewSpace({ finds, keptBytes, ending, keeping, clearedAt, emptyAt, ...s }: Space, tried: Space["finds"] = {}) {
    // What was found before the first of it was deleted says nothing of how far that came, and
    // what is there once nothing was left has nothing to do with it.
    if (emptyAt || (clearedAt && !ending && (s.seen ?? "") <= clearedAt)) {
        Object.assign(s, { seen: undefined, use: {
            held: 0, files: 0, part: false, beside: 0, atLeast: false, movedIn: false, backups: 0, gone: false, theirs: false, binned: 0, binnedMore: false, binnedIn: 0,
        } });
    }
    const known = !!s.seen, back = !!s.backAt, { says, theirs } = s.use, used = known ? s.use.held + s.use.beside : 0;
    const elsewhere = known && !back && theirs && !!says?.takenBack, most = Math.max(s.limitBytes, keptBytes ?? 0);
    return {
        ...s, used, noLogin: !!s.noLogin, refused: !!tried.refused, error: tried.error, other: known && !theirs, cleared: !!clearedAt, elsewhere,
        over: theirs && !back && !elsewhere && used - most > most / 100 ? used - most : 0,
        state: ending ? "ending" : keeping ? "keeping" : emptyAt || (elsewhere && !s.use.files && !s.use.part) ? "back" : back || elsewhere ? "cut"
            : s.stoppedAt ? "stopped" : !known ? "" : s.use.movedIn ? "used" : s.until && s.until < iso(0) ? "expired" : "invited",
        note: back || elsewhere || !known || !theirs || s.use.gone ? "" : !says ? "missing"
            : says.limitBytes !== s.limitBytes || !!says.stopped !== !!s.stoppedAt ? "other" : "",
    };
}

// whyDue is what Home has to say of a space, as spacesDue in gui/given.go.
function whyDue(s: Space): string {
    const v = viewSpace(s, s.finds);
    if (["ending", "keeping", "back"].includes(v.state)) return "";
    return v.other ? "other" : v.use.gone ? "gone" : v.state === "cut" ? "cut" : v.over ? "over"
        : (v.error || v.noLogin) && (v.seen ?? v.givenAt) < iso(7 * D) ? "unseen" : v.use.part ? "part" : "";
}

// The storages each of CATS goes to, by their places in the list above.
const GOES: Record<Scenario, number[][]> = {
    demo: [[0, 1], [0, 1], [2], [1]], worst: [[0, 2, 10, 1], [2, 10], [4, 9], [3, 8], [8]], empty: [], one: [], many: [[0, 1], [0, 1, 2], [2], [3]],
    pictures: [[0, 1], [0, 1], [0, 1], [0, 1]],
};

// SECOND is what ?second= makes of the backups on the drive in Demo: too old, failed, without
// a part of the folder, damaged, or on a drive that was not plugged in for a while, or for
// longer than is good.
const SECOND: Record<string, NonNullable<Src["at"]>[string]> = {
    late: { lastAgo: 5 * D }, failed: { ok: false, error: "There is not enough space on the disk." }, part: { part: true }, damaged: {},
    drawer: { lastAgo: 12 * D }, away: { lastAgo: 45 * D },
};

// Two paths on one drive, as filepath.VolumeName tells it.
const sameDrive = (a: string, b: string) => /^[a-z]:/i.test(a) && a.slice(0, 2).toLowerCase() === b.slice(0, 2).toLowerCase();

// keepsIn is what a folder of this importance keeps in a category, as
// config.Category.Keeps.
function keepsIn(c: Cat, own: string): Keep {
    const levels = Object.keys(KEEP), more = levels.indexOf(c.priority) - levels.indexOf(own);
    if (!own || !more) return c.keep;
    const pick = more > 0 ? Math.max : Math.min, k = KEEP[own];
    return { daily: pick(c.keep.daily, k.daily), weekly: pick(c.keep.weekly, k.weekly), monthly: pick(c.keep.monthly, k.monthly) };
}

const DEMO: Src[] = [
    { id: "s1", name: "Documents", path: "C:\\Users\\demo\\Documents", cat: "docs", prio: "critical", sched: "daily at 04:00", lastAgo: 5 * H, ok: true, bytes: 12 * GiB, files: 48213 },
    { id: "s2", name: "Photos", path: "D:\\Photos", cat: "irreplaceable", prio: "critical", sched: "daily at 04:00", lastAgo: 6 * H, ok: true, bytes: 210 * GiB, files: 61022, tags: ["family"] },
    { id: "s3", name: "Game saves", path: "C:\\Users\\demo\\Saved Games", cat: "irreplaceable", prio: "critical", sched: "hourly", lastAgo: 40 * 60000, ok: true, bytes: 820 * MiB, files: 1310, at: { BACKUP: { never: true } } },
    { id: "s4", name: "Website", path: "C:\\Users\\demo\\Projects\\website", cat: "projects", prio: "normal", sched: "every 6 hours", lastAgo: 3 * H, ok: true, partial: 3, bytes: 1.4 * GiB, files: 22014, error: "3 files could not be read (in use by another program)", tags: ["code"], was: ["BACKUP"] },
    { id: "s5", name: "Recordings", path: "C:\\Users\\demo\\Videos\\Captures", cat: "media", prio: "bulk", sched: "daily at 04:00", lastAgo: 2 * D, ok: true, bytes: 96 * GiB, files: 412 },
    { id: "s6", name: "Old laptop", path: "D:\\Backup of old laptop", cat: "docs", prio: "normal", sched: "manual", lastAgo: 40 * D, ok: true, bytes: 55 * GiB, files: 90211, archived: true },
];

// What the README's pictures show, and what is in the first of these folders.
const PICTURED: Src[] = [
    { id: "p1", name: "Documents", path: "C:\\Users\\demo\\Documents", cat: "docs", prio: "normal", sched: "hourly", lastAgo: 25 * 60000, ok: true, bytes: 12 * GiB, files: 8213 },
    { id: "p2", name: "Pictures", path: "C:\\Users\\demo\\Pictures", cat: "irreplaceable", prio: "critical", sched: "hourly", lastAgo: 20 * 60000, ok: true, bytes: 210 * GiB, files: 61022 },
    { id: "p3", name: "Desktop", path: "C:\\Users\\demo\\Desktop", cat: "docs", prio: "normal", sched: "hourly", lastAgo: 24 * 60000, ok: true, bytes: 820 * MiB, files: 310 },
    { id: "p4", name: "Website", path: "C:\\Users\\demo\\Projects\\Website", cat: "projects", prio: "normal", sched: "every 6 hours", lastAgo: 3 * H, ok: true, bytes: 1.4 * GiB, files: 2014 },
    { id: "p5", name: "Films", path: "D:\\Films", cat: "media", prio: "bulk", sched: "daily at 04:00", lastAgo: 15 * H, ok: true, bytes: 96 * GiB, files: 412 },
    { id: "p6", name: "Old laptop", path: "D:\\Old laptop", cat: "docs", prio: "normal", sched: "manual", lastAgo: 40 * D, ok: true, bytes: 55 * GiB, files: 90211, archived: true },
];
const PICTURED_FILES: [name: string, bytes: number, ago: number, files?: number][] = [
    ["Garden", 48 * MiB, 9 * D, 61], ["House", 310 * MiB, 3 * D, 184], ["Letters", 22 * MiB, 30 * H, 240], ["Recipes", 95 * MiB, 6 * D, 132], ["Taxes", 140 * MiB, 20 * D, 77],
    ["Book list.txt", 6200, 12 * D], ["Budget 2026.xlsx", 88400, 26 * 60000], ["Packing list.docx", 24100, 41 * D], ["Phone numbers.txt", 3100, 70 * D],
    ["Travel plans.docx", 412000, 2 * D], ["Wedding speech.docx", 31800, 160 * D],
];

// LED is where the links in Worst case's first folder lead.
const LED = ["E:\\Recordings", "\\\\nas.local\\share\\" + "a-folder-without-breaks-".repeat(5), "D:\\写真\\2026", "D:\\Everywhere else", "F:\\x"];

const WORST: Src[] = [
    { id: "w1", name: "A source whose name goes on far longer than any table column was ever drawn to hold, and then some more", path: "C:\\Users\\a-very-long-user-name\\Documents\\Projects\\Clients\\2026\\Northwind Traders International\\Deliverables\\Final\\Really final\\v12", cat: "docs", prio: "critical", sched: "daily at 04:00", lastAgo: 30 * D, ok: false, bytes: 9.9 * 1024 * GiB, files: 987654321, error: "Fatal: unable to open repository at sftp:u000000@u000000.your-storagebox.de:/home/restic/a/very/long/path/that/never/breaks/anywhere/at/all: ssh: handshake failed: read tcp 192.0.2.10:51234->203.0.113.5:23: wsarecv: An existing connection was forcibly closed by the remote host.", tags: ["code", "credentials", "client-work", "do-not-delete", "very-long-tag-name-without-breaks"] },
    { id: "w2", name: "写真とビデオ 📸🎥 Ünïcödé", path: "D:\\写真\\2026\\家族旅行", cat: "irreplaceable", prio: "critical", sched: "hourly", lastAgo: 2 * 60000, ok: true, bytes: 0, files: 0, missing: true },
    { id: "w3", name: "x", path: "C:\\x", cat: "projects", prio: "bulk", sched: "manual", lastAgo: 400 * D, ok: true, bytes: 1, files: 1 },
    { id: "w4", name: "superlongunbrokentokenwithoutanyspacesatallsothatwrappingmustbreakit", path: "\\\\nas.local\\share\\superlongunbrokenfoldernamewithoutanyspacesatallsothatwrappingmustbreakit", cat: "media", prio: "normal", sched: "every 6 hours", lastAgo: 3 * D, ok: true, partial: 1, bytes: 123456789012, files: 1, error: "1 item could not be read: C:\\pagefile.sys" },
    { id: "w5", name: "Archived and gone", path: "F:\\Unplugged drive", cat: "docs", prio: "normal", sched: "daily at 04:00", lastAgo: 900 * D, ok: true, bytes: 4 * GiB, files: 12, archived: true, missing: true, inUse: true },
    { id: "w6", name: "Music", path: "C:\\Users\\a-very-long-user-name\\Music", cat: "friends", prio: "normal", sched: "daily at 04:00", lastAgo: 9 * D, ok: true, bytes: 31 * GiB, files: 8123 },
    // It goes to every storage there is, and something else is the matter in each: see EVERYWHERE.
    { id: "w7", name: "A folder that is good in one place only, whatever else was tried with it, and that needs two lines", path: "D:\\Everywhere", cat: "projects", prio: "critical", sched: "daily at 04:00", lastAgo: 5 * H, ok: true, bytes: 70 * GiB, files: 31337 },
    { id: "w8", name: "Sent elsewhere", path: "D:\\Sent elsewhere", cat: "docs", prio: "normal", sched: "every 6 hours", lastAgo: 3 * H, ok: true, bytes: 8 * GiB, files: 512, to: ["NAS"], was: ["personal"] },
    { id: "w9", name: "From the PC before this one", path: "D:\\From the PC before this one", cat: "docs", prio: "normal", sched: "daily at 04:00", lastAgo: 3 * D, ok: true, bytes: 0, files: 0, to: ["bulk", "NAS"], unread: true },
];
const EVERYWHERE: NonNullable<Src["at"]>[string][] = [
    {}, { ok: false, error: "ssh: handshake failed: connection reset by peer" }, { lastAgo: 45 * D }, { never: true }, { partial: 1204, part: true },
    { ok: false, error: WORST[0].error }, { ok: false, error: "Ann has stopped backups into this storage for now." }, { lastAgo: 9 * D }, { never: true },
];

// In Worst case these go to a part of a friend's storage that the friend has taken back.
const AT_FRIENDS: Omit<Cat, "to"> = { id: "friends", name: "At a friend's place", colour: "#e07a9b", priority: "normal", sched: "daily at 04:00", keep: KEEP.normal };

// The mock writes schedules in words; the Go side stores them like this.
const RAW: Record<string, string> = { "daily at 04:00": "04:00", hourly: "1h", "every 6 hours": "6h", manual: "" };
// inWords is one that was chosen on a page.
function inWords(at: string): string {
    const words = at === "manual" ? at : Object.keys(RAW).find((w) => RAW[w] === at) ?? (at.includes(":") ? `daily at ${at}` : `every ${at}`);
    RAW[words] ??= at;
    return words;
}

// nextOf is when a folder is due again, in the words of humanWhen in gui/app.go.
function nextOf(s: Src): string {
    const every = parseInt(RAW[s.sched]), at = new Date(now + every * H - s.lastAgo);
    return RAW[s.sched].includes(":") ? `tomorrow ${RAW[s.sched]}`
        : `${at.getDate() === new Date(now).getDate() ? "today" : "tomorrow"} ${at.toTimeString().slice(0, 5)}`;
}

// The other PC that keeps backups in the same repository. Its name can be as
// long as Windows allows one, and nothing in it has to break.
const OTHER_PC: Record<Scenario, string> = {
    demo: "LAPTOP", worst: "A-COMPUTER-NAME-AS-LONG-AS-WINDOWS-ALLOWS-ONE-TO-BE-63-LETTERS1", empty: "", one: "", many: "LAPTOP", pictures: "",
};

// Go's zero time, which it sends for something that has never happened.
const NEVER = "0001-01-01T00:00:00Z";

// ask reads what the address asks for besides a scenario.
const ask = (what: string) => new URLSearchParams(location.search).get(what);

// unreadable is why the settings can't be read, and all there is to show then: ?broken=1 is
// a file that nobody lets Spareshelf open, ?broken=newer one that a newer Spareshelf has saved.
const unreadable = () => ({
    1: "open C:\\Users\\demo\\AppData\\Roaming\\Spareshelf\\config.json: Access is denied.",
    newer: "a newer Spareshelf has saved these settings, and this one would lose what it doesn't know of them. Install the newer one again",
} as Record<string, string>)[ask("broken") ?? ""] ?? "";

// config.ErrNoStorage, which every reason given for it holds.
const NO_STORAGE = "no storage has been set up yet";

// What storage was to get as its password that was begun and never finished: see checkStorage.
const BEGUN_WITH = "wq4n-8hve-c2rt-m9kx-j5ya-7dfp";

// skip is one SkipItem of gui/skips.go: a folder name in force that nothing
// has now, unless told otherwise.
const skip = (name: string, more: object = {}) => ({
    name, patterns: [`**/${name}/**`], folder: true, skipped: true, ordinary: false, system: false, custom: false, online: false,
    folders: 0, files: 0, bytes: 0, projects: 0, where: [] as string[], ...more,
});

function sourcesFor(sc: Scenario): Src[] {
    switch (sc) {
        case "demo": return DEMO;
        case "worst": return WORST;
        case "pictures": return PICTURED;
        case "empty": return [];
        case "one": return [DEMO[0]];
        case "many": return Array.from({ length: 2000 }, (_, i) => {
            const b = DEMO[i % DEMO.length];
            return { ...b, id: `m${i}`, name: `${b.name} ${i + 1}`, path: `${b.path}\\${i + 1}`, lastAgo: (i % 97) * H + 60000, archived: false };
        });
    }
}

export class World {
    readonly sc: Scenario;
    readonly srcs: Src[];
    cats: Cat[];
    // What the preview's own saves changed, for this page load only.
    paused = false;
    savedSettings: Record<string, unknown> = {};
    // Where backups go, and what was added to it on this page load, and who else has a
    // part of it.
    readonly stores: Store[];
    spaces: Space[];
    // fresh is a PC that came without storage and never had any, so nothing on
    // it has ever been backed up. In Worst case there was some once: its folders
    // have old backups and nowhere for new ones.
    private readonly fresh: boolean;
    // ?halved=1, or up to 5: restores that were cut off, of an archived folder, of files chosen in
    // Files, of a whole backup into a folder, of several backups with nothing half done, and of a
    // folder that has come back some other way.
    halves: any[] = [];
    dropHalf(id: string) { this.halves = this.halves.filter((h) => h.id !== id); }
    constructor(sc: Scenario) {
        this.sc = sc;
        this.srcs = sourcesFor(sc);
        const [one = { name: "Films" }, two = one] = this.srcs;
        const half = (id: string, name: string, ago: number, more: object) =>
            ({ id, name, repo: "personal", bytes: 0, total: 0, kept: true, ended: iso(ago), until: iso(ago - 7 * D), ...more });
        this.halves = [
            half("a", one.name, 3 * H, { bytes: 212 * GiB, total: 640 * GiB, why: "The PC was turned off, or Spareshelf was ended, in the middle of it." }),
            half("b", `3 things of ${two.name}`, 26 * H, { bytes: 40 * MiB, total: 910 * MiB, dest: "D:\\Restored" }),
            half("c", two.name, 50 * H, { folder: `D:\\Restored\\Unfinished restore of ${two.name}`, dest: "D:\\Restored" }),
            half("d", `${two.name} (archived recordings)`, 60 * H, { kept: false, dest: "D:\\Restored" }),
            half("e", two.name, 70 * H, { bytes: 3 * GiB, settled: "The folder is no longer archived." }),
        ].slice(0, Number(ask("halved") ?? 0));
        // ?new=2: as many folders are still to be backed up for the first time. ?off=2: as many
        // are switched off. ?missing=2: as many aren't on this PC. A PC that was set up in the
        // place of another begins with ?missing=9&unread=9, and goes on with ?missing=9&found=9.
        const some = (what: string, then: Partial<Src>) =>
            this.srcs.filter((s) => !s.archived).slice(0, Number(ask(what))).forEach((s) => { Object.assign(s, then); });
        some("new", { isNew: true });
        some("off", { off: true });
        some("missing", { missing: true });
        some("unread", { unread: true });
        some("found", { found: true });
        // And ?inuse=1 has files in the archived ones.
        if (ask("inuse")) this.srcs.filter((s) => s.archived).forEach((s) => { s.inUse = true; });
        // What was archived in storage that is taken back is gone, and Spareshelf leaves the folder alone.
        if (ask("lent") === "back") this.srcs.filter((s) => s.archived).forEach((s) => { Object.assign(s, { archived: false, deleted: true, off: true }); });
        this.stores = storesFor(sc).map((r) => ({ ...r }));
        for (const s of this.srcs) s.was = s.was?.filter((name) => this.store(name));
        this.spaces = spacesFor(sc).filter((v) => this.store(v.storage));
        this.fresh = withoutStorage() && sc !== "worst";
        this.cats = [...CATS, ...(sc === "worst" ? [AT_FRIENDS] : [])].map((c, i) => ({
            ...c, to: this.storesAt(GOES[sc][i] ?? []),
            ...(sc === "worst" && !i ? { name: "A category with a name long enough to need wrapping in its column", keep: { daily: 9999, weekly: 520, monthly: 1200 } } : {}),
        }));
        const second = SECOND[ask("second") ?? ""];
        if (sc === "demo") {
            if (second) this.srcs.filter((s) => !s.archived && s.prio !== "bulk").forEach((s) => { s.at = { BACKUP: second }; });
            if (ask("second") === "drawer") this.cats[3].to = ["personal"]; // or it has the only copy of what is there
            if (ask("second") === "here") this.cats[0].to = [HERE.name];
            if (ask("lent") === "two") this.cats[2].to = [LENT.name, "personal"];
        }
        if (sc === "worst" && !withoutStorage()) {
            const s = this.srcs.find((x) => x.id === "w7")!;
            s.to = this.mine.map((r) => r.name);
            s.at = Object.fromEntries(s.to.map((name, i) => [name, EVERYWHERE[i]]));
        }
        // Every seventh in 2,000 rows goes its own way, for a list of all the ways there are.
        const ways = this.mine.length;
        if (sc === "many" && ways) this.srcs.filter((_, i) => i % 7 === 0).forEach((s, i) => { s.to = this.storesAt([i % ways, (i * 3) % ways]); });
        // Without storage there is none that a folder could go to.
        if (!this.stores.length) for (const s of this.srcs) s.to = undefined;
        // ?gone= is backups of the first two folders that something else than this PC deleted:
        // all of them everywhere (all) or in the first storage (one), or the newest there (newest).
        const gone = ask("gone");
        if (gone) for (const s of this.srcs.filter((x) => this.on(x)).slice(0, 2)) {
            const at = gone === "newest" ? { vanished: true, lastAgo: s.lastAgo + D } : { vanished: true, never: true };
            s.at = { ...s.at, ...Object.fromEntries(this.goes(s).slice(0, gone === "all" ? undefined : 1).map((repo) => [repo, at])) };
        }
        // What is archived is in the drive alone, for that to be missing where the drive's backups are now.
        const drive = this.somewhereElse();
        if (drive && /archive|older/.test(ask("moved")!)) for (const s of this.srcs) if (s.archived) s.to = [drive.name];
    }

    // storesAt is some of the storage by its places in the list, or the first there is.
    private storesAt(at: number[]): string[] {
        const some = at.filter((i) => this.stores[i]).map((i) => this.stores[i].name);
        return some.length ? [...new Set(some)] : this.stores.slice(0, 1).map((r) => r.name);
    }

    private catOf(s: Src): Cat {
        return this.cats.find((c) => c.id === s.cat)!;
    }

    // mine is the storage to back up to, which another machine's is not, and neither is
    // what its owner took back.
    private get mine(): Store[] {
        return this.stores.filter((r) => !r.external && !r.takenBack);
    }

    // goes is the storage that a folder goes to, the first one first: [""] where there is none.
    private goes(s: Src): string[] {
        const to = s.to ?? this.catOf(s).to;
        return to.length ? to : [""];
    }

    // stand is how every backup of a folder does, and whole how it does itself, which is as
    // well as the best of them: Look.Of in internal/report. Ages are in milliseconds, and good
    // is that of the newest one that worked, null where none has.
    private stand(s: Src) {
        const timed = !!RAW[s.sched] && this.on(s);
        const each = this.goes(s).map((repo) => {
            const r = this.store(repo), own = s.at?.[repo] ?? {}, gone = !!r?.takenBack, { ok, lastAgo, error, partial } = { ...s, ...own };
            const never = this.fresh || !!s.deleted || !!s.isNew || !!s.unread || gone || !!own.never;
            // One that failed had worked a day before, and in Worst case never.
            const good = never || (!ok && this.sc === "worst") ? null : ok ? lastAgo : lastAgo + D;
            return {
                repo, lentBy: r?.lentBy, stopped: r?.stopped, absent: r?.absent, damaged: r?.damaged, gone, never,
                deleted: !!s.deleted || gone || (never && !!(own.vanished || own.left)),
                vanished: own.vanished, left: own.left, lastAgo, ok: !never && ok, good, unread: (!!s.unread && !gone) || undefined,
                error: (!never && error) || "", partial: never ? 0 : partial ?? 0, part: !!own.part, late: timed && (!repo || good === null || good > 2 * D),
            };
        });
        const rank = (c: (typeof each)[number]) => (c.gone ? -1 : c.ok && !c.late ? (c.partial ? 2 : 3) : c.never ? 0 : 1);
        const [whole] = [...each].sort((a, b) => rank(b) - rank(a) || (a.good ?? Infinity) - (b.good ?? Infinity));
        if (rank(whole) > 1) for (const c of each) if (c.gone || (c.absent && (c.good ?? 0) <= 30 * D)) c.late = false;
        return { each, whole };
    }

    // lost is a folder whose storage was taken back, with every backup of it.
    private lost(s: Src): boolean {
        return this.goes(s).every((name) => this.store(name)?.takenBack);
    }

    // gone is that storage, as lost in gui/lent.go says it.
    private gone() {
        return this.stores.filter((r) => r.takenBack).map((r) => {
            const here = this.srcs.filter((s) => this.on(s) && this.goes(s).includes(r.name)), waiting = here.filter((s) => this.lost(s));
            return { name: r.name, lentBy: r.lentBy, at: r.takenBack, archived: r.lost ?? [], waiting: !!waiting.length, fewer: here.length - waiting.length || undefined };
        });
    }

    // shut is what stoppedStorage says beside it.
    private shut() {
        const gone = this.lostArchives();
        return this.mine.filter((r) => r.stopped).map((r) => ({
            name: r.name, lentBy: r.lentBy,
            archived: this.srcs.filter((s) => {
                const at = gone.find((l) => l.id === s.id)?.in ?? this.goes(s).filter((name) => this.mine.some((o) => o.name === name));
                return s.archived && at.length === 1 && at[0] === r.name;
            }).map((s) => ({ id: s.id, name: s.name })),
        }));
    }

    // targets is the storage to choose from, and goesTo some of it that was chosen, as in
    // gui/copies.go and gui/app.go.
    private targets() {
        return this.mine.map((r) => ({
            repo: r.name, where: r.where ?? r.url, lentBy: r.lentBy, stopped: r.stopped, away: isAway(r), absent: r.absent, damaged: r.damaged,
            with: this.mine.filter((o) => o !== r && device(o.url) === device(r.url)).map((o) => o.name),
        }));
    }
    private goesTo(names: string[]) {
        const url = (name: string) => { const r = this.store(name); return r && !r.takenBack ? device(r.url) : undefined; };
        return names.map((repo, i) => ({
            repo, lentBy: this.store(repo)?.lentBy, stopped: this.store(repo)?.stopped, takenBack: !!this.store(repo)?.takenBack, absent: this.store(repo)?.absent,
            with: names.slice(0, i).find((n) => url(n) !== undefined && url(n) === url(repo)),
        }));
    }

    // lostArchives is the archived folders whose archive is gone from some storage, as that
    // function in gui/archive.go has them. See archiveCopy for ?archive=.
    private lostArchives() {
        const drive = this.stores.find((r) => r.moved), away = drive && /archive|older/.test(ask("moved")!);
        const how = ask("archive") ?? (away ? (ask("moved") === "older" ? "lost" : "gone") : "");
        return !/^(lost|gone|earlier)$/.test(how) ? [] : this.srcs.filter((s) => s.archived).map((s) => {
            const at = this.goes(s).filter((name) => this.store(name) && !this.store(name)!.takenBack), n = how === "earlier" ? 1 : at.length;
            return {
                id: s.id, name: s.name, in: at.slice(n),
                from: at.slice(0, n).map((repo) => ({ repo, when: how === "gone" ? undefined : when(41 * D), moved: this.store(repo)!.moved })),
            };
        });
    }

    // copies counts them, and puts the folders together that have the same: gui/copies.go.
    private copies() {
        type In = { repo: string; lentBy?: string; away: boolean };
        const rows = new Map<string, any>(), url = (repo: string) => device(this.store(repo)!.url);
        const as = (repo: string): In => ({ repo, lentBy: this.store(repo)!.lentBy, away: isAway(this.store(repo)!) });
        const beside = (some: In[], repo: string) => some.find((o) => url(o.repo) === url(repo));
        for (const s of this.srcs) {
            if (s.off) continue;
            const here = (repo: string) => !s.archived && device(s.path) === url(repo), own = s.archived ? 0 : 1, some: In[] = [];
            const missing = own && s.missing ? "all" : undefined;
            const isGone = (repo: string) => this.lostIn(s, repo) === "all";
            const rest = this.stand(s).each.filter((c) => {
                if (!this.store(c.repo) || c.gone) return false;
                // Nothing new can come of a folder that isn't here, so its backup is as good as ever.
                const old = c.late && !missing;
                if (c.damaged || isGone(c.repo) || beside(some, c.repo) || (!s.archived && (c.good === null || old || c.part || here(c.repo)))) return true;
                some.push(as(c.repo));
                return false;
            });
            const once = [...some], out = rest.map(({ repo, good, late, damaged, unread, vanished }) => {
                const twin = beside(some, repo);
                if (isGone(repo)) return { repo, why: "gone" };
                if (!twin && !here(repo) && !beside(once, repo)) once.push(as(repo));
                return here(repo) ? { repo, why: "here" } : twin ? { repo, why: "with", with: twin.repo }
                    : { repo, why: damaged ? "damaged" : unread ? "unread" : good === null ? (vanished ? "gone" : "none") : late && !missing ? "late" : "part" };
            });
            const more = this.mine.filter((r) => own && !r.damaged && !this.goes(s).includes(r.name) && !beside(once, r.name) && !here(r.name)).map((r) => as(r.name));
            if (!own && !some.length && !out.length) continue;
            const row = {
                folders: [{ id: s.id, name: s.name, bytes: s.bytes, category: s.to ? undefined : this.catOf(s).name }],
                archived: !own, bulk: s.prio === "bulk", missing, in: some, out, more,
                count: some.length + (missing ? 0 : own), away: some.some((c) => c.away), once: once.length + own, onceAway: once.some((c) => c.away),
            };
            const key = JSON.stringify([own, row.bulk, missing, some, out, more]), same = rows.get(key);
            if (same) same.folders.push(...row.folders);
            else rows.set(key, row);
        }
        return [...rows.values()].sort((a, b) => a.bulk - b.bulk || a.count - b.count || a.away - b.away || b.folders.length - a.folders.length);
    }

    // on is a folder that is to be backed up at all, as config.Source.Backupable.
    private on(s: Src): boolean {
        return !s.archived && !s.off;
    }

    private get noStorage(): boolean {
        return !this.mine.length;
    }

    // stored is every folder with a backup.
    private get stored(): Src[] {
        return this.srcs.filter((s) => !this.bare(s));
    }

    // bare is a folder without one.
    private bare(s: Src): boolean {
        return this.stand(s).each.every((c) => c.never);
    }

    // storedIn is the storage with a folder's backups: where it goes now and where it went,
    // and with nowhere to go, where all of them went once. ever is with what is gone from there.
    private storedIn(s?: Src, ever = false): string[] {
        const some = s ? this.stand(s).each.filter((c) => c.repo && !c.never).map((c) => c.repo) : [];
        return some.length ? [...some, ...(s?.was ?? [])].filter((repo) => ever || this.lostIn(s!, repo) !== "all") : ["personal"];
    }

    // lostIn is what is left of an archived folder in storage that its archive is gone from:
    // a backup from before it was archived (older), or not even that (all).
    private lostIn(s: Src, repo: string): "older" | "all" | undefined {
        const from = s.archived ? this.lostArchives().find((l) => l.id === s.id)?.from.find((f) => f.repo === repo) : undefined;
        return from && (from.when ? "older" : "all");
    }

    // blockerOf is why a folder can't leave this PC, as archivable in
    // gui/archive.go says it.
    private blockerOf(s: Src): string {
        if (s.archived) return "already archived";
        const to = this.goes(s).map((name) => this.store(name));
        for (const r of to) {
            if (!r) return NO_STORAGE;
            if (r.lentBy && r.sheetDue) return `the recovery sheet for “${r.name}” has not been saved yet`;
            if (r.takenBack) return `${r.lentBy} has taken back “${r.name}”`;
            if (r.damaged) return `some of what is in “${r.name}” is damaged, so what is only there might not come back`;
            if (sameDrive(s.path, r.url)) return `its backups ${to.length > 1 ? `in “${r.name}” ` : ""}are on the same drive, so that would free next to nothing`;
        }
        const shut = to.find((r) => r!.stopped);
        if (shut) return `${shut.lentBy} has stopped “${shut.name}”, so nothing more can be stored there for now`;
        return "";
    }

    private sheetsDue(): string[] {
        return this.mine.filter((r) => r.sheetDue).map((r) => r.name);
    }

    private amissIn(r: Store) {
        return r.sheetDue || r.takenBack ? undefined : r.sheetAmiss;
    }

    private store(name: string): Store | undefined {
        return this.stores.find((r) => r.name === name);
    }

    // own is the importance a folder has that its category does not.
    private own(s: Src): string {
        return s.prio === this.catOf(s).priority ? "" : s.prio;
    }

    sources() {
        if (unreadable()) return { categories: null, sources: null, allTags: null, targets: null, noStorage: false, error: unreadable() } as any;
        const view = (c: ReturnType<World["stand"]>["whole"]) => ({
            repo: c.repo, lentBy: c.lentBy, stopped: c.stopped, takenBack: c.gone, absent: c.absent, damaged: c.damaged,
            lastRun: c.never ? "" : ago(c.lastAgo), lastOk: c.ok, neverRun: c.never,
            unread: c.unread, deleted: c.deleted, leftBehind: c.deleted && c.left, vanished: c.vanished, overdue: c.late, lastError: c.error,
            lastSuccess: c.ok || c.never ? "" : c.good === null ? "never" : ago(c.good),
            partial: !!c.partial, skipped: c.partial,
        });
        return {
            categories: this.cats.map((c) => ({
                id: c.id, name: c.name, priority: c.priority, schedule: RAW[c.sched], to: this.goesTo(c.to),
                keeps: Object.fromEntries(Object.keys(KEEP).map((p) => [p, keepsIn(c, p)])),
            })),
            targets: this.targets(),
            sources: this.srcs.map((s) => {
                const cat = this.catOf(s), blocker = this.blockerOf(s), { each, whole } = this.stand(s), on = !!RAW[s.sched] && this.on(s) && !this.noStorage;
                // As whenDue in gui/scheduler.go says it.
                const next = on && !s.missing ? each.find((c) => (c.vanished || c.left || c.never && !c.deleted) && !c.absent) : undefined;
                return {
                    id: s.id, name: s.name, kind: "folder", category: s.cat, catName: cat.name, catColour: cat.colour,
                    paths: [s.path], tags: s.tags ?? [], priority: s.prio, schedule: RAW[s.sched] ?? "", scheduleLabel: s.sched,
                    ownPriority: this.own(s), keep: keepsIn(cat, s.prio), ownKeep: false,
                    inherits: this.follows(s),
                    catSchedule: RAW[cat.sched], catScheduleLabel: cat.sched,
                    ...view(whole), copies: each.map(view), ownStorage: !!s.to, enabled: this.on(s) || !!s.archived,
                    missing: !!s.missing && !s.off, missingPaths: s.missing && !s.off ? [s.path] : [],
                    ...(s.id === "s1" ? { leadsTo: ["D:\\Scans"], leads: 1 } : s.id === "w1" ? { leadsTo: LED.slice(0, 3), leads: 5000 } : {}),
                    nextRun: !on || this.lost(s) ? "" : next ? "now" : this.sc === "pictures" ? nextOf(s) : "tomorrow 04:00", dueNow: !!next,
                    dueReason: !next ? "" : next.vanished || next.left ? `its last backup is gone from “${next.repo}”`
                        : each.every((c) => c.never) ? "never backed up" : `not in “${next.repo}” yet`,
                    archived: !!s.archived, archivedAt: s.archived ? ago(s.lastAgo) : "", ageOut: "", inUse: (s.archived && s.inUse) || undefined,
                    archivedIn: s.archived ? this.goes(s).filter((name) => this.store(name) && !this.store(name)!.takenBack) : [],
                    lost: this.lostArchives().find((l) => l.id === s.id),
                    canArchive: !blocker, canDelete: !this.noStorage && !this.lost(s), blocker,
                    bytes: s.bytes, files: s.files,
                };
            }),
            allTags: [...new Set(this.srcs.flatMap((s) => s.tags ?? []))],
            noStorage: this.noStorage,
            error: "",
        };
    }

    setPriority(id: string, p: string) {
        const s = this.srcs.find((x) => x.id === id)!;
        s.prio = p || this.catOf(s).priority;
    }
    setCategory(id: string, sched: string, priority: string, keep: Keep) {
        const c = this.cats.find((x) => x.id === id)!;
        for (const s of this.srcs) if (s.cat === id && !this.own(s)) s.prio = priority;
        Object.assign(c, { priority, keep, sched: inWords(sched) });
        for (const s of this.srcs) if (s.cat === id && this.follows(s)) Object.assign(s, { follows: true, sched: c.sched });
    }

    // previewPrune is what a prune removes from the folders it is given, and from which
    // storage: a great many in Worst case, and in One not known yet.
    previewPrune(some = this.srcs.filter((s) => !s.archived), from = some.flatMap((s) => this.goes(s))) {
        return this.pruned(some.map((s) => s.name), from);
    }
    private pruned(fewer: string[], from: string[]) {
        const known = this.sc !== "one";
        const folders = known ? fewer.map((name, i) => ({ name, count: Math.ceil((this.sc === "worst" ? 98765 : 23) / (i + 1)) })) : [];
        return { known, removes: folders.reduce((n, f) => n + f.count, 0), folders, fewer, from: this.mine.map((r) => r.name).filter((n) => from.includes(n)) };
    }
    // previewKeeps is that for the folders a change has keeping less.
    previewKeeps(changed: (s: Src) => Keep) {
        return this.previewPrune(this.srcs.filter((s) => {
            const was = keepsIn(this.catOf(s), s.prio), now = changed(s);
            return !s.archived && (now.daily < was.daily || now.weekly < was.weekly || now.monthly < was.monthly);
        }));
    }
    // previewAdd is that for a folder put on the list, which was on it before
    // in Worst case and One.
    previewAdd(as: any) {
        const to = as.storage.length ? as.storage : this.cats.find((c) => c.id === as.category)?.to ?? [];
        return this.pruned(this.sc === "worst" || this.sc === "one" ? [as.name] : [], to);
    }
    // addFolder puts one on the list with what was chosen for it, and moveFolder puts one into
    // another category. What it was not given itself comes from there.
    addFolder(path: string, as: any) {
        const c = this.cats.find((x) => x.id === as.category)!;
        this.srcs.push({
            id: `added-${this.srcs.length}`, name: as.name, path, cat: c.id, prio: as.priority || c.priority, sched: as.schedule ? inWords(as.schedule) : c.sched,
            follows: !as.schedule, lastAgo: 0, ok: true, bytes: 194 * MiB, files: 3181, isNew: true, to: as.storage.length ? as.storage : undefined,
        });
        return this.noStorage ? `Added, but nothing backs it up yet, because ${NO_STORAGE}.` : "";
    }
    moveFolder(id: string, cat: string) {
        const s = this.srcs.find((x) => x.id === id)!, to = this.cats.find((c) => c.id === cat)!, follows = this.follows(s);
        Object.assign(s, { cat, prio: this.own(s) || to.priority, follows, sched: follows ? to.sched : s.sched });
        return "";
    }
    previewMove(goes: (s: Src) => boolean, cat: string) {
        const to = this.cats.find((c) => c.id === cat);
        return this.previewKeeps((s) => (to && goes(s) ? keepsIn(to, this.own(s)) : keepsIn(this.catOf(s), s.prio)));
    }
    rename(id: string, name: string) {
        (this.srcs.find((s) => s.id === id) ?? this.cats.find((c) => c.id === id))!.name = name;
        return "";
    }
    setSchedule(id: string, at: string) {
        const s = this.srcs.find((x) => x.id === id)!;
        Object.assign(s, { follows: !at, sched: at ? inWords(at) : this.catOf(s).sched });
        return "";
    }
    // follows is whether a folder goes by the schedule of its category. Documents do, and the
    // rest set their own.
    private follows(s: Src): boolean {
        return s.follows ?? (s.cat === "docs" && s.sched === "daily at 04:00");
    }

    addCategory(name: string) {
        if (this.cats.some((c) => c.name.toLowerCase() === name.toLowerCase())) return { id: "", error: `There is a category called ${name} already.` };
        const id = `cat-${this.cats.length + 1}`;
        this.cats = [...this.cats, { id, name, colour: "#5cc8c2", priority: "normal", sched: "hourly", keep: KEEP.normal, to: this.cats[0].to }];
        return { id };
    }
    removeCategory(id: string, into: string) {
        for (const s of this.srcs) if (s.cat === id) this.moveFolder(s.id, into);
        this.cats = this.cats.filter((c) => c.id !== id);
        return "";
    }
    // previewSend is that for folders which go to storage that has backups of them from before.
    previewSend(now: (s: Src) => string[] | undefined) {
        const back = (s: Src) => (s.archived ? [] : (s.was ?? []).filter((n) => !this.goes(s).includes(n) && now(s)?.includes(n)));
        const some = this.srcs.filter((s) => back(s).length);
        return this.previewPrune(some, some.flatMap(back));
    }
    previewPriority(id: string, p: string) {
        return this.previewKeeps((s) => keepsIn(this.catOf(s), s.id === id ? p || this.catOf(s).priority : s.prio));
    }
    previewCategory(id: string, priority: string, keep: Keep) {
        return this.previewKeeps((s) => (s.cat === id
            ? keepsIn({ ...this.catOf(s), priority, keep }, this.own(s) || priority) : keepsIn(this.catOf(s), s.prio)));
    }

    dashboard(): any {
        if (unreadable()) return { error: unreadable(), loaded: true };
        const none = this.noStorage;
        const stored = this.fresh ? 0 : this.srcs.reduce((a, s) => a + s.bytes / 3, 0), stand = this.srcs.map((s) => this.stand(s).whole);
        const failing = stand.filter((c) => !c.never && !c.ok).length, partial = stand.filter((c) => c.ok && c.partial && !c.late).length;
        const overdue = stand.filter((c) => c.late).length;
        // Worst case: the server timed out, so personal and the host figure are
        // the ones remembered from three hours ago, and bulk was never measured.
        const worst = this.sc === "worst", then = iso(worst ? 3 * H : ask("silent") === "days" ? 4 * D : 0);
        const box = this.mine.find((r) => r.host);
        const inIt = (r: Store) => r.holds ?? (this.fresh || r.isNew ? 0 : Math.round(this.srcs.filter((s) => this.storedIn(s).includes(r.name)).reduce((a, s) => a + s.bytes / 3, 0)));
        const used = this.mine.filter((r) => r.host).reduce((a, r) => a + inIt(r), 0);
        const holds = Math.max(1024 * GiB, used * 1.02);
        return {
            // report.Dashboard, embedded in DashboardView.
            host: box ? { host: box.host, totalBytes: holds, usedBytes: used, freeBytes: holds - used, available: true, remembered: worst, measuredAt: then }
                : { host: "", totalBytes: 0, usedBytes: 0, freeBytes: 0, available: false, measuredAt: NEVER },
            newVersion: this.newer(), version: "0.7.0",
            noStorage: none, sheetsDue: this.sheetsDue(),
            sheetsAmiss: this.stores.filter((r) => this.amissIn(r)).map((r) => ({ name: r.name, why: this.amissIn(r) })),
            damaged: this.stores.filter((r) => r.damaged).map((r) => ({ name: r.name, found: iso(4 * D), lentBy: r.lentBy, external: r.external,
                repairable: !r.external && !r.lentBy, checking: r.mended === "checking", mended: r.mended === "mended",
                lost: r.mended === "lost" ? this.gaps() : undefined })),
            unchecked: this.stores.filter((r) => r.unchecked).map((r) => ({
                name: r.name, last: r.unchecked === "never" ? undefined : iso(31 * D),
                why: "stopped because the PC was turned off, or Spareshelf was ended by force",
            })),
            repos: this.mine.map((r, i) => {
                const known = !r.error || r.remembered;
                return {
                    name: r.name, url: r.url, host: r.host, bytes: known ? inIt(r) : 0, snapshots: known && inIt(r) ? 120 - i : 0, capacityBytes: r.capacity ?? 0,
                    reachable: !r.error, remembered: !!r.remembered, measuredAt: !known ? NEVER : r.remembered ? then : iso(0),
                    error: r.error, absent: r.absent, needs: r.needs, notFound: r.notFound, freeBytes: r.free, totalBytes: r.total,
                    lentBy: r.lentBy, limitBytes: r.limitBytes, stopped: r.stopped,
                };
            }),
            restores: this.halves,
            lost: this.gone(), stopped: this.shut(), lostArchives: this.lostArchives(), movable: this.stores.filter(movable).map((r) => r.name),
            spaces: this.spaces.filter(whyDue).map((s) => {
                const { id, to, storage, limitBytes, used, seen } = viewSpace(s);
                return { id, to, storage, limitBytes, used, since: seen, why: whyDue(s) };
            }),
            categories: this.cats.map((c) => {
                const mine = this.srcs.filter((s) => s.cat === c.id);
                return { id: c.id, name: c.name, colour: c.colour, bytes: Math.round(mine.reduce((a, s) => a + (this.lost(s) ? 0 : s.bytes / 3), 0)), sources: mine.length };
            }).filter((c) => c.sources > 0),
            copies: this.copies(),
            protection: this.srcs.map((s) => {
                const comes = !!RAW[s.sched] && this.on(s) && !s.missing, { each, whole } = this.stand(s);
                const view = (c: typeof whole) => ({
                    repo: c.repo, absent: c.absent, gone: c.gone, lastRun: c.never ? NEVER : iso(c.lastAgo), lastOk: c.ok, neverRun: c.never, unread: c.unread,
                    deleted: c.deleted, leftBehind: c.deleted && c.left, vanished: c.vanished,
                    overdue: c.late, overdueBy: c.late && !c.never ? ago(c.lastAgo - D) : "", lastError: c.error, partial: !!c.partial, skipped: c.partial,
                    lastGood: c.good === null ? NEVER : iso(c.good), waiting: c.never && comes,
                });
                return {
                    sourceId: s.id, name: s.name, category: s.cat, priority: s.prio, enabled: this.on(s), archived: !!s.archived, scheduled: s.sched !== "manual",
                    bytesTotal: s.bytes, missing: s.missing && this.on(s) ? "all" : undefined, ...view(whole), copies: each.map(view),
                };
            }),
            recent: this.allRuns().slice(0, 8),
            protectedCount: none ? 0 : this.srcs.length - failing - overdue - partial, overdueCount: overdue, failingCount: failing, partialCount: partial,
            storedBytes: stored, generatedAt: new Date(now).toISOString(),

            localDisks: this.disks(),
            reclaimableBytes: none || this.fresh ? 0 : this.srcs.filter((s) => !s.archived && !s.missing).reduce((n, s) => n + s.bytes, 0), error: "", loading: worst, loaded: true,
            resticNote: worst ? "restic 0.21.0 is newer than Spareshelf has been tested with (0.19 to 0.20). A new restic can report errors differently, so a failed or partial backup might show as a success. Check the next backup’s Activity entry, and look for a Spareshelf update." : "",
        };
    }

    // The PC's drives: one in Empty and One, a second SSD in Demo, and in
    // Worst case a nearly full system drive, many partitions and an external
    // disk with a long label that a source lives on.
    disks() {
        const disk = (letter: string, label: string, free: number, total: number, more: object = {}) =>
            ({ root: `${letter}:\\`, name: `${label} (${letter}:)`, freeBytes: free * GiB, totalBytes: total * GiB, system: letter === "C", external: false, sources: 0, ...more });
        switch (this.sc) {
            case "empty": return [disk("C", "Local disk", 180, 953)];
            case "one": return [disk("C", "Local disk", 180, 953, { sources: 1 })];
            case "worst": return [
                disk("C", "Local disk", 2, 953, { sources: 3 }),
                disk("D", "Games and other very large things that would not fit anywhere else", 0.4, 1863, { sources: 1 }),
                disk("E", "Recovery", 0.6, 0.9),
                disk("G", "An external USB disk with a long volume label", 1800, 1863, { external: true, sources: 2 }),
            ];
            case "many": return ["C", "D", "E", "F", "H", "I"].map((l, i) => disk(l, `Volume ${i + 1}`, 100 + i * 40, 953, { sources: i * 100 }));
            default: return [disk("C", "Local disk", 242, 953, { sources: 4 }), disk("D", "Games", 163, 932, { sources: 1 })];
        }
    }

    // Every run, newest first: three per source (one in 2,000 rows), a
    // restore with warnings, and upkeep of the repositories. Worst case adds
    // a long run of the same failure and a restic error that is a paragraph.
    allRuns(): any[] {
        if (this.fresh) return [];
        // One after another where a folder goes to several, as both can start at once.
        const runs: any[] = this.srcs.filter((s) => !s.unread).flatMap((s, i) => this.storedIn(s, true).flatMap((repo, j) => {
            const n = this.sc === "many" || s.found ? 1 : 3, c = this.stand(s).each.find((x) => x.repo === repo) ?? this.stand(s).whole;
            return Array.from({ length: n }, (_, k) => {
                const unchanged = k === 2, well = c.ok || k > 0;
                const of = {
                    started: iso(c.lastAgo + k * D - j * 90_000), action: "backup", sourceId: s.id, sourceName: s.name, category: s.cat, repo,
                    snapshotId: (i * 7919 + j * 104729 + k).toString(16).padStart(64, "0"), files: s.files, bytesTotal: s.bytes,
                };
                // Of one that turned up in storage there is only what the storage tells.
                if (s.found) return { ...of, duration: 0, outcome: "success", found: iso(5 * 60000) };
                return {
                    ...of, duration: (40 + i) * 1e9, outcome: well ? "success" : "partial",
                    // One in which nothing changed says nothing about what is in the folder.
                    ...(unchanged ? { files: 0, bytesTotal: 0 } : {}), bytesStored: unchanged ? 0 : Math.round(s.bytes / 50), bytesFreed: 0,
                    filesNew: unchanged ? 0 : Math.round(s.files / 40), filesChanged: unchanged ? 0 : Math.round(s.files / 90),
                    filesUnmodified: unchanged ? 0 : s.files - Math.round(s.files / 40) - Math.round(s.files / 90),
                    errorCount: well ? 0 : 3, error: k === 0 ? c.error : "", unchanged,
                    missing: !well && this.sc === "worst" ? [s.path] : undefined,
                };
            });
        }));
        if (this.srcs.length) {
            const s = this.srcs[0], [repo] = this.storedIn(s);
            runs.push({
                started: iso(5 * 3600_000), duration: 12e9, action: "restore", sourceId: `${repo}/source:${s.id}`,
                sourceName: "letter.docx, notes", repo, outcome: "success", snapshotId: "ab".repeat(32),
                files: 2, bytesTotal: 48_000,
                warnings: this.sc === "worst"
                    ? Array.from({ length: 20 }, (_, i) => `C:\\Users\\demo\\Documents\\A folder with a long name ${i}\\${"deep\\".repeat(6)}file-${i}.docx was left as it is`)
                    : ["notes was left as it is: it is newer on disk than in the backup"],
            });
            runs.push({
                started: iso(9 * 3600_000), duration: 1800e9, action: "check", sourceId: `repo:${repo}`,
                sourceName: repo, repo, outcome: this.sc === "worst" ? "failed" : "success",
                error: this.sc === "worst" ? "Fatal: repository contains errors: pack 3f1a… is damaged. " + "restic said more. ".repeat(40) : "",
                warnings: this.lostArchives().flatMap((l) => l.from.filter((f) => f.repo === repo)
                    .map(() => `the archive of ${l.name} (backup cccccccc) is no longer in it`)),
            });
            runs.push({
                started: iso(4 * 3600_000), duration: 95e9, action: "prune", sourceId: `repo:${repo}`,
                sourceName: repo, repo, outcome: "success", removed: this.sc === "worst" ? 98765 : this.sc === "one" ? 1 : 44,
            });
        }
        // What this PC found to be gone.
        for (const s of this.srcs) for (const c of this.stand(s).each.filter((c) => c.vanished)) {
            runs.push({
                started: iso(6 * 60000), found: iso(6 * 60000), duration: 0, action: "delete", sourceId: s.id, sourceName: s.name, category: s.cat, repo: c.repo,
                outcome: "success", snapshotId: "9".repeat(64), emptied: c.never || undefined,
                error: `${c.never ? "All" : "The newest"} backups of ${s.name} are gone from “${c.repo}”, and ${NOT_HERE}.`
                    + (c.never ? "" : ` The last one left there is from ${when(c.good!)}.`),
            });
        }
        // And what didn't come along when its storage moved.
        for (const s of this.srcs) for (const c of this.stand(s).each.filter((c) => c.left)) {
            runs.push({
                started: iso(0), leftBehind: true, duration: 0, action: "delete", sourceId: s.id, sourceName: s.name, category: s.cat, repo: c.repo,
                outcome: "success", snapshotId: "8".repeat(64), emptied: c.never || undefined,
                error: `“${c.repo}” is somewhere else now, and ` + (c.never ? `there is no backup of ${s.name} in it.`
                    : `the newest backups of ${s.name} didn't come along. The last one there is from ${when(c.good!)}.`),
            });
        }
        // What was taken back: from somebody here, and by whoever lent this PC a part.
        for (const v of this.spaces) {
            if (!v.emptyAt) continue;
            runs.push({
                started: v.emptyAt, duration: 41e9, action: "delete", sourceId: `space:${v.id}`, sourceName: `${v.to}'s space`, repo: v.storage,
                outcome: "success", files: 412, bytesFreed: 42 * GiB,
            });
        }
        for (const r of this.stores) {
            if (!r.takenBack) continue;
            runs.push({
                started: r.takenBack, duration: 0, action: "delete", sourceId: `repo:${r.name}`, sourceName: r.name, repo: r.name,
                outcome: "success", emptied: true, error: `${r.lentBy} has taken back “${r.name}” and deleted the backups in it.`,
            });
        }
        if (this.sc === "worst") {
            for (let k = 0; k < 30; k++) {
                runs.push({
                    started: iso(k * 1800_000 + 60_000), duration: 3e9, action: "backup", sourceId: "gone",
                    sourceName: "An old folder that was removed and had a very long name that wraps", repo: "bulk",
                    outcome: "failed", error: "ssh: handshake failed: connection reset by peer", interrupted: false,
                });
            }
        }
        return runs.sort((a, b) => b.started.localeCompare(a.started));
    }

    // Activity filters and pages as the Go side does (gui/app.go).
    activity(q: any = {}) {
        const all = this.allRuns();
        const sourceOf = (r: any) => {
            const id = String(r.sourceId ?? "").split("/").pop()!;
            return id.replace(/^(source|aged):/, "");
        };
        const outcomeIs = (r: any, want: string) => {
            // Storage that its owner took back went as it should, for them.
            const lost = r.action === "delete" && (r.sourceId.startsWith("repo:") || !!r.found || !!r.leftBehind);
            switch (want) {
                case "": case undefined: return true;
                case "problems": return !r.interrupted && (lost || r.outcome === "failed" || r.outcome === "partial");
                case "stopped": return r.interrupted || r.outcome === "cancelled";
                case "unchanged": return !!r.unchanged;
                default: return !r.interrupted && !lost && r.outcome === want;
            }
        };
        const matched = all.filter((r) => (!q.source || sourceOf(r) === q.source)
            && (!q.action || r.action === q.action) && outcomeIs(r, q.outcome));
        const seen = new Set<string>();
        const sources: any[] = [];
        for (const r of all) {
            const id = sourceOf(r), space = id.startsWith("space:");
            if (!id || seen.has(id) || (r.sourceId !== id && !id.startsWith("repo:"))) continue;
            seen.add(id);
            sources.push(id.startsWith("repo:") || space ? { id, name: space ? r.sourceName : id.slice(5), repo: true } : { id, name: r.sourceName });
        }
        sources.sort((a, b) => Number(!!a.repo) - Number(!!b.repo) || a.name.localeCompare(b.name));
        const from = q.offset ?? 0;
        return { runs: matched.slice(from, from + (q.limit || 200)), total: matched.length, sources, error: "" };
    }

    snapshots() {
        const snaps = this.stored.flatMap((s) => this.storedIn(s).map((repo) => ({ s, repo, at: this.newestIn(s, repo) }))).slice(0, 2000).map(({ s, repo, at }, i) => ({
            // Eight letters of it, which is how restic shows one.
            id: (0xa0000000 + i * 104729).toString(16), repo, label: s.name,
            when: stamp(at), unix: Math.floor((now - at) / 1000), ago: ago(at),
            tags: [`source=${s.id}`, ...(s.tags ?? [])], paths: [s.path],
        })).sort((a, b) => b.unix - a.unix);
        const errors: { repo: string; error: string; kept?: boolean; unplugged?: boolean }[] = [
            ...(this.sc === "worst" ? [
                { repo: "bulk", kept: true, error: "Something else is at work in this storage, maybe on another PC, and has it locked. If nothing is running there, an interrupted run left the lock behind, and Spareshelf clears it once it is half an hour old." },
                { repo: "personal", error: "The storage took too long to answer, so Spareshelf stopped waiting." },
            ] : []),
            ...this.mine.filter((r) => r.absent).map((r) => ({ repo: r.name, error: `${r.absent} is not plugged in`, kept: true, unplugged: true })),
        ];
        const missing = errors.filter((e) => !e.kept).map((e) => e.repo);
        return { snapshots: snaps.filter((s) => !missing.includes(s.repo)), loading: false, loaded: true, errors };
    }

    schedule() {
        const none = this.noStorage, gone = this.stores.find((r) => r.takenBack);
        if (unreadable()) {
            return { holding: true, reason: `nothing is backed up, because the settings ${ask("broken") === "newer" ? "are from a newer Spareshelf" : "can't be read"}`,
                nextRun: "", nextName: "", dueCount: 0, autoStart: true, version: "0.0.0-mock" } as any;
        }
        return {
            paused: this.paused, holding: (none || this.sc === "worst") && !this.paused,
            reason: none ? (gone ? `${gone.lentBy} has taken back “${gone.name}”, so its folders are no longer backed up` : NO_STORAGE)
                : this.sc !== "worst" ? ""
                : ask("wait") === "game" ? "a game is running — bulk folders wait until it ends"
                : `waiting for the backups of ${this.srcs[0]?.name} and ${this.srcs[1]?.name} to finish`,
            nextRun: none || this.sc === "empty" ? "" : this.sc === "pictures" ? nextOf(this.srcs[0]) : "today 22:00", nextName: none ? "" : this.srcs[0]?.name ?? "",
            dueCount: none ? this.srcs.filter((s) => this.on(s)).length : this.sc === "worst" ? 3 : 0, autoStart: true, autoStartStale: false, autoStartTarget: "", autoStartProblem: "",
            signInFailedAt: "", version: "0.0.0-mock",
        };
    }

    // ?new=1, and the worst case, have a newer version than this one.
    newer() {
        return (this.sc === "worst" || ask("new")) && !this.savedSettings.ignoreNewVersions ? "0.12.0" : undefined;
    }

    settings() {
        if (unreadable()) {
            const none = { uploadLimit: 0, connections: 0, readConcurrency: 0, sessions: 0, checkEveryDays: 0, pruneEveryDays: 0, healthchecksUrl: "", maintenanceKey: "" };
            return { settings: { ...none, verifyRestores: false, throttleWhileGaming: false, schedulePaused: false }, storage: null, targets: null, categories: null,
                noStorage: false, needsMaintenanceKey: false, spaces: 0, restic: "", schedule: this.schedule(), exePath: "C:\\Programs\\Spareshelf\\Spareshelf.exe", portable: false,
                error: unreadable() } as any;
        }
        const configPath = `C:\\Users\\${this.sc === "worst" ? "a-user-name-that-goes-on-".repeat(4) : "demo"}\\AppData\\Roaming\\Spareshelf\\config.json`;
        // Only a server where backups can be added and not deleted has a key of
        // its own for deleting them.
        const guarded = this.stores.some((r) => r.guarded);
        return {
            noStorage: this.noStorage, needsMaintenanceKey: guarded, newVersions: { version: this.newer(), newest: !this.newer(), at: iso(3 * H) },
            // Worst case without storage is after a slip in that file.
            configNote: this.noStorage && this.sc === "worst"
                ? "Spareshelf’s settings file could not be read (parse config: invalid escape sequence `\\B` in string), so it is using the copy from "
                    + `21 Dec 16:35. Check your folders, keys and settings for anything changed since. The unreadable file is kept as ${configPath}.unreadable-20261221-163512.`
                : "",
            settings: {
                uploadLimit: this.sc === "worst" ? 20 : 0, connections: 6, readConcurrency: 4, sessions: 2, verifyRestores: true, throttleWhileGaming: true,
                schedulePaused: false, healthchecksUrl: this.sc === "worst" ? "https://hc-ping.example/" + "x".repeat(80) : "",
                checkEveryDays: 7, pruneEveryDays: 30, maintenanceKey: guarded ? "C:\\Users\\demo\\.ssh\\maintenance_ed25519" : "",
                ...this.savedSettings,
            },
            storage: this.stores.map((r) => ({
                name: r.name, where: r.where ?? r.url, capacityBytes: r.capacity, external: !!r.external,
                signIn: r.signIn, keyId: r.keyId, guarded: !!r.guarded, sheetDue: !!r.sheetDue && !r.takenBack, sheetAmiss: this.amissIn(r),
                lentBy: r.lentBy, limitBytes: r.limitBytes, stopped: r.stopped, takenBack: r.takenBack, given: this.givenOf(r.name), away: isAway(r), overInternet: overInternet(r), movable: movable(r),
            })),
            targets: this.targets(),
            spaces: this.spaces.length,
            categories: this.cats.map((c) => {
                const mine = this.srcs.filter((s) => s.cat === c.id);
                return {
                    id: c.id, name: c.name, colour: c.colour, schedule: RAW[c.sched], scheduleLabel: c.sched,
                    priority: c.priority, retention: c.keep, storage: c.to,
                    sources: mine.length, inheriting: mine.filter((s) => this.follows(s)).length,
                };
            }),
            restic: "C:\\Tools\\restic.exe", schedule: this.schedule(), exePath: "C:\\Programs\\Spareshelf\\Spareshelf.exe", portable: false, error: "",
        };
    }

    // maintenance is when each was last looked after: never, for one added on
    // this page load. In Worst case bulk is damaged and another PC was writing
    // to it when it was to be pruned. Of what was taken back there is nothing to
    // look after.
    maintenance() {
        const worst = this.sc === "worst";
        return this.stores.filter((r) => !r.takenBack).map((r, i) => ({
            repo: r.name, external: !!r.external, needs: r.needs, canPrune: true, pruneDeferred: false, checkOk: false, pruneOk: false,
            ...(r.isNew || r.needs ? {} : { lastCheck: `${3 + i} days ago`, checkOk: true, lastPrune: i % 2 ? "" : "12 days ago", pruneOk: true }),
            ...(r.damaged ? { canPrune: false, blocker: "damage was found in it on 14 Dec 2026, 04:12, and deleting anything could make that worse",
                checkOk: false, checkError: `Fatal: repository contains errors: pack 3f2a… is damaged. ${"restic said more. ".repeat(worst ? 20 : 0)}`,
                damaged: true, checking: r.mended === "checking", mended: r.mended === "mended", lost: r.mended === "lost" ? this.gaps() : undefined,
                noRepair: r.external ? `Another machine writes its backups to “${r.name}”, so it is repaired there.` : undefined } : {}),
            ...(r.unchecked ? { lastCheck: r.unchecked === "never" ? "" : "31 days ago", halfChecked: 37 } : {}),
            ...(r.damaged && worst ? {
                lastPrune: "yesterday", pruneOk: false, pruneDeferred: true,
                pruneError: `${r.name} was locked by the machine that writes to it for more than 5 minutes, so nothing was changed. It will be tried again in 15 minutes.`,
            } : {}),
            ...(r.external ? {
                policy: "keeps 14 days of SERVER's backups, and is cleaned up every 30 days", quietHours: "02:00-05:00",
                snapshots: 337, sizeBytes: 41 * GiB, spanDays: 14, measured: "2 days ago",
            } : {}),
        }));
    }

    // gaps is what a repair found no copy of: one file, or in Worst case far too many.
    gaps() {
        if (this.sc !== "worst") return { files: 1, names: ["C:\\Users\\demo\\Videos\\Holiday 2019.mp4"] };
        return { files: 1204, folders: 2, backups: 3, names: LED.map((n) => `C:\\x\\${n}\\${"Holiday-".repeat(12)}.mp4`), unasked: [this.stores[2].name], noRoomHere: 2,
            noRoomNames: ["C:\\x\\Film.mkv", "C:\\x\\Other.mkv"], refused: 1, refusedNames: [`C:\\x\\${"Notes-".repeat(12)}.docx`], refusedWhy: "The process cannot access the file because it is being used by another process",
            folderNames: ["C:\\x\\Scans", `C:\\x\\${"Letters-".repeat(12)}`], folderIn: [this.stores[0].name], others: ["LAPTOP", "DESK"] };
    }

    repairPreview(repo: string) {
        const others = this.mine.filter((r) => r.name !== repo && !r.external), r = this.store(repo);
        return { from: others.filter((o) => !o.absent).map((o) => o.name), away: others.filter((o) => o.absent).map((o) => o.name),
            reads: this.sc === "worst" ? 8 : ask("repair") === "reads" ? 1 : 0, parts: 8, lost: r?.mended === "lost" ? this.gaps() : undefined };
    }

    repaired(repo: string, gaveUp = false): string {
        const r = this.store(repo)!, partly = !gaveUp && (ask("repair") === "partly" || this.sc === "worst");
        r.mended = partly ? "lost" : "checking";
        return gaveUp ? `“${repo}” has only what can be read in it now. It is checked now, to make sure.`
            : partly ? `“${repo}” was repaired: 3 damaged files in its backups are whole again. No copy was found of Holiday 2019.mp4. In Settings you can have the part kept that can still be read.`
            : `“${repo}” was repaired: 3 damaged files in its backups are whole again. It is checked now, to make sure.`;
    }

    heartbeat() {
        return { configured: this.sc !== "empty", at: "2 min ago", healthy: this.sc !== "worst", message: this.sc === "worst" ? "1 folder needs attention" : "healthy", error: "" };
    }

    coverage() {
        return this.sc !== "worst" ? [] : [
            { source: WORST[0].name, path: "C:\\Users\\x\\Docs\\Linked", target: "E:\\Somewhere else entirely", files: 12034, bytes: 3 * GiB },
            { source: WORST[2].name, path: "C:\\x\\mail.pst", target: "E:\\Mail\\mail.pst", files: 1, bytes: 9 * GiB, file: true },
            { source: WORST[4].name, path: "", target: `${LED.slice(0, 3).join(", ")} and 4997 more`, files: 61234, bytes: 180 * GiB, links: 5000 },
        ];
    }

    // The first-run checklist: only a PC that has never finished a backup,
    // which here is the empty scenario. ?stick= plugs in the key stick of an old PC (see
    // setUpFromStick), ?restic=none is a Spareshelf whose own copy of it is gone,
    // ?copied=1 a PC that has copied its keys and passwords already, and ?first=failed one
    // whose first backup came to nothing.
    setup() {
        if (this.sc !== "empty") return null;
        return {
            ...(ask("restic") === "none" ? { restic: "", resticError: "Restic, the program that does the storing, is missing or does not run. Install Spareshelf again, which brings it." }
                : { restic: "C:\\Programs\\Spareshelf\\restic.exe" }),
            ...(ask("first") === "failed" ? { noStorage: false, repos: [{ name: "BACKUP", password: true }] }
                : { noStorage: this.noStorage, repos: this.mine.map((r) => ({ name: r.name, password: !r.needs, lentBy: r.lentBy })) }),
            sheetsDue: this.sheetsDue(),
            folders: this.paused ? [] : ["Documents", "Desktop", "Pictures"], paused: this.paused,
            ...(ask("first") === "failed" ? { failed: { folder: "Documents", at: iso(2 * H), reason: "the storage is full, so nothing more can be put there" } } : {}),
            autoStart: false, monitoring: false, maintenanceKey: false, needsMaintenanceKey: false,
            newVersion: this.newer(), version: "0.7.0",
            keyVault: ask("keys") === "none" || !!ask("copied"), keysCopied: !!ask("copied"),
            sticks: ask("stick") && !ask("copied") ? [{ root: "E:\\", label: "KINGSTON (E:)" }] : [],
        };
    }

    // places are the drives storage can go on: none in Empty, so that there is
    // a page without any to look at.
    places() {
        const place = (letter: string, label: string, free: number, total: number, inside = false) =>
            ({ root: `${letter}:\\`, name: `${label} (${letter}:)`, freeBytes: free * GiB, totalBytes: total * GiB, inside });
        switch (this.sc) {
            case "empty": return ask("stick") ? [place("E", "KINGSTON", 28, 29)] : [];
            case "one": return [place("E", "BACKUP", 1370, 1863)];
            case "worst": return [
                place("G", "An external USB disk with a long", 0.4, 1863),
                place("E", "USB drive", 0, 0),
                place("D", "Games and other very large thing", 0.4, 1863, true),
            ];
            case "many": return [..."EGHIJKLMNOPQ"].map((l, i) => place(l, `Volume ${i + 1}`, 100 + i * 40, 953, i > 8));
            default: return [place("F", "SanDisk", 58, 115), place("D", "Games", 163, 932, true)];
        }
    }

    // storeAt is the storage that what was typed leads to, by the names and in
    // the words of internal/storage/sheet.go.
    private storeAt(d: any): Store {
        const at = d.folder?.trim() || "spareshelf";
        switch (d.kind) {
            case "hetzner": return {
                name: "Storage Box", url: `sftp://${d.user}@${d.user}.your-storagebox.de/${at}`,
                where: `${at} on ${d.user}@${d.user}.your-storagebox.de`, signIn: "sign-in password",
            };
            case "sftp": return {
                name: d.host, url: `sftp://${d.user}@${d.host}:${d.port}/${at}`, where: `${at} on ${d.user}@${d.host}${d.port === "22" ? "" : `, port ${d.port}`}`,
                signIn: d.byKey ? undefined : "sign-in password",
            };
            case "s3": return {
                name: d.bucket, url: `s3:https://${d.endpoint}/${d.bucket}/${at}`, where: `${d.bucket}/${at} at ${d.endpoint}`,
                signIn: "secret access key", keyId: d.keyId,
            };
        }
        const url = `${d.path.trim().replace(/[\\/]+$/, "")}\\Spareshelf backups`;
        const place = this.places().find((p) => sameDrive(p.root, url));
        return {
            url, free: place?.freeBytes || undefined, total: place?.totalBytes || undefined,
            name: /^\\\\([^\\]+)/.exec(url)?.[1] ?? place?.name.replace(/ \(.:\)$/, "") ?? (/^c:/i.test(url) ? "This PC" : `Drive ${url[0].toUpperCase()}`),
        };
    }

    // checkStorage is what is found where a draft leads. What is typed picks the
    // answer to look at: an empty field is wrong, a server called "off" never
    // answers, and the password "wrong" is refused. One has backups there
    // already, and Worst case everything there can be to say about a place.
    // ?begun=ours is storage that this PC began to make and did not finish, used
    // the same with backups in it by now, and theirs one that nobody ever used.
    checkStorage(d: any) {
        const wrong: Record<string, string> = {};
        const needs = (field: string, msg: string, ok = !!String(d[field] ?? "").trim()) => { if (!ok) wrong[field] = msg; };
        const secret = (who: string) => needs("secret", `Type the password that goes with ${who || "that name"}.`);
        switch (d.kind) {
            case "folder":
                needs("path", "Write the folder out in full, such as E:\\Backups or \\\\nas\\backups.", /^([a-z]:|\\\\[^\\]+\\[^\\]+)/i.test(d.path.trim()));
                needs("path", "Pick a folder or a drive to keep the backups in.");
                break;
            case "hetzner":
                needs("user", "A Storage Box's user name is a u and a number, such as u123456, or u123456-sub1 for a sub-account. Hetzner shows it beside the box.",
                    /^u\d+(-sub\d+)?$/.test(d.user.trim()));
                secret(d.user.trim());
                break;
            case "sftp":
                needs("host", "Type the server's address, such as nas.local or 192.168.1.20.");
                needs("port", "A port is a number from 1 to 65535. It is 22 unless the server was set up otherwise.", /^\d{1,5}$/.test(d.port.trim()));
                needs("user", "Type the user name you sign in to the server with.");
                if (d.byKey) needs("keyFile", "Pick the key to sign in with, or have Spareshelf make one.");
                else secret(d.user.trim());
                break;
            case "s3":
                needs("endpoint", "Type the address your provider gives for S3, such as s3.eu-central-1.amazonaws.com.");
                needs("bucket", "Type the name of the bucket the backups go into.");
                needs("keyId", "Type the access key's ID, the shorter of its two halves.");
                needs("secret", "Type the secret access key. Providers show it once, when the key is made.");
        }
        const nothing = { found: false, where: "", name: "", freeBytes: 0, totalBytes: 0, cautions: null };
        if (Object.keys(wrong).length) return { ...nothing, wrong };
        if (d.host === "off") return { ...nothing, error: "There is no answer from off. Check the address, and that this PC is online." };
        if (d.secret === "wrong") {
            return { ...nothing, error: "The server refused the sign-in. Check the user name and the password, or, where you sign in with a key, that the key has been added on the server." };
        }
        const at = this.storeAt(d), has = this.stores.find((r) => r.url === at.url);
        if (has) return { ...nothing, error: `That is set up here already, as “${has.name}”.` };
        let name = at.name.slice(0, 37);
        for (let n = 2; this.stores.some((r) => r.name === name); n++) name = `${at.name.slice(0, 37)} ${n}`;
        const inside = this.places().find((p) => sameDrive(p.root, at.url))?.inside, windows = sameDrive("C:", at.url);
        const cautions = [
            (windows || this.sc === "worst") && "This is on the same disk as Windows. It brings back a file you delete or overwrite, but if that disk breaks, the backups go with it.",
            (inside || this.sc === "worst") && "This is a disk inside this PC. It survives the disk with Windows on it breaking, but not the PC being stolen or damaged.",
            this.sc === "worst" && "OneDrive looks after this folder. It uploads every backup, and may take files off this PC to save space, which Spareshelf then has to wait for. A folder outside OneDrive works better.",
            this.sc === "worst" && "Only 412.0 MiB is free there.",
            this.sc === "worst" && `“${WORST[0].name}”, “${WORST[1].name}”, “${WORST[3].name}” and 4 more are on the same drive. If it breaks or gets lost, the files and their backups go together.`,
        ].filter(Boolean);
        const begun = ask("begun"), unused = begun === "theirs", how = ask("moved");
        return {
            found: this.sc === "one" || !!ask("whose") || !!how || unused || begun === "used", unused,
            password: begun && !unused ? BEGUN_WITH : "", moved: how === "typed" ? undefined : this.movedFrom(this.somewhereElse()),
            where: at.where ?? at.url, name, freeBytes: at.free ?? 0, totalBytes: at.total ?? 0, cautions,
        };
    }

    // ?moved= is a drive of the list that is found where storage is to be added, with all that
    // was in it (all, or typed where only its password tells), without the newest backups (newest),
    // or also without what is archived in it, of which there is an older backup or none (older and
    // archive). An invitation then leads to where a friend has moved the space.
    private somewhereElse(): Store | undefined {
        return ask("moved") ? this.stores.find((r) => movable(r) && /^[a-z]:/i.test(r.url)) : undefined;
    }

    // movedFrom is what that comes to, as movedTo in gui/moved.go.
    private movedFrom(was?: Store) {
        const how = ask("moved");
        if (!how || !was) return undefined;
        const archived = /archive|older/.test(how) ? this.srcs.filter((s) => s.archived && this.goes(s).includes(was.name)) : [];
        return {
            name: was.name, from: was.where ?? was.url, lentBy: was.lentBy, missing: /all|typed/.test(how) ? 0 : how === "newest" ? 3 : 412,
            archives: archived.map((s) => ({ id: s.id, name: s.name, when: how === "older" ? when(41 * D) : undefined })),
            cautions: this.sc === "worst" ? [
                `“${OTHER_PC.worst}”, “PC” and 3 more have backups in it as well. If one of them still stores there, choose the new place on that PC too.`,
                `You gave ${LONG_NAME} space there, which stays on your list with its old address. If it has moved as well, give it to them again, so that they get the new one.`,
            ] : how === "newest" ? ["“LAPTOP” has backups in it as well. If it still stores there, choose the new place on that PC too."] : [],
        };
    }

    // moveStorage goes on with one where a draft leads. To a server called "busy" it never comes.
    moveStorage(d: any, name: string) {
        return d.host === "busy" ? { name: "", error: "Something is running or waiting its turn. Try again when that is done." } : this.goOnAt(name, this.storeAt(d));
    }
    moveInvited(name: string) {
        return this.goOnAt(name, {
            name, url: INVITED, where: "spareshelf on demo@203.0.113.7", signIn: "sign-in password", limitBytes: 250 * GiB,
        });
    }
    private goOnAt(name: string, at: Store) {
        const r = this.store(name)!, how = ask("moved")!;
        Object.assign(r, { ...at, name, moved: true, sheetAmiss: r.sheetDue ? undefined : "old", absent: undefined, error: undefined, remembered: undefined, needs: undefined });
        // The first folder has lost all it had there where an archive has, and the next only the newest.
        const some = /all|typed/.test(how) ? [] : this.srcs.filter((s) => this.on(s) && this.goes(s).includes(name)).slice(0, 2);
        some.forEach((s, i) => { s.at = { ...s.at, [name]: !i && how !== "newest" ? { left: true, never: true } : { left: true, lastAgo: s.lastAgo + D } }; });
        return { name };
    }

    // whose is what there is to ask about backups that are in storage already. ?whose=same is
    // about a PC with this one's name, account about another account's here, and several about a
    // few PCs. Without it they are another PC's, and with none it is not asked.
    private whose() {
        const pc = (name: string, ago: number, folders: string[], more = {}) => ({ name, at: iso(ago), folders, ...more });
        const some = ["Documents", "Pictures"], same = { sameName: true };
        switch (ask("whose")) {
            case "none": return null;
            case "same": return { pcs: [pc("DEMO-PC", 26 * D, some, same)], apart: "DEMO-PC (demo)", likely: "pc:DEMO-PC" };
            case "account": return { pcs: [pc("DEMO-PC", 2 * H, some, { ...same, account: true })], apart: "DEMO-PC (demo)", likely: "none" };
            case "several": return {
                pcs: [pc("OLD-PC", 26 * D, ["Documents", "Music", "Pictures", "Projects", "Videos"]), pc("DEMO-PC (ann)", 200 * D, some, { ...same, account: true }),
                    pc("DEMO-PC", 400 * D, ["Documents"], same)], apart: "DEMO-PC (demo)", likely: "pc:DEMO-PC",
            };
        }
        return this.sc === "worst" ? { pcs: [pc(OTHER_PC.worst, 400 * D, WORST.map((s) => s.name)), pc("PC", 700 * D, ["C"])], apart: "DEMO-PC" }
            : { pcs: [pc("OLD-PC", 26 * D, some)], apart: "DEMO-PC" };
    }

    // addStorage is the storage made, or, with a password of under twelve
    // characters for backups that are there, not opened.
    addStorage(d: any, name: string, password: string, create: boolean, which: string) {
        const wrong: Record<string, string> = {}, short = password.trim().length < 12;
        name = name.trim();
        if (!name) wrong.name = "Give it a name to tell it by, such as BACKUP or NAS.";
        else if (this.stores.some((r) => r.name.toLowerCase() === name.toLowerCase())) wrong.name = `There is storage called “${name}” already.`;
        if (!password.trim()) wrong.password = "Type the password.";
        else if (short) wrong.password = create ? "Use at least 12 characters. It is all that keeps others out of the backups." : "That password does not open the backups there.";
        if (Object.keys(wrong).length) return { name: "", wrong };
        if (create && ask("begun") && password.trim() !== BEGUN_WITH) {
            return { name: "", error: "Spareshelf has begun this storage already, with another password. Check again, and it goes on with that one." };
        }
        const moved = !create && this.movedFrom(this.somewhereElse());
        if (moved) return { name: "", moved };
        const whose = !create && !which && this.whose();
        if (whose) return { name: "", ask: whose };
        this.stores.push({ ...this.storeAt(d), name, password, sheetDue: create, isNew: true });
        // What is there already is this PC's, from when its folders went there before.
        if (!create && which !== "none") for (const s of this.srcs) s.was = [...(s.was ?? []), name];
        this.shelter(name);
        return { name };
    }

    // shelter has what goes nowhere go to a new storage, as saveStorage in gui/addstorage.go.
    private shelter(name: string) {
        for (const c of this.cats) if (c.to.every((n) => this.store(n)?.takenBack)) c.to = [name];
        for (const s of this.srcs) if (s.to?.every((n) => this.store(n)?.takenBack)) s.to = undefined;
    }

    suggestPassword(): string {
        const letters = "abcdefghjkmnpqrstuvwxyz23456789";
        return Array.from({ length: 6 }, () => Array.from({ length: 4 }, () => letters[Math.floor(Math.random() * letters.length)]).join("")).join("-");
    }

    // sheet is a storage's recovery sheet, line by line as in
    // internal/storage/sheet.go.
    sheet(name: string) {
        const r = this.stores.find((x) => x.name === name);
        if (!r) return { text: "", error: `There is no storage called “${name}” any more.` };
        if (r.needs) return { text: "", error: `${name} needs its ${r.needs} — set it on its row in Settings` };
        const field = (what: string, is: string) => `${`${what}:`.padEnd(17)} ${is}`;
        const password = r.password ?? "7kqm-x4tz-9hwe-c2nv-m8rd-j5ya", byHand = r.url.startsWith("sftp:storagebox");
        const day = new Date(now).toLocaleDateString("en-GB", { day: "numeric", month: "long", year: "numeric" });
        const shared = r.url.startsWith("\\\\");
        const kind = shared ? "NAS or shared folder" : r.url.startsWith("s3:") ? "S3 storage"
            : r.url.includes("your-storagebox") ? "Hetzner Storage Box" : r.url.startsWith("sftp:") ? "Server (SFTP)" : "Drive or folder";
        const lines = [
            `Spareshelf recovery sheet: ${name}`, "",
            "This page gets your backups back when this PC is lost or broken.",
            "Print it, or keep it in a password manager: anywhere but only on this PC.",
            "Whoever has it can read your backups. Without the password on it nobody",
            "can, and nobody can give you a new one.", "",
            `Made on ${day}, on the PC DEMO-PC.`, "",
            ...(r.lentBy ? [field("Belongs to", `${r.lentBy}, who gave you ${human(r.limitBytes!)} of it`)] : []),
            field(r.where || byHand ? "Address" : "Folder", r.where ?? r.url),
            ...(r.keyId ? [field("Access key ID", r.keyId), field("Secret key", "the one that was typed")]
                : r.signIn ? [field("Sign-in password", r.lentBy ? "the one in the invitation" : "the one that was typed")] : []),
            ...(r.name === "BACKUP" ? [field("On the drive", "BACKUP (its letter may be another one next time)")] : []),
            ...(shared ? [field("User name", "_".repeat(30)), field("Sign-in password", "_".repeat(30))] : []),
            field("Backup password", password), "",
            ...(shared ? [
                "Windows asked for the user name and the sign-in password when this folder",
                "was first opened. Spareshelf does not know them, so write them in, or leave",
                "them empty if it never asked. On a new PC, open the folder in Explorer and",
                "sign in there before anything else.", "",
            ] : []),
            "With Spareshelf, on any PC",
            ...(byHand ? [
                "  This storage was written into Spareshelf's settings by hand, and Add",
                "  storage cannot take it. A USB stick made under Keys can: it holds the",
                "  settings, the keys and the passwords. Plug it in on the new PC before",
                "  anything is backed up there, and Home offers to set the PC up from it.",
            ] : [
                "  1. Install Spareshelf, open it and choose Add storage.",
                `  2. Choose “${kind}” and type in what is above.`,
                "  3. Spareshelf finds the backups that are there and asks for the backup",
                "     password. After that, everything in them is under Files.",
            ]), "",
            "Without Spareshelf",
            "  The backups are ordinary restic ones, and restic is free: https://restic.net",
            "  With it, in PowerShell:", "",
            `    $env:RESTIC_PASSWORD = '${password}'`,
            `    restic -r '${r.url}' --no-lock snapshots`,
            `    restic -r '${r.url}' --no-lock restore latest --target C:\\Restored`,
            "    icacls C:\\Restored /reset /T /C /Q", "",
            "  That lists the backups and gets the newest one back. Every folder has",
            "  backups of its own: for another, put its ID from the list in place of",
            "  latest. The last line makes the files yours: they keep the permissions",
            "  they had, and on another PC those are for an account it does not have.",
        ];
        const amiss = this.amissIn(r);
        return { text: lines.join("\r\n") + "\r\n", amiss, note: amiss && SHEET[amiss] };
    }

    // keptSheet is a recovery sheet that was copied, or saved, which in Worst
    // case, or with ?save=here, is to a folder where it does the least good.
    keptSheet(name: string, saved: boolean) {
        const here = saved && (this.sc === "worst" || ask("save") === "here");
        const r = this.stores.find((x) => x.name === name);
        if (r) Object.assign(r, { sheetDue: false, sheetAmiss: here ? "here" : undefined });
        return here
            ? { path: `C:\\Users\\${this.sc === "worst" ? "a-user-name-that-goes-on-".repeat(4) : "demo"}\\Documents\\Spareshelf recovery sheet - ${name}.txt`,
                amiss: "here", note: SHEET.here }
            : { path: `F:\\Spareshelf recovery sheet - ${name}.txt` };
    }

    signIn(name: string, id: string) {
        const r = this.stores.find((x) => x.name === name)!;
        Object.assign(r, { keyId: id || r.keyId, needs: "", error: "", sheetAmiss: r.needs ? r.sheetAmiss : "old" });
    }

    // send has the folders of a category go to some storage, and sendOne one folder, which goes
    // along with its category again if that is the same.
    send(id: string, names: string[]) {
        if (!names.length) return "Choose at least one storage.";
        this.cats.find((c) => c.id === id)!.to = names;
        return "";
    }
    sendOne(id: string, names: string[]) {
        if (!names.length) return "Choose at least one storage.";
        const s = this.srcs.find((x) => x.id === id)!, usual = this.catOf(s).to;
        s.to = names.length === usual.length && names.every((n) => usual.includes(n)) ? undefined : names;
        // There is none in storage that it has never gone to.
        for (const name of names) if (!usual.includes(name)) (s.at ??= {})[name] ??= { never: true };
        return "";
    }
    keepAt(name: string, kept: string) {
        this.store(name)!.kept = kept;
        return "";
    }

    // storageUse is what goes with a storage, as in gui/addstorage.go.
    storageUse(name: string) {
        const r = this.stores.find((x) => x.name === name)!;
        const here = this.srcs.filter((s) => this.goes(s).includes(name)), kept = here.filter((s) => s.archived && this.goes(s).length < 2);
        const names = (ss: Src[]) => quoted(ss.map((s) => s.name));
        if (kept.length) {
            return { text: "", sheet: false, blocker: `${names(kept)} ${kept.length === 1 ? "is" : "are"} archived in it, and nowhere else. Restore ${kept.length === 1 ? "it" : "them"} to this PC first.` };
        }
        const next = this.mine.find((x) => x.name !== name)?.name, then = new Map<string, Src[]>();
        for (const s of here) {
            const others = this.goes(s).filter((n) => n !== name), to = quoted(others);
            const what = s.archived ? `is archived in ${to} as well, and stays archived there|are archived in ${to} as well, and stay archived there`
                : others.length ? `is then backed up to ${to} only|are then backed up to ${to} only`
                : next ? `goes to “${next}” from the next backup on|go to “${next}” from the next backup on`
                : "is then backed up nowhere, until you add other storage|are then backed up nowhere, until you add other storage";
            then.set(what, [...(then.get(what) ?? []), s]);
        }
        // Nobody is asked about those, so what they cost is said here.
        const back = this.previewSend((s) => (next && here.includes(s) && this.goes(s).length < 2 ? [next] : undefined));
        return {
            sheet: !r.needs && !r.takenBack,
            text: (r.takenBack ? `Spareshelf forgets this storage. ${r.lentBy} has taken back “${name}”, and the backups that were in it are deleted.`
                : `Spareshelf forgets this storage. The backups in it stay at ${r.where ?? r.url}, and nothing there is deleted. To use them again, choose Add storage and give the same place and password.`)
                + [...then].map(([what, ss]) => ` ${names(ss)} ${what.split("|")[ss.length === 1 ? 0 : 1]}.`).join("")
                + (back.fewer.length ? ` “${next}” has backups of ${quoted(back.fewer)} from before, and the next cleanup then deletes `
                    + `${back.known ? `${back.removes} of them that it would have left` : "those past the history that each of them keeps"}.` : ""),
        };
    }

    removeStorage(name: string) {
        this.stores.splice(this.stores.findIndex((r) => r.name === name), 1);
        this.spaces = this.spaces.filter((v) => v.storage !== name);
        const first = this.mine.slice(0, 1).map((r) => r.name);
        for (const c of this.cats) if (!(c.to = c.to.filter((n) => n !== name)).length) c.to = first;
        for (const s of this.srcs) if (s.to && !(s.to = s.to.filter((n) => n !== name)).length) s.to = undefined;
    }

    // givenOf is who has a part of a storage now, as Config.Given.
    private givenOf(name: string) {
        return this.spaces.filter((v) => v.storage === name && !v.backAt).map(({ to, limitBytes }) => ({ to, limitBytes }));
    }

    spacesView() {
        return { spaces: this.spaces.map((v) => viewSpace(v)), canGive: this.stores.filter((r) => !r.lentBy && !r.external).map((r) => r.name) };
    }

    // lookAtSpace is what comes of looking into one: in Worst case the storage of one
    // gives no answer, and that of another refuses the login.
    lookAtSpace(id: string) {
        const v = this.spaces.find((s) => s.id === id);
        if (!v) return { id: "", error: "That space is not on the list any more." };
        if (!v.finds?.error && !v.noLogin && !v.ending && !v.emptyAt) v.seen = new Date().toISOString();
        return viewSpace(v, v.finds);
    }

    // changeSpace makes a change to one, unless a login or an answer is missing.
    changeSpace(id: string, change: (v: Space) => void) {
        const v = this.spaces.find((s) => s.id === id)!;
        if (v.finds?.error) return { error: v.finds.error };
        change(v);
        v.use.says = { limitBytes: v.limitBytes, stopped: !!v.stoppedAt };
        return { space: viewSpace(v) };
    }

    setSpaceSize(id: string, bytes: number) {
        return this.changeSpace(id, (v) => {
            if (bytes !== v.limitBytes) v.keptBytes = Math.max(0, v.use.held + v.use.beside);
            v.limitBytes = bytes;
        });
    }

    stopSpace(id: string, stop: boolean) {
        return this.changeSpace(id, (v) => { v.stoppedAt = stop ? v.stoppedAt ?? new Date().toISOString() : undefined; });
    }

    // setSpaceLogin takes whatever is long enough. It is another one than before, unless there
    // is "same" in it.
    setSpaceLogin(id: string, keyId: string, secret: string) {
        const v = this.spaces.find((s) => s.id === id)!;
        if (secret.length < 12) return { wrong: { secret: "The server refused the sign-in. Check the user name and the password." } };
        const changed = !v.noLogin && !/same/i.test(secret);
        v.finds = undefined;
        v.noLogin = false;
        if (keyId) v.login = { ...v.login, keyId };
        return { space: this.lookAtSpace(id), changed };
    }

    keepSpace(id: string) {
        const v = this.spaces.find((s) => s.id === id)!;
        if (v.clearedAt) return { error: "Part of it is deleted already, so they cannot keep it any more. Take it back again to delete the rest." };
        return this.changeSpace(id, () => { v.backAt = undefined; });
    }

    inviteAgain(id: string) {
        const v = this.spaces.find((s) => s.id === id)!;
        if (v.finds?.error) return { error: v.finds.error };
        if (v.login.kind === "nas") return { tell: this.letter(v.to, "Cat", v.limitBytes, v.login.path) };
        v.until = iso(-7 * D);
        return { code: "7kqm-x4tz-9hwe-c2nv", until: v.until };
    }

    forgetSpace(id: string) {
        this.spaces = this.spaces.filter((v) => v.id !== id);
    }

    // takeBackSpace is the start of taking one back, or its end and what came of it.
    takeBackSpace(id: string, done: boolean) {
        const v = this.spaces.find((s) => s.id === id)!, { files, held: bytes, binned } = v.use;
        v.ending = !done;
        v.backAt ??= new Date().toISOString();
        if (!done) return "";
        v.clearedAt ??= v.backAt;
        v.emptyAt = new Date().toISOString();
        return `${v.to}'s space is taken back. ${files ? `${count(files)} files, ${human(bytes)}, were deleted.` : "There was nothing in it."}`
            + (binned ? " Deleted files are in a recycle bin there, and take up room until somebody empties it." : "");
    }

    // spaceFor is what the page for giving a part of a storage away starts with.
    // One with an address Spareshelf has no form for is of no kind.
    spaceFor(name: string) {
        const none = { kind: "", from: "", given: [], freeBytes: 0, totalBytes: 0 }, r = this.store(name);
        if (!r) return { ...none, error: `There is no storage called “${name}” any more.` };
        if (r.lentBy) return { ...none, error: `That storage belongs to ${r.lentBy}. Only they can give a part of it away.` };
        const [, , host = "", port = ""] = /^(sftp|s3:https):\/\/(?:[^@/]*@)?([^:/]+)(?::(\d+))?/.exec(r.url) ?? [];
        const kind = /^[a-z]:/i.test(r.url) ? "folder" : r.url.startsWith("\\\\") ? "nas" : r.url.startsWith("s3:") ? "s3"
            : r.url.includes("storagebox") ? "hetzner" : r.url.startsWith("sftp:") ? "sftp" : "";
        const box = this.dashboard().host, given = this.givenOf(name);
        return {
            kind, ...(kind === "sftp" ? { host, port } : kind === "s3" ? { endpoint: host } : {}),
            from: this.spaces.length ? (this.sc === "worst" ? LONG_NAME : "Demo") : "", given,
            freeBytes: r.host ? box.freeBytes : r.free ?? 0, totalBytes: r.host ? box.totalBytes : r.total ?? 0,
        };
    }

    // trySpace is what the test of a login says. What is typed picks the answer: an
    // empty field is wrong, a server called "off" never answers, the password
    // "wrong" is refused, and with "wide", or \mine in a folder, it gets to more
    // than their part. In Worst case one that is good comes with everything there
    // is to know about it.
    trySpace(g: any) {
        const nothing = { where: "", passed: false, findings: [] };
        const looked: any = this.checkStorage(g.login), wrong = { ...looked.wrong, ...this.wrongIn(g) };
        if (Object.keys(wrong).length) return { ...nothing, wrong };
        if (looked.error) return { ...nothing, error: looked.error };
        const stop = (what: string, act?: string) => ({ stops: true, what, do: act }), note = (what: string, act?: string) => ({ stops: false, what, do: act });
        const long = this.sc === "worst" ? "/a-folder-whose-name-goes-on-for-longer-than-most".repeat(3) : "/srv/spareshelf";
        const { kind, bucket, path, secret } = g.login, nas = kind === "folder";
        const gone = "Old backups that their Spareshelf deletes stay there as well, and it takes them for gone.";
        const onlyTheirs = "Make them a bucket of their own, and a key that opens nothing but that bucket.";
        const wide = kind === "s3" ? [
            stop(`There is something in the bucket ${bucket} already: Photos, Documents, Taxes and 12 more.`, onlyTheirs),
            stop(`This key gets to your own backups, in spareshelf of the bucket ${this.sc === "worst" ? "a-bucket-with-a-long-name-".repeat(2) : "my-bucket"}.`, onlyTheirs),
        ] : nas ? [
            stop(`Your own backups are in that shared folder, in ${path}\\Spareshelf backups.`, "Make them a shared folder of their own, with nothing in it."),
        ] : kind === "hetzner" ? [
            stop(`This login gets out of its folder. In ${long} it sees Photos, Documents, Taxes and 12 more.`,
                "At Hetzner, give the sub-account a base directory of its own, one that nothing else is in."),
        ] : [
            stop(`This login gets out of its folder. In ${long} it sees Photos, Documents, Taxes and 12 more.`, "Lock this login into a folder of its own on the server. The steps above say how."),
            stop("This login can run programs on your server, and not only store files.", "Set ForceCommand internal-sftp for it. The steps above say where."),
            stop("Your server passes this login's connections on. They could reach everything in your network that the server reaches.",
                "Set DisableForwarding yes for it. The steps above say where."),
        ];
        const findings = secret === "wide" || (nas && /\\mine/i.test(path)) ? wide : [
            ...(nas ? [note("Spareshelf looked at that folder with your own login. Windows signs in to a NAS as one person at a time, so theirs has not been tried.",
                "Sign in with theirs once, on the web page of the NAS or from another PC. Nothing of yours or of anybody else's may show up there.")] : []),
            ...(this.sc === "worst" ? [
                note("There is room for 12.0 GiB there now, and you are giving them 1.0 PiB.", "They can store less until you make room."),
                note(`This key opens no other bucket, but it shows what yours are called: ${"a-bucket-with-a-long-name-".repeat(2)}, ${"another-one-".repeat(4)} and 12 more.`),
                kind === "s3" ? note(`The bucket ${bucket} keeps an older version of what is deleted, and that takes up room until it is deleted too. ${gone}`,
                    "Have it keep only the last version of each file. Your provider has that under versioning, or among the lifecycle rules. "
                    + "If you have done that, all is well: some take a day to delete the older ones.")
                    : note(`What is deleted there goes to a recycle bin, and takes up room until somebody empties it. ${gone}`, nas
                        ? "Switch the bin off for that shared folder, or have the NAS empty it every few days."
                        : "Switch the bin off for their folder, or have it emptied every few days."),
            ] : []),
        ];
        return { where: looked.where, passed: !findings.some((f) => f.stops), findings };
    }

    // wrongIn is what is the matter with who gets a space, and how much of it.
    private wrongIn(g: any): Record<string, string> {
        const wrong: Record<string, string> = {}, named = (s: string) => !!s.trim() && s.trim().length <= 60;
        if (!named(g.to)) wrong.to = "Type who it is for. Up to 60 characters.";
        if (!named(g.from)) wrong.owner = "Type your name, so that they know whose storage it is. Up to 60 characters.";
        if (g.limitBytes < GiB || g.limitBytes > 1024 ** 5) wrong.limit = "Type how much room they get, from 1 GiB up.";
        return wrong;
    }

    giveSpace(g: any) {
        const wrong = this.wrongIn(g), to = g.to.trim(), nas = g.login.kind === "folder", until = nas ? undefined : iso(-7 * D);
        if (Object.keys(wrong).length) return { wrong };
        // A person who is called "off" gets nothing: the storage is gone by then.
        if (to === "off") return { error: "There is no answer from 203.0.113.5. Check the address, and that this PC is online." };
        const at = this.storeAt(g.login), { secret, ...login } = g.login;
        this.spaces = [...this.spaces, {
            id: `space-new-${this.spaces.length}`, to, storage: g.storage, limitBytes: g.limitBytes, givenAt: new Date().toISOString(), until,
            where: at.where ?? at.url, login: { ...login, kind: nas ? "nas" : login.kind }, seen: new Date().toISOString(),
            use: {
                held: 0, files: 0, part: false, beside: 0, atLeast: false, movedIn: false, backups: 0, gone: false, theirs: true, binned: 0, binnedMore: false, binnedIn: 0,
                says: { limitBytes: g.limitBytes },
            },
        }];
        if (nas) return { tell: this.letter(to, g.from.trim(), g.limitBytes, g.login.path) };
        return { code: "7kqm-x4tz-9hwe-c2nv", until };
    }

    // letter is what somebody with a folder on a NAS is written, as tellAbout in
    // gui/spaces.go.
    private letter(to: string, from: string, limitBytes: number, path: string): string {
        return `Hi ${to}, there is room for your backups on my storage: ${human(limitBytes)}.\n\n`
            + `1. Open ${path} in File Explorer. Windows asks for a user name and a password. I will tell you both. Tick “Remember my credentials”.\n`
            + `2. Install Spareshelf, choose Add storage, then “NAS or shared folder”, and type ${path}.\n`
            + "3. Save the recovery sheet that Spareshelf shows you. Without it nobody can open your backups, and neither can I.\n\n"
            + `Don't keep the only copy of anything important there. My storage can break too.\n\n${from}\n`;
    }

    saveInvitation() {
        return { path: this.sc === "worst" ? `C:\\Users\\${"a-user-name-that-goes-on-".repeat(4)}\\Documents\\Spareshelf invitation for ${LONG_NAME}.fsinvite`
            : "C:\\Users\\demo\\Documents\\Spareshelf invitation for Ann.fsinvite" };
    }

    // openInvitation is what an invitation says. The code "wrong" does not open it,
    // and one with "old" in its name has run out. One with "again" in it is to a space
    // that one has already, as any is that was accepted.
    openInvitation(path: string, code: string) {
        const wrong = !path.trim() ? { file: "Choose the file you were sent." }
            : !code.trim() ? { code: "Type the code. Whoever sent you the file tells you what it is." }
            : !/\.fsinvite"?$/i.test(path.trim()) ? { file: "That is not an invitation from Spareshelf." }
            : code.trim() === "wrong" ? { code: "That code does not open this invitation. Check it with whoever sent it to you." }
            : /old/i.test(path) ? { file: "This invitation ran out on 2 December 2026. Ask Cat for a new one." } : null;
        if (wrong) return { wrong };
        const worst = this.sc === "worst", from = worst ? LONG_NAME : "Cat", host = worst ? `${"a-long-name-for-a-server.".repeat(4)}example` : "203.0.113.7";
        const has = this.stores.find((r) => r.lentBy && !r.takenBack && (r.url === INVITED || /again/i.test(path)))?.name;
        return {
            id: `opened ${path}`, from, to: worst ? LONG_NAME : "Demo", limitBytes: 250 * GiB, until: iso(-5 * D), kind: "sftp", has,
            parts: [
                { label: "Server", value: host }, { label: "Port", value: "22" },
                { label: "User name", value: worst ? "wolfeschlegelsteinhausenbergerdorff" : "demo" }, { label: "Folder", value: "spareshelf" },
            ],
            name: `Your space from ${from}`.slice(0, 37) + (this.stores.some((r) => r.lentBy) ? " 2" : ""),
        };
    }

    // renewLogin has a space that is there sign in with the login of an invitation, unless
    // there is "refused" in its name.
    renewLogin(id: string): string {
        if (/refused/i.test(id)) return "Not stored. The server refused the sign-in. Check the user name and the password, or, where you sign in with a key, that the key has been added on the server.";
        const r = this.stores.find((s) => s.lentBy && !s.takenBack)!;
        Object.assign(r, { needs: undefined, error: undefined, sheetAmiss: r.sheetDue ? undefined : "old" });
        return "";
    }

    // acceptInvitation is the storage that is there then. In One there are backups
    // in it already, and a storage that is to be called "off" never answers.
    acceptInvitation(name: string, password: string, which: string) {
        name = name.trim();
        if (!name) return { wrong: { name: "Give it a name to tell it by, such as BACKUP or NAS." } };
        if (this.store(name)) return { wrong: { name: `There is storage called “${name}” already.` } };
        if (name === "off") return { error: "There is no answer from 203.0.113.7. Check the address, and that this PC is online." };
        const moved = this.movedFrom(this.stores.find((r) => r.lentBy && !r.takenBack));
        if (moved) return { moved };
        if ((this.sc === "one" || ask("whose")) && !password.trim()) return { found: true };
        if (password.trim() && password.trim().length < 12) return { wrong: { password: "That password does not open the backups there." } };
        const whose = password.trim() && !which && this.whose();
        if (whose) return { ask: whose };
        const { from } = this.openInvitation("an.fsinvite", "code") as { from: string };
        this.stores.push({
            ...LENT, name, lentBy: from, limitBytes: 250 * GiB, url: INVITED, where: "spareshelf on demo@203.0.113.7",
            sheetDue: !password.trim(), isNew: true,
        });
        this.shelter(name);
        return { name };
    }

    // online is whether keys can have a copy online, which so far takes a server
    // written into the settings by hand.
    private get online(): boolean {
        return this.stores.some((r) => r.host);
    }

    private forgotten = new Set<string>(); // sticks, by their serial
    private lookedAfter: any[] = [];

    forgetStick(serial: string): string {
        this.forgotten.add(serial);
        return "";
    }

    lookAfterKey(path: string): string {
        this.lookedAfter.push({
            id: `own${this.lookedAfter.length}`, name: path.split("\\").at(-1), path, usbOnly: false, guarded: false, onPc: true, files: 1, bytes: 411, online: "off",
            usbCurrent: 0, usbOlder: 0, removable: false, policy: false, password: "", protect: "", state: "warn", problems: ["It has no USB copy."],
            leftovers: [], noPassword: [], staleIn: [], removedAt: "0001-01-01T00:00:00Z",
        });
        return "";
    }

    // The sticks. With ?sticks=two there is another one, that is not plugged in, and damaged and
    // gone are what became of the copy on the first.
    private get sticks(): any[] {
        const how = ask("sticks"), fault = how === "damaged" || how === "gone" ? how : undefined;
        const all = this.sc === "empty" ? [] : this.sc === "worst"
            ? [{ label: "A USB stick with a very long volume label (E:)", serial: "1234-ABCD", at: iso(30 * D), readBack: iso(30 * D), items: 3, passwords: false, root: "E:\\" }, { label: "Backup stick (F:)", serial: "9876-FEDC", at: iso(200 * D), readBack: iso(200 * D), items: 1, passwords: true, root: "" }]
            : [{ label: "USB (E:)", serial: "1234-ABCD", at: iso(20 * D), readBack: iso(3 * D), items: 2, passwords: true, root: "E:\\" },
                ...(how === "two" ? [{ label: "KINGSTON (E:)", serial: "2222-ABCD", at: iso(90 * D), readBack: iso(90 * D), items: 2, passwords: true, root: "" }] : [])];
        const left = all.filter((s) => !this.forgotten.has(s.serial));
        return left.map((s, i) => ({ ...s, folder: s.root && "Spareshelf Keys", fault: i ? undefined : fault, others: s === all[0] && this.sc === "worst" ? ["LAPTOP"] : [], lost: s === all[0] && this.sc === "worst" && fault !== "gone" ? ["Recovery key"] : [],
            bare: left.length < 2 && fault !== "gone" ? ["SSH keys", "Recovery key"] : [], lastPasswords: left.length < 2 && fault !== "gone" }));
    }

    // checkStick is what a check of the first of them finds.
    checkStick(password: string) {
        const [s] = this.sticks;
        if (password.length < 12) return { error: `that vault password does not open ${s.label}` };
        if (s.fault) {
            return { faulty: true, error: `Some of what is stored on ${s.label} is damaged, so Spareshelf doesn't count it as a copy. To put the stick right, delete its `
                + "“Spareshelf Keys” folder and copy to it again. Another stick is better, because this one may be wearing out." };
        }
        return { message: `${s.label} read back whole: every key Spareshelf recorded on it is there.` };
    }

    // ?keys=none is a vault without a key in it, for whoever has none, and off is no vault. With
    // ?loose=1 there is a key that no copy has.
    keysSummary() {
        const how = ask("keys"), key = "C:\\Users\\demo\\Keys\\server\\spareshelf_ed25519";
        const loose = ask("loose") && !this.lookedAfter.length ? [{ path: key, for: ["“server”"] }] : [];
        const say = loose.length ? ["The key for “server” has no copy: the key vault doesn't look after it."] : [];
        if (this.sc === "empty" || how === "off" || how === "none") {
            const has = how === "none" && this.sc !== "empty";
            return { setUp: how === "none", items: this.lookedAfter, summary: say, state: say.length || this.lookedAfter.length ? "warn" : "ok", leaks: [], passwordsOnUsb: has,
                passwordsOutdated: [], loose };
        }
        const worst = this.sc === "worst";
        const base = { leftovers: [], problems: [] as string[], noPassword: [] as string[], staleIn: [] as any[], removedAt: "0001-01-01T00:00:00Z" };
        const items = [
            { ...base, id: "k1", name: "SSH keys", path: "C:\\Users\\demo\\.ssh", usbOnly: false, onPc: true, files: 6, bytes: 9000, online: "current", onlineAt: iso(3 * D), usbCurrent: 1, usbOlder: 0, usbAt: iso(3 * D), removable: false, policy: false, password: "", protect: "", state: "ok" },
            { ...base, id: "k2", name: worst ? "Recovery key for the old encrypted archive drive that nobody remembers the name of any more" : "Recovery key", path: worst ? "\\\\nas.local\\very\\long\\share\\path\\that\\keeps\\going\\recovery-key-without-breaks.key" : "C:\\Users\\demo\\Keys\\recovery.key", usbOnly: true, onPc: !worst, files: 1, bytes: 412, online: worst ? "held" : "never", onlineAt: iso(40 * D), usbCurrent: 1, usbOlder: 0, usbAt: iso(20 * D), removable: !worst, policy: false, password: "", protect: "", state: worst ? "bad" : "ok", problems: worst ? ["It is not on this PC. Restore it from a copy.", "It is still in the online copy, which it should never be."] : [] },
            { ...base, id: "k3", name: "Release signing key", path: "C:\\Users\\demo\\Keys\\release.key", usbOnly: false, onPc: true, files: 1, bytes: 400, online: worst ? "nopassword" : "current", onlineAt: iso(3 * D), usbCurrent: worst ? 0 : 1, usbOlder: worst ? 1 : 0, usbAt: iso(3 * D), removable: false, policy: true, password: worst ? "no" : "yes", protect: worst ? "pc" : "", noPassword: worst ? ["online", "E:"] : [], staleIn: worst ? [{ where: "online", serial: "", label: "the online copy" }, { where: "usb", serial: "1234-ABCD", label: "USB (E:)" }] : [], state: worst ? "warn" : "ok" },
        ];
        for (const it of items) Object.assign(it, { guarded: it.usbOnly });
        // Keys kept on sticks alone: there is no online copy for one to be in.
        if (!this.online) for (const it of items) Object.assign(it, { online: it.usbOnly ? "never" : "off", staleIn: it.staleIn.filter((p: any) => p.where !== "online") });
        const { sticks } = this, [first] = sticks;
        if (first?.fault) say.unshift(first.fault === "gone" ? `${first.label} had a copy, and has none any more.` : `The copy on ${first.label} is damaged, so it doesn't count any more.`);
        if (!worst && !sticks.some((s) => !s.fault)) {
            for (const it of items) Object.assign(it, { usbCurrent: 0, removable: false, state: "warn", problems: ["It has no USB copy."] });
            say.push("Need a USB copy: SSH keys, Recovery key and Release signing key.", "The passwords of your storage have no USB copy.");
        }
        // The first in every storage that the folder goes to, one of a folder that is off the list,
        // and the last in storage that nobody has any more.
        const leaks = worst ? [
            { itemId: "k3", itemName: items[2].name, sourceId: "gone", sourceName: "An old folder that was removed and had a very long name that wraps", repo: "bulk", backups: 5, last: iso(60 * D), onlyKeys: false, plain: true, gone: true },
            ...this.storedIn(WORST[0]).map((repo, i) => ({ itemId: "k2", itemName: items[1].name, sourceId: "w1", sourceName: WORST[0].name, repo, backups: 14 - i, last: iso(2 * D), onlyKeys: false })),
            { itemId: "k1", itemName: items[0].name, sourceId: "w2", sourceName: WORST[1].name, repo: this.storedIn(WORST[1])[0], backups: 3, last: iso(40 * D), onlyKeys: false, plain: true },
            { itemId: "k1", itemName: items[0].name, sourceId: "w2", sourceName: WORST[1].name, repo: "A drive that was taken off the list", forgotten: true, backups: 1, last: iso(400 * D), onlyKeys: false },
        ] : [];
        return {
            setUp: true, items: [...items, ...this.lookedAfter], state: worst ? "bad" : say.length || this.lookedAfter.length ? "warn" : "ok", leaks,
            summary: [...(worst ? ["Recovery key is online and should not be.", "Release signing key has no password."] : []), ...say],
            passwordsOnUsb: sticks.some((s) => !s.fault && s.passwords), passwordsOutdated: [], loose,
        };
    }

    keys() {
        const { sticks } = this;
        return {
            ...this.keysSummary(),
            url: this.online ? "sftp:server:key-vault" : "", repoPasswords: this.sc !== "worst",
            online: this.online ? { where: "online", label: "", serial: "", snapshot: "abcd1234", at: iso(3 * D), items: {}, passwords: true, passwordRepos: {}, stale: [] } : null,
            sticks,
            drives: this.sc === "empty" ? (ask("stick") ? [{ root: "E:\\", label: "KINGSTON", serial: "1234-ABCD", removable: true, freeBytes: 28 * GiB, hasVault: true, name: "KINGSTON (E:)" }] : []) : [
                { root: "E:\\", label: "USB", serial: "1234-ABCD", removable: true, freeBytes: 28 * GiB, hasVault: true, name: "USB (E:)" },
                ...(this.sc === "worst" ? [{ root: "G:\\", label: "An external USB disk with a long volume label", serial: "5555-0001", removable: false, freeBytes: 1800 * GiB, hasVault: false, name: "An external USB disk with a long volume label (G:)" }] : []),
            ],
            covering: this.sc === "worst" ? { k2: [WORST[0].name] } : {}, error: "",
        };
    }

    filesRoots() {
        // One for each storage that has some, which says where it is when there is more than one.
        const root = (s: Src, repo: string, twin = false, pc = "") => {
            const key = `${repo}/source:${s.id}${pc && `@${pc}`}`, at = this.newestIn(s, repo);
            return {
                key, name: (pc ? `${s.name} on ${pc}` : s.name) + (twin ? ` (${repo})` : ""), kind: "source", repo, paths: [s.path],
                when: when(at), whenUnix: Math.floor((now - at) / 1000), ago: ago(at),
                files: s.files, bytes: s.bytes, versions: 12, archived: !!s.archived, gone: !!s.missing && !pc, pc,
                index: { key, snapshotId: "a".repeat(64), when: when(at), state: "ready", done: s.files, total: s.files, error: "" },
            };
        };
        const roots = this.fresh ? [] : [
            ...this.stored.flatMap((s) => this.storedIn(s).map((repo, _, all) => root(s, repo, all.length > 1))),
            ...this.otherPC().map((s) => root(s, this.storedIn(s)[0], false, OTHER_PC[this.sc])),
        ];
        const unplugged = this.mine.filter((r) => r.absent).map((r) => r.name);
        return { roots, loaded: true, loading: false, saved: roots.length > 0, lost: this.gone(), unplugged, error: "" };
    }

    // newestIn is how long ago the newest backup that a storage has of a folder was made.
    // What it does not go to any more got its last one two months before.
    private newestIn(s: Src, repo: string): number {
        return this.lostIn(s, repo) ? 41 * D : this.stand(s).each.find((c) => c.repo === repo)?.good ?? s.lastAgo + 60 * D;
    }

    // filesStored is the storage with backups of a folder, the one to go by first, as in
    // gui/files_api.go. What gave no answer in Worst case is still in the list. With
    // ?archive=silent none does, and none was read since the last backups were made.
    filesStored(id: string) {
        const s = this.srcs.find((x) => x.id === id), now = s ? this.goes(s) : [];
        if (s && !this.bare(s) && ask("archive") === "silent") {
            return { in: [], error: `It was backed up to “${now[0]}”, which cannot be opened right now: it gives no answer.` };
        }
        const some = s && !this.bare(s) ? this.storedIn(s).map((repo) => {
            const r = this.store(repo), at = this.newestIn(s, repo);
            return { key: `${repo}/source:${id}`, repo, lentBy: r?.lentBy, when: when(at), ago: ago(at), absent: r?.absent, unread: !!r?.error && !r.absent || undefined,
                damaged: r?.damaged, former: !now.includes(repo) || undefined, at, far: !!r && isAway(r) };
        }) : [];
        const newest = Math.min(...some.filter((x) => !x.absent && !x.unread).map((x) => x.at));
        const worse = (x: (typeof some)[number]) => (x.absent || x.unread ? 2 : x.damaged || x.at - newest > H ? 1 : 0);
        return { in: some.sort((a, b) => worse(a) - worse(b) || (worse(a) ? a.at - b.at : Number(a.far) - Number(b.far))) };
    }

    // archiveCopy is where an archived folder comes back from, as bestCopy in gui/archive.go.
    // ?archive= is what became of it in the first storage: something is damaged there (hurt),
    // only a backup from before is left of it (earlier), some of it was taken out in a repair
    // (partly), or nothing is left (none); or in all of
    // them (lost and gone, and silent where nobody can tell).
    archiveCopy(id: string) {
        const s = this.srcs.find((x) => x.id === id), how = ask("archive") ?? "", all = /lost|gone|silent/.test(how);
        const some = (s?.archived ? this.goes(s) : []).flatMap((repo, i) => {
            const r = this.store(repo), it = all || !i ? how : "", fallback = /earlier|lost/.test(it), gone = it === "gone", known = !gone && it !== "silent";
            return !r || r.takenBack || it === "none" ? [] : [{
                repo, key: known ? `${repo}/source:${id}` : "", snapshot: gone ? "" : "c".repeat(64), when: known ? when(41 * D) : "", rels: [""],
                fallback, gone, damaged: r.damaged, partly: it === "partly",
                away: r.absent ? `${r.absent} is not plugged in` : r.error ? `${device(r.url)} gives no answer` : "",
            }];
        });
        const worse = (c: (typeof some)[number]) => +c.gone << 5 | +c.fallback << 4 | +c.partly << 3 | +!!c.damaged << 2 | +!!c.away << 1 | +!c.key;
        some.sort((a, b) => worse(a) - worse(b) || Number(isAway(this.store(a.repo)!)) - Number(isAway(this.store(b.repo)!)));
        const [best] = some;
        return best ? { ...best, instead: best.away ? some.find((c) => !c.away && !c.gone) : undefined }
            : { repo: "", key: "", snapshot: "", rels: null, fallback: false, gone: false };
    }

    // locate is what in Files a backup belongs to.
    locate(repo: string, id: string): { key: string; error?: string } {
        if (ask("archive") === "silent") {
            return { key: "", error: "The storage could not be reached. This is usually the network, or the other end being down; a scheduled run tries again by itself." };
        }
        const of = this.snapshots().snapshots.find((x) => x.repo === repo && x.id === id)?.tags[0].slice("source=".length);
        return { key: of ? `${repo}/source:${of}` : "" };
    }

    // otherPC is what another PC backed up into the same repository, one folder
    // of it archived there: nothing in Empty and One.
    private otherPC(): Src[] {
        return OTHER_PC[this.sc] && ask("lent") !== "back" ? [this.srcs[0], { ...this.srcs[1], archived: true }] : [];
    }

    // pcOf is whose a thing in Files is, or "" for this PC's.
    pcOf(key: string): string {
        return key.split("@")[1] ?? "";
    }

    // previewDelete is what deleting a thing in Files, or a folder in Folders,
    // would take. Another PC's always asks for the name to be typed, and so does
    // everything in Worst case, where these are the last copy, and in One, where
    // nobody can say. An archived folder's other storage has all of it still, as far as it
    // can be asked. repo is the storage to delete from, which a thing in Files has in its key.
    // ?finishes=1 is storage from which another folder's archive is gone.
    previewDelete(key: string, repo = "") {
        const pc = this.pcOf(key), unread = !pc && this.sc === "one", s = this.srcOf(key), to = s ? this.goes(s) : [];
        repo ||= this.repoOf(key) || this.storedIn(s)[0];
        const gone = !pc && !!s?.archived && this.sc !== "worst", others = gone ? this.storedIn(s).filter((name) => name !== repo) : [];
        const asked = others.filter((name) => !this.store(name)?.absent), elsewhere = asked.filter((name) => !this.store(name)!.damaged);
        const unasked = !elsewhere.length && asked.length < others.length, hurt = !elsewhere.length && !unasked && !!asked.length;
        const archived = "This folder is archived, and its files are not on this disk";
        return {
            name: pc ? `${s?.name} on ${pc}` : s?.name, pc,
            count: 3, bytes: GiB, repo, oldest: "2026-11-01", newest: "2026-12-15", snapshotIds: [],
            lastCopy: !!pc || unread || this.sc === "worst" || (gone && !elsewhere.length), unsure: !!pc || unread || unasked || hurt,
            elsewhere: elsewhere.length ? elsewhere : undefined,
            finishes: ask("finishes") ? `The archive of “Films” is gone from “${repo}”. This also deletes what is left there of the files, so put it back first if you can.` : "",
            why: pc ? `${pc} made these, and this PC cannot tell whether ${pc} still has the files`
                : unread ? `Spareshelf cannot read ${this.srcs[0].path}, so it cannot tell whether the files are still there`
                : unasked ? `${archived}. Spareshelf cannot ask “${others[0]}” now whether it is still in there`
                : hurt ? `${archived}. “${asked[0]}” has the same, but some of what is stored there is damaged`
                : gone ? `${archived}, so the stored copy is the only copy`
                : "The folder it was backed up from has nothing in it any more, so the stored copy is the only copy",
            again: !pc && s && RAW[s.sched] && !s.archived && to.includes(repo)
                ? `It is backed up there again when it is next due. To stop that, ${to.length > 1 ? "change its storage" : "switch it off"} in Folders.` : "",
        };
    }
    private srcOf(key: string): Src | undefined {
        const id = key.split("@")[0].split(":").pop();
        return this.srcs.find((s) => s.id === id);
    }
    private repoOf(key: string): string {
        return key.slice(0, Math.max(0, key.lastIndexOf("/source:")));
    }

    // deleteStored is that delete done, and backUp what puts it right: one
    // folder, or every one without a backup.
    deleteStored(key: string, repo = "") {
        const s = this.pcOf(key) ? undefined : this.srcOf(key);
        if (!s) return;
        repo ||= this.repoOf(key) || this.storedIn(s)[0];
        if (this.storedIn(s).length < 2) s.deleted = true;
        else (s.at ??= {})[repo] = { never: true };
        s.was = s.was?.filter((name) => name !== repo);
    }
    // backAgain is an archived folder that is backed up as it is on this PC now.
    backAgain(id: string) {
        Object.assign(this.srcs.find((s) => s.id === id)!, { archived: false, inUse: false, missing: false });
    }
    backUp(id = "") {
        for (const s of this.srcs) {
            if ((id && s.id !== id) || s.archived) continue;
            if (s.deleted || s.isNew || s.unread) Object.assign(s, { deleted: false, isNew: false, unread: false, ok: true, lastAgo: 0, error: "", partial: 0 });
            // Every storage that is there to be asked has a new one then.
            for (const name of Object.keys(s.at ?? {})) if (!this.store(name)?.absent) delete s.at![name];
        }
    }

    // setUpFromStick is another PC's stick. Without the answers it asks for them. ?stick=old is
    // one PC's, same one by the name of this PC, account another account's here, and several
    // what a few PCs copied to it, one of which can't be read. In worst everything is long and
    // not all of it comes back.
    setUpFromStick(pw: string, from: string, as: string) {
        if (pw.length < 12) return { error: "that password does not open this copy" };
        const how = ask("stick"), long = OTHER_PC.worst;
        const pc = (name: string, ago: number, folders: string[], more = {}) => ({ name, at: iso(ago), folders, apart: "DEMO-PC", ...more });
        const six = ["Documents", "Desktop", "Pictures", "Music", "Projects", "Mail"];
        const same = { sameName: true, apart: "DEMO-PC (demo)", likely: "replaces" };
        const pcs = how === "same" ? [pc("DEMO-PC", 26 * D, six, same)]
            : how === "account" ? [pc("DEMO-PC", 26 * D, six, { ...same, account: true, likely: "beside" })]
            : how === "several" ? [pc("OLD-PC", 26 * D, six), pc("LAPTOP", 200 * D, ["Documents"]), pc("DEMO-PC", 400 * D, [], same),
                { ...pc("BROKEN", 700 * D, []), problem: "its settings on the stick can't be read" }]
            : how === "worst" ? [pc(long, 400 * D, [LED[0], ...six])]
            : how === "broken" ? [{ ...pc("BROKEN", 700 * D, []), problem: "its settings on the stick can't be read" }]
            : [pc("OLD-PC", 26 * D, six)];
        const it = pcs.find((p) => p.name === from);
        if (!it || !as) return { ask: pcs };
        const rough = how === "worst";
        return {
            message: `This PC now has the settings that ${from} had on 3 December 2026: 6 folders and the storage “personal”, “bulk” and “NAS”. What was changed there after that isn't among them.`
                + (as === "beside" ? ` Its backups are kept apart from ${from}'s, which are in Files under that name. What ${from} archived stays with it: Old laptop. `
                    + "Monitoring is off here, because one check can't tell which of two PCs stopped: make another in Healthchecks.io and add it in Settings." : "")
                + (rough ? " What you had already added on this PC stays: the folder Camera, the storage NAS (now NAS 2)." : "")
                + "\n\nPut back 9 key files."
                + (rough ? " On this PC they belong in C:\\Users\\demo\\.ssh. A different file that was in the way is beside it now, as C:\\Users\\demo\\.ssh\\config.before-restore. "
                    + "Not put back: D:\\Keys\\sign.key. Drive D is not on this PC. Once that is put right, Restore on the Keys page brings it back." : "")
                + (rough ? "\n\nThe passwords of your storage did not all come back (Windows could not encrypt one). Restore on the Keys page tries it again, or type each on its row in Settings."
                    : "\n\nStored the passwords of “personal”, “bulk” and “NAS”."),
            missing: rough ? [LED[0], ...six] : ["Photos"],
        };
    }

    // keyCopy is what a copy of the keys holds. In worst another PC copied keys of the same
    // names to it, and the one with a password here has none there. In empty it is all another PC's.
    keyCopy(pw: string) {
        if (pw.length < 12) return { error: "that password does not open this copy" };
        const { items } = this.keysSummary(), other = OTHER_PC[this.sc] || "OLD-PC", worst = this.sc === "worst";
        const mine = items.map((it: any) => ({
            id: `|${it.path}`, path: it.path, name: it.name, files: it.files, bytes: it.bytes, onPc: it.onPc, usbOnly: it.usbOnly,
            at: it.usbAt, locked: it.policy && !worst, pcLocked: it.policy,
            damaged: this.sticks[0]?.fault === "damaged" && !it.policy ? 1 : undefined,
        }));
        const theirs = !mine.length || worst ? [
            { name: "SSH keys", path: "C:\\Users\\demo\\.ssh", files: 3, onPc: worst },
            { name: "sign.key", path: "D:\\Keys\\sign.key", files: 1, usbOnly: true },
        ].map((g) => ({ bytes: 900, onPc: false, at: iso(40 * D), ...g, id: `${other}|${g.path}`, pc: other })) : [];
        const passwords = [...(mine.length || !theirs.length ? [{ at: iso(20 * D) }] : []), ...(theirs.length ? [{ pc: other, at: iso(40 * D) }] : [])];
        return { at: iso(20 * D), groups: [...mine, ...theirs], passwords };
    }

    // restoreKeys is that done. In worst some of it can't be, and a copy without a password
    // has to be asked about.
    restoreKeys(ids: string[], passwords: string[], anyway: boolean) {
        const bare = this.sc === "worst" && !anyway ? ids.filter((id) => id.endsWith("release.key")) : [];
        const paths = ids.filter((id) => !bare.includes(id)).map((id) => id.split("|")[1]);
        const partly = this.sticks[0]?.fault === "damaged" && paths.some((p) => p.endsWith(".ssh"));
        const said = [
            paths.length && `Put back ${paths.length === 1 ? "1 file" : `${paths.length} files`}.`,
            partly && "Not put back: C:\\Users\\demo\\.ssh\\known_hosts. What is stored of that is damaged, so only another copy can bring it back.",
            passwords.length && "Stored the password of “personal”.",
        ].filter(Boolean).join(" ");
        const failed = this.sc === "worst" && passwords.length
            ? "the passwords of your storage did not all come back: Windows could not encrypt one" : undefined;
        return { message: said, error: failed, partly, unprotect: bare.map((id) => ({ id, name: "release.key", path: id.split("|")[1] })) };
    }

    filesList(key: string, snapshotID: string, rel: string) {
        const n = this.sc === "many" ? 2000 : this.sc === "empty" ? 0 : 24;
        const name = (i: number) => this.sc === "worst" && i === 0 ? "a-file-name-that-never-breaks-".repeat(4) + ".txt" : `file-${String(i + 1).padStart(4, "0")}.txt`;
        const rows = this.sc === "pictures" ? PICTURED_FILES.map(([name, size, ago, files]) => ({
            name, kind: files ? "dir" : "file", size, files: files ?? 1, mtime: Math.floor((now - ago) / 1000), hasDirs: false,
        })) : [
            ...Array.from({ length: Math.min(4, n) }, (_, i) => ({ name: `Folder ${i + 1}`, kind: "dir", size: 3 * MiB * (i + 1), files: 40 * (i + 1), mtime: Math.floor((now - i * D) / 1000), hasDirs: i % 2 === 0 })),
            ...Array.from({ length: n }, (_, i) => ({ name: name(i), kind: "file", size: 1000 * (i + 1), files: 1, mtime: Math.floor((now - i * H) / 1000), hasDirs: false })),
        ];
        const parts = rel ? rel.split("/") : [];
        const group = this.filesRoots().roots.find((r) => r.key === key)?.name ?? "Folder";
        return {
            key, group, kind: "source", snapshotId: snapshotID || "a".repeat(64),
            when: when(this.sc === "pictures" ? PICTURED[0].lastAgo : 5 * H), latest: true, rel, local: `C:\\Users\\demo\\${rel.replaceAll("/", "\\")}`,
            // As crumbsFor in files_api.go: the saved thing, then each folder.
            crumbs: [{ label: group, rel: "" }, ...parts.map((p, i) => ({ label: p, rel: parts.slice(0, i + 1).join("/") }))], rows, mode: "index", fallback: "", select: "", build: null, error: "",
        };
    }

    // filesSearch finds files named like the query in the first few sources:
    // none in Empty, a long name in Worst case.
    filesSearch(query: string) {
        if (this.sc === "empty") return { query, hits: [], total: 0, pending: [], took: "2 ms" };
        const hits = this.srcs.slice(0, 3).flatMap((s, i) => Array.from({ length: this.sc === "many" ? 400 : 4 }, (_, j) => ({
            key: `${this.storedIn(s)[0]}/source:${s.id}`, group: s.name, snapshotId: "a".repeat(64), kind: j === 0 ? "dir" : "file",
            name: j === 0 ? `${query} folder` : this.sc === "worst" && j === 1 ? `${query}-${"long-name-".repeat(8)}.txt` : `${query}-${i}-${j}.txt`,
            rel: `Folder ${j + 1}/${query}-${i}-${j}.txt`, size: 2048 * (j + 1), files: 12, mtime: Math.floor((now - j * H) / 1000),
        })));
        return { query, hits, total: hits.length, pending: this.sc === "worst" ? [this.srcs[3]?.name ?? "Other"] : [], took: "4 ms" };
    }

    fileVersions() {
        const versions = this.sc === "empty" ? [] : Array.from({ length: 5 }, (_, i) => ({
            snapshotId: (i + 1).toString(16).padStart(64, "c"), when: when(i * D + H), firstWhen: when((i + 2) * D),
            backups: i === 0 ? 1 : 3, size: 1000 + i * 10, mtime: Math.floor((now - i * D) / 1000), onDisk: i === 0, viewing: i === 0,
        }));
        if (this.sc === "pictures") {
            const M = 60_000, made = [[26 * M, 25 * M, 1, 88400], [2 * D, 85 * M, 14, 87100], [6 * D, 2 * D + H, 6, 84900], [15 * D, 6 * D + H, 9, 79300]];
            return {
                name: "Budget 2026.xlsx", local: `${PICTURED[0].path}\\Budget 2026.xlsx`, onDisk: "matches", error: "",
                versions: made.map(([changed, last, backups, size], i) => ({
                    snapshotId: (i + 1).toString(16).padStart(64, "c"), when: when(last), firstWhen: when(changed - 20 * M),
                    backups, size, mtime: Math.floor((now - changed) / 1000), onDisk: !i, viewing: !i,
                })),
            };
        }
        return { name: "notes.txt", local: "C:\\Users\\demo\\notes.txt", onDisk: "matches", versions, error: "" };
    }

    filesFolders() {
        if (this.sc === "pictures") return { folders: PICTURED_FILES.filter(([, , , files]) => files).map(([name]) => ({ name, hasDirs: false })), error: "" };
        return { folders: Array.from({ length: 4 }, (_, i) => ({ name: `Folder ${i + 1}`, hasDirs: i % 2 === 0 })), error: "" };
    }

    // restoreCheck is a comparison with what is on disk that has something
    // to say in every part: in Worst case a great many files, half of them
    // changed since, and the check cut short.
    // Older versions differ from the PC in more files, so picking one
    // visibly changes the answer. ?check=partial is a check that was cut
    // short before it came upon anything that is missing or different.
    restoreCheck(key = "", snap = "") {
        const worst = this.sc === "worst", pc = this.pcOf(key), s = pc ? undefined : this.srcOf(key);
        const age = /^[ac]/.test(snap) ? 0 : parseInt(snap.slice(-4), 16) || 1; // the newest, and an archive
        const cut = ask("check") === "partial" ? { missing: 0, missingBytes: 0, differ: 0, newer: 0, extra: 0, partial: true } : {};
        return {
            pc, archived: s?.archived ? s.name : undefined, back: (s?.archived && !age) || undefined,
            files: worst ? 987654 : 48213, bytes: 12 * GiB, missing: worst ? 120000 : 12 + age * 3, missingBytes: 40 * MiB + age * 7 * MiB,
            same: worst ? 800000 : 48190 - age * 13, differ: worst ? 67654 : age ? 11 + age * 10 : 0, newer: worst ? 30000 : age ? 2 + age : 0, extra: worst ? 45120 : 3,
            examples: worst ? ["a/very/long/path/that/keeps/going/and/never/breaks/anywhere/at/all/report-final-final-v12.docx", "b.txt"] : ["notes.txt", "budget.xlsx"],
            where: [worst ? "C:\\Users\\a-very-long-user-name\\Documents\\Projects\\Clients\\2026" : "C:\\Users\\demo\\Documents"],
            known: this.sc !== "one", partial: worst, error: "", at: Date.now(), ...cut,
        };
    }

    filesBackups(key: string) {
        const s = this.srcOf(key), none = this.fresh || !!s?.deleted, first = s ? this.newestIn(s, this.repoOf(key)) : 5 * H;
        return Array.from({ length: none ? 0 : this.sc === "many" ? 400 : 6 }, (_, i) => ({
            // The newest is the one a listing shows by default.
            id: i === 0 ? "a".repeat(64) : "b" + (i + 1).toString(16).padStart(63, "0"),
            when: when(first + i * D), whenUnix: Math.floor((now - first - i * D) / 1000), ago: ago(first + i * D),
            files: Math.max(1, (s?.files ?? 48213) - i * 10), bytes: Math.max(1, (s?.bytes ?? 12 * GiB) - i * MiB), indexed: i < 3, latest: i === 0, label: "",
        }));
    }

    // found is what in a folder has a name Spareshelf can skip: a code project's
    // dependencies and output, and folders of someone's own that share the
    // names. Nothing in Empty, and only what Windows leaves in One; in Worst
    // case, names and paths that never break; in 2,000 rows, a long list.
    private found() {
        switch (this.sc) {
            case "empty": return [];
            case "one": return [skip("Thumbnails and folder settings", { folder: false, system: true, patterns: ["**/desktop.ini"], files: 1, bytes: 282 })];
            case "worst": return [
                skip("build", { ordinary: true, skipped: false, folders: 98765, files: 987654321, bytes: 4 * 1024 * GiB, projects: 98764, where: ["Clients\\2026\\Northwind Traders International\\Deliverables\\Final\\Really final\\v12\\build", "a-folder-name-that-never-breaks-".repeat(4) + "\\build", "写真\\build"] }),
                skip("node_modules", { folders: 1, files: 1, bytes: 1, projects: 1, where: ["node_modules"] }),
                skip("Temporary files and unfinished downloads", { folder: false, patterns: ["*.tmp"], files: 2, bytes: 123456789012 }),
                skip("Files that are only online", { folder: false, online: true, skipped: false, patterns: ["only-online:"], files: 123456789, bytes: 3 * 1024 * GiB }),
            ];
            case "many": return Array.from({ length: 40 }, (_, i) => skip(`output-${i + 1}`, { ordinary: i % 3 === 0, skipped: i % 3 !== 0, folders: i + 1, files: 1000 * (i + 1), bytes: (40 - i) * GiB, projects: i % 3 === 0 ? i % 2 : i + 1, where: [`app-${i}\\output-${i + 1}`] }));
            default: return [
                skip("build", { ordinary: true, skipped: false, folders: 2, files: 214, bytes: 96 * MiB, projects: 1, where: ["House\\build", "site\\build"] }),
                skip("dist", { ordinary: true, skipped: false, folders: 1, files: 88, bytes: 31 * MiB, projects: 1, where: ["site\\dist"] }),
                skip("coverage", { ordinary: true, skipped: false, folders: 1, files: 9, bytes: 4 * MiB, where: ["Insurance\\coverage"] }),
                skip("*.obj", { folder: false, ordinary: true, skipped: false, patterns: ["*.obj"], files: 3, bytes: 2 * MiB }),
                skip("node_modules", { folders: 5, files: 45032, bytes: 1.9 * GiB, projects: 5, where: ["site\\node_modules", "shop\\node_modules", "old\\node_modules"] }),
                skip("Temporary files and unfinished downloads", { folder: false, patterns: ["*.tmp", "*.crdownload", "*.part"], files: 12, bytes: 3 * MiB }),
                skip("Files that are only online", { folder: false, online: true, skipped: false, patterns: ["only-online:"], files: 312, bytes: 96 * MiB }),
                skip("Thumbnails and folder settings", { folder: false, system: true, patterns: ["**/desktop.ini"], files: 6, bytes: 2000 }),
            ];
        }
    }

    // pick is what choosing a folder to add comes back with. ?pick=listed is one that is on the
    // list already, refused one that can't be, inside one that is in another, and around one
    // that others are in.
    // Without one in the chooser it is what Home has named: see PickThat in gui/app.go.
    pick(path = "") {
        const worst = this.sc === "worst", none = this.sc === "empty", as = ask("pick"), on = this.srcs.filter((s) => !s.archived);
        const name = path ? path.split("\\").at(-1)! : worst ? "A folder with a name long enough that the page's title has to wrap onto another line" : "Site";
        const pick = {
            path: path || `C:\\Users\\demo\\${name}`, name, error: "", partial: worst, oneDrive: worst, free: 212 * GiB, category: this.cats[worst ? 0 : 2].id,
            // Where some of its backups would be on this very drive, there is no space to free.
            beside: this.mine.filter((r) => sameDrive("C:", r.url)).map((r) => r.name),
            within: as === "inside" || worst ? on.slice(0, worst ? 2 : 1).map((s) => s.name) : [],
            holds: as === "around" || worst ? on.slice(worst ? 2 : 0, worst ? 9 : 2).map((s) => s.name) : [],
            files: none ? 0 : worst ? 1987654321 : 48213, bytes: none ? 0 : (worst ? 9 * 1024 : this.sc === "many" ? 2000 : 2.1) * GiB, skips: this.found(),
        };
        if (as === "listed" && on[0]) return { ...pick, path: on[0].path, name: on[0].name, listed: on[0].id };
        return as === "refused" ? { ...pick, refused: "That folder is where Spareshelf keeps the backups themselves, so it is not backed up." } : pick;
    }

    // skips is what a folder leaves out now. Demo's was added before Spareshelf
    // asked about names people use too, so it skips them, found or not.
    skips(id: string) {
        const s = this.srcs.find((x) => x.id === id);
        const tools = [".venv", "__pycache__", ".gradle", ".cache"].map((n) => skip(n));
        const items = [
            ...this.found().map((it) => (this.sc === "demo" ? { ...it, skipped: it.name !== "coverage" } : it)),
            ...(this.sc === "demo" ? ["out", "target", "Pods"].map((n) => skip(n, { ordinary: true })) : []),
            ...(this.sc === "one" ? [] : [
                skip("Drafts", { custom: true, folders: 1, files: 40, bytes: 7 * MiB, where: ["Letters\\Drafts"] }),
                // Skipped by its own path, as a list edited by hand can have it.
                skip(`${s?.path}\\Exports\\2019`, { custom: true, folder: false, folders: 1, files: 1204, bytes: 380 * MiB, where: ["Exports\\2019"] }),
            ]),
            ...(this.sc === "worst" ? [
                skip("\\\\nas.local\\share\\" + "a-path-without-breaks-".repeat(6), { custom: true, folder: false, folders: 1, files: 7, bytes: 123456789012, where: ["linked"] }),
                skip("D:\\" + "nothing-has-this-path-".repeat(6), { custom: true, folder: false }),
            ] : []),
            ...tools,
        ];
        // The folder's own size is what is stored of it, so what is skipped is on top.
        const out = items.filter((it) => it.skipped);
        return {
            name: s?.name ?? "", items, partial: this.sc === "worst", error: "",
            files: out.reduce((n, it) => n + it.files, s?.files ?? 0), bytes: out.reduce((n, it) => n + it.bytes, s?.bytes ?? 0),
        };
    }

    // archivePreview is what freeing a folder's space would store, and what it
    // leaves out, by name: in One, only what Windows put there. In Worst case there are
    // files behind links as well, and all of it is in OneDrive.
    archivePreview(id: string) {
        const s = this.srcs.find((x) => x.id === id), worst = this.sc === "worst";
        const out = (name: string, pattern: string, files: number, bytes: number, more: object = {}) => ({ name, pattern, files, bytes, ordinary: false, system: false, ...more });
        const long = "node_modules-".repeat(9);
        const leftOut = this.sc === "one" ? [out("desktop.ini", "**/desktop.ini", 1, 282, { system: true })] : [
            out(worst ? long : "node_modules", `**/${worst ? long : "node_modules"}/**`, 45032, 1.9 * GiB),
            out("build", "**/build/**", 214, 96 * MiB, { ordinary: true }),
            out("*.tmp", "**/*.tmp", 12, 3 * MiB),
        ];
        const to = s ? this.goes(s) : [], away = to.map((name) => this.store(name)).find((r) => r?.absent);
        return {
            sourceId: id, name: s?.name ?? "", to: this.goesTo(to),
            blocker: away && `${to.length > 1 ? `${s?.name} was not archived: it has to be in “${away.name}” as well before anything is deleted here. ` : ""}${away.error}`,
            storedFiles: s?.files ?? 0, storedBytes: s?.bytes ?? 0,
            excludedFiles: leftOut.reduce((n, l) => n + l.files, 0), excludedBytes: leftOut.reduce((n, l) => n + l.bytes, 0),
            linkedFiles: worst ? 12044 : 0, linkedBytes: worst ? 380 * MiB : 0, linkedAlone: worst ? LED : undefined, oneDrive: worst,
            onlineFiles: this.sc === "one" ? 0 : 312, onlineBytes: this.sc === "one" ? 0 : 96 * MiB, onlineStays: worst,
            leftOut, unreadable: worst ? ["weird[0-9]*"] : [], error: "",
        };
    }

    // restPreview is that for what is in an archived folder here: one file in One.
    restPreview(id: string) {
        const p = this.archivePreview(id), one = this.sc === "one";
        return { ...p, storedFiles: one ? 1 : 3, storedBytes: one ? 700 * MiB : 2.4 * GiB, linkedFiles: 0, linkedBytes: 0, linkedAlone: undefined,
            onlineFiles: 0, onlineBytes: 0 };
    }
    restGone(id: string) {
        this.srcs.find((s) => s.id === id)!.inUse = false;
    }

    // analyse is a source's biggest folders, for the review dialog: none in
    // One, and in Worst case a name that never breaks.
    analyse(id: string) {
        const folders = this.sc === "one" || this.sc === "empty" ? [] : [
            { name: this.sc === "worst" ? "References-".repeat(9) : "References", pattern: "**/References/**", share: 0.41, files: 120034, bytes: 4.9 * 1024 ** 3, hint: "12 git checkouts inside" },
            { name: "Exports", pattern: "**/Exports/**", share: 0.18, files: 3022, bytes: 2.1 * 1024 ** 3, hint: "" },
            { name: "Videos", pattern: "**/Videos/**", share: 0.09, files: 41, bytes: 1.1 * 1024 ** 3, hint: "" },
        ];
        return { sourceId: id, name: "Documents", basis: "backup", files: 48213, bytes: 12 * 1024 ** 3, excludes: 3, folders };
    }

    // job is what the job bar shows: nothing in Empty and One, a backup in
    // Demo, and in Worst case two at once under long names, with a short one
    // beside them, errors and a queue behind them.
    job() {
        const idle = { running: false, done: false, seq: 1, jobId: 0, waiting: [], lanes: [] };
        if (/empty|one|pictures/.test(this.sc) || this.noStorage) return idle;
        const worst = this.sc === "worst";
        // A backup says where it goes when that is not the only place, as label in gui/scheduler.go.
        const name = (i: number) => {
            const s = this.srcs[i % this.srcs.length], to = this.goes(s);
            return s.name + (to.length > 1 ? ` (${to[i % to.length]})` : "");
        };
        const front = {
            running: true, done: false, seq: 2, jobId: 7, kind: "backup", target: name(0), targetId: "s0",
            phase: worst ? "uploading, and then checking every pack it wrote against the index" : "uploading",
            percent: worst ? 0.07 : 0.42, bytes: 12 * 1024 ** 3, bytesDone: worst ? 0.8 * 1024 ** 3 : 5 * 1024 ** 3,
            files: 48213, filesDone: worst ? 3120 : 20110, eta: worst ? "3 h 12 min" : "4 min", errors: worst ? 3 : 0,
        };
        // ?counting=first is one that is still being counted and never was backed up before, and
        // ?counting=again one that was.
        const counting = ask("counting");
        if (counting) Object.assign(front, { counting: true, eta: "", percent: counting === "first" ? 0 : front.percent });
        const lanes = [front];
        if (worst) {
            lanes.push({ ...front, jobId: 8, target: name(1), targetId: "s1", phase: "scanning", percent: NaN, errors: 0, eta: "" },
                { ...front, jobId: 9, target: name(8), targetId: "s8", phase: "uploading", percent: 0.6, bytes: 48 * 1024 ** 2, bytesDone: 29 * 1024 ** 2,
                    files: 31, filesDone: 12, errors: 0, eta: "1 min" });
        }
        const queued = worst ? 6 : this.sc === "many" ? 12 : 0;
        const waiting = Array.from({ length: queued }, (_, i) => ({ id: 100 + i, kind: i % 3 ? "backup" : "check", target: name(i + 2) }));
        return { ...front, lanes, waiting };
    }

    // beingSent is the folders of those that go to storage over the internet.
    beingSent() {
        return (this.job().lanes as { targetId: string }[]).map((l) => this.srcs[Number(l.targetId.slice(1)) % this.srcs.length])
            .filter((s) => this.goes(s).some((name) => overInternet(this.store(name)!))).map((s) => s.name);
    }

    // log is empty in Empty, and unreadable in Worst case, with a path long
    // enough to have to wrap.
    log() {
        const path = this.sc === "worst"
            ? `C:\\Users\\${"a-user-name-that-goes-on-".repeat(4)}\\AppData\\Local\\Spareshelf\\logs\\spareshelf.log`
            : "C:\\Users\\demo\\AppData\\Local\\Spareshelf\\logs\\spareshelf.log";
        if (this.sc === "worst") {
            return { path, text: "", error: "The process cannot access the file because it is being used by another process." };
        }
        const n = this.sc === "many" ? 2000 : this.sc === "empty" ? 0 : 30;
        const lines = Array.from({ length: n }, (_, i) => `2026/12/16 0${i % 10}:00:00 scheduler: backing up Source ${i} (due — hourly)`);
        return { path, text: lines.join("\n"), error: "" };
    }
}
