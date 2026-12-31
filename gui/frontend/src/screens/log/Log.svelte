<!--
  The newest part of spareshelf.log. Activity says what ran; the log says what
  the scheduler decided and why something failed.
-->
<script lang="ts">
    import Empty from "../../ui/Empty.svelte";
    import Icon from "../../ui/Icon.svelte";
    import type { LogModel } from "./model.svelte";

    let { m }: { m: LogModel } = $props();
</script>

{#if m.data.error}
    <div class="banner bad">
        <Icon name="alert" />
        <span class="log-error">Could not read {m.data.path}: {m.data.error}</span>
    </div>
{:else}
    <div class="hint log-path" title={m.data.path}>{m.data.path}</div>
    {#if m.lines.length}
        <!-- A tab stop so the keyboard can scroll it: it scrolls on its own,
             inside the page. -->
        <!-- svelte-ignore a11y_no_noninteractive_tabindex -->
        <pre class="fx-pre log-pre" tabindex="0" role="region" aria-label="Log, newest line first">{m.lines.join("\n")}</pre>
    {:else}
        <Empty title="The log is empty" hint="Spareshelf writes here as the scheduler runs and jobs finish." />
    {/if}
{/if}

<style>
    .log-path,
    .log-error {
        overflow-wrap: anywhere;
        min-width: 0;
    }
    .log-pre:focus-visible {
        outline: 2px solid var(--accent);
        outline-offset: 2px;
    }
</style>
