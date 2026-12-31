<!-- The Dashboard header: "Updating…" while fresher figures are on the way,
     and Refresh. -->
<script lang="ts">
    let { loading, onrefresh }: { loading: boolean; onrefresh: () => void } = $props();
</script>

{#if loading}
    <span class="chip-refresh"><span class="chip-dot"></span><span>Updating…</span></span>
{/if}
<button class="btn" type="button" onclick={onrefresh}>
    <svg class="ic" aria-hidden="true"><use href="#i-refresh" /></svg>Refresh
</button>
