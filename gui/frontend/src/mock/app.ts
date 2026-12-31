// A stand-in for the generated Go bindings in the browser preview. Vite maps
// the bindings import here when run with `--mode mock` (see vite.config.ts).
//
// Reads come from World for the chosen scenario. Anything that would change
// something succeeds after a short wait and says so in the console: the
// preview is for looking at screens, not for exercising the Go side, which
// has its own tests.

import { Events } from "./runtime";
import { currentScenario, mountSwitcher } from "./scenario";
import { World } from "./world";

const world = new World(currentScenario());
if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", mountSwitcher);
else mountSwitcher();

const later = <T>(v: T, ms = 120): Promise<T> => new Promise((r) => setTimeout(() => r(v), ms));

// The scheduler looks again when storage comes or goes, and says how it stands.
const rescheduled = <T>(v: T): T => { Events.Emit("schedule", world.schedule()); return v; };

// ended is a job that is over as soon as it starts. The page sees it run and
// end, as it does a real one, and reads again what it changed.
const ended = (message: string, change: () => void) => {
    change();
    for (const at of [{ running: true }, { done: true }]) {
        setTimeout(() => {
            const j = world.job();
            Events.Emit("job", { ...j, lanes: [...j.lanes, { kind: "mock", targetId: "", jobId: 99, message, ...at }] });
        }, 200);
    }
    return "";
};

// takesAWhile is a job that can be watched: the page sees it run for some seconds, and
// what it changes is half done until it ends.
const takesAWhile = (target: string, job: object, change: (done: boolean) => string) => {
    const emit = (at: object) => {
        const j = world.job();
        Events.Emit("job", { ...j, lanes: [...j.lanes, { ...job, target, jobId: 98, percent: 0.4, ...at }] });
    };
    change(false);
    setTimeout(() => emit({ running: true }), 50);
    setTimeout(() => emit({ done: true, message: change(true) }), 4000);
    return "";
};

// checked is storage that goes on somewhere else, and is looked at there from end to end.
const checked = (r: any) => {
    if (r.name) takesAWhile(r.name, { kind: "check", targetId: `repo:${r.name}`, phase: "checking" }, () => `${r.name} checked — no damage found`);
    return rescheduled(r);
};

