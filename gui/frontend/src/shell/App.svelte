<!--
  The window: title bar, navigation pane, the screen's title and buttons,
  the screen itself, the toasts and the dialog. Running jobs are at the foot
  of the navigation pane. Screens mount into the two
  elements handed to the shell below; the router swaps them in and out.
-->
<script lang="ts">
    import NavPane from "./NavPane.svelte";
    import type { Shell } from "./shell.svelte";
    import ShellDialog from "./ShellDialog.svelte";
    import { roundWithTab } from "./tabs";
    import Titlebar from "./Titlebar.svelte";
    import Toasts from "./Toasts.svelte";

    let { shell }: { shell: Shell } = $props();

    const hostFor = (key: "viewHost" | "actionsHost") => (el: HTMLElement) => {
        shell[key] = el;
        return () => { if (shell[key] === el) shell[key] = null; };
    };
</script>

<svelte:window onkeydown={(e) => { shell.shortcut(e); roundWithTab(e); }} onunhandledrejection={(e) => shell.unhandled(e.reason)} />

<Titlebar />

<div class="shell">
    <NavPane {shell} />

    <main class="main">
        <header class="main-head">
            <!-- tabindex -1: where focus lands when what had it is removed. -->
            {#if shell.parentView}
                <!-- A sub-page's title is the way back up: Folders › Documents. -->
                <h1 id="view-title" class="page-crumbs" tabindex="-1">
                    <button type="button" class="crumb-up" onclick={() => shell.render(shell.parentView)}>{shell.views[shell.parentView]?.title}</button>
                    <svg class="ic crumb-sep" aria-hidden="true"><use href="#i-chev" /></svg>
                    <span class="crumb-here" title={shell.crumb || shell.title}>{shell.crumb || shell.title}</span>
                </h1>
            {:else}
                <h1 id="view-title" tabindex="-1">{shell.title}</h1>
            {/if}
            <div class="head-actions" id="head-actions" {@attach hostFor("actionsHost")}></div>
        </header>
        <div class={["main-body", shell.fill && "fill", shell.entering && "entering"]} id="view" {@attach hostFor("viewHost")}></div>
    </main>
</div>

<Toasts {shell} />

{#if shell.dialog}
    {#key shell.dialog.id}
        <ShellDialog {shell} d={shell.dialog} />
    {/key}
{/if}
