<!--
  How many copies there are of every folder and where they are, and the one thing that would
  make it safer. Nothing in here is coloured: a folder with two copies is no fault, and what
  is one stands above, under what needs attention.
-->
<script lang="ts">
    import { count, plural } from "../../format";
    import { advice, type Host, key, named, type Row, where, whose } from "./copies";

    let { rows, room, host }: { rows: Row[]; room: Map<string, number>; host: Host } = $props();

    // What can't be replaced comes first, and of that what has the fewest copies, so what is
    // past these is what matters least.
    const SHOWN = 5;
    let all = $state(false);
    const shown = $derived(all ? rows : rows.slice(0, SHOWN));
    const better = $derived(advice(rows, room, host));
</script>

{#snippet icon(name: string)}
    <svg class="ic" aria-hidden="true"><use href="#i-{name}" /></svg>
{/snippet}

<ul class="srows">
    {#each shown as r (key(r))}
        <li class="srow">
            <span class="srow-icon">{@render icon(r.archived ? "snapshots" : "copy")}</span>
            <span class="srow-text">
                <span class="srow-name" title={named(r.folders, 50)}>{whose(r, rows)}</span>
                <small>{where(r)}</small>
            </span>
            <span class="srow-side">{plural(r.count, "copy", "copies")}</span>
        </li>
    {/each}
    {#if better}
        {const { title, text, act } = $derived(better)}
        <li class="srow">
            <span class="srow-icon">{@render icon("shield")}</span>
            <span class="srow-text">
                <span>{title}</span>
                <small>{text}</small>
            </span>
            {#if act}<span class="srow-side"><button class="btn" type="button" onclick={act.run}>{act.label}</button></span>{/if}
        </li>
    {/if}
</ul>
{#if rows.length > SHOWN}
    <button class="linkbtn below" type="button" aria-expanded={all} onclick={() => (all = !all)}>
        {all ? "Show fewer" : `Show ${count(rows.length - SHOWN)} more`}</button>
{/if}

<style>
    .below { margin-top: 8px; font-size: 13px; font-weight: 400; }
</style>
