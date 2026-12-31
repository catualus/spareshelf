<!--
  The navigation pane, Windows 11's: a search box that finds files in the
  backups, labelled items with the protected things grouped under one
  heading, and at its foot what is running and when the next backup is,
  which used to take a strip across every screen and a chip in the rail.
-->
<script lang="ts">
    import Icon from "../ui/Icon.svelte";
    import JobStatus from "./JobStatus.svelte";
    import { NAV, type Shell } from "./shell.svelte";

    let { shell }: { shell: Shell } = $props();

    // Whether Protected is open is the reader's choice and outlives the
    // session; storage that throws (a locked-down profile) just forgets it.
    const KEY = "spareshelf.nav.protected";
    let open = $state(read());
    function read() {
        try { return localStorage.getItem(KEY) !== "closed"; } catch { return true; }
    }
    function toggle() {
        open = !open;
        try { localStorage.setItem(KEY, open ? "open" : "closed"); } catch { /* not kept */ }
    }

    const top = NAV.filter((n) => !n.group && n.view !== "settings");
    const grouped = NAV.filter((n) => n.group === "protected");
    const settings = NAV.find((n) => n.view === "settings")!;
    const keyOf = (view: string) => NAV.findIndex((n) => n.view === view) + 1;
    // A closed group still shows where you are, the way File Explorer's
    // tree does: its heading is marked when one of its screens is on display.
    const here = $derived(shell.parentView || shell.currentView);
    const inGroup = $derived(grouped.some((n) => n.view === here));

    // The box is a way into the Files screen's search, not a second search:
    // what is typed is carried over and run there.
    let query = $state("");
    function search(e: SubmitEvent) {
        e.preventDefault();
        shell.searchFiles(query.trim());
        query = "";
    }
</script>

{#snippet item(n: (typeof NAV)[number], child = false)}
    {const on = $derived(here === n.view)}
    <li>
        <button type="button" data-view={n.view} class={["ni", child && "child", on && "active"]}
            aria-current={on ? "page" : undefined}
            title={`${n.label} (Ctrl+${keyOf(n.view)})`} aria-keyshortcuts={`Control+${keyOf(n.view)}`}
            onclick={() => shell.render(n.view)}>
            <Icon name={n.icon} /><span class="ni-label">{n.label}</span>
        </button>
    </li>
{/snippet}

<nav class="navpane" aria-label="Spareshelf">
    <form class="nav-search" role="search" onsubmit={search}>
        <label class="sr-only" for="nav-search">Find a file in your backups</label>
        <input id="nav-search" type="search" placeholder="Find a file in your backups" autocomplete="off"
            spellcheck="false" bind:value={query} />
        <button type="submit" class="nav-search-go" aria-label="Find"><Icon name="search" /></button>
    </form>

    <ul class="nav-list" id="nav">
        {@render item(top[0])}
        <li>
            <button type="button" class={["ni", "ni-group", !open && inGroup && "active"]} aria-expanded={open}
                aria-controls="nav-protected" onclick={toggle} title="Protected">
                <Icon name="shield" /><span class="ni-label">Protected</span>
                <span class="ni-chev" aria-hidden="true"><Icon name="chev" /></span>
            </button>
            <ul class="nav-sub" id="nav-protected" hidden={!open}>
                {#each grouped as n (n.view)}{@render item(n, true)}{/each}
            </ul>
        </li>
        {#each top.slice(1) as n (n.view)}{@render item(n)}{/each}
    </ul>

    <div class="nav-foot">
        <JobStatus {shell} />
        <ul class="nav-list">{@render item(settings)}</ul>
    </div>
</nav>
