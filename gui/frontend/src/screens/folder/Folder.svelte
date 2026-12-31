<!--
  One folder's page: what it is and how it is doing, then getting files back.
  Pick a version on the left and the right says, before anything happens,
  what restoring it would do to your PC right now: what comes back, what is
  different, what changed after that version, what already matches. The
  choice about files that differ sits beside those numbers, and the button
  says how many files it will touch.
-->
<script lang="ts">
    import { RadioGroup } from "bits-ui";
    import { App } from "../../../bindings/github.com/catualus/spareshelf/gui";
    import { human } from "../../dom";
    import { count, isAre, listed, plural, reason, sentence } from "../../format";
    import { kept } from "../../keeps";
    import { type Copy, named, NOT_HERE, quoted, standing, stoppedBy, storedHint, tookBack, usable, whyNone } from "../../where";
    import Empty from "../../ui/Empty.svelte";
    import ErrorLine from "../../ui/ErrorLine.svelte";
    import MidPath from "../../ui/MidPath.svelte";
    import RowMenu from "../../ui/RowMenu.svelte";
    import { editable, type Row } from "../sources/choices";
    import Choices from "../sources/Choices.svelte";
    import * as flow from "../sources/flows";
    import type { SourcesModel } from "../sources/model.svelte";
    import type { FolderHost } from "./mount";

    let { m, id, host }: { m: SourcesModel; id: string; host: FolderHost } = $props();

    const s = $derived(((m.data?.sources ?? []) as any[]).find((x) => x.id === id));
    // One for every storage it goes to. Without any storage there is one of nowhere.
    const copies = $derived<Copy[]>((s?.copies ?? []).filter((c: Copy) => c.repo));

    // What there is to change about it, each saved on its own as soon as it is answered.
    // svelte-ignore state_referenced_locally
    let editing = $state(host.edits());
    const choices = $derived<Row[]>(s ? editable(m, s, host.setCrumb) : []);

    // ------------------------------------------------------------ versions

    // Read once the page is up: finding a folder's backups waits for the
    // storage's listing, which can take a minute on a cold start, and the
    // rest of the page has nothing to wait for.
    //
    // They are listed by the storage they are in: a version is one backup in one place,
    // and getting it back from a drive on the desk is another matter than from the internet.
    let stored = $state.raw<any[]>([]);
    let key = $state("");
    let points = $state.raw<any[] | null>(null);
    let newest = $state.raw<any>(null);
    let listError = $state("");
    let snap = $state("");
    const from = $derived(stored.find((x) => x.key === key));

    const inWords = (e: unknown) => (e instanceof Error ? e.message : String(e));
    // What has a label is no backup of its own, but several read together.
    const versions = async (of: string): Promise<any[]> => ((await App.FilesBackups(of)) ?? []).filter((p: any) => !p.label);

    async function load() {
        let found: any;
        try {
            found = await App.FilesStored(id);
        } catch (e) {
            listError = inWords(e);
            points = [];
            return;
        }
        stored = found.in ?? [];
        await show(stored[0]?.key ?? "");
        newest = points?.[0];
        // It was backed up, and nobody can look now.
        if (!stored.length) listError = found.error ?? "";
    }

    // reread catches up after a job, or once storage was listed again. The storage and the
    // version that were chosen stay chosen, even when there is a newer one: this comes
    // whenever a backup of any folder ends, and what a button is about to restore must not
    // change under the mouse.
    //
    // after says that a job has ended, which may have brought files back or changed some. So
    // the version is compared with the PC once more.
    let reads = 0;
    export async function reread(after: boolean) {
        if (points === null) return; // the first reading is still under way
        const mine = ++reads, at = key;
        try {
            const found: any = await App.FilesStored(id), now: any[] = found.in ?? [], first = now[0]?.key ?? "";
            const there = now.some((x) => x.key === at);
            const list = there ? await versions(at) : [];
            const top = first === at ? list[0] : first ? (await versions(first))[0] : undefined;
            if (mine !== reads || key !== at) return;
            stored = now;
            newest = top;
            // Those in the storage that was chosen are gone.
            if (first && !there) {
                await show(first);
                return;
            }
            points = list;
            listError = now.length ? "" : found.error ?? "";
            const still = list.some((p) => p.id === snap), next = still ? snap : list[0]?.id ?? "";
            if (s?.archived || !next) snap = "";
            else if (after || !still) await choose(next, still);
        } catch {
            // What is on the page is still the last that is known.
        }
    }

    // show lists the versions in one storage. Another choice makes an older answer stale.
    async function show(next: string) {
        key = next;
        token++;
        points = null;
        check = null;
        comparing = false;
        showAll = false;
        snap = listError = "";
        let got: any[] = [], wrong = "";
        try {
            if (next) got = await versions(next);
        } catch (e) {
            wrong = inWords(e);
        }
        if (key !== next) return;
        points = got;
        listError = wrong;
        if (got.length && !s?.archived) choose(got[0].id);
    }

    // Grouped the way File History and Time Machine do: near versions by
    // day, older ones by month.
    const DAY = 86400000;
    function groupOf(unix: number): string {
        const t = unix * 1000;
        const midnight = new Date(); midnight.setHours(0, 0, 0, 0);
        const m0 = midnight.getTime();
        if (t >= m0) return "Today";
        if (t >= m0 - DAY) return "Yesterday";
        if (t >= m0 - 6 * DAY) return "Earlier this week";
        if (t >= m0 - 13 * DAY) return "Last week";
        return new Date(t).toLocaleDateString(undefined, { month: "long", year: "numeric" });
    }
    // A version's name, said the way people say it: "Today, 04:10",
    // "Monday 14 Dec, 04:10", "3 Nov 2025, 04:10". The group above it
    // already says which week, so the day name is what tells them apart.
    function label(p: any): string {
        const d = new Date(p.whenUnix * 1000);
        const time = d.toLocaleTimeString(undefined, { hour: "2-digit", minute: "2-digit" });
        const g = groupOf(p.whenUnix);
        if (g === "Today" || g === "Yesterday") return `${g}, ${time}`;
        const thisYear = d.getFullYear() === new Date().getFullYear();
        const day = d.toLocaleDateString(undefined, g.includes("week")
            ? { weekday: "long", day: "numeric", month: "short" }
            : { day: "numeric", month: "short", year: thisYear ? undefined : "numeric" });
        return `${day}, ${time}`;
    }
    const SHOWN = 40;
    let showAll = $state(false);
    const groups = $derived.by(() => {
        const list = showAll ? points ?? [] : (points ?? []).slice(0, SHOWN);
        const out: { name: string; items: any[] }[] = [];
        for (const p of list) {
            const g = groupOf(p.whenUnix);
            if (out.at(-1)?.name !== g) out.push({ name: g, items: [] });
            out.at(-1)!.items.push(p);
        }
        return out;
    });
    const picked = $derived((points ?? []).find((p) => p.id === snap));

    // ------------------------------------------------------------ preview

    // The comparison with the PC for the chosen version. A newer choice
    // makes an older answer stale, so each carries a token.
    let check = $state.raw<any>(null);
    let comparing = $state(false);
    let token = 0;
    async function choose(next: string, again = false) {
        snap = next;
        const mine = ++token;
        // Compared once more, the answer from before stays until there is a new one.
        if (!again) {
            comparing = true;
            check = null;
        }
        let c: any;
        try {
            c = await App.FilesRestoreCheck(key, next, [""]);
        } catch (e) {
            c = { error: `Could not compare with your PC: ${inWords(e)}` };
        }
        if (mine !== token) return;
        check = c;
        comparing = false;
    }
    load();

    // What to do with a file on the PC that differs from the version.
    let conflict = $state<"keep-both" | "replace" | "skip">("keep-both");
    let into = $state<"original" | "folder">("original");
    const CONFLICT_HINT = {
        "keep-both": "The backed-up copy goes beside yours, with “(from backup …)” in its name.",
        replace: "Yours is overwritten with the backed-up copy.",
        skip: "Yours stays as it is. Only missing files come back.",
    };

    const where = $derived((check?.where ?? []).length === 1 ? check.where[0] : plural((check?.where ?? []).length, "place"));
    const examples = (n: number, ex: string[] = []) => {
        const shown = ex.slice(0, 2).map((p) => p.split(/[\\/]/).pop());
        return shown.length ? `${shown.join(", ")}${n > shown.length ? ` and ${count(n - shown.length)} more` : ""}` : "";
    };
    // That is only asked where files differ, or where some may that nobody has compared. An
    // answer that was given for another version is none where it isn't asked: "Replace yours"
    // overwrote what was changed since, on a page that spoke of nothing but missing files.
    const asks = $derived(!!check && (!check.known || check.partial || check.differ > 0));
    const chosen = $derived(asks ? conflict : "skip");
    // How many files the button would touch, and what it would do to them.
    const touched = $derived(!check?.known ? 0 : check.missing + (chosen === "skip" ? 0 : check.differ));
    const plan = $derived.by(() => {
        if (!check) return "";
        if (into === "folder") return "Everything in this version goes into a folder you choose. Nothing in your PC's copy changes.";
        if (!check.known) return "Missing files come back. What happens to a file that differs depends on your choice above.";
        const parts: string[] = [], least = check.partial ? "at least " : "";
        if (check.missing) parts.push(`${least}${count(check.missing)} come${check.missing === 1 ? "s" : ""} back`);
        if (check.differ) {
            parts.push(chosen === "keep-both" ? `${least}${count(check.differ)} ${check.differ === 1 ? "copy goes" : "copies go"} next to yours`
                : chosen === "replace" ? `${least}${count(check.differ)} ${isAre(check.differ)} replaced`
                : check.differ === 1 ? "the one that differs is left as it is"
                : `the ${count(check.differ)} that differ are left as they are`);
        }
        // Of what was not compared nobody can say that it matches.
        const rest = check.partial ? " The rest is compared while it is restored." : "";
        if (!parts.length) return check.partial ? `What was compared already matches this version.${rest}` : "Every file already matches this version.";
        return `${sentence(parts.join(" and "))}. Nothing is deleted.${rest}`;
    });
    const nothing = $derived(into === "original" && check?.known && !check.partial && touched === 0);

    // Pressed twice it ran twice, and with "Keep both" that put a second set of copies there.
    let starting = $state(false), again = $state(false); // compared once more, before anything is replaced
    async function restore() {
        if (!check || !picked || starting) return;
        starting = true;
        try {
            // The page may have been open for hours, and what was changed meanwhile would be
            // overwritten without having been named.
            const at = label(picked), of = key, version = snap;
            if (into === "original" && chosen === "replace") {
                again = true;
                await choose(version, true).finally(() => { again = false; });
                if (key !== of || snap !== version || !check || check.error) return;
            }
            await begin(check, at);
        } finally {
            starting = false;
        }
    }
    // comparedOn says when that was in a way that stays true while the page is open.
    function comparedOn(ms: number): string {
        const d = new Date(ms);
        return `at ${d.toLocaleTimeString(undefined, { hour: "2-digit", minute: "2-digit" })} on `
            + d.toLocaleDateString(undefined, { day: "numeric", month: "short" });
    }

    // begin asks what is left to ask, and restores the version that is called at. What was
    // asked about is what is restored, whatever the page reads meanwhile.
    async function begin(c: any, at: string) {
        const of = key, version = snap, how = chosen, back = `\n\nIn ${where}. Nothing is deleted.`;
        if (into === "folder") {
            await host.start(() => App.StartRestore(from?.repo ?? s.repo, version));
            return;
        }
        if (how === "replace") {
            const n = plural(c.differ, "file"), newer = c.newer ? `, including ${plural(c.newer, "file")} you changed after that` : "";
            const seen = !c.known ? "This version couldn't be compared with your PC, so it isn't known how many that is."
                : `Only the first part was compared, and ${c.differ ? `${n} there ${c.differ === 1 ? "differs" : "differ"}` : "nothing there differs"}${newer}.`;
            const ok = c.known && !c.partial
                ? await host.ask(`Replace ${n} on your PC?`,
                    `${c.differ === 1 ? "It is" : "They are"} overwritten with the copies from ${at}${newer}.${back}`, `Replace ${n}`, true)
                : await host.ask("Replace every file that differs?",
                    `${seen} Each one that differs is overwritten with the copy from ${at}, even if yours is newer.${back}`, "Replace those files", true);
            if (!ok) return;
        }
        await host.start(() => App.FilesPutBack(of, version, [""], how, c.at));
    }

    // ------------------------------------------------------------ summary

    const status = $derived.by(() => {
        if (!s) return "";
        if (s.archived) {
            const at = quoted(flow.comesFrom(s)) || "storage";
            if (s.lost) {
                return `Archived ${s.archivedAt}. ${flow.archiveGone(s)}` + (s.inUse ? " There are files in it on this PC, and nothing backs those up. "
                    + "Choose “Back it up again” in its menu, and it is backed up as before."
                    : flow.noArchive(s) ? " If it can't be found again, “Stop backing up” in its menu takes it off the list." : "");
            }
            return `Archived ${s.archivedAt}. ` + (s.inUse
                ? `What was archived is in ${at}, and every backup of it is kept. There are files in it on this PC as well, and nothing backs those up. `
                    + "To free their space too, choose “Archive the rest” in its menu. To use the folder here again, bring it back, or choose “Back it up again”."
                : `Its files are in ${at}, not on this PC, and every backup of it is kept.`);
        }
        if (s.takenBack) return `It is no longer backed up: ${tookBack(s.copies)}, and the backups there are deleted.`;
        const none = `It has no backup, because its backups ${whyNone(s)}.`;
        if (!s.enabled) return `Paused: scheduled backups skip it.${s.neverRun && s.deleted ? ` ${none}` : ""}`;
        if (s.missing) return "The folder isn't on this PC, so it isn't being backed up.";
        if (s.neverRun) {
            return s.unread ? "This PC has made no backup of it, and Spareshelf hasn't been able to look yet whether there is one in storage."
                : s.vanished ? `It has no backup any more. The ones it had are gone from storage, and ${NOT_HERE}.`
                : s.deleted ? none
                : m.data?.noStorage ? "Not backed up yet, because no storage has been set up." : "Not backed up yet.";
        }
        if (!s.lastOk) {
            return s.lastSuccess !== "never" ? `The last backup failed. The last one that worked was ${s.lastSuccess}.`
                : s.deleted ? `The last backup failed, and the ones before it ${whyNone(s)}.` : "The last backup failed, and none has ever worked.";
        }
        return `Last backed up ${s.lastRun}${newest?.files ? `: ${plural(newest.files, "file")}, ${human(newest.bytes)}` : ""}.`
            + (s.vanished ? ` There were newer ones. They are gone from storage, and ${NOT_HERE}.` : s.overdue ? " That is later than its schedule allows." : "")
            + (s.partial ? ` ${s.skipped ? plural(s.skipped, "item") : "Something"} ${s.skipped > 1 ? "were" : "was"} left out.` : "");
    });
