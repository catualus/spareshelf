import { App } from "../../../bindings/github.com/catualus/spareshelf/gui";
import { human } from "../../dom";
import { listed } from "../../format";
import { agreeToGoBack } from "../../keeps";
import type { Choice } from "../../shell/shell.svelte";
import type { RadioCard } from "../../ui/RadioCards.svelte";
import { type Goes, type Target, usable } from "../../where";
import { Invitation } from "./invitation.svelte";
import { lacks, type Moved, Moving } from "./moving.svelte";
import { Whose } from "./whose.svelte";

// What the page borrows from the window around it.
export type StorageHost = {
    go(view: string): void;
    toast(msg: string, kind?: "ok" | "bad" | "info"): void;
    // What a wait is for, said for as long as it lasts.
    during<T>(msg: string, work: Promise<T>): Promise<T>;
    ask(title: string, body: string, okLabel: string, danger?: boolean): Promise<boolean>;
    askChoice(title: string, body: string, options: Choice[], current: string): Promise<string | null>;
    // The recovery sheet of a storage, on a page of its own.
    showSheet(name: string): void;
    schedule(): any; // ScheduleStatus
};

export type Kind = "folder" | "nas" | "hetzner" | "sftp" | "s3" | "invite";

// The kinds of storage, by the names a recovery sheet tells people to choose
// (internal/storage/sheet.go), and a part of somebody else's, by the name an
// invitation does (internal/invite). To the Go side a NAS is a folder like any
// other.
export const KINDS: (RadioCard & { value: Kind })[] = [
    { value: "folder", label: "Drive or folder", icon: "drive", hint: "A USB drive, a second disk, or a folder on this PC." },
    { value: "nas", label: "NAS or shared folder", icon: "nas", hint: "A folder on a NAS or another PC in your network." },
    { value: "hetzner", label: "Hetzner Storage Box", icon: "cloud", hint: "Rented space online. It takes only a user name and a password." },
    { value: "sftp", label: "Server (SFTP)", icon: "server", hint: "Your own server, or any space you sign in to over SSH." },
    { value: "s3", label: "S3 storage", icon: "bucket", hint: "A bucket at Amazon, Backblaze, Wasabi, Cloudflare and others." },
    { value: "invite", label: "I have an invitation", icon: "letter", hint: "Somebody gives you room on their storage." },
];

// OTHER is the answer to "which drive" that is none of them.
export const OTHER = "other";

// Draft is storage.Draft: what was typed, for the Go side to make sense of.
type Draft = { kind: string } & Record<string, string | boolean>;

// Going is a category, and whether its folders go to the new storage. before is where they
// go besides, and bytes how much there is of them, or of those that this is known of where
// they are not all sized. apart is how many more there are that have storage of their own,
// and follow no switch.
export type Going = {
    id: string; name: string; bulk: boolean; folders: number; bytes: number; sized: boolean; apart: number;
    here: boolean; before: string[];
};

// StorageModel is the Add storage page: what was typed, what was found there,
// and the storage once it exists.
//
// It lives longer than the page does (mount.ts). Someone who leaves to look
// something up comes back to the form as it was, and storage that was still
// being made meanwhile is there when they do.
export class StorageModel {
    readonly host: StorageHost;
    // Whether the page is up, and whether what came of it has been seen there.
    shown = false;
    seen = false;

    // ----------------------------------------------------------- the form

    places = $state.raw<any[]>([]); // []StoragePlace
    kind = $state<Kind>("folder");
    place = $state("");
    folder = $state("");
    share = $state("");
    box = $state({ user: "", secret: "", folder: "" });
    server = $state({ host: "", port: "22", user: "", byKey: false, keyFile: "", secret: "", folder: "" });
    bucket = $state({ endpoint: "", bucket: "", keyId: "", secret: "", region: "", folder: "" });
    readonly invitation = new Invitation(this);

    // The key Spareshelf made for this PC, and the line of it that goes on the
    // server.
    ownKey = $state.raw({ path: "", public: "" });

    // The drive picked, or OTHER. One that has been pulled out is no answer
    // any more, and is again once it is back.
    chosen = $derived.by(() => {
        if (this.places.some((p) => p.root === this.place)) return this.place;
        return this.place === OTHER || !this.places.length || this.folder ? OTHER : "";
    });

