// A folder that is being added: which one, and what has been decided about it so far.
//
// Everything has an answer from the start, taken from the category that the folder is probably
// meant for, so that adding one is a look and a click. Nothing is saved before that click.

import { App } from "../../../bindings/github.com/catualus/spareshelf/gui";
import { human } from "../../dom";
import { isAre, listed, plural, sentence } from "../../format";
import { agreeToFewer, askImportance, kept } from "../../keeps";
import { allGone, askWhere, named, onlyCopy, plugIn, sameAs, usable, type Goes, type Target } from "../../where";
import { askCategory, askName, rows, type Row } from "../sources/choices";
import { pickFolder } from "../sources/flows";
import type { SourcesHost, SourcesModel } from "../sources/model.svelte";
import { askWhatToSkip, bytesIn, filesIn, GOES_FROM_ONEDRIVE, inText, onlineToo, onlyOnline, skippable, usualSkips, WINDOWS_FILES_GO,
    type SkipAnswer, type SkipItem } from "../sources/skips";

// picked is the folder that was chosen, as PickFolder in gui/app.go has it.
export type AddHost = SourcesHost & { picked(): any };

export class AddModel {
    readonly m: SourcesModel;
    pick = $state.raw<any>(null);
    adding = $state(false);

    // Decided for this folder. "" and none are what its category has, and no category is
    // the one that it is probably meant for.
    name = $state("");
    private category = $state("");
    private schedule = $state("");
    private priority = $state("");
    private storage = $state.raw<string[]>([]);
    private skips = $state.raw<SkipAnswer>({ add: [], remove: [], out: [] });
    private frees = $state(false);

    constructor(m: SourcesModel, pick: any) {
        this.m = m;
        this.take(pick);
    }

    // take begins with another folder. What was decided about the one before goes for this one
    // as well, but for what was found in it.
    private take(pick: any) {
        this.pick = pick;
        this.name = pick.name;
        this.skips = usualSkips(pick);
    }

    private get host() { return this.m.host; }
    private targets = $derived.by(() => (this.m.data?.targets ?? []) as Target[]);
    private cat = $derived.by(() => {
        const all = (this.m.data?.categories ?? []) as any[], id = this.category || this.pick.category;
        return all.find((c) => c.id === id) ?? all[0];
    });
    // Where it goes: to what was chosen for it, or wherever its category does.
    private to = $derived.by((): Goes[] => {
        const own = this.targets.filter((t) => this.storage.includes(t.repo));
        return !own.length ? (this.cat?.to ?? [])
            : own.map((t) => ({ repo: t.repo, lentBy: t.lentBy, stopped: t.stopped, absent: t.absent, with: t.with.find((w) => this.storage.includes(w)) }));
    });

    // What is backed up of what it holds.
    private files = $derived(this.pick.files - filesIn(this.skips.out));
    private bytes = $derived(this.pick.bytes - bytesIn(this.skips.out));
    private least = $derived(this.pick.partial ? "at least " : "");
    // What is only online takes up nothing here: backed up it is downloaded first, and with its
    // space freed there is none to gain from it.
    private online = $derived(onlyOnline(this.pick));
    private fetched = $derived(this.online && !this.skips.out.includes(this.online) ? this.online : undefined);
    private freed = $derived(this.bytes - (this.fetched?.bytes ?? 0));
    readonly size = $derived.by(() => {
        const p = this.pick;
        if (!p.files) return p.partial ? "There was no time to measure it." : "There is nothing in it yet.";
        const all = `${sentence(this.least)}${plural(p.files, "file")}, ${human(p.bytes)}`;
        // The few that Windows keeps in every folder are nothing to mention.
        return this.skips.out.some((it) => !it.system)
            ? `${all}, of which ${plural(this.files, "file")}, ${human(this.bytes)} ${isAre(this.files)} backed up.` : `${all}.`;
    });

    // why is what is in the way of freeing the space, once there is storage to free it into.
    private why = $derived.by(() => {
        const to = usable(this.to);
        const same = to.filter((g) => this.pick.beside?.includes(g.repo));
        const hurt = to.filter((g) => this.targets.some((t) => t.repo === g.repo && t.damaged));
        const shut = to.filter((g) => g.stopped);
        return same.length ? `${named(same)} ${isAre(same.length)} in the same place as this folder, so moving it there would free nothing.`
            : shut.length ? `Nothing more can be stored in ${named(shut)} for now, so the files are better kept here.`
            : hurt.length ? `Some of what is stored in ${named(hurt)} is damaged, so the files are better kept here for now.` : "";
    });
    private canFree = $derived.by(() => !this.m.data?.noStorage && usable(this.to).length > 0 && !this.why);
    readonly freeing = $derived(this.frees && this.canFree);

