<!--
  The file list: column headings, the rows in view, and the empty states.

  Only the rows in view are drawn. A folder here can hold tens of thousands of
  files, and a node per row for all of them is what makes a list stutter when
  it scrolls. Rows are a fixed height, so which ones are in view is arithmetic.
-->
<script lang="ts">
    import { human } from "../../dom";
    import Empty from "../../ui/Empty.svelte";
    import MidPath from "../../ui/MidPath.svelte";
    import Icon from "../../ui/Icon.svelte";
    import { listed, plural } from "../../format";
    import { badgeOf, iconSpec, inTwo, parentOf, rid, typeName, when } from "./kinds";
    import { type FilesModel, ROW_H } from "./model.svelte";

    let { m }: { m: FilesModel } = $props();

    let scrollTop = $state(0);
    let height = $state(0);

    const search = $derived(!!m.results);
    const total = $derived(m.rows.length);
    const first = $derived(Math.max(0, Math.floor(scrollTop / ROW_H) - 6));
    const last = $derived(Math.min(total, Math.ceil((scrollTop + height) / ROW_H) + 6));
    const shown = $derived(m.rows.slice(first, last));
    const focusAt = $derived(m.focus ? m.index.get(m.focus) ?? -1 : -1);
    // Storage that was only lent can be gone, and all that was in it.
    const gone = $derived.by(() => {
        const from: any[] = m.roots?.lost ?? [];
        if (from.length > 1) return `${listed(from.map((r) => `“${r.name}”`))} were taken back, and the backups in them are deleted.`;
        return from.length ? `${from[0].lentBy} has taken back “${from[0].name}”, and the backups in it are deleted.` : "";
    });

    function attachList(el: HTMLElement) {
        m.list = el;
        height = el.clientHeight;
        const ro = new ResizeObserver(() => { height = el.clientHeight; });
        ro.observe(el);
        return () => {
            ro.disconnect();
            if (m.list === el) m.list = null;
        };
    }

    function rowAt(e: MouseEvent): number {
        const row = (e.target as HTMLElement).closest<HTMLElement>(".fx-row");
        return row ? Number(row.dataset.i) : -1;
    }

    function onmousedown(e: MouseEvent) {
        if (e.button !== 0) return;
        const i = rowAt(e);
        m.list?.focus();
        if (i < 0) {
            if (!e.ctrlKey && !e.shiftKey) m.clearSelection();
            return;
        }
        // The second press of a double-click opens, as it does in Explorer.
        // The browser counts presses by time and position, so this holds
        // whatever was redrawn in between, unlike the dblclick event, which
        // needs both clicks to land on the very same element.
        if (e.detail >= 2) {
            e.preventDefault();
            m.openRow(m.rows[i]);
            return;
        }
        m.clickRow(i, e);
    }

    function oncontextmenu(e: MouseEvent) {
        e.preventDefault();
        // From the keyboard (Menu key, Shift+F10) it is no right-click: the
        // menu belongs to the focused row, wherever the pointer happens to be.
        if (e.button !== 2) { m.keyMenu(); return; }
        const i = rowAt(e);
        if (i >= 0) {
            m.selectForMenu(i);
            m.rowMenu(e.clientX, e.clientY);
        } else {
            m.backgroundMenu(e.clientX, e.clientY);
        }
    }

    function onscroll(e: Event) {
        scrollTop = (e.currentTarget as HTMLElement).scrollTop;
        // A menu stays with what it was opened on; once that scrolls away
        // it would point at the wrong row.
        if (m.menu) m.menu = null;
    }

    const where = (r: { group?: string; rel: string }) => [r.group, ...parentOf(r.rel).split("/").filter(Boolean)].join(" › ");
</script>

