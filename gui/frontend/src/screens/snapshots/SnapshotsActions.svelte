<!-- The Snapshots header: the filter, and "Updating…" while a fresher
     listing is being fetched. -->
<script lang="ts">
    import type { SnapshotsModel } from "./model.svelte";

    let { m }: { m: SnapshotsModel } = $props();
</script>

{#if m.data?.loading}
    <span class="chip-refresh"><span class="chip-dot"></span><span>Updating…</span></span>
{/if}
{#if m.data?.snapshots?.length}
    <!-- A snapshot list grows without bound, and the reason you open it is
         almost always "the version of this one thing, from around then".
         data-keep lets the router put focus and the caret back after a
         refresh replaces the screen. -->
    <input class="filter" type="search" placeholder="Filter by name, path or ID…"
        aria-label="Filter backups" autocomplete="off" spellcheck="false"
        data-keep="snap-filter" bind:value={m.filter} />
{/if}