    draft = $derived.by((): Draft => {
        switch (this.kind) {
            case "folder": return { kind: "folder", path: this.chosen === OTHER ? this.folder : this.chosen };
            case "nas": return { kind: "folder", path: this.share };
            case "hetzner": return { kind: "hetzner", ...this.box };
            case "sftp": return { kind: "sftp", ...this.server };
            case "s3": return { kind: "s3", ...this.bucket };
            case "invite": return { kind: "invite" }; // which is never sent: see Invitation
        }
    });

    // ---------------------------------------------------------- the check

    checking = $state(false);
    // What the last check was of, and what came of it. It holds for as long as
    // nothing it was about has been changed, and again once that is back.
    private asked = $state.raw<Draft | null>(null);
    private answer = $state.raw<any>(null); // StorageCheck
    private call: any = null;

    private same = $derived(JSON.stringify(this.asked) === JSON.stringify(this.draft));
    found = $derived(this.same && this.answer?.where ? this.answer : null);
    trouble = $derived<string>((this.same && this.answer?.error) || "");

    // ------------------------------------------------------- the new one

    name = $state("");
    private offered = "";
    // Two passwords: the one that will lock new storage, and the one that
    // opens backups that are there already.
    newPassword = $state("");
    oldPassword = $state("");
    password = $derived(this.found?.found ? this.oldPassword : this.newPassword);
    // Storage that this PC began to make before goes on being made, with the
    // password that it was begun with.
    goesOn = $derived(!!this.found?.password && !this.found.found);
    private begunWith = "";
    readonly whose = new Whose();
    // Storage that is on the list already and has turned up here is not a new one.
    readonly moving = new Moving(this);

    adding = $state(false);
    // Whatever was typed is on its way, and is not to change under that.
    busy = $derived.by(() => this.adding || this.moving.working || this.invitation.accepting || this.invitation.renewing || this.invitation.moving.working);
    private sent = $state.raw({ name: "", password: "" });
    private refusal = $state.raw<any>(null); // AddedStorage
    refused = $derived<string>(this.refusal?.error ?? "");
    wrongName = $derived<string>((this.sent.name === this.name && this.refusal?.wrong?.name) || "");
    wrongPassword = $derived<string>((this.sent.password === this.password && this.refusal?.wrong?.password) || "");

    // What there is to say and settle once it is there. movedTo is where it is
    // now, for what was on the list before, and lacks what is only where it was;
    // lentBy is whose storage it is a part of, where it is not one's own; beside
    // is other storage on the same device, and free how much fits in it, 0 where
    // nobody knows.
    ready = $state.raw<{
        name: string; created: boolean; movedTo: string; lacks: string; sheet: { text: string; note?: string }; sheetError: string;
        lentBy: string; limitBytes: number; beside: string[]; free: number;
    } | null>(null);
    folders = $state.raw<string[]>([]);
    // Those of them without a schedule, which wait to be asked.
    unscheduled = $state.raw<string[]>([]);
    going = $state<Going[]>([]);
    // Whether its recovery sheet was kept, and what is wrong with where: see Sheet.svelte.
    kept = $state(false);
    amiss = $state("");

    constructor(host: StorageHost) {
        this.host = host;
    }

    readPlaces = async () => {
        this.places = (await App.StoragePlaces()) ?? [];
    };

    placeCards = $derived.by((): RadioCard[] => [
        ...this.places.map((p) => ({
            value: p.root, label: p.name, icon: "drive",
            hint: [p.totalBytes && `${human(p.freeBytes)} free of ${human(p.totalBytes)}`,
                p.inside && "inside this PC, so lost along with it"].filter(Boolean).join(", "),
        })),
        { value: OTHER, label: "Another folder", icon: "folder" },
    ]);

    // wrong is what is the matter with one field, until it is changed.
    wrong(field: string): string {
        const { asked, draft } = this;
        return (asked?.kind === draft.kind && asked[field] === draft[field] && this.answer?.wrong?.[field]) || "";
    }

    setKind = (kind: string) => {
        this.stop();
        this.kind = kind as Kind;
    };

    // pick is a drive chosen from the list. There is nothing more to type then,
    // so what is on it is looked up at once.
    pick = async (place: string) => {
        this.stop();
        this.place = place;
        if (place !== OTHER) await this.check();
    };

