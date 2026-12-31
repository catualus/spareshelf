<!--
  The Settings screen. A field that is wrong says so under itself as you leave
  it, and Save names every wrong field at once instead of one per dialog.
-->
<script lang="ts">
    import { App } from "../../../bindings/github.com/catualus/spareshelf/gui";
    import { day, human, stamp } from "../../dom";
    import { age, count, isAre, listed, plural, reason, sentence } from "../../format";
    import { agreeToFewer, agreeToGoBack, keepWords, kept, LEVELS, ofWhom } from "../../keeps";
    import { askWhere, notPutBack, quoted, type Target } from "../../where";
    import { addCategory, freeName } from "../sources/choices";
    import Empty from "../../ui/Empty.svelte";
    import ErrorLine from "../../ui/ErrorLine.svelte";
    import MidPath from "../../ui/MidPath.svelte";
    import Field from "../../ui/Field.svelte";
    import Icon from "../../ui/Icon.svelte";
    import RowMenu, { type MenuItem } from "../../ui/RowMenu.svelte";
    import Switch from "../../ui/Switch.svelte";
    import { gave } from "../give/model.svelte";
    import type { SettingsData, SettingsHost } from "./host";

    let { data, host }: { data: SettingsData; host: SettingsHost } = $props();

    // Captured once: this screen is remounted, not updated, when the saved
    // values change.
    // svelte-ignore state_referenced_locally
    const v = data.view;
    const s = v.settings ?? {};

    type Num = "uploadLimit" | "connections" | "readConcurrency" | "checkEveryDays" | "pruneEveryDays";
    const NUMS: { key: Num; label: string; min: number; max: number; fallback: number }[] = [
        { key: "uploadLimit", label: "Upload at most (Mbit/s)", min: 0, max: 10000, fallback: 0 },
        { key: "connections", label: "Parallel connections", min: 1, max: 8, fallback: 6 },
        { key: "readConcurrency", label: "Files read at once", min: 1, max: 16, fallback: 8 },
        { key: "checkEveryDays", label: "Check storage every (days)", min: 0, max: 365, fallback: 7 },
        { key: "pruneEveryDays", label: "Delete old backups every (days)", min: 0, max: 365, fallback: 30 },
    ];

    function fromSaved() {
        return {
            uploadLimit: String(s.uploadLimit ?? 0),
            connections: String(s.connections ?? 6),
            readConcurrency: String(s.readConcurrency ?? 8),
            checkEveryDays: String(s.checkEveryDays ?? 7),
            pruneEveryDays: String(s.pruneEveryDays ?? 30),
            healthchecksUrl: s.healthchecksUrl ?? "",
            maintenanceKey: s.maintenanceKey ?? "",
            verifyRestores: s.verifyRestores !== false,
            throttleWhileGaming: !!s.throttleWhileGaming,
            newVersions: !s.ignoreNewVersions,
        };
    }

    let form = $state(fromSaved());
    let saved = $state.raw(fromSaved());
    let saving = $state(false);
    // Errors show once a field has been left, or after a save attempt, so a
    // field is not marked wrong while it is still being typed.
    let touched = $state<Record<string, boolean>>({});
    let tried = $state(false);
    const inputs: Record<string, HTMLInputElement | undefined> = $state({});

    const dirty = $derived(
        (Object.keys(saved) as (keyof typeof saved)[]).some((k) => {
            const a = form[k], b = saved[k];
            return typeof a === "string" ? a.trim() !== String(b).trim() : a !== b;
        }),
    );
    // The one effect: it tells the router outside Svelte, which asks before
    // leaving and holds back refreshes. It sets no state of this component.
    $effect(() => host.setDirty(dirty));

    // Number(""), which is what a field emptied while retyping it gives, is 0,
    // and 0 means "never" for verification and pruning. A decimal used to fail
    // inside the binding with no message. Each field is checked here instead.
    const errors = $derived.by(() => {
        const out: Partial<Record<Num, string>> = {};
        for (const f of NUMS) {
            const text = form[f.key].trim();
            if (!/^\d+$/.test(text) || Number(text) < f.min || Number(text) > f.max) {
                out[f.key] = text === ""
                    ? `Enter a whole number from ${f.min} to ${f.max}.`
                    : `“${text}” is not a whole number from ${f.min} to ${f.max}.`;
            }
        }
        return out;
    });
    const shown = (k: Num) => (tried || touched[k] ? errors[k] ?? "" : "");

    // What the limit for uploads comes to. Megabits a second mean little to most people, and a
    // large folder has four fifths of them: see shareOf in gui/jobs.go.
    const online: string[] = ((v.storage ?? []) as any[]).filter((r) => r.overInternet).map((r) => r.name);
    const limitHint = $derived.by(() => {
        const mbit = errors.uploadLimit ? 0 : Number(form.uploadLimit);
        const says = ["How much of your internet connection backups may use. 0 is no limit."];
        if (!online.length) says.push("None of your storage is reached over the internet, so this changes nothing yet.");
        else {
            if (mbit) says.push(`At ${count(mbit)} Mbit/s, 100 GB take about ${age((100 * 2 ** 30 * 8) / (mbit * 800))}. `
                + "A fifth of the limit is kept for small backups, so that they need not wait for a large one.");
            says.push(`It counts for ${quoted(online)}. Backups to a drive or to a NAS at home are as fast as ever.`);
        }
        return says.join(" ");
    });

    // What GitHub said last. "This is the newest" holds only for as long as it is asked.
    const newest = $derived.by(() => {
        const n = v.newVersions;
        if (!n?.at || !saved.newVersions) return "";
        if (n.version) return `Spareshelf ${n.version} is out`;
        return n.newest ? `This was the newest version on ${stamp(n.at)}` : `Last looked on ${stamp(n.at)}`;
    });

    // --- the schedule card and the sign-in switch act at once; they are never
    // part of what Save stores.
    let schedule = $state.raw(v.schedule ?? {});
    let scheduled = $state(!(v.schedule ?? {}).paused);
    let autoStart = $state(!!(v.schedule ?? {}).autoStart);

    const schedLine = $derived(
        schedule.paused ? "Paused"
            : schedule.holding ? sentence(schedule.reason)
            : schedule.nextRun ? `Next ${schedule.nextRun}`
            : schedule.away === 1 ? "Waiting for a folder that isn't on this PC"
            : schedule.away ? `Waiting for ${count(schedule.away)} folders that aren't on this PC`
            : "No folder has a schedule",
    );
    const schedSub = $derived(
        schedule.paused ? "Nothing runs on its own until this is switched back on."
            : schedule.nextName ? `${schedule.nextName} · ${schedule.dueCount} due now`
            : schedule.holding && schedule.dueCount ? `${plural(schedule.dueCount, "folder")} due now`
            : schedule.away ? "Plug the drive in, and backups go on."
            : "Set a time on a folder, under Folders, to schedule it.",
    );

    async function setScheduled(on: boolean) {
        const err = await App.SetSchedulePaused(!on);
        if (err) {
            host.toast(err, "bad");
            scheduled = !on;
            return;
        }
        await rereadSchedule();
    }

    async function rereadSchedule() {
        const now: any = await App.Settings().catch(() => null);
        if (now?.schedule) {
            schedule = now.schedule;
            host.renderSchedule(now.schedule);
        }
    }

    async function setAutoStart(on: boolean) {
        const err = await App.SetAutoStart(on);
        if (err) {
            host.toast(err, "bad");
            autoStart = !on;
            return;
        }
        host.toast(on ? "Spareshelf will start at sign-in" : "Spareshelf no longer starts at sign-in");
        await rereadSchedule(); // the entry may have been broken until now
    }

    // --- monitoring
    // svelte-ignore state_referenced_locally
    let heartbeat = $state.raw(data.heartbeat);
    let sending = $state(false);
    let sendError = $state("");
    const monState = $derived.by(() => {
        if (sending) return "Sending…";
        if (sendError) return `Could not send: ${sendError}`;
        const h = heartbeat;
        if (h?.error && !h?.at) return h.error;
        if (!h?.configured) return "Not set up — nothing is watching for Spareshelf going quiet.";
        if (!h?.at) return "Nothing sent yet this session.";
        const verdict = h.healthy ? "healthy" : "needs attention";
        return h.error
            ? `Last attempt ${h.at} did not arrive: ${h.error}`
            : `Last sent ${h.at}: ${verdict} — ${String(h.message ?? "").split("\n")[0]}`;
    });

    async function sendNow() {
        if (dirty) {
            await host.say("Save first", "Save settings before sending, so the monitor hears from the URL you entered.");
            return;
        }
        sending = true;
        sendError = "";
        try {
            heartbeat = await App.TestHeartbeat();
        } catch (e) {
            sendError = String(e);
        } finally {
            sending = false;
        }
    }

    // --- save
    async function save() {
        tried = true;
        const wrong = NUMS.filter((f) => errors[f.key]);
        if (wrong.length) {
            inputs[wrong[0].key]?.focus();
            return;
        }
        const n = Object.fromEntries(NUMS.map((f) => [f.key, Number(form[f.key].trim())])) as Record<Num, number>;

        // Turning either off is legitimate, but it should be a decision rather
        // than a side effect of clearing a field.
        const off: string[] = [];
        if (n.checkEveryDays === 0 && Number(saved.checkEveryDays) !== 0) off.push("checking what is stored");
        if (n.pruneEveryDays === 0 && Number(saved.pruneEveryDays) !== 0) off.push("deleting old backups");
        if (off.length && !await host.ask("Turn this off?",
            `0 days means never: this stops ${off.join(" and ")} on a schedule. `
            + "You can still run it by hand, under Storage at the top of this page.", "Turn it off", true)) return;

        saving = true;
        let err: string;
        try {
            err = await App.SaveSettings({
                ...n,
                verifyRestores: form.verifyRestores,
                throttleWhileGaming: form.throttleWhileGaming,
                ignoreNewVersions: !form.newVersions,
                healthchecksUrl: form.healthchecksUrl.trim(),
                maintenanceKey: form.maintenanceKey.trim(),
            } as any);
        } catch (e) {
            err = String(e);
        } finally {
            saving = false;
        }
        if (err) {
            await host.say("Could not save settings", err);
            return;
        }
        // What is being sent by now keeps to the limit that it began with.
        const sent = n.uploadLimit === Number(saved.uploadLimit) ? [] : (await App.BeingSent().catch(() => null)) ?? [];
        host.toast("Settings saved");
        saved = { ...form, healthchecksUrl: form.healthchecksUrl.trim(), maintenanceKey: form.maintenanceKey.trim() };
        tried = false;
        touched = {};
        if (sent.length) {
            const [goes, it] = sent.length === 1 ? ["goes", "it"] : ["go", "them"];
            await host.say("The new limit counts from the next backup on",
                `${listed(sent)} ${isAre(sent.length)} being backed up at this moment, and ${goes} on as fast as before.\n\n`
                + `For the limit to count at once, stop ${it} and start ${it} again. A backup then goes on from where it was, `
                + "and only the last ten minutes or so are sent once more.");
        }
    }

    // --- categories
    // Each change is saved at once, like the schedule switch above: these
    // are not part of what Save stores, and a half-edited default sitting in
    // a form would be one more thing the router has to hold back for.
    let cats = $state.raw<any[]>(v.categories ?? []);

    // The retention each priority implies (config.DefaultFor), offered as
    // the presets; anything else is typed in.
    const KEEPS = [
        { daily: 14, weekly: 8, monthly: 24, hint: "the default for critical data" },
        { daily: 7, weekly: 4, monthly: 12, hint: "the default for normal data" },
        { daily: 1, weekly: 0, monthly: 0, hint: "the default for bulk: only the newest backup" },
    ];
    const keepKey = (r: any) => `${r?.daily ?? 0}/${r?.weekly ?? 0}/${r?.monthly ?? 0}`;
    function readKeep(text: string): { value: any; error: string } {
        const nums = text.trim().split(/[\s,/]+/).filter(Boolean);
        if (nums.length !== 3 || nums.some((n) => !/^\d{1,4}$/.test(n))) {
            return { value: null, error: "Enter three whole numbers — daily, weekly and monthly — as in 7 4 12." };
        }
        const [daily, weekly, monthly] = nums.map(Number);
        if (!daily && !weekly && !monthly) return { value: null, error: "Keep at least one: one of the three has to be above 0." };
        return { value: { daily, weekly, monthly }, error: "" };
    }

    // Fewer kept is fewer backups after the next prune, and those are deleted
    // from the storage for good. A folder with an importance of its own keeps
    // more or less than the category, so either of the category's two answers
    // can cost it some.
    async function mayKeep(c: any, change: { priority?: string; retention?: any }, says: string): Promise<boolean> {
        const goes: any = await App.PreviewCategory(c.id, change.priority ?? c.priority, change.retention ?? c.retention);
        return agreeToFewer(host, c.name, says, goes);
    }

    async function saveCategory(c: any, change: { schedule?: string; priority?: string; retention?: any }) {
        const err = await App.SetCategory(c.id, change.schedule ?? c.schedule ?? "",
            change.priority ?? c.priority, change.retention ?? c.retention);
        if (err) {
            await host.say(`Could not change ${c.name}`, err);
            return;
        }
        host.toast(`${c.name} updated`);
        await host.reread();
    }

    async function editSchedule(c: any) {
        const own = c.sources - c.inheriting;
        const moves = !c.sources ? "No folder is in it yet."
            : !c.inheriting ? "Every folder in it has a schedule of its own, so this moves none of them."
            : own ? `${plural(c.inheriting, "folder")} in it ${c.inheriting === 1 ? "follows" : "follow"} this; `
                + `${count(own)} with ${own === 1 ? "its" : "their"} own ${own === 1 ? "does" : "do"} not.`
            : "Every folder in it follows this.";
        const at = await host.pickSchedule({
            title: `How often should ${c.name} be backed up?`,
            body: `What folders in ${c.name} do unless they have a schedule of their own. ${moves}`,
            current: c.schedule || "manual",
        });
        if (at === null || (at || "manual") === (c.schedule || "manual")) return;
        await saveCategory(c, { schedule: at });
    }

    async function editPriority(c: any) {
        const p = await host.askChoice(`How important is ${c.name}?`,
            "This decides what is backed up first when several folders are due. It applies to the folders in it that have "
            + "no importance of their own. How much history they keep is set separately, under Keeps.", LEVELS, c.priority);
        if (p === null || p === c.priority) return;
        const says = `Folders with an importance of their own keep more or less history than ${c.name} does, by which of `
            + "the two matters more.";
        if (!await mayKeep(c, { priority: p }, says)) return;
        await saveCategory(c, { priority: p });
    }

    async function editKeep(c: any) {
        const own = !KEEPS.some((k) => keepKey(k) === keepKey(c.retention));
        const options = KEEPS.map((k) => ({ value: keepKey(k), label: sentence(keepWords(k)), hint: k.hint }));
        if (own) options.push({ value: keepKey(c.retention), label: sentence(keepWords(c.retention)), hint: "as it is now" });
        options.push({ value: "other", label: "Other…", hint: "set the daily, weekly and monthly counts" });
        const pick = await host.askChoice(`How many backups of ${c.name} are kept?`,
            "The newest backup of each of this many days, weeks and months is kept, and the next cleanup deletes the rest. "
            + "A folder with an importance of its own keeps more or less than this; its page says how much.",
            options, keepKey(c.retention));
        if (pick === null) return;
        let keep: any;
        if (pick === "other") {
            const text = await host.askText(`Keep how many backups of ${c.name}?`,
                "Three counts: daily, weekly and monthly. 0 keeps none of that kind.",
                { label: "Daily, weekly, monthly", placeholder: "7 4 12", ok: "Set",
                    value: `${c.retention?.daily ?? 0} ${c.retention?.weekly ?? 0} ${c.retention?.monthly ?? 0}`,
                    check: (t) => readKeep(t).error });
            if (text === null) return;
            keep = readKeep(text).value;
        } else {
            const [daily, weekly, monthly] = pick.split("/").map(Number);
            keep = { daily, weekly, monthly };
        }
        if (keepKey(keep) === keepKey(c.retention)) return;
        if (!await mayKeep(c, { retention: keep },
            `It keeps ${kept(c.retention)} of each folder now, and would keep ${kept(keep)}.`)) return;
        await saveCategory(c, { retention: keep });
    }

    async function editStorage(c: any) {
        const lost = (c.storage as string[]).filter((name) => gone.has(name)).map((name) => gone.get(name));
        const to = await askWhere(host, `Where are the folders in ${c.name} backed up to?`,
            lost.length ? `${listed(lost.map((r) => `${r.lentBy} has taken back “${r.name}”`))}, and the backups that were in it are `
                    + "deleted. A change counts from their next backup on."
                : "Tick more than one, and each keeps a copy of its own. A change counts from their next backup on. What is stored "
                    + "already stays where it is, and goes on being in Backups and Files.",
            targets, c.storage);
        if (!to) return;
        const goes: any = await host.during(`Looking at what is in ${quoted(to)} already…`, App.PreviewCategoryStorage({ [c.id]: to }));
        if (!await agreeToGoBack(host, c.name, goes)) return;
        const err = await App.SetCategoryStorage(c.id, to);
        if (err) {
            await host.say(`Could not change ${c.name}`, err);
            return;
        }
        host.toast(`${c.name} goes to ${quoted(to)} from now on`);
        await host.reread();
    }

    async function newCategory() {
        if (!await addCategory(host, cats, "in its row afterwards")) return;
        host.toast("Category added");
        await host.reread();
    }

    async function renameCategory(c: any) {
        const name = await host.askText(`What should ${c.name} be called?`, "Only its name changes. The folders in it stay as they are.",
            { label: "Name", ok: "Save", value: c.name, check: freeName(cats.filter((o) => o.id !== c.id)) });
        if (name === null || name === c.name) return;
        const err = await App.RenameCategory(c.id, name);
        if (err) {
            await host.say(`Could not rename ${c.name}`, err);
            return;
        }
        host.toast(`${c.name} is called ${name} now`);
        await host.reread();
    }

    // A folder is always in a category, so those in one that goes have to go into another. What
    // that changes for them stands beside each: they may be backed up less often there, kept for
    // less long, and somewhere else.
    async function removeCategory(c: any) {
        const others = cats.filter((o) => o.id !== c.id);
        let into = "";
        if (c.sources) {
            const pick = await host.askChoice(`Where should the ${plural(c.sources, "folder")} in ${c.name} go?`,
                `${c.name} is then taken off the list. Whatever a folder doesn't have of its own comes from the category it goes into. `
                + "What is stored of it already stays where it is.",
                others.map((o) => ({ value: o.id, label: o.name,
                    hint: `${sentence(o.scheduleLabel)} · ${o.priority} · keeps ${kept(o.retention)}${choice ? ` · goes to ${quoted(o.storage) || "nowhere"}` : ""}` })), "");
            if (pick === null) return;
            into = pick;
            const to = others.find((o) => o.id === into)!;
            const goes: any = await host.during(`Looking at what ${to.name} keeps…`, App.PreviewRemoveCategory(c.id, into));
            if (!await agreeToFewer(host, c.name, `${c.name} keeps ${kept(c.retention)} of each folder, and ${to.name} ${kept(to.retention)}.`, goes)) return;
        } else if (!await host.ask(`Remove ${c.name}?`, "No folder is in it, so nothing is backed up any differently.", "Remove", true)) return;
        const err = await App.RemoveCategory(c.id, into);
        if (err) {
            await host.say(`Could not remove ${c.name}`, err);
            return;
        }
        host.toast(`${c.name} is gone`);
        await host.reread();
        // The row that had the button went with it.
        await host.afterRemoval(() => document.getElementById("categories"));
    }

    const moreOf = (c: any): MenuItem[] => [
        { label: "Rename…", run: () => renameCategory(c) },
        { label: "Remove…", danger: true, disabled: cats.length === 1, run: () => removeCategory(c),
            hint: cats.length === 1 ? "every folder is in a category, and this is the only one"
                : c.sources ? "its folders go into another one" : "no folder is in it" },
    ];

    // --- storage
    // The table is read again on its own after a password is stored or a
    // job ends. A whole-screen reload is held back while the form has
    // unsaved edits, and the table used to wait with it: "Password stored",
    // and the row still asked for one.
    let storage = $state.raw<any[]>(v.storage ?? []);
    // The ones to back up to, which an external one, another machine's, is not, nor what
    // was taken back.
    let targets = $state.raw<Target[]>(v.targets ?? []);
    // How many spaces others were given, which have a page of their own.
    let spaces = $state.raw<number>(v.spaces ?? 0);
    let maintenance = $derived<any[]>(data.maintenance ?? []);
    export async function rereadRepos() {
        const [now, fresh]: any[] = await Promise.all([App.Settings().catch(() => null), App.Maintenance().catch(() => null)]);
        if (now?.storage) {
            storage = now.storage;
            targets = now.targets ?? [];
            spaces = now.spaces ?? 0;
        }
        if (now?.categories) cats = now.categories;
        if (fresh) maintenance = fresh;
    }
    const byRepo = $derived(new Map<string, any>(maintenance.map((m: any) => [m.repo, m])));
    const blocked = $derived(maintenance.filter((m: any) => !m.canPrune && !m.external));
    // What whoever lent it to this PC has taken back, by name. It stays on the list
    // until somebody takes it off, so that nobody misses it.
    const gone = $derived(new Map<string, any>(storage.filter((r) => r.takenBack).map((r) => [r.name, r])));
    // With only one to back up to there is no choosing where a category goes, unless that
    // one is not where it goes now.
    const choice = $derived(targets.length > 1
        || (targets.length === 1 && cats.some((c) => c.storage.length !== 1 || c.storage[0] !== targets[0].repo)));
    // How much was rented is written into the settings by hand, so for storage
    // added on its page there is none. Of somebody else's there is what they gave.
    const sizeOf = (r: any): number => (r.takenBack ? 0 : r.limitBytes || r.capacityBytes || 0);
    const sized = $derived(storage.some(sizeOf));
    // A key that opens storage for a moment to delete from it is for storage
    // that has to be opened. Any other never asks for it.
    const wantsKey = !!v.needsMaintenanceKey || !!s.maintenanceKey;

    // changed has the page catch up with what was done to a storage. The button
    // that did it may be another one now, or gone with the row.
    async function changed(repo: string) {
        await host.reread();
        await host.afterRemoval(() => document.querySelector<HTMLElement>(`[aria-label="More actions for ${CSS.escape(repo)}"]`));
        host.reload();
    }

    // give asks for whatever is missing to open a storage: its password, or
    // what it takes to get in first.
    const give = (r: any, needs: string) => (needs === "password" ? setPassword(r.name) : setSignIn(r));

    async function setPassword(repo: string) {
        const value = await host.askSecret(`Password for ${repo}`,
            "Paste it from your password manager or the recovery sheet. It is checked against the backups there "
            + "before it is kept, encrypted for your Windows account on this PC. That is a convenience, and not a "
            + "second copy of it: keep yours.",
            "Check and store");
        if (value === null) return;
        const err = await host.during(`Checking the password against ${repo}…`, App.SetRepoPassword(repo, value));
        if (err) {
            await host.say(`Password for ${repo}`, err);
            return;
        }
        await changed(repo);
        host.toast(`Password for ${repo} stored${sheetToo(repo)}`);
    }

    // What gets in is on the recovery sheet, so another one makes that out of date.
    const sheetToo = (repo: string): string =>
        (storage.find((r) => r.name === repo)?.sheetAmiss === "old" ? ". Its recovery sheet has the old one: save it again." : "");

    // setSignIn is for a server's password or an S3 key that was changed where
    // it comes from, or that a new PC does not have yet.
    async function setSignIn(r: any) {
        let id = "";
        if (r.keyId) {
            const typed = await host.askText(`Access key for ${r.name}`,
                "An access key has two halves. This is the one that is no secret; the other comes next.",
                { label: "Access key ID", value: r.keyId, ok: "Next", check: (t) => (t.trim() ? "" : "Type the access key's ID.") });
            if (typed === null) return;
            id = typed;
        }
        const secret = await host.askSecret(`${sentence(r.signIn)} for ${r.name}`,
            `Spareshelf signs in to ${r.where} with it before keeping it, encrypted for your Windows account on this PC.`,
            "Check and store");
        if (secret === null) return;
        const err = await host.during(`Signing in to ${r.name}…`, App.SetStorageAccount(r.name, id, secret));
        if (err) {
            await host.say(`${sentence(r.signIn)} for ${r.name}`, err);
            return;
        }
        await changed(r.name);
        host.toast(`Spareshelf gets in to ${r.name} with it${sheetToo(r.name)}`);
    }

    // Removing storage deletes nothing there, but the password goes out of sight
    // with it: hence the sheet, before anything else.
    async function remove(r: any) {
        const use: any = await App.StorageUse(r.name);
        if (use?.blocker) {
            await host.say(`${r.name} has to stay for now`, use.blocker);
            return;
        }
        const title = `Remove ${r.name} from Spareshelf?`;
        let kept: any = null;
        if (use.sheet) {
            const how = await host.askChoice(title, use.text, [
                { value: "sheet", label: "Save its recovery sheet, then remove it", hint: "with the sheet you can add it again whenever you like" },
                { value: "", label: "Remove it", hint: "for when you have the sheet, or are done with these backups" },
            ], "none");
            if (how === null) return;
            if (how === "sheet") {
                kept = await App.SaveStorageSheet(r.name);
                if (kept?.error) {
                    // Saved, but not written down: what stood in the way of that is in the way of
                    // removing the storage as well.
                    await host.say(kept.path ? `${r.name} was not removed` : "The recovery sheet was not saved", kept.error);
                    return;
                }
                if (!kept?.path) return;
            }
        } else if (!await host.ask(title, use.text, "Remove", true)) {
            return;
        }
        const err = await App.RemoveStorage(r.name);
        if (err) {
            await host.say(`${r.name} was not removed`, err);
            return;
        }
        const left = r.takenBack ? "" : `Its backups are still at ${r.where}.`;
        // Home says no more about that sheet, now that the storage is off the list.
        if (kept?.note) await host.say(`${r.name} removed`, `${left} With the recovery sheet you get back to them. ${kept.note}`.trim());
        else host.toast(`${r.name} removed. ${left}`.trim());
        await changed(r.name);
    }

    // Home counts the copies that are away from home, and an address tells no more than a
    // guess: a server at a friend's looks like one in the next room, and so does a drive.
    async function setKept(r: any) {
        const now = r.away ? "away" : "home";
        const where = await host.askChoice(`Where is ${r.name} kept?`,
            "A fire or a burglar can take everything under one roof, so Spareshelf counts the copies that are kept somewhere else. "
            + "It goes by the storage's address, and that doesn't always tell.",
            [
                { value: "home", label: "At home, with this PC", hint: "a drive in a drawer, or a NAS in the next room" },
                { value: "away", label: "Somewhere else", hint: "online, at a friend's, or a drive that you keep at work" },
            ], now);
        if (where === null || where === now) return;
        const err = await App.SetStorageKept(r.name, where);
        if (err) {
            await host.say(`Could not change ${r.name}`, err);
            return;
        }
        host.toast(`${r.name} counts as ${where === "away" ? "away from home" : "at home"} from now on`);
        await host.reread();
    }

    // No field for the address: Spareshelf would have to take anybody's word for it. Under Add
    // storage it looks at what is there, and knows its own.
    async function hasMoved(r: any) {
        if (!await host.ask(`Where is ${r.name} now?`,
            `Spareshelf has it at ${r.where}. If ${r.lentBy ? `${r.lentBy} has moved it, ask for a new invitation and open it` : "it is somewhere else now, choose that place"} `
            + `under Add storage. Spareshelf sees that it is “${r.name}” and asks whether to go on with it there. The folders that go to it and `
            + "all that is stored stay as they are."
            + (r.lentBy ? "" : "\n\nIf you have yet to move it, copy it to the new place first, with everything in it. Leave the old one as it is "
                + "until Spareshelf has checked the new one."), r.lentBy ? "Open Add storage" : "Choose its place")) return;
        host.go("storage");
    }

    // mendable is damage that Spareshelf here can do something about, and that it hasn't yet.
    const mendable = (m: any): boolean => !!m.damaged && !m.noRepair && !m.checking && !m.mended && !m.needs;

    function more(r: any, m: any): MenuItem[] {
        const items: MenuItem[] = [];
        if (mendable(m)) {
            items.push({ label: "Check", run: () => { void verify(r.name); }, hint: "Read a part of it back again" });
            if (m.lost) {
                items.push({ label: "Keep what can be read…", danger: true, run: () => { void host.keepReadable(r.name); },
                    hint: "And give up what could not be put back" });
            }
        }
        items.push({ label: "Recovery sheet", run: () => host.showSheet(r.name),
            hint: r.sheetDue ? "Nobody has kept it yet" : r.sheetAmiss === "old" ? "The one you kept is out of date"
                : r.sheetAmiss ? "It is only on this PC" : "What opens these backups without this PC" });
        if (r.signIn) items.push({ label: `Change its ${r.signIn}…`, run: () => setSignIn(r) });
        // No folder of this PC has a copy in what another machine writes.
        if (!r.external) {
            items.push({ label: "Where it is kept…", run: () => setKept(r),
                hint: r.away ? "It counts as away from home now" : "It counts as at home now, with this PC" });
        }
        if (r.movable) {
            items.push({ label: "It has moved…", run: () => hasMoved(r), hint: "To another drive, folder or address" });
        }
        // Only what is one's own can be given away, and what another machine
        // writes has its own keeper.
        if (!r.lentBy && !r.external) {
            items.push({ label: "Give someone space…", run: () => host.giveSpace(r.name), hint: "A part of it, for the backups of somebody else" });
        }
        items.push({ label: "Remove from Spareshelf…", danger: true, run: () => remove(r) });
        return items;
    }

    async function verify(repo: string) {
        const err = await App.StartCheck(repo);
        if (err) host.toast(err, "bad");
        else await host.showJob();
    }

    // What a cleanup of one of Spareshelf's own storages deletes, by the last
    // listing of it. restic calls that a prune, and so does the code.
    function whatGoes(repo: string, p: any): string {
        if (!p?.known) {
            return "Each folder keeps the history set for it, and its backups past that are deleted. This can't be undone from here.";
        }
        if (!p.removes) {
            return `Every backup in ${repo} is within the history its folder keeps, as last listed, so there is nothing to delete.`;
        }
        const one = p.removes === 1;
        return `${plural(p.removes, "backup")} ${isAre(p.removes)} past the history ${one ? "its folder keeps" : "their folders keep"}: ${ofWhom(p)}. `
            + `${one ? "It is deleted and its" : "They are deleted and their"} space freed. This can't be undone from here.`;
    }

    async function prune({ name: repo, guarded }: any, m: any) {
        const how = m.external
            ? "Another machine puts its backups in here, and Spareshelf never adds any. "
              + `It ${m.policy || "keeps them by a rule of its own"}: older ones are deleted and their space `
              + "freed. This can't be undone from here.\n\n"
              + "The unrestricted key opens it for that. The other machine's own key can only add backups, throughout."
            : `${whatGoes(repo, await host.during(`Looking at what is in “${repo}” now…`, App.PreviewPrune(repo)))}\n\n`
              + "It leaves alone the backups of archived folders, of folders that go somewhere else now or are no longer in "
              + "Spareshelf, the ones made where a folder used to be, and those from other PCs."
              + (guarded ? "\n\nNothing can be deleted there otherwise. That is lifted for as long as it takes, and put back afterwards." : "");
        if (!await host.ask(`Clean up ${repo}?`, how, "Clean up", true)) return;
        const err = await App.StartPrune(repo);
        if (err) host.toast(err, "bad");
        else await host.showJob();
    }
