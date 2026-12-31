<!-- The Files header: the two things done with a selection, where every
     other screen keeps its actions. -->
<script lang="ts">
    import Icon from "../../ui/Icon.svelte";
    import type { FilesModel } from "./model.svelte";

    let { m }: { m: FilesModel } = $props();
</script>

<button class="btn" type="button" disabled={!m.sel.size} onclick={() => m.saveSelection()}
    title="Restore the selection into a folder you choose, leaving the originals alone">
    <Icon name="download" />Save a copy…
</button>
<button class="btn primary" type="button" disabled={!m.sel.size} onclick={() => m.restoreSelection()}
    title="Put the selection back where it was backed up from">
    <Icon name="putback" />Restore
</button>