</script>

{#snippet icon(name: string)}
    <svg class="ic" aria-hidden="true"><use href="#i-{name}" /></svg>
{/snippet}

{#if !s && m.data?.error}
    <Empty title="Your folders can't be read" hint={`${reason(m.data.error)} Until they can be, nothing is backed up. Press F5 to try again.`} />
{:else if !s}
    <Empty title="That folder isn't in Spareshelf any more" hint="It may have been removed. Its backups stay in storage until you delete them.">
        <button class="btn" type="button" onclick={() => host.go("sources")}>Go to Folders</button>
    </Empty>
{:else}
    <div class="srows">
        <div class="srow">
            <span class="srow-icon">{@render icon("folder")}</span>
            <span class="srow-text">
                {#each s.paths ?? [] as p (p)}<MidPath path={p} />{/each}
                {#if s.leads}
                    <small>Backs up {listed(s.leadsTo, s.leads)} as well, because {s.leads === 1 ? "a link in it leads" : "links in it lead"} there.</small>
                {/if}
                <small>
                    {s.catName || s.category || "No category"}{s.priority && s.priority !== "normal" ? `, ${s.priority}` : ""},
                    {s.scheduleLabel || "backed up when you ask"}{s.inherits ? ` (from ${s.catName || "its category"})` : ""}{
                        usable(copies).length && !s.archived ? `, to ${named(usable(copies))}` : ""}.
                    {status}
                    {#if !s.archived && !s.takenBack}Keeps {kept(s.keep)}{usable(copies).length > 1 ? " in each" : ""}.{/if}
                </small>
                <!-- What went wrong stands with the storage it went wrong in, where there are several. -->
                {#if copies.length > 1 && !s.archived}
                    {#each copies as c (c.repo)}
                        {const now = $derived(standing(c))}
                        <small class={[now.tone && "warn-line"]}>“{c.repo}”: {now.text}</small>
                        {#if c.lastError && !c.takenBack && !c.stopped && (!c.lastOk || c.partial)}<ErrorLine text={c.lastError} />{/if}
                    {/each}
                {:else}
                    {#if s.lastError && !s.takenBack && !s.stopped && !s.archived && (!s.lastOk || s.partial)}<ErrorLine text={s.lastError} />{/if}
                    {#if flow.hurt(s).length}<small class="warn-line">{flow.mayNotCome(flow.hurt(s))}</small>{/if}
                    {#if flow.atRisk(s)}<small class="warn-line">{flow.atRisk(s)}</small>
                    {:else if !s.archived && stoppedBy(copies)}<small class="warn-line">{stoppedBy(copies)}, so nothing more is backed up there for now.</small>{/if}
                {/if}
            </span>
            <span class="srow-side">
                <button class="btn" type="button" aria-expanded={editing} aria-controls={editing ? "folder-edit" : undefined}
                    onclick={() => (editing = !editing)}>{editing ? "Close" : "Edit"}</button>
                {#if s.archived}
                    {const none = $derived(flow.noArchive(s))}
                    <button class={["btn", !none && "primary"]} type="button" aria-disabled={none}
                        title={none ? "Nothing is left in storage to bring back" : undefined}
                        onclick={() => flow.restoreArchived(m, s)}>Bring it back</button>
                {:else}
                    {const off = $derived(flow.cannotBackUp(m, s))}
                    <!-- Says why when pressed, as its row in Folders does. -->
                    <button class="btn" type="button" aria-disabled={!!off} title={off || undefined}
                        onclick={() => flow.backUp(m, s)}>Back up now</button>
                {/if}
                <RowMenu items={flow.menu(m, s, true)} label="More for {s.name}" />
            </span>
        </div>
    </div>
    {#if editing}
        <div class="edit" id="folder-edit"><Choices rows={choices} label="How {s.name} is backed up" /></div>
    {/if}

    <h2 class="page-h">Get files back</h2>
    {#if stored.length > 1}
        <label class="from">
            <span>From</span>
            <select class="tb-select" value={key} onchange={(e) => show(e.currentTarget.value)}>
                {#each stored as st (st.key)}<option value={st.key}>{st.repo}</option>{/each}
            </select>
            <small>{from ? storedHint(from) : ""}</small>
        </label>
    {/if}
    {#if points === null}
        <div class="srows"><div class="srow"><span class="job-spinner" aria-hidden="true"></span>
            <span class="srow-text"><span>Finding {s.name}'s backups…</span><small>The first time after Spareshelf starts, this waits for your storage to list them.</small></span></div></div>
    {:else if !points.length}
        {const unseen = $derived(quoted(copies.filter((c) => c.unread).map((c) => c.repo)))}
        <div class="srows"><div class="srow"><Empty title={listError ? "Its backups couldn't be listed" : s.unread ? "It isn't known yet whether there are any"
                : s.deleted || s.archived ? "No backups any more" : "No backups yet"}
            hint={listError || (s.unread ? `Spareshelf hasn't been able to look into ${unseen} yet. Once it has, every version stored there is here.`
                : s.archived ? "Should any turn up in storage again, every version is here."
                : `Once it has been backed up${s.deleted ? " again" : ""}, every version is here.`)} /></div></div>
    {:else}
        <div class="restore">
            <div class="versions">
                <RadioGroup.Root class="v-list" aria-label="Versions of {s.name}" value={snap} onValueChange={(v) => choose(v)}>
                    {#each groups as g (g.name)}
                        <div class="v-group" aria-hidden="true">{g.name}</div>
                        {#each g.items as p (p.id)}
                            <RadioGroup.Item value={p.id} class="v-item" disabled={s.archived}>
                                <span>{label(p)}</span>
                                <small>{p.latest ? "Newest. " : ""}{p.files ? plural(p.files, "file") : p.ago}{p.bytes ? `, ${human(p.bytes)}` : ""}</small>
                            </RadioGroup.Item>
                        {/each}
                    {/each}
                </RadioGroup.Root>
                {#if points.length > SHOWN}
                    <button class="linkbtn v-more" type="button" onclick={() => (showAll = !showAll)}>
                        {showAll ? "Show fewer" : `Show ${count(points.length - SHOWN)} older ${points.length - SHOWN === 1 ? "version" : "versions"}`}</button>
                {/if}
            </div>

            <section class="pv" aria-labelledby="pv-h" aria-busy={comparing}>
                {#if flow.noArchive(s)}
                    <h3 id="pv-h">None of these is the archive</h3>
                    <p class="pv-sub">They were made after the folder was archived, or have nothing in them.
                        You can <button class="linkbtn" type="button" onclick={() => host.pickFiles(key, points?.[0]?.id ?? "")}>look through them in Files</button>.</p>
                {:else if s.archived}
                    <h3 id="pv-h">Bring the folder back first</h3>
                    <p class="pv-sub">What was archived is only in storage. Bring it back, and then any version can be restored over it.
                        Or <button class="linkbtn" type="button" onclick={() => host.pickFiles(key, points?.[0]?.id ?? "")}>look through it in Files</button>.</p>
                {:else if picked}
                    <h3 id="pv-h">Restore {label(picked)}</h3>
                    <p class="pv-sub">
                        {comparing || again ? "Comparing with your PC…" : check?.known ? `Compared with your PC ${comparedOn(check.at)}.` : ""}
                        All of {s.name}, or <button class="linkbtn" type="button" onclick={() => host.pickFiles(key, snap)}>pick files and folders</button>.
                    </p>

                    {#if comparing}
                        <div class="ch"><span class="job-spinner" aria-hidden="true"></span><span class="ch-t"><span>Reading this version's list of files</span><small>A big folder, or a version not read before, takes longer.</small></span></div>
                    {:else if check?.error}
                        <div class="infobar bad"><span class="ib-sev" aria-hidden="true">{@render icon("x")}</span><div class="ib-text"><strong>It couldn't be compared.</strong> <span>{check.error}</span></div></div>
                    {:else if check && !check.known}
                        <div class="ch"><span class="dot diff" aria-hidden="true">{@render icon("alert")}</span><span class="ch-t"><span>Not compared</span>
                            <small>This version's list of files couldn't be read just now. Missing files come back; your choice below decides the rest.</small></span></div>
                    {:else if check}
                        <ul class="changes">
                            {#if check.missing}
                                <li class="ch"><span class="dot back" aria-hidden="true">{@render icon("download")}</span><span class="ch-t">
                                    <span>{plural(check.missing, "file")} come{check.missing === 1 ? "s" : ""} back</span>
                                    <small>{check.missing === 1 ? "It's" : "They're"} missing from your PC now. {human(check.missingBytes)}.</small></span></li>
                            {/if}
                            {#if check.differ}
                                <li class="ch"><span class="dot diff" aria-hidden="true">{@render icon("alert")}</span><span class="ch-t">
                                    <span>{plural(check.differ, "file")} {isAre(check.differ)} different on your PC</span>
                                    <small>{examples(check.differ, check.examples)}. Your choice below decides what happens to {check.differ === 1 ? "it" : "them"}.</small></span></li>
                            {/if}
                            {#if check.newer}
                                <li class="ch"><span class="dot newer" aria-hidden="true">{@render icon("clock")}</span><span class="ch-t">
                                    <span>{plural(check.newer, "file")} changed after this version</span>
                                    <small>{check.newer === 1 ? "It's" : "They're"} among the different ones: yours {check.newer === 1 ? "is" : "are"} newer.</small></span></li>
                            {/if}
                            {#if check.same}
                                <li class="ch quiet"><span class="dot same" aria-hidden="true">{@render icon("check")}</span><span class="ch-t">
                                    <span>{plural(check.same, "file")} already match{check.same === 1 ? "es" : ""}</span><small>Nothing to do.</small></span></li>
                            {/if}
                            {#if check.extra}
                                <li class="ch quiet"><span class="dot same" aria-hidden="true">{@render icon("folder")}</span><span class="ch-t">
                                    <span>{plural(check.extra, "file")} {isAre(check.extra)} only on your PC</span><small>Left alone. Restoring never deletes.</small></span></li>
                            {/if}
                            {#if check.partial}
                                <li class="ch quiet"><span class="dot diff" aria-hidden="true">{@render icon("alert")}</span><span class="ch-t">
                                    <span>Only the first part was compared</span><small>There are a great many files, so the rest may be missing or differ too.</small></span></li>
                            {/if}
                        </ul>
                    {/if}

                    {#if check && !check.error}
                        <div class="opts">
                            {#if asks}
                                <label class="opt">
                                    <span>When a file is different</span>
                                    <select class="tb-select" bind:value={conflict} disabled={into === "folder"}>
                                        <option value="keep-both">Keep both</option>
                                        <option value="replace">Replace yours</option>
                                        <option value="skip">Keep yours</option>
                                    </select>
                                    <small>{CONFLICT_HINT[conflict]}</small>
                                </label>
                            {/if}
                            <label class="opt">
                                <span>Put the files</span>
                                <select class="tb-select" bind:value={into}>
                                    <option value="original">Back where they were</option>
                                    <option value="folder">Into a folder you choose</option>
                                </select>
                                <small class="opt-where" title={into === "original" ? where : ""}>{into === "original" ? `In ${where}` : "You pick the folder next."}</small>
                            </label>
                        </div>
                        <div class="pv-foot">
                            <p>{again ? "Looking once more at what has changed on this PC…" : plan}</p>
                            <button class="btn primary" type="button" disabled={comparing || nothing} aria-disabled={starting} onclick={restore}>
                                {into === "folder" ? "Restore into a folder…" : nothing ? "Nothing to restore" : touched && !check.partial ? `Restore ${plural(touched, "file")}` : "Restore"}
                            </button>
                        </div>
                    {/if}
                {/if}
            </section>
        </div>
    {/if}
{/if}

<style>
    .page-h { margin: 28px 0 8px; font-size: 14px; font-weight: 600; }
    .edit { margin-top: 3px; }
    small.warn-line { color: var(--warn); }

    /* Which storage the versions below are in. */
    .from { display: flex; flex-wrap: wrap; align-items: center; gap: 4px 10px; margin-bottom: 10px; font-size: 13px; }
    .from small { flex: 1 1 260px; min-width: 0; font-size: 12px; color: var(--text-2); overflow-wrap: anywhere; }

    /* The versions on the left, the preview of one on the right: the
       master-detail of Windows' own File History. */
    .restore {
        display: grid; grid-template-columns: minmax(220px, 300px) minmax(0, 1fr); gap: 12px; align-items: start;
    }
    @media (max-width: 900px) { .restore { grid-template-columns: minmax(0, 1fr); } }
    .versions {
        background: var(--surface); border: 1px solid var(--line-soft); border-radius: var(--r-lg);
        padding: 6px; max-height: 560px; overflow: auto;
    }
    @media (max-width: 900px) { .versions { max-height: 280px; } }
    .versions :global(.v-list) { display: flex; flex-direction: column; gap: 1px; }
    .v-group { padding: 10px 10px 4px; font-size: 12px; font-weight: 600; color: var(--text-2); }
    .versions :global(.v-item) {
        position: relative; display: flex; flex-direction: column; align-items: flex-start; gap: 1px; width: 100%;
        padding: 7px 10px 7px 14px; border: 0; border-radius: var(--r); background: none; color: var(--text);
        font: inherit; text-align: left; cursor: pointer; transition: background var(--t-fast) var(--ease);
    }
    .versions :global(.v-item small) { font-size: 12px; color: var(--text-2); }
    .versions :global(.v-item:hover) { background: var(--surface-3); }
    .versions :global(.v-item[data-state="checked"]) { background: var(--sel-bg); }
    .versions :global(.v-item[data-state="checked"])::before {
        content: ""; position: absolute; left: 3px; top: 10px; bottom: 10px; width: 3px; border-radius: 2px; background: var(--accent);
    }
    @media (forced-colors: active) { .versions :global(.v-item[data-state="checked"])::before { background: Highlight; } }
    .versions :global(.v-item[data-disabled]) { cursor: default; }
    .v-more { display: block; margin: 6px 10px 4px; font-size: 13px; }

    .pv {
        min-width: 0; background: var(--surface); border: 1px solid var(--line-soft); border-radius: var(--r-lg);
        padding: 20px 20px 16px;
    }
    .pv h3 { margin: 0; font: 600 20px/28px "Segoe UI Variable Display", "Segoe UI", system-ui, sans-serif; overflow-wrap: anywhere; }
    .pv-sub { margin: 2px 0 14px; font-size: 13px; color: var(--text-2); }
    .changes { list-style: none; margin: 0; padding: 0; }
    .ch { display: grid; grid-template-columns: 28px minmax(0, 1fr); gap: 12px; align-items: start; padding: 10px 0; border-top: 1px solid var(--line-soft); }
    .changes .ch:first-child { border-top: 0; }
    .ch-t { display: flex; flex-direction: column; gap: 1px; min-width: 0; overflow-wrap: anywhere; }
    .ch-t small { font-size: 12px; color: var(--text-2); }
    .ch.quiet .ch-t > span { color: var(--text-2); }
    .dot { display: grid; place-items: center; width: 28px; height: 28px; border-radius: 50%; background: var(--surface-3); color: var(--text-2); }
    .dot :global(.ic) { width: 14px; height: 14px; }
    .dot.back { background: color-mix(in srgb, var(--accent) 18%, transparent); color: var(--accent); }
    .dot.diff { background: color-mix(in srgb, var(--warn) 18%, transparent); color: var(--warn); }
    .dot.newer { background: color-mix(in srgb, var(--danger) 16%, transparent); color: var(--danger); }

    .opts {
        display: grid; grid-template-columns: repeat(auto-fit, minmax(min(100%, 220px), 1fr)); gap: 12px 16px;
        margin-top: 12px; padding-top: 14px; border-top: 1px solid var(--line-soft);
    }
    .opt { display: flex; flex-direction: column; gap: 4px; min-width: 0; font-size: 13px; }
    .opt .tb-select { max-width: 100%; }
    .opt small { font-size: 12px; color: var(--text-2); overflow-wrap: anywhere; }
    .opt-where { display: -webkit-box; line-clamp: 2; -webkit-line-clamp: 2; -webkit-box-orient: vertical; overflow: hidden; }
    .pv-foot {
        display: flex; flex-wrap: wrap; align-items: center; justify-content: flex-end; gap: 8px 16px;
        margin: 16px -20px -16px; padding: 14px 20px; border-top: 1px solid var(--line-soft);
        background: var(--surface-2); border-radius: 0 0 var(--r-lg) var(--r-lg);
    }
    .pv-foot p { flex: 1 1 240px; margin: 0; font-size: 13px; color: var(--text-2); }
</style>
