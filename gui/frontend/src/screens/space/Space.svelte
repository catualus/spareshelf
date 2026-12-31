<!--
  Free up space: every folder that could leave this PC, biggest first, with
  what it would free. Archiving backs a folder up once more, then deletes the
  local copy; "Bring it back" restores it from that last backup.
-->
<script lang="ts">
    import { human } from "../../dom";
    import { listed, plural, reason, sentence } from "../../format";
    import { type Copy, named, plugIn, quoted, usable } from "../../where";
    import Empty from "../../ui/Empty.svelte";
    import ErrorLine from "../../ui/ErrorLine.svelte";
    import MidPath from "../../ui/MidPath.svelte";
    import * as flow from "../sources/flows";
    import type { SourcesModel } from "../sources/model.svelte";

    let { m }: { m: SourcesModel } = $props();

    const all = $derived<any[]>(m.data?.sources ?? []);
    // Sized from the last backup that finished, so a folder never backed up
    // has no figure yet. It is still offered, after the ones that have one.
    // A folder that isn't on this PC has nothing here to free.
    const free = $derived(all.filter((s) => !s.archived && s.canArchive && !s.missing)
        .toSorted((a, b) => (b.bytes ?? 0) - (a.bytes ?? 0) || a.name.localeCompare(b.name)));
    const archived = $derived(all.filter((s) => s.archived)
        .toSorted((a, b) => a.name.localeCompare(b.name)));
    // What can't be freed, and why. A folder whose backups are on its own drive
    // was only left out, under "Every folder is already archived".
    const staying = $derived(m.data?.noStorage ? [] : all.filter((s) => !s.archived && (s.missing || !s.canArchive))
        .toSorted((a, b) => a.name.localeCompare(b.name)));
    const why = (s: any) => s.missing ? "It isn't on this PC, so there is nothing here to free."
        : `${sentence(s.blocker || "it can't be archived")}.`;
    const total = $derived(free.reduce((n, s) => n + (s.bytes ?? 0), 0));
    // The last run made no backup if it failed: what counts here is the last
    // one that did.
    const backedUp = (s: any) => {
        const last = s.lastOk ? s.lastRun : s.lastSuccess === "never" ? "" : s.lastSuccess;
        return last ? `last backed up ${last}` : s.unread ? "not known yet whether there is a backup" : s.deleted ? "no backup" : "never backed up";
    };
    // A critical folder can be archived too, but it is the one you'd want on
    // hand if the storage didn't answer, so the row says so. And it says whose
    // storage it is, where it would only be in somebody else's, and which drive
    // it takes: nothing is deleted here before all of them have it.
    const mind = (s: any) => {
        const to = usable<Copy>(s.copies), critical = s.priority === "critical", drive = plugIn(to);
        const owners = to.every((c) => c.lentBy) ? listed([...new Set(to.map((c) => c.lentBy!))]) : "";
        return [
            to.length && (critical || owners)
                ? `${critical ? "It's marked critical, and once" : "Once"} archived it is only in ${named(to)}${
                    owners ? `, which belong${to.length === 1 ? "s" : ""} to ${owners}` : ""}.`
                : "",
            drive && `${drive}.`,
        ].filter(Boolean).join(" ");
    };

    // Biggest first means the top of the list is what matters; past that,
    // thousands of rows would only slow the page down.
    const SHOWN = 50;
    let more = $state(false);
    let moreStaying = $state(false);
    const shown = $derived(more ? free : free.slice(0, SHOWN));
    const stayingShown = $derived(moreStaying ? staying : staying.slice(0, SHOWN));

    let busy = $state("");
    async function archive(s: any) {
        busy = s.id;
        try {
            if (await m.host.confirmArchive(s.id, s.name)) await m.reload();
        } finally {
            busy = "";
        }
    }
</script>