    readonly rows = $derived.by((): Row[] => {
        const cat = this.cat, level = this.priority || cat?.priority || "normal";
        return [
            ...rows(this.host, {
                name: this.name, cat, schedule: this.schedule, level, ownLevel: !!this.priority, keep: cat?.keeps[level], to: this.to, ownTo: !!this.storage.length,
            }, {
                name: this.rename, category: this.changeCategory, schedule: this.changeSchedule, importance: this.changeImportance,
                storage: this.targets.length > 1 ? this.changeStorage : undefined,
            }),
            this.skipRow(),
            this.staysRow(),
        ];
    });

    private skipRow(): Row {
        const all = skippable(this.pick), out = all.filter((it) => this.skips.out.includes(it));
        const stays = all.filter((it) => it.ordinary && !out.includes(it));
        const get = this.fetched, room = this.pick.free;
        const about = [
            out.length ? `${sentence(this.least)}${plural(filesIn(out), "file")}, ${human(bytesIn(out))}, in no backup.` : "",
            out.length && out.every((it) => !it.ordinary && !it.online) ? "Programs can make them again." : "",
            get ? `${sentence(this.least)}${plural(get.files, "file")} (${human(get.bytes)}) in it ${isAre(get.files)} only online. The first backup downloads ${
                get.files === 1 ? "it" : "them all"} to this PC${!room ? "" : get.bytes > room ? `, which has room for only ${human(room)}` : `, which has ${human(room)} free`}.` : "",
            stays.length ? `${sentence(listed(stays.map(inText)))} ${stays.length > 1 ? "are" : "is"} backed up, since what is in there may be yours.` : "",
            all.length ? "" : "Nothing in it has a name that only programs give.",
        ];
        return {
            what: "Left out", now: out.length ? sentence(listed(out.map(inText))) : "Nothing", about: about.filter(Boolean).join(" "),
            change: all.length ? this.changeSkips : undefined,
        };
    }

    private staysRow(): Row {
        const drive = plugIn(this.to);
        return {
            what: "On this PC",
            now: this.freeing ? "Deleted once it is backed up" : "Stays here",
            about: this.freeing ? `Frees about ${human(this.freed)}. You can bring it back from Folders.${drive && ` ${drive}.`}`
                : this.canFree ? "It can be stored and then deleted here, to free the space." : this.why || "Spareshelf deletes nothing here unless you say so.",
            change: this.canFree ? this.changeStay : undefined,
        };
    }

    // ------------------------------------------------------------ questions

    another = async () => {
        const pick = await pickFolder(this.host);
        if (pick) this.take(pick);
    };

    private rename = async () => {
        const name = await askName(this.host, this.name, "What should it be called?");
        if (name !== null) this.name = name;
    };

    private changeCategory = async () => {
        const id = await askCategory(this.m, this.name, this.cat?.id ?? "");
        if (id !== null) this.category = id;
    };

    private changeSchedule = async () => {
        const at = await this.host.pickSchedule({
            title: `How often should ${this.name} be backed up?`,
            body: "A run missed while the PC was asleep or switched off happens at the next opportunity.",
            current: this.schedule,
            inherit: this.host.scheduleWords(this.cat?.schedule ?? ""),
        });
        if (at !== null) this.schedule = at;
    };

    private changeImportance = async () => {
        if (!this.cat) return;
        const p = await askImportance(this.host, this.name, this.cat, this.priority);
        if (p !== null) this.priority = p;
    };

    private changeStorage = async () => {
        const usual = usable<Goes>(this.cat?.to).map((g) => g.repo), now = this.storage.length ? this.storage : usual;
        const to = await askWhere(this.host, `Where should ${this.name} be backed up to?`,
            `Its category, ${this.cat?.name}, goes to ${named(usable(this.cat?.to)) || "no storage"}. Tick the same, and this folder follows it.`,
            this.targets, now);
        if (to) this.storage = sameAs(to, usual) ? [] : to;
    };

    private changeSkips = async () => {
        const to = await askWhatToSkip(this.host, this.name, this.pick, this.skips);
        if (to) this.skips = to;
    };

    // "Back up" and "move it off this disk" are different intentions, and this is the moment
    // the person knows which one they meant.
    private changeStay = async () => {
        const to = usable(this.to), drive = plugIn(to);
        const keep = await this.host.askChoice(`Keep the local copy of ${this.name}?`,
            `Either way it is backed up to ${named(to)} and can be brought back later.`,
            [
                { value: "keep", label: "Keep it here", hint: "an ordinary backup, and the usual choice" },
                {
                    value: "free", label: "Store it and free the space",
                    hint: `deletes it from this disk once ${to.length > 1 ? "every backup is checked" : "the backup is checked"}, freeing about ${
                        human(this.freed)}${drive && ` · ${drive}`}`,
                },
            ], this.freeing ? "free" : "keep");
        if (keep !== null) this.frees = keep === "free";
    };

