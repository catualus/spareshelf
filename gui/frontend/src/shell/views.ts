import { refreshActivity, runActivity } from "../screens/activity/mount";
import { refreshAdd, runAdd } from "../screens/add/mount";
import { runDashboard } from "../screens/dashboard/mount";
import { initFiles, openFilesAt, refreshFiles, runFiles, searchFilesFor } from "../screens/files/mount";
import { runGive, showInvitation } from "../screens/give/mount";
import { refreshGiven, runGiven } from "../screens/given/mount";
import { refreshSpace, runSpace } from "../screens/space/mount";
import { refreshFolder, runFolder } from "../screens/folder/mount";
import { refreshKeys, runKeys } from "../screens/keys/mount";
import { refreshLog, runLog } from "../screens/log/mount";
import { refreshSettingsRepos, runSettings } from "../screens/settings/mount";
import { runSnapshots } from "../screens/snapshots/mount";
import { refreshSources, runSources } from "../screens/sources/mount";
import { refreshStorage, runSheet, runStorage } from "../screens/storage/mount";
import { flows, scheduleWords } from "./flows";
import type { Shell, ViewDef } from "./shell.svelte";

// views is the router's table: each screen, and what it borrows from the
// window through its host.
export function views(shell: Shell): Record<string, ViewDef> {
    const { toast, during, ask, say, askSecret, askTyped, askChoice, askChecks, statusFrom, start } = shell;
    const showJob = shell.showJobNow;
    const go = (view: string, at = "") => { void (at ? shell.openAt(view, at) : shell.render(view)); };
    const f = flows(shell);

    initFiles({
        toast, during, ask, say, askTyped, askChoice, statusFrom, start, restoreInPlace: f.restoreInPlace,
        active: () => shell.currentView === "files",
    });

    shell.searchFiles = (q) => {
        if (!searchFilesFor(q)) go("files");
    };

    // The recovery sheet of one storage. Not remembered over a restart, as the
    // open folder is: the page has a password on it.
    let sheetOf = "", sheetFrom = "";
    const showSheet = (name: string) => {
        sheetOf = name;
        sheetFrom = shell.currentView === "dashboard" ? "dashboard" : "settings";
        go("sheet");
    };
    const sheetHost = { toast, go, sheetOf: () => sheetOf, back: () => go(sheetFrom) };
    const storageHost = { toast, during, go, ask, askChoice, showSheet, schedule: () => shell.schedule };

    // The storage that a part of is given away.
    let spaceOf = "";
    const giveSpace = (name: string) => { spaceOf = name; go("give"); };
    const giveHost = { toast, go, spaceOf: () => spaceOf };
    const givenHost = {
        go, toast, during, start, say, ask, askSecret, askText: shell.askText, askTyped, askChoice, giveSpace,
        showInvitation: (storage: string, given: Parameters<typeof showInvitation>[2]) => {
            spaceOf = storage;
            showInvitation(giveHost, storage, given);
        },
        afterRemoval: shell.afterRemoval,
    };

    // The folder that is being added. Not remembered over a restart: what was found in it is
    // out of date by then.
    let picked: any = null;
    const addPicked = (pick: any) => { picked = pick; go("add"); };
    const dashboardHost = {
        statusFrom, go, start, say, ask, askSecret, askChoice, toast, showSheet, openFolder: shell.openFolder, addPicked,
        repairStorage: f.repairStorage, schedule: () => shell.schedule, refresh: () => go("dashboard"),
    };
    const sourcesHost = {
        toast, during, say, ask, askText: shell.askText, askChoice, askChecks, statusFrom, start, showJob, go, addPicked,
        confirmArchive: f.confirmArchive, confirmArchiveRest: f.confirmArchiveRest, reviewSource: f.reviewSource, browseSource: f.browseSource,
        confirmRemoteDelete: f.confirmRemoteDelete, scheduleWords, pickSchedule: f.pickSchedule,
        restoreAsOf: f.restoreAsOf, restoreArchived: f.restoreArchived, openFolder: shell.openFolder,
        afterRemoval: shell.afterRemoval,
    };
    const addHost = { ...sourcesHost, picked: () => picked };
    const folderHost = {
        ...sourcesHost,
        folderId: () => shell.folderId,
        edits: () => shell.folderEdit,
        setCrumb: (name: string) => { shell.crumb = name; },
        pickFiles: (key: string, snap: string) => { openFilesAt(key, snap); go("files"); },
    };
    const snapshotsHost = {
        toast, ask, askChoice, showJob, browseSnapshot: f.browseSnapshot, restoreSnapshot: f.restoreSnapshot,
    };
    const keysHost = {
        toast, ask, say, askSecret, askChoice, askChecks, askText: shell.askText, confirmKeyDelete: f.confirmKeyDelete,
        afterRemoval: shell.afterRemoval,
    };
    const settingsHost = {
        toast, during, go, showSheet, giveSpace,
        say: async (title: string, body: string) => { await say(title, body); },
        ask, askSecret, askChoice, askChecks, askText: shell.askText, showJob, pickSchedule: f.pickSchedule,
        repairStorage: f.repairStorage, keepReadable: f.keepReadable,
        renderSchedule: shell.setSchedule,
        reload: () => shell.reloadView(),
        reread: refreshSettingsRepos,
        afterRemoval: shell.afterRemoval,
        setDirty: shell.setSettingsDirty,
    };
    const logHost = { toast, go };
    const activityHost = { toast, browseSnapshot: f.browseSnapshot, onlog: () => go("log") };

    return {
        dashboard: { title: "Home", shape: "cards",
            run: (view, actions, ctx) => runDashboard(view, actions, dashboardHost,
                (v) => ctx.waiting(v, "cards", "Reading your storage…")) },
        sources: { title: "Folders", shape: "table", refresh: refreshSources,
            run: (view, actions) => runSources(view, actions, sourcesHost) },
        space: { title: "Free up space", shape: "cards", parent: "dashboard", refresh: refreshSpace,
            run: (view, actions) => runSpace(view, actions, sourcesHost) },
        folder: { title: "Folder", shape: "cards", parent: "sources", refresh: refreshFolder,
            run: (view, actions) => runFolder(view, actions, folderHost) },
        add: { title: "Add folder", shape: "form", parent: "sources", refresh: refreshAdd,
            run: (view) => runAdd(view, addHost) },
        files: { title: "Files", shape: "table", fill: true, refresh: refreshFiles, run: (view, actions) => runFiles(view, actions) },
        snapshots: { title: "Backups", shape: "table",
            run: (view, actions, ctx) => runSnapshots(view, actions, snapshotsHost,
                (v) => ctx.waiting(v, "table", "Listing the backups…")) },
        activity: { title: "Activity", shape: "table", refresh: refreshActivity, run: (view, actions) => runActivity(view, actions, activityHost) },
        keys: { title: "Keys", shape: "cards", refresh: refreshKeys, run: (view, actions) => runKeys(view, actions, keysHost) },
        settings: { title: "Settings", shape: "form", whileEditing: refreshSettingsRepos,
            run: (view) => runSettings(view, settingsHost) },
        storage: { title: "Add storage", shape: "form", parent: "settings", refresh: refreshStorage,
            run: (view) => runStorage(view, storageHost) },
        sheet: { title: "Recovery sheet", shape: "form", parent: "settings", refresh: async () => {},
            run: (view) => runSheet(view, sheetHost) },
        give: { title: "Give someone space", shape: "form", parent: "settings", refresh: async () => {},
            run: (view) => runGive(view, giveHost) },
        given: { title: "Spaces you gave", shape: "cards", parent: "settings", refresh: refreshGiven,
            run: (view, actions) => runGiven(view, actions, givenHost) },
        log: { title: "Log", shape: "table", refresh: refreshLog, run: (view, actions) => runLog(view, actions, logHost) },
    };
}
