<!--
  The Sources screen. The table is a VirtualTable, so a long list draws only
  the rows near the screen.
-->
<script lang="ts">
    import { untrack } from "svelte";
    import { App } from "../../../bindings/github.com/catualus/spareshelf/gui";
    import { count, listed, ofTotal, plural, reason } from "../../format";
    import { named, NOT_HERE, quoted, tookBack, usable, voided, whyNone, type Copy } from "../../where";
    import Empty from "../../ui/Empty.svelte";
    import ErrorLine from "../../ui/ErrorLine.svelte";
    import MidPath from "../../ui/MidPath.svelte";
    import RowMenu from "../../ui/RowMenu.svelte";
    import Switch from "../../ui/Switch.svelte";
    import VirtualTable from "../../ui/VirtualTable.svelte";
    import * as flow from "./flows";
    import { bare, type SourcesModel } from "./model.svelte";

    let { m }: { m: SourcesModel } = $props();

    const v = $derived(m.data ?? {});
    const sources = $derived<any[]>(v.sources ?? []);

    // Those whose storage was taken back are backed up no longer, whatever their last
    // run did, so nothing else that is wrong with them counts. Unless they aren't on
    // this PC either: other storage is no use to them before they are.
    const isHomeless = (s: any) => s.takenBack && !s.missing;
    const isMissing = (s: any) => s.missing || (!s.takenBack && !!s.missingPaths?.length);
    // Those that have a good backup, and an old one or none in other storage they go to.
    const isBehind = (s: any) => flow.behind(s).some((c) => c.tone);
    // Those that may have a backup, in storage that nobody has looked into yet.
    const isUnread = (s: any) => s.unread && !s.archived;
    // Those whose backup is too old. Of one without any, one that isn't here and one that may
    // have a newer one, there is something else to say.
    const isLate = (s: any) => s.overdue && !s.missing && !bare(s) && !isUnread(s);
    // Archived ones with files in them here, which are in no backup.
    const isInUse = (s: any) => s.archived && s.inUse;

    // The rail's status line speaks for this screen's figures while it is shown.
    const status = $derived.by(() => {
        if (v.noStorage) return { tone: "warn" as const, text: "Nothing is being backed up" };
        const on = sources.filter((s) => s.enabled && !s.archived);
        const kept = on.filter((s) => !s.takenBack);
        const lost = on.filter(isHomeless).length;
        const missing = on.filter(isMissing).length;
        const failing = kept.filter((s) => !s.missing && !s.neverRun && !s.lastOk).length;
        const hurt = sources.filter((s) => flow.hurt(s).length).length;
        const without = kept.filter(bare).length, gone = kept.filter(voided).length;
        const noArchive = sources.filter(flow.noArchive).length, moved = sources.filter((s) => s.lost).length;
        const overdue = kept.filter(isLate).length;
        const behind = kept.filter(isBehind).length;
        const unread = kept.filter(isUnread).length;
        const partial = kept.filter((s) => s.partial && !s.missingPaths?.length).length;
        const inUse = sources.filter(isInUse).length;
        const kind: "ok" | "warn" | "bad" | "" = failing || lost || hurt || gone || noArchive ? "bad"
            : missing || without || overdue || behind || unread || partial || moved || inUse ? "warn" : on.length ? "ok" : "";
        const text = lost ? `${count(lost)} no longer backed up`
            : failing ? `${count(failing)} failing`
            : noArchive ? `${plural(noArchive, "archive")} lost`
            : gone ? `${count(gone)} without a backup`
            : hurt ? `${count(hurt)} in damaged storage`
            : missing ? `${plural(missing, "folder")} missing`
            : without ? `${count(without)} without a backup`
            : overdue ? `${count(overdue)} overdue`
            : behind ? `${count(behind)} not up to date everywhere`
            : unread ? `${count(unread)} not known yet`
            : partial ? `${count(partial)} with files left out`
            : moved ? `${plural(moved, "archive")} not where ${moved === 1 ? "it was" : "they were"}`
            : inUse ? `${count(inUse)} archived, but in use`
            : on.length ? "All current"
            : sources.length && sources.every((s) => s.archived) ? "Every folder is archived" : "No folder is switched on";
        return { tone: kind, text };
    });
    // Handed over once, at mount: the shell reads it as the figures change.
    untrack(() => m.host.statusFrom(() => status));

    // How much attention a folder needs, for "Needs attention first": what
    // has lost protection, then what is losing it, then the rest.
    function rank(s: any): number {
        if (flow.inDoubt(s) || flow.noArchive(s)) return 1;
        if (s.archived) return flow.hurt(s).length || s.lost ? 4 : s.inUse ? 5 : 8;
        if (!s.enabled) return 7;
        if (s.takenBack) return 0;
        if (!s.missing && !s.neverRun && !s.lastOk || voided(s)) return 1;
        if (s.missing || s.missingPaths?.length || s.neverRun) return 2;
        if (s.overdue) return 3;
        if (isBehind(s) || flow.swept(s).length || flow.hurt(s).length) return 4;
        if (s.partial) return 5;
        return 6;
    }
    const categories = $derived.by(() => {
        const seen = new Map<string, string>();
        for (const s of sources) if (!seen.has(s.category)) seen.set(s.category, s.catName || s.category || "No category");
        return [...seen].sort((a, b) => a[1].localeCompare(b[1]));
    });
    // Each folder's text to match, made once per listing, not per keystroke.
    const haystacks = $derived(new Map(sources.map((s) =>
        [s.id, [s.name, s.catName, ...(s.paths ?? []), ...(s.tags ?? [])].join(" ").toLowerCase()])));
    const shown = $derived.by(() => {
        const needle = m.filter.trim().toLowerCase();
        const out = sources.filter((s) => (!m.category || s.category === m.category)
            && (!needle || haystacks.get(s.id)!.includes(needle)));
        const byName = (a: any, b: any) => a.name.localeCompare(b.name);
        if (m.order === "name") return out.sort(byName);
        if (m.order === "category") return out.sort((a, b) => (a.catName || "").localeCompare(b.catName || "") || byName(a, b));
        return out.sort((a, b) => rank(a) - rank(b) || byName(a, b));
    });

    // What is wrong with several folders at once, above the rows, so it is
    // read before a long list is scrolled through for it.
    const active = $derived(sources.filter((s) => s.enabled && !s.archived));
    const homeless = $derived(active.filter(isHomeless));
    const enabled = $derived(active.filter((s) => !s.takenBack));
    const takers = $derived(listed([...new Set<string>(homeless.flatMap((s) => s.copies.map((c: any) => c.lentBy)))]));
    const taken = $derived([...new Set<string>(homeless.flatMap((s) => s.copies.map((c: any) => c.repo)))]);
    const failingN = $derived(enabled.filter((s) => !s.missing && !s.neverRun && !s.lastOk).length);
    const missingN = $derived(active.filter(isMissing).length);
    // Not with nowhere to back up to: every folder is behind for the one reason
    // then, which has a bar of its own.
    const overdueN = $derived(v.noStorage ? 0 : enabled.filter((s) => isLate(s) && s.lastOk).length);
    const robbedN = $derived(v.noStorage ? 0 : enabled.filter(voided).length);
    const bareN = $derived(v.noStorage ? 0 : enabled.filter((s) => bare(s) && !s.vanished).length);
    const emptiedN = $derived(enabled.filter((s) => bare(s) && s.deleted && !s.vanished).length);
    const behind = $derived(v.noStorage ? [] : enabled.filter(isBehind));
    // Those in damaged storage, the archived ones too, and that storage.
    const hurt = $derived(sources.filter((s) => flow.hurt(s).length));
    const damaged = $derived([...new Set(hurt.flatMap((s) => flow.hurt(s).map((c) => c.repo)))]);
    const unread = $derived(v.noStorage ? [] : enabled.filter(isUnread));
    const unseen = $derived([...new Set(unread.flatMap((s) => usable<Copy>(s.copies).filter((c) => c.unread).map((c) => c.repo)))]);
    // What can be done about it: plug a drive in, or back up what is late somewhere.
    const lateIn = $derived(behind.flatMap(flow.behind).filter((c) => c.tone && c.overdue));
    const drives = $derived([...new Set(lateIn.flatMap((c) => c.absent ?? []))]);
    // Or nothing, where whoever lent it has only stopped it. What is there can be as new as
    // any other backup.
    const halted = $derived(behind.length > 0 && behind.every((s) => flow.behind(s).every((c) => !c.tone || c.stopped)));

    // A switch shows the saved value, or the one just chosen while it is
    // being applied, and falls back to the saved one if the change is refused.
    let pending = $state<Record<string, boolean>>({});

    async function setEnabled(s: any, on: boolean) {
        pending[s.id] = on;
        try {
            const err = await App.SetSourceEnabled(s.id, on);
            if (err) m.host.toast(err, "bad");
            await m.reload();
        } finally {
            delete pending[s.id];
        }
    }

    type Pill = { text: string; cls: string; title?: string };
    function lastRun(s: any): Pill {
        if (flow.noArchive(s)) return { text: "archive lost", cls: "bad", title: flow.archiveGone(s) };
        if (flow.inDoubt(s)) return { text: s.archived ? "archived, damaged" : "damaged", cls: "bad", title: flow.mayNotCome(flow.hurt(s)) };
        if (s.lost && !s.lost.in.length) return { text: "archive gone", cls: "warn", title: flow.archiveGone(s) };
        if (s.archived) return { text: "archived", cls: "info", title: flow.comesFrom(s).length ? `Its files are in ${quoted(flow.comesFrom(s))}.` : undefined };
        if (!s.enabled) return { text: "paused", cls: "muted" };
        if (s.takenBack) return { text: "not backed up", cls: "bad", title: `${tookBack(s.copies)}, and the backups there are deleted.` };
        if (s.missing) {
            return { text: "folder missing", cls: "warn",
                title: `${(s.paths ?? []).join(", ")} is not on this disk. It is not backed up `
                    + "again until it is back. Restore it, or stop backing it up." };
        }
        if (s.neverRun) {
            return s.unread ? { text: "not known yet", cls: "muted",
                    title: "This PC has made no backup of it, and Spareshelf hasn't looked yet whether there is one in its storage." }
                : s.vanished ? { text: "no backup", cls: "bad", title: `Its backups are gone from storage, and ${NOT_HERE}.` }
                : s.deleted ? { text: "no backup", cls: "warn", title: `Its backups ${whyNone(s)}.` }
                : { text: "never run", cls: "warn" };
        }
        if (!s.lastOk) {
            return { text: "failed", cls: "bad",
                title: s.deleted ? `It has no backup. The ones it had ${whyNone(s)}.`
                    : s.lastSuccess === "never" ? "It has never been backed up successfully."
                    : s.lastSuccess ? `Last backed up ${s.lastSuccess}.` : undefined };
        }
        // The rest of the source backs up and the run is partial, which on its
        // own looks like a locked file. Say which folder is gone.
        if (s.missingPaths?.length) {
            return { text: "folder missing", cls: "warn",
                title: `${s.missingPaths.join(", ")} is not on this disk, so the newest backups are `
                    + "without it. The rest is still backed up. Plug the drive in, or add the folder where it is now." };
        }
        // Made its snapshot without some files: usually one held open, which
        // is then in no backup at all. Its message says which.
        if (s.partial) {
            return { text: s.skipped ? `${plural(s.skipped, "item")} left out` : "some left out", cls: "warn" };
        }
        return { text: s.lastRun, cls: s.overdue ? "warn" : "ok",
            title: s.overdue ? `Overdue: not backed up for longer than ${s.scheduleLabel || "its schedule"} allows.` : undefined };
    }