</script>

{#snippet alertIcon()}
    <svg class="ic" aria-hidden="true"><use href="#i-alert" /></svg>
{/snippet}

{#if v.error}
    <!-- Nothing below is known then: fields full of zeros would look like settings. -->
    <div class="banner bad">{@render alertIcon()}<span>{reason(v.error)}</span></div>
    <Empty title="Your settings can't be read" hint="Until they can be, nothing is backed up. Press F5 to try again." />
{/if}
{#if v.configNote}
    <div class="banner bad">{@render alertIcon()}<span><strong>Your settings were read from an older copy.</strong> {v.configNote}</span></div>
{/if}

<!-- First, because nothing else here matters without it, and because Home sends
     people here when a storage needs something of them. -->
{#if storage.length}
    <div class="section store">
        <div class="store-head">
            <div>
                <h2>Storage</h2>
                {#if !targets.length}
                    <div class="group-hint">Nothing is backed up until there is somewhere to put it: a USB drive, a NAS, a server or space online</div>
                {/if}
            </div>
            <div class="head-acts">
                {#if spaces}
                    <button class="btn" type="button" onclick={() => host.go("given")} title="Who has a part of your storage, and how much of it they use">
                        <Icon name="person" />Spaces you gave
                    </button>
                {/if}
                <button class={["btn", !targets.length && "primary"]} type="button" onclick={() => host.go("storage")}><Icon name="drive" />Add storage</button>
            </div>
        </div>
        <table class="list fixed rows">
            <thead>
                <tr>
                    <th>Name</th>
                    {#if sized}<th class="c-size num">Capacity</th>{/if}
                    <th class="c-status">Checked</th>
                    <th class="c-status">Cleaned up</th>
                    <th class="c-store"><span class="visually-hidden">Actions</span></th>
                </tr>
            </thead>
            <tbody>
                {#each storage as r (r.name)}
                    {const m = $derived(byRepo.get(r.name) ?? {})}
                    {const unprunable = $derived(m.needs ? `Spareshelf can't open it yet: it needs its ${m.needs}.`
                        : m.canPrune ? "" : m.blocker || "Nothing says how long the backups in it are kept.")}
                    <tr>
                        <td>
                            <div class="name" title={r.name}>{r.name}</div>
                            <MidPath path={r.where} />
                            {#if r.takenBack}
                                <div class="sub-line warn-line">{r.lentBy} took it back on {day(r.takenBack)}, and the backups in it are deleted</div>
                            {:else if r.lentBy}
                                <div class="sub-line">Belongs to {r.lentBy}, who gave you {human(r.limitBytes)}</div>
                                {#if r.stopped}<div class="sub-line warn-line">{r.lentBy} has stopped it, so nothing more is stored there for now</div>{/if}
                            {/if}
                            {#if r.given?.length}
                                <div class="sub-line">
                                    <button class="linkbtn" type="button" title="See how much of it they use" onclick={() => host.go("given")}>{gave(r.given)}</button>
                                </div>
                            {/if}
                            {#if r.sheetDue}
                                <div class="sub-line warn-line">
                                    Its recovery sheet isn't saved yet{r.lentBy ? ", and nothing is backed up there before that" : ""}
                                </div>
                            {:else if r.sheetAmiss}
                                <div class={["sub-line", r.sheetAmiss === "old" && "warn-line"]}>
                                    Its recovery sheet is {r.sheetAmiss === "old" ? "out of date" : "only on this PC"}
                                </div>
                            {/if}
                            {#if m.external}
                                <div class="sub-line">
                                    {["external", m.policy, m.quietHours && `not between ${m.quietHours}`].filter(Boolean).join(" · ")}
                                </div>
                                {#if m.snapshots}
                                    <div class="sub-line">
                                        {[plural(m.snapshots, "backup"), m.sizeBytes ? human(m.sizeBytes) : "", `spanning ${plural(m.spanDays, "day")}`].filter(Boolean).join(" · ")}{m.measured ? ` (as of ${m.measured})` : ""}
                                    </div>
                                {/if}
                            {/if}
                        </td>
                        {#if sized}<td class="num">{sizeOf(r) ? human(sizeOf(r)) : "—"}</td>{/if}
                        <!-- Without a password nothing about the repository can be
                             known, so say that rather than "never", which reads as neglect.
                             Of one that was taken back there is nothing left to look after. -->
                        <td title={m.historyError ? `The run history could not be read: ${m.historyError}` : undefined}>
                            {#if r.takenBack}—
                            {:else if m.needs}<span class="pill warn" title="It needs its {m.needs}">{m.needs === "password" ? "no password" : "not signed in"}</span>
                            {:else if m.historyError && !m.lastCheck}<span class="pill muted">unknown</span>
                                <ErrorLine text={`The run history could not be read: ${m.historyError}`} />
                            {:else if !m.lastCheck}<span class="pill warn">never</span>
                            {:else}<span class={["pill", m.checkOk ? "ok" : "bad"]}>{m.lastCheck}</span>{/if}
                            {#if m.checkError}<ErrorLine text={m.checkError} />{/if}
                            {#if m.checking}<div class="sub-line">Repaired, and being checked part by part</div>
                            {:else if m.mended}<div class="sub-line">Repaired. Check it to make sure</div>
                            {:else if m.lost}<div class="sub-line warn-line" title={notPutBack(m.lost).join(" ")}>{notPutBack(m.lost)[0]}</div>
                            {:else if m.noRepair}<div class="sub-line">{m.noRepair}</div>{/if}
                            {#if m.halfChecked}<div class="sub-line" title="It goes on by itself once nothing else is to be done">Next one {m.halfChecked}% done</div>{/if}
                        </td>
                        <td>
                            {#if r.takenBack}—
                            {:else if m.historyError && !m.lastPrune}<span class="pill muted">unknown</span>
                            {:else if !m.lastPrune}<span class="pill muted">never</span>
                            <!-- Deferred is amber, not red: the other writer held the
                                 lock, and it will be tried again on its own. -->
                            {:else}<span class={["pill", m.pruneOk ? "ok" : m.pruneDeferred ? "warn" : "bad"]}>{m.lastPrune}</span>{/if}
                            {#if m.pruneError}<ErrorLine text={m.pruneError} />{/if}
                        </td>
                        <td>
                            <div class="row-actions">
                                {#if r.takenBack}
                                    <button class="btn sm" type="button" onclick={() => remove(r)} aria-label="Remove {r.name} from Spareshelf">Remove…</button>
                                {:else}
                                    {#if m.needs}
                                        <button class="btn sm primary" type="button" onclick={() => give(r, m.needs)}
                                            title="Give its {m.needs}, which is then kept encrypted for your Windows account">
                                            {m.needs === "password" ? "Set password" : "Sign in"}
                                        </button>
                                    {:else if mendable(m)}
                                        <button class="btn sm primary" type="button" onclick={() => host.repairStorage(r.name)}
                                            aria-label="Repair {r.name}"
                                            title="Put back what is damaged, from a copy that is whole">Repair…</button>
                                    {:else}
                                        <button class="btn sm" type="button" onclick={() => verify(r.name)}
                                            title="Read a part of what is stored back, and see whether it is what was put there">Check</button>
                                    {/if}
                                    <button class="btn sm" type="button" aria-disabled={!!unprunable}
                                        onclick={() => unprunable ? host.say(`${r.name} can't be cleaned up`, unprunable) : prune(r, m)}
                                        title={unprunable || "Delete the backups that its folder no longer keeps, and free their space"}>Clean up</button>
                                    <RowMenu label="More actions for {r.name}" items={more(r, m)} />
                                {/if}
                            </div>
                        </td>
                    </tr>
                {/each}
            </tbody>
        </table>
        {#if blocked.length}
            <!-- Each its own reason: one line used to give the first
                 storage's reason for all of them. -->
            {#each blocked as b (b.repo)}
                <div class="hint">{b.repo} can't be cleaned up: {b.blocker || "nothing says how long the backups in it are kept"}</div>
            {/each}
        {/if}
    </div>
{/if}

<div class="settings-grid" style:display={v.error ? "none" : null}>
    {#if !storage.length}
        <section class="group" aria-labelledby="g-store">
            <div class="group-head"><h2 id="g-store">Storage</h2></div>
            <div class="card none">
                <p>Nothing is backed up until there is somewhere to put it: a USB drive, a NAS, a server or space online.</p>
                <button class="btn primary" type="button" onclick={() => host.go("storage")}>Add storage</button>
            </div>
        </section>
    {/if}

    <section class="group" aria-labelledby="g-sched">
        <div class="group-head">
            <h2 id="g-sched">Schedule</h2>
            <div class="group-hint">When backups happen, and whether they happen at all</div>
        </div>
        <div class="card sched-card">
            <Switch bind:checked={scheduled} label="Scheduled backups" onCheckedChange={setScheduled} />
            <div class="big sched-line">{schedLine}</div>
            <div class="sub">{schedSub}</div>
        </div>
        <Switch bind:checked={autoStart} label="Start Spareshelf when you sign in" onCheckedChange={setAutoStart} />

        <!-- A Run entry pointing at a file that is gone is worse than no
             entry: the switch reads as on and nothing runs. -->
        {#if schedule.autoStartStale}
            <div class="banner bad">
                {@render alertIcon()}
                <span class="prose">
                    <strong>Spareshelf will not start at sign-in. </strong>
                    {sentence(schedule.autoStartProblem) || "The startup entry is broken"}{schedule.autoStartTarget ? ` (${schedule.autoStartTarget})` : ""}.
                    Turn the switch off and on again to rewrite it.
                </span>
            </div>
        {:else if schedule.signInFailedAt}
            <div class="banner bad">
                {@render alertIcon()}
                <span class="prose">
                    <strong>Spareshelf did not start when you signed in. </strong>
                    Signed in {schedule.signInFailedAt}. The log in %LOCALAPPDATA%\Spareshelf\logs records every start.
                </span>
            </div>
        {/if}
        <div class="hint">
            Scheduled backups only run while Spareshelf is running. Closing the window keeps it in the
            notification area. At sign-in Task Scheduler starts it there, with a task that belongs
            to your Windows account alone.
        </div>
    </section>

    <section class="group" aria-labelledby="g-xfer">
        <div class="group-head">
            <h2 id="g-xfer">Transfers</h2>
            <div class="group-hint">How much of your connection and your disk a backup uses</div>
        </div>
        <Field type="number" min={0} max={10000} label="Upload at most (Mbit/s)" bind:value={form.uploadLimit}
            bind:input={inputs.uploadLimit} error={shown("uploadLimit")} hint={limitHint} />
        <Field type="number" min={1} max={8} label="Parallel connections" bind:value={form.connections}
            bind:input={inputs.connections} error={shown("connections")}
            hint="How many uploads run at once. Several fill a fast link that one alone does not. Up to 8: more than that brings nothing." />
        <Field type="number" min={1} max={16} label="Files read at once" bind:value={form.readConcurrency}
            bind:input={inputs.readConcurrency} error={shown("readConcurrency")}
            hint="How many files are read at once. Higher is faster on an SSD with many small files. Up to 16." />
        <Switch bind:checked={form.throttleWhileGaming} label="Wait while a game is running"
            hint="Folders of bulk importance, checks and cleanups wait until the game ends. The other folders are backed up all the same." />
    </section>

    <section class="group" aria-labelledby="g-maint">
        <div class="group-head">
            <h2 id="g-maint">Storage maintenance</h2>
            <div class="group-hint">Checking what is stored, and cleaning up what is no longer kept</div>
        </div>
        <Field type="number" min={0} max={365} label="Check storage every (days)" bind:value={form.checkEveryDays}
            bind:input={inputs.checkEveryDays} error={shown("checkEveryDays")}
            hint="Each check reads back an eighth of what is stored, so it takes eight of them to get through everything: about two months at 7 days. 0 turns it off. Even then, a cleanup looks first whether anything is missing." />
        <Field type="number" min={0} max={365} label="Delete old backups every (days)" bind:value={form.pruneEveryDays}
            bind:input={inputs.pruneEveryDays} error={shown("pruneEveryDays")}
            hint="How many each folder keeps is under Categories, below. A cleanup deletes the ones past that, and frees their space. 0 turns it off." />
        {#if wantsKey}
            <Field label="Maintenance SSH key" wide bind:value={form.maintenanceKey}
                placeholder="C:\Users\you\.ssh\maintenance_ed25519"
                hint="The unrestricted key that can lift append-only for a moment, which deleting backups needs. Anyone with this PC has it too. Only snapshots that the storage makes by itself, if it does, protect against that." />
        {/if}
    </section>

    <section class="group" aria-labelledby="g-restore">
        <div class="group-head"><h2 id="g-restore">Restores</h2></div>
        <Switch bind:checked={form.verifyRestores} label="Check restored files"
            hint="Reads every restored file back and compares it with the backup. It takes longer, and is the only way to notice a file that this PC did not write correctly. Damage in the storage is noticed either way." />
    </section>

    <section class="group" aria-labelledby="g-mon">
        <div class="group-head"><h2 id="g-mon">Monitoring</h2></div>
        <!-- The URL is the check's secret — anyone holding it can ping or
             silence the monitor — so it is masked like a password unless asked for. -->
        <Field label="Healthchecks.io ping URL" wide type="password"
            placeholder="https://hc-ping.com/…" bind:value={form.healthchecksUrl}
            hint="Spareshelf reports every 30 minutes and after each backup: healthy, or which folders need attention (failed twice in a row, unable to start for an hour, or overdue: not backed up for twice its schedule's interval and two hours more — about two days for a daily one). Silence is the alert. Set the check's period to 1 day and its grace time to 1 hour, so it only alerts when Spareshelf has not been running for a day — the monitor can't tell a sleeping PC from a dead one. What it is sent are the names you gave your folders and storage and what is wrong with them, never a path, a file's name or the text of an error.">
            <div class="row-actions wrap mon-row">
                <button class="btn sm" type="button" disabled={sending} onclick={sendNow}
                    title="Send the current verdict to the monitor now and show whether it arrived">Send now</button>
            </div>
            <div class="hint" aria-live="polite">{monState}</div>
        </Field>
    </section>

    {#if v.newVersions}
        <section class="group" aria-labelledby="g-new">
            <div class="group-head">
                <h2 id="g-new">New versions</h2>
                {#if newest}<div class="group-hint">{newest}</div>{/if}
            </div>
            <Switch bind:checked={form.newVersions} label="Look for new versions"
                hint="Once a day Spareshelf asks GitHub for the number of the newest version, and Home says so if there is one. It downloads and installs nothing. GitHub sees your internet address, as every website does, and nothing about your backups." />
        </section>
    {/if}

</div>

<!-- Errors are found as fields are left, so this is the only place that
     lists them together, after a save attempt. -->
<div class="settings-actions" style:display={v.error ? "none" : null}>
    {#if tried && Object.keys(errors).length}
        <div class="save-errors" role="alert">
            Not saved. {Object.keys(errors).length === 1 ? "One field needs" : `${Object.keys(errors).length} fields need`} fixing:
            {NUMS.filter((f) => errors[f.key]).map((f) => f.label).join(", ")}.
        </div>
    {/if}
    <button class="btn primary" type="button" disabled={saving} onclick={save}>
        <svg class="ic" aria-hidden="true"><use href="#i-check" /></svg>{saving ? "Saving…" : "Save settings"}
    </button>
    {#if dirty && !saving}<span class="unsaved">Unsaved changes</span>{/if}
</div>

<svelte:document onfocusout={(e) => {
    const t = e.target as HTMLElement;
    for (const f of NUMS) if (inputs[f.key] === t) touched[f.key] = true;
}} />

{#if cats.length}
    <div class="section">
        <div class="store-head">
            <!-- Home sends people here to choose where their folders go. -->
            <h2 id="categories" tabindex="-1">Categories</h2>
            <button class="btn" type="button" onclick={newCategory}>Add category</button>
        </div>
        <div class="hint above">What each folder in a category does unless it has something of its own. Changes are saved as you make them.</div>
        <table class="list fixed rows">
            <thead>
                <tr>
                    <th>Category</th>
                    {#if choice}<th class="c-to">Storage</th>{/if}
                    <th class="c-sched">Schedule</th>
                    <th class="c-prio">Importance</th>
                    <th class="c-keep">Keeps</th>
                    <th class="c-more"><span class="visually-hidden">Actions</span></th>
                </tr>
            </thead>
            <tbody>
                {#each cats as c (c.id)}
                    <tr>
                        <td>
                            <div class="cat">
                                <span class="cat-dot" style:background={c.colour || "var(--text-3)"}></span>
                                <span class="name" title={c.name}>{c.name}</span>
                            </div>
                            <div class="sub-line">
                                {c.sources ? `${plural(c.sources, "folder")}, ${count(c.inheriting)} on its schedule` : "no folders"}
                            </div>
                        </td>
                        {#if choice}
                            {const to = $derived(c.storage as string[])}
                            {const lost = $derived(to.filter((name) => gone.has(name)))}
                            <td>
                                <button class="linkish" type="button" onclick={() => editStorage(c)}
                                    aria-label="Where {c.name} is backed up to: {listed(to, to.length, 20) || 'nowhere'}{lost.length ? `. ${listed(lost)} ${lost.length === 1 ? 'was' : 'were'} taken back` : ''}. Change it">{listed(to) || "nowhere"}</button>
                                {#if lost.length}<div class="sub-line warn-line">{to.length > 1 ? `${quoted(lost)} taken back` : "taken back"}</div>{/if}
                            </td>
                        {/if}
                        <td>
                            <button class="linkish" type="button" aria-label="Schedule for {c.name}: {c.scheduleLabel}. Change it"
                                onclick={() => editSchedule(c)}>{c.scheduleLabel}</button>
                        </td>
                        <td>
                            <button class="linkish" type="button" aria-label="Importance of {c.name}: {c.priority}. Change it"
                                onclick={() => editPriority(c)}>{c.priority}</button>
                        </td>
                        <td>
                            <button class="linkish" type="button" aria-label="{c.name} keeps {keepWords(c.retention)}. Change it"
                                onclick={() => editKeep(c)}>{keepWords(c.retention)}</button>
                        </td>
                        <td>
                            <div class="row-actions"><RowMenu label="More actions for {c.name}" items={moreOf(c)} /></div>
                        </td>
                    </tr>
                {/each}
            </tbody>
        </table>
    </div>
{/if}

<!-- Which build is running, and where from: the first things worth knowing
     when something behaves unexpectedly. -->
<div class="section about">
    <span>Spareshelf {schedule.version || "dev"}</span>
    {#if v.exePath}<span class="about-path" title={v.exePath}>{v.exePath}</span>{/if}
    {#if v.portable}<span class="about-warn">This copy isn't installed: it runs from the folder it is in</span>{/if}
</div>

<style>
    .sched-line {
        font-size: 19px;
        margin-top: 8px;
        overflow-wrap: anywhere;
    }
    .sub {
        overflow-wrap: anywhere;
    }
    .mon-row {
        justify-content: flex-start;
    }
    .none {
        display: flex;
        flex-wrap: wrap;
        align-items: center;
        gap: 12px 24px;
    }
    .none p {
        flex: 1 1 320px;
        margin: 0;
    }
    .store {
        margin: 0 0 28px;
    }
    .store-head {
        display: flex;
        align-items: end;
        justify-content: space-between;
        gap: 12px;
        margin-bottom: 8px;
    }
    .store-head h2 {
        margin: 0;
        font-size: 14px;
        font-weight: 600;
    }
    .head-acts {
        display: flex;
        flex-wrap: wrap;
        justify-content: flex-end;
        gap: 8px;
    }
    /* Two buttons and the menu. */
    .c-store {
        width: 214px;
    }
    .c-to {
        width: 150px;
    }
    .settings-actions {
        display: flex;
        flex-wrap: wrap;
        align-items: center;
        gap: 12px;
    }
    .save-errors {
        flex-basis: 100%;
        color: var(--danger);
        font-size: 13px;
        overflow-wrap: anywhere;
    }
    .unsaved {
        color: var(--warn);
        font-size: 12px;
    }
    /* Wider than Activity's column of the same name: "critical" is a button
       here, and its arrow fell onto a line of its own. */
    .c-prio {
        width: 104px;
    }
    .c-keep {
        width: 190px;
    }
    .c-more {
        width: 68px;
    }
    .above {
        margin-bottom: 12px;
    }
    .linkish {
        overflow-wrap: anywhere;
        text-align: left;
    }
    .visually-hidden {
        position: absolute;
        width: 1px;
        height: 1px;
        overflow: hidden;
        clip-path: inset(50%);
        white-space: nowrap;
    }
</style>