const reads: Record<string, (...a: any[]) => unknown> = {
    Dashboard: () => world.dashboard(),
    // ?theme=light or dark, or the browser's own setting; the accent is
    // Windows' default blue, or orchid to see that the accent really follows.
    Appearance: () => {
        const q = new URLSearchParams(location.search);
        const t = q.get("theme");
        const dark = t ? t === "dark" : matchMedia("(prefers-color-scheme: dark)").matches;
        return q.get("accent") === "orchid"
            ? { dark, accentLight: "#8a1f86", accentDark: "#e4a5de" }
            : { dark, accentLight: "", accentDark: "" };
    },
    Sources: () => world.sources(),
    Activity: (q: any) => world.activity(q),
    Snapshots: () => world.snapshots(),
    Settings: () => world.settings(),
    ScheduleStatus: () => world.schedule(),
    Maintenance: () => world.maintenance(),
    HeartbeatStatus: () => world.heartbeat(),
    CoverageGaps: () => world.coverage(),
    Keys: () => world.keys(),
    KeysSummary: () => world.keysSummary(),
    ForgetKeyStick: (serial: string) => world.forgetStick(serial),
    LookAfterKey: (path: string) => world.lookAfterKey(path),
    Setup: () => world.setup(),
    Job: () => world.job(),
    BeingSent: () => world.beingSent(),
    LogTail: () => world.log(),
    FilesRoots: () => world.filesRoots(),
    FilesList: (key: string, snap: string, rel: string) => world.filesList(key, snap, rel),
    FilesFolders: () => world.filesFolders(),
    FilesBackups: (key: string) => world.filesBackups(key),
    FilesStored: (id: string) => world.filesStored(id),
    ArchiveCopy: (id: string) => world.archiveCopy(id),
    FilesLocate: (repo: string, id: string) => world.locate(repo, id),
    FilesRestoreCheck: (key: string, snap: string) => world.restoreCheck(key, snap),
    FilesSearch: (query: string) => world.filesSearch(query),
    FilePreview: () => ({ name: "notes.txt", kind: "text", text: "A preview from the mock data.\n".repeat(20), data: "", truncated: false, size: 640, reason: "", error: "" }),
    FileVersions: () => world.fileVersions(),
    PreviewRemoteDelete: (_kind: string, id: string, repo: string) => world.previewDelete(id, repo),
    PreviewKeyDelete: (_item: string, id: string, repo: string) => {
        const p: any = world.previewDelete(id, repo);
        // ?keys=archived is of an archived folder, with more of it archived later.
        const more = new URLSearchParams(location.search).get("keys") === "archived" && {
            notHere: true, older: "3 Dec 2026, 04:00", later: 2, laterIn: `${p.name} — archived later`,
            unread: "one more backup could not be looked into, because some of it is damaged. It may have the key in it as well",
        };
        return { ...p, stay: 11, ...more, ...p.lastCopy && { unsure: true, why: `${p.why}. What stays there has fewer files in it` } };
    },
    PreviewDeleteStored: (key: string) => world.previewDelete(key),
    AnalyseSource: (id: string) => world.analyse(id),
    PickFolder: () => world.pick(),
    PickThat: (dir: string) => world.pick(dir),
    PreviewArchive: (id: string) => world.archivePreview(id),
    PreviewArchiveRest: (id: string) => world.restPreview(id),
    StartArchiveRest: (id: string) => ended("3 more files archived.", () => world.restGone(id)),
    PreviewRepair: (repo: string) => world.repairPreview(repo),
    StartRepair: (repo: string) => takesAWhile(repo, { kind: "repair", targetId: `repo:${repo}`, phase: "looking for what is missing from the backups" },
        (done) => done ? world.repaired(repo) : ""),
    StartKeepReadable: (repo: string) => takesAWhile(repo, { kind: "repair", targetId: `repo:${repo}`, phase: "taking out what can't be read" },
        (done) => done ? world.repaired(repo, true) : ""),
    PreviewPrune: () => world.previewPrune(),
    PreviewAddFolder: (_dir: string, as: any) => world.previewAdd(as),
    AddFolder: (dir: string, as: any) => world.addFolder(dir, as),
    AddFolderAndFree: (dir: string, as: any) => world.addFolder(dir, as),
    RenameFolder: (id: string, name: string) => world.rename(id, name),
    PreviewMoveFolder: (id: string, cat: string) => world.previewMove((s) => s.id === id, cat),
    MoveFolder: (id: string, cat: string) => world.moveFolder(id, cat),
    AddCategory: (name: string) => world.addCategory(name),
    RenameCategory: (id: string, name: string) => world.rename(id, name),
    PreviewRemoveCategory: (id: string, into: string) => world.previewMove((s) => s.cat === id, into),
    RemoveCategory: (id: string, into: string) => world.removeCategory(id, into),
    SetSourceSchedule: (id: string, at: string) => world.setSchedule(id, at),
    PreviewSourcePriority: (id: string, p: string) => world.previewPriority(id, p),
    PreviewCategory: (id: string, p: string, keep: any) => world.previewCategory(id, p, keep),
    PreviewSourceStorage: (id: string, names: string[]) => world.previewSend((s) => (s.id === id ? names : undefined)),
    // Storage that was only just added is still being read, and the answer waits for that.
    PreviewCategoryStorage: (to: Record<string, string[]>) => later(world.previewSend((s) => s.to ?? to[s.cat]),
        world.stores.some((r) => r.isNew && Object.values(to).flat().includes(r.name)) ? 3000 : 0),
    SetSourcePriority: (id: string, p: string) => { world.setPriority(id, p); return ""; },
    SetCategory: (id: string, sched: string, p: string, keep: any) => { world.setCategory(id, sched, p, keep); return ""; },
    SaveSettings: (s: Record<string, unknown>) => { world.savedSettings = { ...world.savedSettings, ...s }; return ""; },
    OpenNewVersion: () => "",
    StoragePlaces: () => world.places(),
    PickStorageFolder: () => ({ path: world.sc === "worst" ? `\\\\nas.local\\${"a-share-without-breaks-".repeat(6)}` : "D:\\Backups" }),
    PickSSHKey: () => ({ path: "C:\\Users\\demo\\.ssh\\id_ed25519" }),
    MakeSSHKey: () => ({ path: "C:\\Users\\demo\\.ssh\\spareshelf_ed25519", public: `ssh-ed25519 ${"INVENTED".repeat(8)} Spareshelf on DEMO-PC` }),
    SuggestPassword: () => world.suggestPassword(),
    StorageSheet: (name: string) => world.sheet(name),
    SaveStorageSheet: (name: string) => world.keptSheet(name, true),
    StorageSheetKept: (name: string) => { world.keptSheet(name, false); return ""; },
    // ?clipboard=held is another program that has it open.
    CopyText: async (text: string) => {
        if (new URLSearchParams(location.search).get("clipboard") === "held") return "Another program is using the clipboard right now. Try again in a moment.";
        await navigator.clipboard?.writeText(text).catch(() => {});
        return "";
    },
    SetCategoryStorage: (id: string, names: string[]) => world.send(id, names),
    SetSourceStorage: (id: string, names: string[]) => world.sendOne(id, names),
    SetStorageKept: (name: string, where: string) => world.keepAt(name, where),
    StorageUse: (name: string) => world.storageUse(name),
    SpaceFor: (name: string) => world.spaceFor(name),
    SaveInvitation: () => world.saveInvitation(),
    Spaces: () => world.spacesView(),
    ForgetSpace: (id: string) => { world.forgetSpace(id); return ""; },
    TakeBackSpace: (id: string) => takesAWhile("Deleting it", { kind: "delete", targetId: `space:${id}` }, (done) => world.takeBackSpace(id, done)),
    PickInvitation: () => ({ path: "C:\\Users\\demo\\Downloads\\Spareshelf invitation for Demo.fsinvite" }),
    OpenInvitation: (path: string, code: string) => world.openInvitation(path, code),
    RemoveStorage: (name: string) => { world.removeStorage(name); return rescheduled(""); },
    StartDeleteRemote: (_kind: string, id: string, repo: string) => ended("Deleted 3 backups.", () => world.deleteStored(id, repo)),
    StartDeleteStored: (key: string) => ended("Deleted 3 backups.", () => world.deleteStored(key)),
    StartBackup: (id: string) => ended("Backed up.", () => world.backUp(id)),
    StartBackingUpAgain: (id: string) => { world.backAgain(id); return ""; },
    GoOnRestoring: (id: string) => ended("Restored.", () => world.dropHalf(id)),
    DropRestore: (id: string) => { world.dropHalf(id); return ""; },
    RunDueNow: () => ended("Backed up.", () => world.backUp()),
    SetSchedulePaused: (paused: boolean) => { world.paused = paused; Events.Emit("schedule", world.schedule()); return ""; },
    TestHeartbeat: () => ({ ...world.heartbeat(), at: "just now" }),
};