    pickFolder = async () => {
        const r: any = await App.PickStorageFolder();
        if (r?.error) this.host.toast(r.error, "bad");
        if (!r?.path) return;
        if (this.kind === "nas") {
            this.share = r.path;
        } else {
            this.place = OTHER;
            this.folder = r.path;
        }
        await this.check();
    };

    pickKey = async () => {
        const r: any = await App.PickSSHKey();
        if (r?.error) this.host.toast(r.error, "bad");
        if (r?.path) this.server.keyFile = r.path;
    };

    makeKey = async () => {
        const r: any = await App.MakeSSHKey();
        if (r?.error) { this.host.toast(r.error, "bad"); return; }
        this.ownKey = { path: r.path, public: r.public };
        this.server.keyFile = r.path;
    };

    // stop gives up on a check, for a change that makes it one of something
    // else, or because someone tired of waiting for a server that is not there.
    stop = () => {
        const call = this.call;
        this.call = null;
        this.checking = false;
        call?.cancel?.();
    };

    check = async () => {
        this.stop();
        let draft = this.draft;
        const call = this.call = App.CheckStorage(draft as any);
        this.answer = this.refusal = null;
        this.whose.drop();
        this.moving.drop();
        this.checking = true;
        let r: any, password = "";
        try {
            r = await call;
            if (r?.where && !r.found && !r.password && (!this.newPassword || this.newPassword === this.begunWith)) {
                password = await App.SuggestPassword();
            }
        } catch (e: any) {
            r = { error: String(e?.message ?? e) };
        }
        if (this.call !== call) return;
        this.call = null;
        this.checking = false;
        const form = { hetzner: this.box, sftp: this.server, s3: this.bucket }[draft.kind];
        if (r?.folder && form) { // the backups are there, though nobody had said so
            form.folder = r.folder;
            draft = this.draft;
        }
        this.asked = draft;
        this.answer = r;
        if (!r?.where) return;
        if (r.moved) this.recognised(r.moved, draft, "");
        if (r.found) {
            this.oldPassword = r.password || this.oldPassword;
        } else {
            this.begunWith = r.password ?? "";
            this.newPassword = r.password || password || this.newPassword;
        }
        if (this.name === this.offered) this.name = r.name;
        this.offered = r.name;
    };

    // recognised is storage of the list that a draft leads to. The password is
    // one that was typed, where this PC has none that opens it.
    private recognised(is: Moved, draft: Draft, password: string) {
        this.moving.put(is, (name, without) => App.MoveStorage(draft as any, name, password, without));
    }

    anotherPassword = async () => {
        this.newPassword = await App.SuggestPassword();
    };

    // add makes the storage, or opens what is there. It goes on without the
    // page: half a repository that nobody has the password of is worse than
    // none.
    add = async () => {
        const { found, draft, name, password, whose } = this;
        if (!found || this.adding || !whose.settled()) return;
        this.adding = true;
        this.refusal = null;
        let r: any;
        try {
            r = await App.AddStorage(draft as any, name, password, !found.found, whose.answer);
            if (r?.name) await this.landed(r.name, !found.found);
        } catch (e: any) {
            r = { error: String(e?.message ?? e) };
        } finally {
            this.adding = false;
        }
        if (r?.name) return;
        if (r?.ask) {
            whose.put(r.ask);
            this.missed(`${name.trim()} is not added yet. Add storage asks whose backups are in it.`);
            return;
        }
        if (r?.moved) {
            this.recognised(r.moved, draft, password);
            this.missed(`That is “${r.moved.name}”, which you have already. Add storage asks whether to go on with it there.`);
            return;
        }
        this.sent = { name, password };
        this.refusal = r;
        // Something about the place itself, which was fine a moment ago.
        const about = Object.keys(r?.wrong ?? {}).filter((f) => f !== "name" && f !== "password");
        if (about.length) this.answer = { wrong: r.wrong };
        this.missed(r?.error || "The storage was not added. Add storage says why.");
    };

    // landed is storage that is there now. Whoever has left the page meanwhile is
    // told, and finds the rest of it here when they come back.
    async landed(name: string, created: boolean) {
        await this.settle(name, created);
        this.there(created ? `${name} is ready. Its recovery sheet still has to be saved: Home has it.`
            : `${name} is added. What is in it is under Files.`);
    }

    // moved is what was on the list before, and goes on in this place.
    async moved(is: Moved) {
        await this.settle(is.name, false, is);
        this.there(`Spareshelf uses ${is.name} at its new place now. Its recovery sheet has to be saved again: Home has it.`);
    }

