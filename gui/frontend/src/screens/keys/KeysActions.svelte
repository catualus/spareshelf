<!-- The Keys screen's header button. It shares the screen's model, so it is
     disabled while an operation runs, like every button in the body. -->
<script lang="ts">
    import * as flow from "./flows";
    import type { KeysModel } from "./model.svelte";

    let { m }: { m: KeysModel } = $props();
</script>

{#if !m.data?.error}
    <button class="btn" type="button" disabled={!!m.busy} onclick={() => flow.restore(m)}>
        <svg class="ic" aria-hidden="true"><use href="#i-putback" /></svg>Restore…
    </button>
{/if}