// Key operations take seconds for real, which is what the screen's "working"
// banner is for; these take long enough to see it. So do looking at storage and
// making it, and measuring what a folder skips, in Worst case longer than an
// ordinary message stays up.
const slowFor = (name: string) => (name === "SourceSkips" && world.sc === "worst" ? 9000 : 1500);
const slow: Record<string, (...a: any[]) => unknown> = {
    SourceSkips: (id: string) => world.skips(id),
    CheckStorage: (d: any) => world.checkStorage(d),
    AddStorage: (d: any, name: string, password: string, create: boolean, which: string) =>
        rescheduled(world.addStorage(d, name, password, create, which)),
    MoveStorage: (d: any, name: string) => checked(world.moveStorage(d, name)),
    MoveInvited: (_id: string, name: string) => checked(world.moveInvited(name)),
    TrySpace: (g: any) => world.trySpace(g),
    GiveSpace: (g: any) => world.giveSpace(g),
    LookAtSpace: (id: string) => world.lookAtSpace(id),
    SetSpaceSize: (id: string, bytes: number) => world.setSpaceSize(id, bytes),
    StopSpace: (id: string, stop: boolean) => world.stopSpace(id, stop),
    SetSpaceLogin: (id: string, keyId: string, secret: string) => world.setSpaceLogin(id, keyId, secret),
    KeepSpace: (id: string) => world.keepSpace(id),
    InviteAgain: (id: string) => world.inviteAgain(id),
    RenewLogin: (id: string) => rescheduled(world.renewLogin(id)),
    AcceptInvitation: (_id: string, name: string, password: string, which: string) => rescheduled(world.acceptInvitation(name, password, which)),
    // Neither says no in the preview, unless nothing long enough was typed.
    SetRepoPassword: (name: string, pw: string) => (pw.length < 12 ? `Not stored — that password does not open ${name}.` : (world.signIn(name, ""), "")),
    SetStorageAccount: (name: string, id: string, secret: string) => (secret.length < 12
        ? "Not stored. The server refused the sign-in. Check the user name and the password, or, where you sign in with a key, that the key has been added on the server."
        : (world.signIn(name, id), "")),
    BackUpKeys: () => ({ message: "Copied 2 keys (7 files) online and read back: identical to this PC." }),
    CopyKeysToUSB: () => ({ removable: [], message: world.keysSummary().items.length
        ? "Copied 3 keys (8 files) to USB (E:) and read them back: identical to this PC. The passwords of your storage are on it too."
        : "Copied the passwords of your storage and Spareshelf's settings to USB (E:) and read them back: identical to this PC." }),
    CheckKeyStick: (_serial: string, pw: string) => world.checkStick(pw),
    KeyCopyContents: (_where: string, _root: string, pw: string) => world.keyCopy(pw),
    RestoreKeys: (_where: string, _root: string, _pw: string, ids: string[], passwords: string[], anyway: boolean) => world.restoreKeys(ids, passwords, anyway),
    SetUpFromStick: (_root: string, pw: string, from: string, as: string) => world.setUpFromStick(pw, from, as),
    // In Worst case another PC keeps something at the same path.
    PurgeOnlineKey: () => (world.sc === "worst" ? { otherPCs: [world.pcOf(world.filesRoots().roots.at(-1)!.key)] } : {}),
};

// The mock App: every method the page calls resolves, so no screen breaks on
// a method this file has not heard of.
export const App: Record<string, (...a: any[]) => Promise<any>> = new Proxy({}, {
    get(_t, name: string) {
        return (...args: any[]) => {
            const read = reads[name];
            if (read) return later(read(...args));
            if (slow[name]) return later(slow[name](...args), slowFor(name));
            console.info(`[mock] App.${name}`, ...args);
            // Something changed, as far as the page knows: let it re-read.
            setTimeout(() => Events.Emit("job", world.job()), 50);
            return later("");
        };
    },
});