    // agreeToFree asks before the folder is deleted here, like the row menu's Free space: what
    // goes, how much, and where. What it leaves out is in no backup, so that goes only when
    // somebody says so, and "build output" is no name for a folder of their own.
    //
    // It resolves to what may go, by the patterns that it is left out for, or to null. Where
    // only a part was measured, more of the same may turn up in the rest, and Windows' own
    // files too.
    private async agreeToFree(): Promise<string[] | null> {
        const { host, name, pick, least } = this, to = usable(this.to), drive = plugIn(to);
        const skipped = this.skips.out.filter((it) => !it.system && !it.online), { online, fetched } = this;
        const windows = (pick.skips ?? []).filter((it: SkipItem) => it.system && it.skipped);
        const windowsOnly = !skipped.length && (filesIn(windows) > 0 || pick.partial);
        const files = filesIn(skipped), size = human(bytesIn(skipped));
        const names = listed(skipped.map(inText));
        let free: string[] = [];
        if (skipped.length) {
            const answer = await host.askChoice(`Delete what ${name} leaves out too?`,
                `${sentence(least)}${plural(files, "file")} (${size}) in ${names} ${isAre(files)} in no backup.`,
                [
                    { value: "keep", label: "Leave them on disk", hint: `frees ${human(this.freed)}; the folder stays, with only those in it` },
                    { value: "free", label: "Delete those too", hint: `frees the full ${human(pick.bytes - (online?.bytes ?? 0))}. Nothing can bring them back` },
                ], "keep");
            if (answer === null) return null;
            if (answer === "free") free = [...skipped, ...windows].flatMap((it) => it.patterns);
        }
        const parts = [
            pick.path,
            (pick.files ? `${sentence(least)}${plural(this.files, "file")} (${human(this.bytes)}) ${isAre(this.files)}` : "It is")
                + ` backed up first, and deleted from this disk only after a check that all of it has arrived.${drive && ` ${drive}.`}`,
        ];
        if (skipped.length) {
            parts.push(free.length
                ? `${sentence(least)}${plural(files, "file")} (${size}) in ${names} ${isAre(files)} deleted outright: none of that is in a backup.`
                : `${sentence(least)}${plural(files, "file")} (${size}) in ${names} ${files === 1 ? "stays" : "stay"} on disk.`);
        } else if (windowsOnly) {
            free = windows.flatMap((it: SkipItem) => it.patterns);
            parts.push(WINDOWS_FILES_GO);
        }
        if (online) parts.push(onlineToo(online.files, online.bytes, !fetched));
        if (pick.oneDrive) parts.push(GOES_FROM_ONEDRIVE);
        parts.push(onlyCopy(to), "You can bring it back from Folders afterwards.");
        return await host.ask(`Back up ${name} and delete it here?`, parts.join("\n\n"), "Back up and delete here", true) ? free : null;
    }

    // One that was in Spareshelf before comes back to the backups it had. A prune left all of
    // those alone while it was off the list, and goes by the answers on this page from now on,
    // which is how adding a folder can cost anyone a backup.
    private async agreeToKeep(as: any): Promise<boolean> {
        const goes: any = await App.PreviewAddFolder(this.pick.path, as), cat = this.cat;
        const now = `${this.name} was in Spareshelf before, and every backup made then has been kept. `
            + `Added again, it would keep ${kept(cat?.keeps[this.priority || cat.priority])}.`;
        return agreeToFewer(this.host, this.name, now, goes);
    }

    add = async () => {
        if (this.adding) return;
        const { host, freeing } = this;
        const as = {
            name: this.name, category: this.cat?.id ?? "", schedule: this.schedule, priority: this.priority,
            storage: this.storage, skip: this.skips.add, keep: this.skips.remove,
        };
        this.adding = true;
        try {
            let err: string;
            if (freeing) {
                const free = await this.agreeToFree();
                if (!free) return;
                err = await App.AddFolderAndFree(this.pick.path, as, free);
            } else {
                if (!await this.agreeToKeep(as)) return;
                err = await App.AddFolder(this.pick.path, as);
            }
            if (err) {
                // That it has nowhere to go stands on this page, and on the next one as well.
                const added = err.startsWith("Added");
                if (!added || !this.nowhere) await host.say(added ? "Folder added" : "Could not add that folder", err);
                if (!added) return;
            } else if (freeing) {
                // Adding already queued the first backup, and the archive queues straight
                // behind it: it needs a verified snapshot to compare against.
                host.toast("Backing up first. The files here are deleted once all of it has arrived");
            }
            host.go("sources");
        } finally {
            this.adding = false;
        }
    };

    cancel = () => this.host.go("sources");

    // What there is to know about the folder before it is added.
    readonly nowhere = $derived.by(() => (this.m.data?.noStorage ? "No storage has been set up yet."
        : allGone(this.to) ? "Its category goes to storage that was taken back." : ""));
}
