<!--
  The title bar, drawn in the page because the window is frameless. On
  Windows the three buttons are marked as non-client regions in style.css,
  so the OS handles the click itself, Snap Layouts included, and these click
  handlers are the fallback for a WebView2 too old to support that. The ids
  are what style.css marks the regions by.
-->
<script lang="ts">
    import { Window } from "@wailsio/runtime";
    import Icon from "../ui/Icon.svelte";

    let maxed = $state(false);

    // The glyph follows the real state, which changes through Snap Layouts
    // and the keyboard as well as through the button.
    async function sync() {
        try { maxed = await Window.IsMaximised(); } catch { /* not on desktop */ }
    }
    sync();

    const maxLabel = $derived(maxed ? "Restore" : "Maximise");
</script>

<svelte:window onresize={sync} />

<header class="titlebar">
    <div class="tb-caption">
        <span class="brand-mark"><Icon name="mark" /></span>
        <span class="tb-title">Spareshelf</span>
    </div>
    <div class="tb-controls">
        <button class="tb-btn" id="win-min" type="button" title="Minimise" aria-label="Minimise"
            onclick={() => Window.Minimise()}><Icon name="min" /></button>
        <button class="tb-btn" id="win-max" type="button" title={maxLabel} aria-label={maxLabel}
            onclick={() => Window.ToggleMaximise()}><Icon name={maxed ? "restore" : "max"} /></button>
        <button class="tb-btn danger" id="win-close" type="button" title="Close" aria-label="Close"
            onclick={() => Window.Close()}><Icon name="close" /></button>
    </div>
</header>
