<!-- The Sources screen's header buttons, on the screen's shared model. -->
<script lang="ts">
    import { voided } from "../../where";
    import * as flow from "./flows";
    import { bare, type SourcesModel } from "./model.svelte";

    let { m }: { m: SourcesModel } = $props();

    const list = $derived((m.data?.sources ?? []) as any[]);
    const due = $derived(list.filter((s) => s.dueNow).length);
    // When folders are behind or without a backup, the bar over the list
    // offers this; two buttons for one act read as two different acts.
    const behind = $derived(list.some((s) => s.enabled && !s.archived && (bare(s) || voided(s) || (s.overdue && (s.missing || s.lastOk))
        || flow.behind(s).some((c) => c.tone && c.overdue && !c.absent))));
</script>

{#if due && !behind}
    <button class="btn" type="button" onclick={() => flow.runDueNow(m)}
        title={due === 1
            ? "Back up the folder that is due now, without waiting for its turn"
            : `Back up all ${due} folders that are due now, without waiting for their turn`}>
        <svg class="ic" aria-hidden="true"><use href="#i-refresh" /></svg>Back up {due} due
    </button>
{/if}
<button class="btn primary" type="button" onclick={() => flow.addFolder(m.host)}>
    <svg class="ic" aria-hidden="true"><use href="#i-sources" /></svg>Add folder
</button>