<div class={["fx-head", "fx-grid", search && "search"]}>
    {#each m.columns as c (c.col)}
        {const sorted = $derived(m.sort.col === c.col && (!search || m.searchSorted))}
        <button class={["fx-th", c.cls]} type="button" onclick={() => m.setSort(c.col)}
            aria-label={`Sort by ${c.label.toLowerCase()}`}>
            <span>{c.label}</span>
            {#if sorted}<span class="fx-sortmark" aria-hidden="true">{m.sort.dir > 0 ? "▲" : "▼"}</span>{/if}
        </button>
    {/each}
</div>

<!-- A listbox while it has rows; empty, it holds a message (and perhaps
     "Try again"), which a listbox may not, so it is a group then. -->
<!-- svelte-ignore a11y_no_noninteractive_tabindex -->
<div
    class={["fx-list", search && "search"]}
    tabindex="0"
    role={total ? "listbox" : "group"}
    aria-label={search ? "Search results" : "Files"}
    aria-multiselectable="true"
    aria-activedescendant={focusAt >= first && focusAt < last ? `fx-opt-${focusAt}` : undefined}
    {onmousedown}
    {oncontextmenu}
    {onscroll}
    onkeydown={(e) => m.listKey(e)}
    {@attach attachList}
>
    <div class="fx-spacer" style:height={total ? `${total * ROW_H}px` : "100%"}>
        {#if !total}
            {#if m.error}
                <Empty title="This could not be read" hint={m.error}>
                    <button class="btn" type="button" onclick={() => m.refresh()}><Icon name="refresh" />Try again</button>
                </Empty>
            {:else if search}
                <Empty title={`Nothing called “${m.query}”`}
                    hint={m.results?.pending?.length ? "Some of what is stored has not been indexed yet, so it was not searched." : "Try part of the name."} />
            {:else if !m.loc.key}
                {#if !m.roots?.loaded}
                    <Empty title="Checking what is stored…" hint="This takes a few seconds the first time." />
                {:else if gone}
                    <Empty title="Nothing is stored any more" hint={`${gone} What you back up from now on will appear here.`} />
                {:else}
                    <Empty title="Nothing is stored yet" hint="Back up a folder, under Folders, and it will appear here." />
                {/if}
            {:else if m.listing?.mode === "wait"}
                <Empty title="Checking what is stored…" />
            {:else}
                <Empty title="This folder is empty" hint="Nothing in it was backed up — it may be empty, or excluded." />
            {/if}
        {:else}
            {#each shown as r, j (rid(r))}
                {const i = $derived(first + j)}
                {const id = $derived(rid(r))}
                {const sel = $derived(m.sel.has(id))}
                {const ic = $derived(iconSpec(r))}
                {const [name, from] = $derived(inTwo(r.name, r.root))}
                {const badge = $derived(r.kind === "root" ? badgeOf(m.rootOf(r.key)?.index ?? r.root?.index) : null)}
                <div
                    id={`fx-opt-${i}`}
                    class={["fx-row", "fx-grid", search && "search", sel && "sel", m.focus === id && "focus",
                        r.kind === "root" && r.root?.gone && "dim"]}
                    style:top={`${i * ROW_H}px`}
                    data-i={i}
                    role="option"
                    aria-selected={sel}
                    aria-setsize={total}
                    aria-posinset={i + 1}
                >
                    <div class="fx-cell fx-name" title={r.kind === "root" ? [r.name, ...(r.root?.paths ?? [])].join("\n") : r.rel}>
                        <span class="fx-ic"><Icon name={ic.name} cls={ic.cls} /></span>
                        <span class="fx-label">{name}</span>
                        {#if from}<span class="fx-from">{from}</span>{/if}
                        {#if badge}<span class={["fx-badge", badge.bad && "bad"]}>{badge.text}</span>{/if}
                    </div>
                    {#if search}
                        <MidPath path={where(r)} sep=" › " cls="fx-cell fx-dim fx-where" />
                    {/if}
                    <div class="fx-cell fx-dim fx-col-date">{when(r.mtime)}</div>
                    {#if !search}<div class="fx-cell fx-dim fx-col-type">{typeName(r)}</div>{/if}
                    <div class="fx-cell fx-num fx-col-size"
                        title={(r.kind === "dir" || r.kind === "root") && r.files >= 0 ? plural(r.files, "file") : ""}>
                        {r.size >= 0 ? human(r.size) : ""}
                    </div>
                </div>
            {/each}
        {/if}
    </div>
</div>

{#if m.busy}
    <div class="fx-overlay"><span class="fx-spin"></span><span>Opening…</span></div>
{/if}