</script>

{#if v.error}
    <div class="banner bad"><svg class="ic" aria-hidden="true"><use href="#i-alert" /></svg><span>{reason(v.error)}</span></div>
{/if}

{#if !sources.length && v.error}
    <!-- An unreadable config is not an empty one: inviting someone to add
         folders over the top of it was the wrong next step. -->
    <Empty title="Your folders can't be read" hint="Until they can be, nothing is backed up. Press F5 to try again." />
{:else if !sources.length}
    <Empty title="No folders yet" hint="Add a folder, and Spareshelf backs it up on a schedule.">
        <button class="btn primary" type="button" onclick={() => flow.addFolder(m.host)}>
            <svg class="ic" aria-hidden="true"><use href="#i-sources" /></svg>Add folder
        </button>
    </Empty>
{:else}
    {#if v.noStorage || homeless.length || failingN || robbedN || missingN || bareN || overdueN || behind.length || hurt.length || unread.length}
        <ul class="infobars page-bars">
            {#if homeless.length}
                <li class="infobar bad">
                    <span class="ib-sev" aria-hidden="true"><svg class="ic"><use href="#i-x" /></svg></span>
                    <div class="ib-text"><strong>{homeless.length === 1 ? "1 folder is" : `${count(homeless.length)} folders are`} no longer backed up.</strong>
                        <span>{takers} took back {listed(taken.map((t) => `“${t}”`))}, and what was in {taken.length === 1 ? "it" : "them"} is deleted.
                            {v.noStorage ? "Add other storage" : `Remove ${taken.length === 1 ? "it" : "them"} in Settings`}, and {homeless.length === 1 ? "this folder is" : "these folders are"} backed up again.</span></div>
                    {#if v.noStorage}<button class="btn" type="button" onclick={() => m.host.go("storage")}>Add storage</button>
                    {:else}<button class="btn" type="button" onclick={() => m.host.go("settings")}>Open Settings</button>{/if}
                </li>
            {:else if v.noStorage}
                <li class="infobar warn">
                    <span class="ib-sev" aria-hidden="true"><svg class="ic"><use href="#i-alert" /></svg></span>
                    <div class="ib-text"><strong>No storage has been set up yet.</strong>
                        <span>These folders are backed up once there is somewhere to put them.</span></div>
                    <button class="btn" type="button" onclick={() => m.host.go("storage")}>Add storage</button>
                </li>
            {/if}
            {#if failingN}
                <li class="infobar bad">
                    <span class="ib-sev" aria-hidden="true"><svg class="ic"><use href="#i-x" /></svg></span>
                    <div class="ib-text"><strong>{failingN === 1 ? "1 folder failed when it last ran." : `${count(failingN)} folders failed when they last ran.`}</strong>
                        <span>{failingN === 1 ? "Its row says" : "Their rows say"} what went wrong.</span></div>
                </li>
            {/if}
            {#if robbedN}
                <li class="infobar bad">
                    <span class="ib-sev" aria-hidden="true"><svg class="ic"><use href="#i-x" /></svg></span>
                    <div class="ib-text"><strong>{robbedN === 1 ? "1 folder has" : `${count(robbedN)} folders have`} no backup any more.</strong>
                        <span>The ones {robbedN === 1 ? "it" : "they"} had are gone from storage, and {NOT_HERE}.</span></div>
                    {#if !bareN && !overdueN}<button class="btn" type="button" onclick={() => flow.runDueNow(m)}>Back up what's due</button>{/if}
                </li>
            {/if}
            {#if hurt.length}
                <li class="infobar bad">
                    <span class="ib-sev" aria-hidden="true"><svg class="ic"><use href="#i-x" /></svg></span>
                    <div class="ib-text"><strong>Some of what is stored in {quoted(damaged)} is damaged.</strong>
                        <span>{plural(hurt.length, "folder has a backup", "folders have backups")} there, and some of {hurt.length === 1 ? "its" : "their"} files may not come back.</span></div>
                    <button class="btn" type="button" onclick={() => m.host.go("settings")}>Open Settings</button>
                </li>
            {/if}
            {#if unread.length}
                <li class="infobar info">
                    <span class="ib-sev" aria-hidden="true"><svg class="ic"><use href="#i-alert" /></svg></span>
                    <div class="ib-text"><strong>It isn't known yet whether {unread.length === 1 ? "1 folder is" : `${count(unread.length)} folders are`} backed up.</strong>
                        <span>This PC has made no backup of {unread.length === 1 ? "it" : "them"}, and Spareshelf hasn't been able to look into {quoted(unseen)} yet.</span></div>
                </li>
            {/if}
            {#if missingN}
                <li class="infobar warn">
                    <span class="ib-sev" aria-hidden="true"><svg class="ic"><use href="#i-alert" /></svg></span>
                    <div class="ib-text"><strong>{missingN === 1 ? "1 folder isn't on this PC." : `${count(missingN)} folders aren't on this PC.`}</strong>
                        <span>Plug the drive in, or add the folder where it is now. Nothing new is backed up from {missingN === 1 ? "it" : "them"} until then.</span></div>
                </li>
            {/if}
            {#if bareN}
                <li class="infobar warn">
                    <span class="ib-sev" aria-hidden="true"><svg class="ic"><use href="#i-alert" /></svg></span>
                    <div class="ib-text"><strong>{bareN === 1 ? "1 folder has" : `${count(bareN)} folders have`} no backup{emptiedN ? "" : " yet"}.</strong>
                        {#if emptiedN}
                            <span>{emptiedN < bareN ? `The backups of ${count(emptiedN)}` : bareN === 1 ? "Its backups" : "Their backups"} were deleted from storage.</span>
                        {/if}</div>
                    <!-- One button for one act: the bar below offers it too. -->
                    {#if !overdueN}<button class="btn" type="button" onclick={() => flow.runDueNow(m)}>Back up what's due</button>{/if}
                </li>
            {/if}
            {#if overdueN}
                <li class="infobar warn">
                    <span class="ib-sev" aria-hidden="true"><svg class="ic"><use href="#i-alert" /></svg></span>
                    <div class="ib-text"><strong>{overdueN === 1 ? "1 folder is behind schedule." : `${count(overdueN)} folders are behind schedule.`}</strong>
                        <span>{overdueN === 1 ? "It hasn't" : "None of them has"} backed up as often as {overdueN === 1 ? "its" : "their"} schedule asks.</span></div>
                    <button class="btn" type="button" onclick={() => flow.runDueNow(m)}>Back up what's due</button>
                </li>
            {/if}
            {#if halted}
                <li class="infobar warn">
                    <span class="ib-sev" aria-hidden="true"><svg class="ic"><use href="#i-alert" /></svg></span>
                    <div class="ib-text"><strong>{behind.length === 1 ? "1 folder isn't" : `${count(behind.length)} folders aren't`} backed up everywhere any more.</strong>
                        <span>{behind.length === 1 ? "Its row says" : "Their rows say"} who has stopped which storage. What is in it already stays there.</span></div>
                </li>
            {:else if behind.length}
                <li class="infobar warn">
                    <span class="ib-sev" aria-hidden="true"><svg class="ic"><use href="#i-alert" /></svg></span>
                    <div class="ib-text"><strong>{behind.length === 1 ? "1 folder isn't" : `${count(behind.length)} folders aren't`} up to date everywhere.</strong>
                        <span>{behind.length === 1 ? "Its row says where, and it has" : "Their rows say where, and each has"} a newer backup in other storage.{drives.length
                            ? ` Plug ${listed(drives)} in, and ${behind.length === 1 ? "it is" : "they are"} backed up there again.` : ""}</span></div>
                    {#if !overdueN && !bareN && !robbedN && lateIn.some((c) => !c.absent)}
                        <button class="btn" type="button" onclick={() => flow.runDueNow(m)}>Back up what's due</button>
                    {/if}
                </li>
            {/if}
        </ul>
    {/if}

    <div class="toolbar" role="search">
        <label class="tb-filter">
            <svg class="ic" aria-hidden="true"><use href="#i-search" /></svg>
            <input class="filter" type="search" placeholder="Filter by name, path or tag" aria-label="Filter folders"
                autocomplete="off" spellcheck="false" data-keep="src-filter" bind:value={m.filter} />
        </label>
        {#if categories.length > 1}
            <select class="tb-select" aria-label="Category" bind:value={m.category}>
                <option value="">Every category</option>
                {#each categories as [id, name] (id)}<option value={id}>{name}</option>{/each}
            </select>
        {/if}
        <select class="tb-select" aria-label="Order" bind:value={m.order}>
            <option value="attention">Needs attention first</option>
            <option value="name">By name</option>
            <option value="category">By category</option>
        </select>
        <span class="tb-count" aria-live="polite">{shown.length === sources.length ? plural(sources.length, "folder") : ofTotal(shown.length, sources.length, "folder")}</span>
    </div>

    {#if !shown.length}
        <Empty title="No folder matches that" hint="Clear the filter, or pick every category, to see them all." />
    {:else}
    <VirtualTable items={shown} key={(s) => s.id} columns={5} estimate={76} class="list fixed rows">
        {#snippet head()}
            <tr>
                <th class="c-toggle"><span class="visually-hidden">On schedule</span></th>
                <th>Folder</th>
                <th class="c-sched">Schedule</th>
                <th class="c-status">Last backup</th>
                <th class="c-act"><span class="visually-hidden">Actions</span></th>
            </tr>
        {/snippet}
        {#snippet row(s)}
            {const pill = $derived(lastRun(s))}
            {const detail = $derived(s.paths?.join("  ·  ") ?? "")}
            {const behindIn = $derived([...flow.behind(s), ...flow.swept(s)])}
            <!-- Of one that is behind there as well, its line says both. -->
            {const hurtIn = $derived(flow.hurt(s).filter((h) => !behindIn.some((c) => c.repo === h.repo)))}
            <td>
                <Switch hideLabel label="Back up {s.name} on schedule"
                    title={s.archived ? `Archived — once it is restored, it ${s.enabled ? "runs on schedule again" : "stays paused"}`
                        : s.enabled ? "Enabled — runs on schedule" : "Paused — skipped by scheduled runs"}
                    bind:checked={() => pending[s.id] ?? !!s.enabled, (on) => setEnabled(s, on)} />
            </td>
            <td>
                <!-- A truncated name needs its full text somewhere: "… Digital
                     Deluxe Edition" and the base game otherwise look identical. -->
                <button class="name name-link" type="button" title="Open {s.name}: its versions, and getting files back"
                    onclick={() => m.host.openFolder(s.id, s.name)}>{s.name}</button>
                {#if s.paths?.length === 1}<MidPath path={s.paths[0]} />
                {:else if detail}<div class="path" title={detail}>{detail}</div>{/if}
                <div class="cat-line">
                    <span class="cat-words">
                        <span class="cat-dot" style:background={s.catColour || "var(--text-3)"}></span>
                        <!-- Where it goes, for one that doesn't go where its category does. -->
                        <span>{s.catName || s.category || "No category"}{s.priority && s.priority !== "normal" ? `, ${s.priority}` : ""}{
                            s.ownStorage && !s.archived && !s.takenBack ? `, to ${named(usable(s.copies))}` : ""}</span>
                    </span>
                    {#each s.tags ?? [] as t (t)}<span class="tag">{t}</span>{/each}
                </div>
                {#if s.ageOut}<div class="sub-line">{s.ageOut}</div>{/if}
                <!-- Which folder is gone was only in the pill's tooltip. -->
                {#if (s.missing ? s.paths : s.missingPaths)?.length && !s.archived}
                    <div class="sub-line warn-line">Not on this disk: {(s.missing ? s.paths : s.missingPaths).join(", ")}</div>
                {/if}
                {#if s.takenBack && !s.archived}
                    <div class="sub-line warn-line">{tookBack(s.copies)}, and the backups there are deleted.</div>
                {/if}
                <!-- "failed" on its own sent people to Activity to find out why. -->
                {#if s.lastError && !s.archived && !s.takenBack && (!s.lastOk || (s.partial && !s.missingPaths?.length))}<ErrorLine text={s.lastError} />{/if}
                <!-- Everything else in the row is of its best backup. -->
                {#each behindIn as c (c.repo)}
                    <div class={["sub-line", c.tone && "warn-line"]}>“{c.repo}”: {c.text}</div>
                    {#if c.tone === "bad" && c.lastError && !c.stopped}<ErrorLine text={c.lastError} />{/if}
                {/each}
                {#if hurtIn.length}<div class="sub-line warn-line">{flow.mayNotCome(hurtIn)}</div>{/if}
                {#if s.lost}<div class="sub-line warn-line">{flow.archiveGone(s)}</div>{/if}
                {#if flow.atRisk(s)}<div class="sub-line warn-line">{flow.atRisk(s)}</div>{/if}
                {#if isInUse(s)}
                    <div class="sub-line warn-line">There are files in it on this PC as well, and nothing backs those up while it is archived.</div>
                {/if}
            </td>
            <td>
                <button class="linkish" type="button" title="Click to change how often this runs"
                    aria-label="Schedule for {s.name}: {s.scheduleLabel || 'manual'}{s.inherits ? ', from its category' : ''}. Change it"
                    onclick={() => flow.changeSchedule(m, s)}>{s.scheduleLabel || "manual"}</button>
                <!-- Says where the schedule comes from: a change to the
                     category moves this row, and one set here does not. -->
                {#if s.inherits}<div class="sub-line">from {s.catName || "its category"}</div>{/if}
                <!-- "Never backed up" is why it is due, and more than is known of one like that. -->
                {#if s.enabled && s.nextRun}<div class="sub-line">{!s.dueNow ? s.nextRun : isUnread(s) ? "due now" : s.dueReason}</div>{/if}
            </td>
            <td>
                <span class={["pill", pill.cls]} title={pill.title}>{pill.text}</span>
                <!-- When the last run did not work, how long the source has
                     gone unprotected is the figure that matters, and it was
                     not on the screen. -->
                {#if s.takenBack}
                    <!-- Its line says so, and nothing from before that counts. -->
                {:else if s.lastSuccess && !s.archived && s.enabled && !s.lastOk}
                    <div class="sub-line">{s.lastSuccess !== "never" ? `last backed up ${s.lastSuccess}` : s.deleted ? "no backup" : "never backed up"}</div>
                {:else if isLate(s) && !s.archived && s.enabled && !v.noStorage}
                    <div class="sub-line">overdue</div>
                {/if}
            </td>
            <td>
                <div class="row-actions">
                    <!-- An archived source has no local files, so backing it up
                         is not a slow action that fails: it has no meaning.
                         Restoring it takes the inline slot instead. -->
                    {#if s.archived}
                        {const none = $derived(flow.noArchive(s))}
                        <button class="btn sm primary" type="button" aria-disabled={none}
                            title={none ? "Nothing is left in storage to bring back"
                                : `Archived ${s.archivedAt}. Bring the files back to ${s.paths?.[0] ?? "their folder"}`}
                            aria-label="Restore {s.name}"
                            onclick={() => flow.restoreArchived(m, s)}>Restore</button>
                    {:else}
                        {const off = $derived(flow.cannotBackUp(m, s))}
                        <!-- Not disabled: a disabled button cannot be focused, so
                             why it was off could only be hovered. It says why
                             when pressed instead. -->
                        <button class="btn sm primary" type="button" aria-disabled={!!off}
                            title={off || "Back it up now"}
                            aria-label="Back up {s.name}"
                            onclick={() => flow.backUp(m, s)}>Back up</button>
                    {/if}
                    <RowMenu items={flow.menu(m, s)} label="More actions for {s.name}" />
                </div>
            </td>
        {/snippet}
    </VirtualTable>
    {/if}
{/if}

<style>
    .page-bars { margin-bottom: 16px; }
    .name-link {
        display: block; max-width: 100%; padding: 0; border: 0; background: none; text-align: left;
        font: inherit; color: inherit; cursor: pointer;
    }
    .name-link:hover { color: var(--accent); text-decoration: underline; text-underline-offset: 3px; }
    .cat-line {
        display: flex; flex-wrap: wrap; align-items: center; gap: 4px 6px; margin-top: 4px;
        font-size: 12px; color: var(--text-2);
    }
    /* One item of that line, so that a long one wraps beside its dot and not under it. */
    .cat-words { display: flex; align-items: baseline; gap: 6px; min-width: 0; max-width: 100%; }
    .cat-words > span:last-child { min-width: 0; overflow-wrap: anywhere; }
    .cat-line .tag { margin: 0; }
    .visually-hidden {
        position: absolute;
        width: 1px;
        height: 1px;
        overflow: hidden;
        clip-path: inset(50%);
        white-space: nowrap;
    }
</style>
