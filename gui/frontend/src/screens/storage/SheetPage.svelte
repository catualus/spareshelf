<!-- The recovery sheet of storage there has been for a while, on a page of its own. -->
<script lang="ts">
    import Icon from "../../ui/Icon.svelte";
    import type { SheetHost } from "./mount";
    import Sheet from "./Sheet.svelte";

    let { name, sheet, host }: { name: string; sheet: any; host: SheetHost } = $props();

    let kept = $state(false);
</script>

<div class="settings-grid">
    <section class="group" aria-labelledby="sh-name">
        <div class="group-head">
            <h2 id="sh-name">{name}</h2>
            <p>
                With this page you get the backups in {name} back when this PC is lost or broken. Whoever has it can read
                them, so keep it where only you can get at it.
            </p>
        </div>
        {#if sheet?.error}
            <div class="infobar bad" role="alert">
                <span class="ib-sev" aria-hidden="true"><Icon name="x" /></span>
                <div class="ib-text"><strong>There is no sheet to show.</strong> <span>{sheet.error}</span></div>
                <button class="btn" type="button" onclick={() => host.go("settings")}>Open Settings</button>
            </div>
        {:else}
            <Sheet {name} {sheet} amiss={sheet.amiss} bind:kept toast={host.toast} />
            <div class="acts">
                <button class={["btn", kept && "primary"]} type="button" onclick={host.back}>Done</button>
            </div>
        {/if}
    </section>
</div>

<style>
    h2 {
        font: 600 20px/28px "Segoe UI Variable Display", "Segoe UI", system-ui, sans-serif;
        overflow-wrap: anywhere;
    }
    .group-head p {
        margin: 4px 0 0;
        max-width: 76ch;
        color: var(--text-2);
        overflow-wrap: anywhere;
    }
    .acts {
        padding-top: 12px;
    }
</style>
