<!--
  The Files screen: a toolbar with back, forward, up, the path and search; the
  folder tree, the list and the details pane; and a status bar.
-->
<script lang="ts">
    import { untrack } from "svelte";
    import Icon from "../../ui/Icon.svelte";
    import FileDetails from "./FileDetails.svelte";
    import FileList from "./FileList.svelte";
    import FilesMenu from "./FilesMenu.svelte";
    import FileTree from "./FileTree.svelte";
    import { rid } from "./kinds";
    import type { FilesModel } from "./model.svelte";
    import PreviewDialog from "./PreviewDialog.svelte";
    import VersionsDialog from "./VersionsDialog.svelte";

    let { m }: { m: FilesModel } = $props();

    // What decides whether the columns fit is the list's own width, not the
    // window's: at an ordinary 1320px window the tree and the details pane
    // left the list 600px, the Size column was pushed out, and its heading
    // landed in the details pane.
    let width = $state(0);
    const narrow = $derived(width > 0 && width < 980); // too little room for a details pane at all
    const compact = $derived(width > 0 && width - (narrow ? 196 : 236) - (m.details && !narrow ? 276 : 0) < 700);

    function measure(el: HTMLElement) {
        const ro = new ResizeObserver(() => { width = el.clientWidth; });
        ro.observe(el);
        return () => ro.disconnect();
    }

    // Keep the end of a long path in view: that is where you are.
    function crumbsEnd(el: HTMLElement) {
        void m.crumbs;
        el.scrollLeft = el.scrollWidth;
    }

    function attachSearch(el: HTMLInputElement) {
        m.searchBox = el;
        return () => { if (m.searchBox === el) m.searchBox = null; };
    }

    function attachAsof(el: HTMLElement) {
        m.asof = el;
        return () => { if (m.asof === el) m.asof = null; };
    }

    let timer = 0;
    function oninput() {
        clearTimeout(timer);
        timer = window.setTimeout(() => m.runSearch(m.searchText), 260);
    }

    function searchKey(e: KeyboardEvent) {
        if (e.key === "Escape") {
            e.preventDefault();
            clearTimeout(timer);
            m.clearSearch();
            m.list?.focus();
        } else if (e.key === "Enter") {
            e.preventDefault();
            clearTimeout(timer);
            m.runSearch(m.searchText).then(() => m.list?.focus());
        } else if (e.key === "ArrowDown") {
            e.preventDefault();
            m.list?.focus();
            if (m.rows.length) m.setFocus(0, false, false);
        }
    }

    function rootKey(e: KeyboardEvent) {
        if (e.altKey && e.key === "ArrowLeft") { e.preventDefault(); m.goBack(); }
        else if (e.altKey && e.key === "ArrowRight") { e.preventDefault(); m.goForward(); }
        else if (e.altKey && e.key === "ArrowUp") { e.preventDefault(); m.goUp(); }
        else if (e.altKey && e.key.toLowerCase() === "p") { e.preventDefault(); m.toggleDetails(); }
        else if (((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === "f") || e.key === "F3") {
            e.preventDefault();
            m.searchBox?.focus();
            m.searchBox?.select();
        } else if (e.key === "Backspace" && e.target === e.currentTarget) { e.preventDefault(); m.goUp(); }
    }

    // The mouse's own back and forward buttons.
    function onmouseup(e: MouseEvent) {
        if (e.button === 3) { e.preventDefault(); m.goBack(); }
        if (e.button === 4) { e.preventDefault(); m.goForward(); }
    }

    // The screen's shortcuts, caught as they bubble up from whatever inside
    // it has focus. Listened for directly: the region is not itself a
    // control, only where its controls' keys arrive.
    function shortcuts(el: HTMLElement) {
        el.addEventListener("keydown", rootKey);
        el.addEventListener("mouseup", onmouseup);
        return () => {
            el.removeEventListener("keydown", rootKey);
            el.removeEventListener("mouseup", onmouseup);
        };
    }

    // The rail names where you are.
    untrack(() => m.host.statusFrom(() => ({ tone: "", text: m.loc.key ? m.rootName(m.loc.key) : "Files" })));

    const older = $derived(!!m.listing && !m.listing.latest && !!m.listing.snapshotId);
</script>

<!-- svelte-ignore a11y_no_noninteractive_tabindex -->
<div
    class={["fx", narrow && "narrow", compact && "compact", !m.details && "no-details", m.busy && "busy"]}
    tabindex="-1"
    role="region"
    aria-label="Files"
    {@attach measure}
    {@attach shortcuts}
>
    <div class="fx-bar">
        <div class="fx-navgroup">
            <button class="fx-iconbtn" type="button" title="Back (Alt+Left)" aria-label="Back" disabled={!m.back.length}
                onclick={() => m.goBack()}><Icon name="back" /></button>
            <button class="fx-iconbtn" type="button" title="Forward (Alt+Right)" aria-label="Forward" disabled={!m.fwd.length}
                onclick={() => m.goForward()}><Icon name="forward" /></button>
            <button class="fx-iconbtn" type="button" title="Up to the containing folder (Alt+Up)" aria-label="Up to the containing folder"
                disabled={!m.loc.key && !m.results} onclick={() => m.goUp()}><Icon name="up" /></button>
            <button class="fx-iconbtn" type="button" title="Refresh (F5)" aria-label="Refresh"
                onclick={() => m.refresh(true)}><Icon name="refresh" /></button>
        </div>
        <nav class="fx-crumbs" aria-label="Path" {@attach crumbsEnd}>
            {#each m.crumbs as c, i (c.to ? rid(c.to) : "here")}
                {#if i > 0}<span class="fx-sep" aria-hidden="true">›</span>{/if}
                <button class={["fx-crumb", !c.to && "current"]} type="button" title={c.label} disabled={!c.to}
                    aria-current={c.to ? undefined : "location"} onclick={() => c.to && m.navigate(c.to)}>
                    {#if c.icon}<Icon name={c.icon} />{/if}<span>{c.label}</span>
                </button>
            {/each}
        </nav>
        {#if m.roots?.loading && m.roots?.saved}
            <span class="fx-checking"><span class="chip-dot"></span><span>Checking storage…</span></span>
        {/if}
        {#if m.loc.key && !m.results}
            <button class={["fx-asof", older && "older"]} type="button" title="Choose which backup to look at"
                aria-haspopup="menu" onclick={() => m.pickBackup()} {@attach attachAsof}>
                <Icon name="clock" /><span>{m.asofLabel}</span><span class="fx-caret" aria-hidden="true">▾</span>
            </button>
        {/if}
        <label class="fx-search">
            <Icon name="search" />
            <input
                type="search"
                spellcheck="false"
                autocomplete="off"
                placeholder={m.loc.key ? `Search ${m.rootName(m.loc.key)}` : "Search all stored files"}
                aria-label={m.loc.key ? `Search ${m.rootName(m.loc.key)}` : "Search all stored files"}
                bind:value={m.searchText}
                {oninput}
                onkeydown={searchKey}
                {@attach attachSearch}
            />
        </label>
    </div>

    {#if m.note}
        <div class={["fx-note", m.note.tone]}>
            <Icon name={m.note.tone === "info" ? "clock" : "alert"} />
            <span>{m.note.text}</span>
            {#if m.note.action}
                <button class="btn sm" type="button" onclick={m.note.action.run}>{m.note.action.label}</button>
            {/if}
        </div>
    {/if}

    <div class="fx-main">
        <FileTree {m} />
        <section class="fx-pane" aria-label="Contents">
            <FileList {m} />
        </section>
        <FileDetails {m} />
    </div>

    <div class="fx-status">
        <span class="fx-status-left">{m.statusLeft}</span>
        <span class="fx-status-right">{m.statusRight}</span>
        <button class="fx-iconbtn" type="button" title="Show or hide the details pane (Alt+P)" aria-label="Details pane"
            aria-pressed={m.details} onclick={() => m.toggleDetails()}><Icon name="panel" /></button>
    </div>
</div>

<FilesMenu {m} />
{#if m.versions}<VersionsDialog {m} v={m.versions} />{/if}
{#if m.preview}<PreviewDialog {m} p={m.preview} />{/if}
