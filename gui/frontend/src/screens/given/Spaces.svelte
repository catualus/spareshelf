<!--
  The spaces that others were given of this PC's storage: who uses how much, and what
  can be done about it. What they store there changes without this PC having a part in
  it, so Spareshelf looks into each while the page is up.
-->
<script lang="ts">
    import { human } from "../../dom";
    import { count, plural } from "../../format";
    import Empty from "../../ui/Empty.svelte";
    import Icon from "../../ui/Icon.svelte";
    import * as flow from "./flows";
    import { lost, type GivenModel, type Space } from "./model.svelte";
    import SpaceRow from "./SpaceRow.svelte";

    let { m }: { m: GivenModel } = $props();

    // One group for each storage, in the order somebody first got a part of it.
    const groups = $derived.by(() => {
        const by = new Map<string, Space[]>();
        for (const v of m.list) by.set(v.storage, [...(by.get(v.storage) ?? []), v]);
        return [...by].map(([name, spaces]) => ({ name, spaces, sum: sum(spaces) }));
    });

    // What was taken back is nobody's any more. While one of the rest was never looked
    // into, or not all of it could be counted, there is no telling how much is used in all.
    function sum(spaces: Space[]): string {
        const theirs = spaces.filter((v) => v.state !== "back" && !lost(v));
        if (theirs.length < 2) return "";
        const given = human(theirs.reduce((n, v) => n + v.limitBytes, 0));
        if (theirs.some((v) => !v.seen || v.use.part)) return `You gave ${given} of it away`;
        return `${human(theirs.reduce((n, v) => n + v.used, 0))} in use, of the ${given} you gave away`;
    }
</script>

{#if m.error}
    <div class="infobar bad" role="alert">
        <span class="ib-sev" aria-hidden="true"><Icon name="x" /></span>
        <div class="ib-text"><strong>The list could not be read.</strong> {m.error}</div>
    </div>
{:else if !m.list.length}
    <Empty centered title="Nobody has a part of your storage"
        hint={m.canGive.length ? "You can give somebody a part of it. They back up into it from their own PC, and it stays your storage."
            : "Add storage first. Then you can give somebody a part of it for their backups."}>
        {#if m.canGive.length}
            <button class="btn primary" type="button" onclick={() => flow.give(m)}>Give someone space</button>
        {:else}
            <button class="btn primary" type="button" onclick={() => m.host.go("storage")}>Add storage</button>
        {/if}
    </Empty>
{:else}
    <p class="lede">
        What others have of your storage. You see how much they keep in it and when they last backed up, and never what it is.
    </p>
    {#each groups as g (g.name)}
        <section aria-label={g.name}>
            <div class="head">
                <h2>{g.name}</h2>
                {#if g.sum}<span>{g.sum}</span>{/if}
            </div>
            <ul class="srows">
                {#each g.spaces as v (v.id)}<SpaceRow {m} {v} />{/each}
            </ul>
        </section>
    {/each}
    <p class="sr-only" role="status">
        {#if m.looking.size}Looking into {plural(m.looking.size, "space")}.{:else}{count(m.list.length)} on the list.{/if}
    </p>
{/if}

<style>
    .lede {
        margin: 0;
        max-width: 76ch;
        color: var(--text-2);
    }
    section {
        margin-top: 24px;
    }
    .head {
        display: flex;
        flex-wrap: wrap;
        align-items: baseline;
        gap: 2px 12px;
        margin-bottom: 8px;
        overflow-wrap: anywhere;
    }
    .head h2 {
        margin: 0;
        min-width: 0;
        font-size: 14px;
        font-weight: 600;
    }
    .head span {
        font-size: 12px;
        color: var(--text-2);
    }
</style>