    // renewed is storage from the list that has the login of an invitation from now on.
    renewed(name: string) {
        this.there(`Spareshelf signs in to “${name}” with the login from the invitation now.`);
    }

    private there(msg: string) {
        this.seen = this.shown;
        if (!this.shown) this.host.toast(msg);
    }

    missed(msg: string) {
        if (!this.shown) this.host.toast(msg, "bad");
    }

    // settle reads what the page says once the storage is there: its recovery
    // sheet, and which folders are backed up to it from now on.
    private async settle(name: string, created: boolean, moved?: Moved) {
        const free = this.found?.freeBytes ?? 0;
        const [sheet, settings, v]: any[] = await Promise.all([
            App.StorageSheet(name).catch((e: any) => ({ error: String(e?.message ?? e) })),
            App.Settings().catch(() => null),
            this.readFolders(name),
        ]);
        const own = ((settings?.storage ?? []) as any[]).find((r) => r.name === name);
        const targets = (v?.targets ?? []) as Target[], lent = own?.limitBytes ?? 0;
        // With no other to go to there is nothing to switch, and what has only
        // moved has the folders that it had.
        this.going = !moved && targets.some((t) => t.repo !== name)
            ? (v.categories ?? []).map((c: any): Going => {
                const to = usable<Goes>(c.to).map((g) => g.repo);
                const of = (v.sources as any[]).filter((s) => s.category === c.id && s.enabled && !s.archived);
                const follow = of.filter((s) => !s.ownStorage);
                return {
                    id: c.id, name: c.name, bulk: c.priority === "bulk", folders: follow.length, apart: of.length - follow.length,
                    bytes: follow.reduce((sum, s) => sum + (s.bytes || 0), 0), sized: follow.every((s) => s.bytes),
                    here: to.includes(name), before: to.filter((r) => r !== name),
                };
            })
            : [];
        this.amiss = sheet?.amiss ?? "";
        this.ready = {
            name, created, movedTo: moved ? own?.where || "its new place" : "", lacks: moved ? lacks(moved) : "",
            sheet: { text: sheet?.text ?? "", note: sheet?.note }, sheetError: sheet?.error ?? "",
            lentBy: own?.lentBy ?? "", limitBytes: lent, free: free || (created ? lent : 0),
            beside: targets.find((t) => t.repo === name)?.with ?? [],
        };
    }

    private async readFolders(name: string): Promise<any> {
        const v: any = await App.Sources().catch(() => null);
        const here = ((v?.sources ?? []) as any[])
            .filter((s) => s.enabled && !s.archived && usable<Goes>(s.copies).some((c) => c.repo === name));
        this.folders = here.map((s) => s.name);
        this.unscheduled = here.filter((s) => !s.schedule || s.schedule === "manual").map((s) => s.name);
        return v;
    }

    // send has the folders of some categories go to the new storage as well from now on,
    // or only where they went before. It says whether that is so now. One waits for the
    // one before, which may have a question to be answered first.
    send = (some: Going[], here: boolean): Promise<boolean> => {
        const done = this.turn.then(() => this.sendNow(some, here));
        this.turn = done.catch(() => {});
        return done;
    };
    private turn: Promise<unknown> = Promise.resolve();

    private async sendNow(some: Going[], here: boolean): Promise<boolean> {
        const { name } = this.ready!;
        let ok = !here || await this.mayGo(some);
        for (const c of some) {
            const err = ok ? await App.SetCategoryStorage(c.id, here ? [...c.before, name] : [...c.before]) : "";
            if (err) this.host.toast(err, "bad");
            ok &&= !err;
            c.here = ok ? here : !here;
        }
        await this.readFolders(name);
        return ok;
    }

    // mayGo asks where that costs something. Storage that was in use before can have backups
    // of these very folders, which have all stayed so far. It is still being read when it
    // was only just added, and the answer waits for that. What was made just now has none.
    private async mayGo(some: Going[]): Promise<boolean> {
        const { name, created } = this.ready!;
        if (created) return true;
        const goes: any = await this.host.during(`Looking at what is in “${name}” already…`,
            App.PreviewCategoryStorage(Object.fromEntries(some.map((c) => [c.id, [...c.before, name]]))));
        return agreeToGoBack(this.host, listed(some.map((c) => c.name), some.length, 5), goes);
    }
}