{#snippet icon(name: string)}
    <svg class="ic" aria-hidden="true"><use href="#i-{name}" /></svg>
{/snippet}

{#if !all.length && m.data?.error}
    <Empty title="Your folders can't be read" hint={`${reason(m.data.error)} Until they can be, nothing is backed up. Press F5 to try again.`} />
{:else if !all.length}
    <Empty title="No folders yet"
        hint="Add a folder in Folders. Once it's backed up, you can free its space here and keep it only in your storage." />
{:else}
    <p class="lede">
        {#if m.data?.noStorage}
            Nothing can leave this PC before it is backed up, and there is nowhere to back it up to yet.
        {:else if total}
            Up to <strong>{human(total)}</strong> can leave this PC. An archived folder is backed up once more,
            then deleted here. Its files are then only in storage, and you can bring it back whenever you want.
        {:else if free.length}
            These folders haven't finished a backup yet, so how much they'd free isn't known.
            Archiving one backs it up first.
        {:else if staying.length}
            No folder can leave this PC right now. The reason is under each of them.
        {:else}
            Every folder is already archived.
        {/if}
    </p>
    {#if m.data?.noStorage}
        <button class="btn primary" type="button" onclick={() => m.host.go("storage")}>
            {@render icon("drive")}Add storage
        </button>
    {/if}

    {#if free.length}
        <h2 class="sec">On this PC</h2>
        <ul class="srows">
            {#each shown as s (s.id)}
                <li class="srow">
                    <span class="srow-icon">{@render icon("folder")}</span>
                    <span class="srow-text">
                        <button class="srow-name name-link" type="button" title={s.name}
                            onclick={() => m.host.openFolder(s.id, s.name)}>{s.name}</button>
                        {#each s.paths ?? [] as p (p)}<MidPath path={p} />{/each}
                        <small>
                            {s.files ? plural(s.files, "file") : "Size not known yet"}, {backedUp(s)}.
                            {mind(s)}
                        </small>
                        {#if s.lastError}<ErrorLine text={s.lastError} />{/if}
                    </span>
                    <span class="srow-side">
                        <button class="btn" type="button" disabled={busy === s.id}
                            aria-label="Free the space {s.name} uses{s.bytes ? `, ${human(s.bytes)}` : ''}"
                            onclick={() => archive(s)}>{s.bytes ? `Free ${human(s.bytes)}` : "Free the space"}</button>
                    </span>
                </li>
            {/each}
        </ul>
        {#if free.length > shown.length}
            <button class="btn more" type="button" onclick={() => (more = true)}>
                Show {plural(free.length - shown.length, "smaller folder")}
            </button>
        {/if}
    {/if}

    {#if staying.length}
        <h2 class="sec">Nothing to free</h2>
        <ul class="srows">
            {#each stayingShown as s (s.id)}
                <li class="srow">
                    <span class="srow-icon">{@render icon("folder")}</span>
                    <span class="srow-text">
                        <button class="srow-name name-link" type="button" title={s.name}
                            onclick={() => m.host.openFolder(s.id, s.name)}>{s.name}</button>
                        {#each s.paths ?? [] as p (p)}<MidPath path={p} />{/each}
                        <small>{why(s)}</small>
                    </span>
                </li>
            {/each}
        </ul>
        {#if staying.length > stayingShown.length}
            <button class="btn more" type="button" onclick={() => (moreStaying = true)}>
                Show {plural(staying.length - stayingShown.length, "more folder")}
            </button>
        {/if}
    {/if}

    {#if archived.length}
        <h2 class="sec">Only in storage</h2>
        <ul class="srows">
            {#each archived as s (s.id)}
                <li class="srow">
                    <span class="srow-icon">{@render icon("snapshots")}</span>
                    <span class="srow-text">
                        <button class="srow-name name-link" type="button" title={s.name}
                            onclick={() => m.host.openFolder(s.id, s.name)}>{s.name}</button>
                        {#each s.paths ?? [] as p (p)}<MidPath path={p} />{/each}
                        <small>{s.archivedAt ? `Archived ${s.archivedAt}` : "Archived"}{s.archivedIn?.length && !s.lost ? `, in ${quoted(s.archivedIn)}` : ""}{s.bytes ? `, ${human(s.bytes)}` : ""}.</small>
                        {#if s.lost}<small class="warn-line">{flow.archiveGone(s)}</small>{/if}
                        {#if flow.atRisk(s)}<small class="warn-line">{flow.atRisk(s)}</small>{/if}
                    </span>
                    <span class="srow-side">
                        <button class="btn" type="button" aria-disabled={flow.noArchive(s)}
                            onclick={() => flow.restoreArchived(m, s)}>Bring it back</button>
                    </span>
                </li>
            {/each}
        </ul>
    {/if}
{/if}

<style>
    .lede {
        margin: 0 0 20px;
        max-width: 70ch;
        color: var(--text-2);
        line-height: 1.55;
    }
    .lede strong {
        color: var(--text);
        font-weight: 600;
    }
    .sec {
        margin: 24px 0 8px;
        font-size: 14px;
        font-weight: 600;
    }
    small.warn-line {
        color: var(--warn);
    }
    .more {
        margin-top: 8px;
    }
    .name-link {
        all: unset;
        cursor: pointer;
        overflow-wrap: anywhere;
    }
    .name-link:hover {
        text-decoration: underline;
    }
    .name-link:focus-visible {
        outline: 2px solid var(--accent);
        outline-offset: 2px;
        border-radius: 2px;
    }
</style>
