<!--
  An empty state: what is missing, what to do about it, and optionally the
  button that does it.
-->
<script lang="ts">
    import type { Snippet } from "svelte";

    let { title, hint = "", centered = false, children }: {
        title: string;
        hint?: string;
        centered?: boolean;
        children?: Snippet;
    } = $props();
</script>

<div class={["empty", centered && "centered"]}>
    <svg class="ic" aria-hidden="true"><use href="#i-empty" /></svg>
    <div class="empty-title">{title}</div>
    {#if hint}<div class="empty-hint">{hint}</div>{/if}
    {@render children?.()}
</div>
