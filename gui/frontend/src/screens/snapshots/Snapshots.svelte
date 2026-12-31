<!--
  The Snapshots screen: every backup in every repository, newest first,
  filtered from the header. The table is a VirtualTable, since the list grows
  without bound.
-->
<script lang="ts">
    import { App } from "../../../bindings/github.com/catualus/spareshelf/gui";
    import { stamp } from "../../dom";
    import { unplugged } from "../../where";
    import Empty from "../../ui/Empty.svelte";
    import VirtualTable from "../../ui/VirtualTable.svelte";
    import type { SnapshotsModel } from "./model.svelte";

    let { m }: { m: SnapshotsModel } = $props();

    const snaps = $derived<any[]>(m.data?.snapshots ?? []);
    const unread = $derived<any[]>(m.data?.errors ?? []);
    // Nothing is wrong with a drive that is in a drawer.
    const errors = $derived(unread.filter((e) => !e.unplugged));
    const away = $derived([true, false].map((kept) =>
        unplugged(unread.filter((e) => e.unplugged && !!e.kept === kept).map((e) => e.repo), kept)).filter(Boolean).join(" "));

    // Tags Spareshelf files snapshots under, as opposed to ones you gave a source.
    const internal = (tag: string) => /^(source|appid)=/.test(tag) || tag === "gamedata" || tag === "tier-a";

    // Each snapshot's text to match, made once per listing rather than once
    // per keystroke.
    const haystacks = $derived(new Map(snaps.map((s) =>
        [s, [s.label, s.id, s.repo, ...(s.tags ?? []), ...(s.paths ?? [])].join(" ").toLowerCase()])));
    const shown = $derived.by(() => {
        const needle = m.filter.trim().toLowerCase();
        return needle ? snaps.filter((s) => haystacks.get(s)!.includes(needle)) : snaps;
    });

    // Putting a snapshot back where it came from goes through the same
    // comparison with what is on disk as restoring from Files: what comes
    // back, what already matches, what differs and how much of that changed
    // since, and a choice about those. It used to replace them on the
    // strength of a warning that measured nothing. Into a folder changes
    // nothing that is there, so it needs no comparison.
    async function restore(s: any) {
        const name = s.label || (s.paths ?? []).join(", ") || s.id;
        const where = await m.host.askChoice(
            `Restore ${name}?`,
            `Taken ${s.when} (${s.ago}), and kept in “${s.repo}”.`,
            [
                { value: "original", label: "Back where it came from",
                    hint: "compared with what is there first; nothing on disk is deleted" },
                { value: "folder", label: "Into a folder you choose", hint: "leaves the current files alone" },
            ],
            "");
        if (where === null) return;
        if (where === "original") {
            await m.host.restoreSnapshot(s.repo, s.id, name, s.when);
            return;
        }
        const err = await App.StartRestore(s.repo, s.id);
        if (err) { m.host.toast(err, "bad"); return; }
        await m.host.showJob();
    }
</script>

<!-- A repository that could not be read is not an empty one. Without these,
     storage being offline, a missing password or a timeout all read as
     "No backups yet". -->
{#each errors as e, i (e.repo + i)}
    <div class="banner bad">
        <svg class="ic" aria-hidden="true"><use href="#i-alert" /></svg>
        <span>{!e.repo ? e.error : e.kept
            ? `“${e.repo}” can't be read right now, so what is listed of it is what it had the last time. ${e.error}`
            : `“${e.repo}” can't be read right now, so its backups are missing here. ${e.error}`}</span>
    </div>
{/each}
{#if away && snaps.length}
    <div class="infobar away">
        <span class="ib-sev" aria-hidden="true"><svg class="ic"><use href="#i-alert" /></svg></span>
        <div class="ib-text">{away}</div>
    </div>
{/if}

{#if !snaps.length}
    {#if errors.length}
        <Empty title="Could not list the backups"
            hint="Nothing could be read from your storage, so this says nothing about what it holds. Press F5 to try again." />
    {:else if away}
        <Empty title="No backups to list just now" hint={away} />
    {:else}
        <Empty title="No backups yet" hint="Every backup of every folder is listed here, once the first one is done." />
    {/if}
{:else if !shown.length}
    <Empty title="Nothing matches that" hint="Clear the filter to see every backup." />
{:else}
    <!-- Led by what each snapshot is a backup of, not by its ID and the
         internal tags it is filed under, which say the same thing in the
         storage format's own words. -->
    <VirtualTable items={shown} key={(s) => s.repo + "/" + s.id} columns={4} estimate={72} class="list fixed rows">
        {#snippet head()}
            <tr>
                <th>Backup of</th>
                <th class="c-when">Taken</th>
                <th>Contents</th>
                <th class="c-act"><span class="visually-hidden">Actions</span></th>
            </tr>
        {/snippet}
        {#snippet row(s)}
            {const tags = $derived((s.tags ?? []).filter((t: string) => !internal(t)).map((t: string) => (t === "archive" ? "archived" : t)))}
            {const detail = $derived(`${s.id} · ${s.repo}`)}
            {const contents = $derived((s.paths ?? []).join("  ·  "))}
            <td>
                <div class="name" title={s.label || s.id}>{s.label || s.id}</div>
                <div class="path" title={detail}>{detail}</div>
                {#if tags.length}
                    <div class="tags-row">{#each tags as t (t)}<span class="tag">{t}</span>{/each}</div>
                {/if}
            </td>
            <td>
                <div>{s.unix ? stamp(s.unix * 1000) : s.when}</div>
                <div class="sub-line">{s.ago}</div>
            </td>
            <td class="path" title={contents}>{contents}</td>
            <td>
                <div class="row-actions">
                    <!-- Looking comes before restoring: it is both the commoner
                         intention and the one that changes nothing. -->
                    <button class="btn sm" type="button" title="Look inside this backup without restoring it"
                        aria-label="Browse {s.label || s.id}"
                        onclick={() => m.host.browseSnapshot(s.repo, s.id)}>
                        <svg class="ic" aria-hidden="true"><use href="#i-folder" /></svg>Browse
                    </button>
                    <button class="btn sm" type="button" title="Bring this backup's files back"
                        aria-label="Restore {s.label || s.id}"
                        onclick={() => restore(s)}>Restore</button>
                </div>
            </td>
        {/snippet}
    </VirtualTable>
{/if}

<style>
    .away { margin-bottom: 16px; }
    .visually-hidden {
        position: absolute;
        width: 1px;
        height: 1px;
        overflow: hidden;
        clip-path: inset(50%);
        white-space: nowrap;
    }
</style>
