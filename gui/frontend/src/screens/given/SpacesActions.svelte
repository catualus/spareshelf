<!-- The header buttons of the spaces that others were given, on the page's shared model. -->
<script lang="ts">
    import Icon from "../../ui/Icon.svelte";
    import * as flow from "./flows";
    import type { GivenModel } from "./model.svelte";

    let { m }: { m: GivenModel } = $props();

    const looking = $derived(m.looking.size > 0);
</script>

{#if m.list.length}
    <button class="btn" type="button" aria-disabled={looking} onclick={() => { if (!looking) m.look(true); }}
        title="Look into every space now, and see what is in each">
        <Icon name="refresh" />{looking ? "Looking…" : "Look again"}
    </button>
    {#if m.canGive.length}
        <button class="btn primary" type="button" onclick={() => flow.give(m)}><Icon name="person" />Give someone space</button>
    {/if}
{/if}
