<!--
  The Activity screen: every backup, archive, restore and upkeep run with its
  size, rate and outcome, filtered by source, action and outcome, a page at a
  time. A row opens the whole run: its error in full, what restic found, and
  the snapshot it made. The table is a VirtualTable, since the history grows
  without bound.
-->
<script lang="ts">
    import { collapseRuns, human, stamp } from "../../dom";
    import { count, plural, sentence } from "../../format";
    import { manyPlaces, runAction, runBytes, runKey, runOutcome, runRate, runWhere } from "../../runs";
    import Empty from "../../ui/Empty.svelte";
    import ErrorLine from "../../ui/ErrorLine.svelte";
    import VirtualTable from "../../ui/VirtualTable.svelte";
    import type { ActivityModel } from "./model.svelte";
    import RunDetail from "./RunDetail.svelte";

    let { m }: { m: ActivityModel } = $props();

    // A run that failed the same way many times in a row is one row, saying
    // how long it has been repeating, not a page of identical rows.
    const groups = $derived(collapseRuns(m.runs));
    const places = $derived(manyPlaces(m.runs));
    const sources = $derived(m.sources.filter((s: any) => !s.repo));
    const repos = $derived(m.sources.filter((s: any) => s.repo));

    const ACTIONS = [
        { value: "", label: "Every action" },
        { value: "backup", label: "Backups" },
        { value: "restore", label: "Restores" },
        { value: "offload", label: "Archives" },
        { value: "check", label: "Checks" },
        { value: "repair", label: "Repairs" },
        { value: "prune", label: "Cleanups" },
        { value: "delete", label: "Deletions" },
    ];
    // Problems first after All: "what went wrong" is why this screen is
    // usually opened.
    const OUTCOMES = [
        { value: "", label: "All" },
        { value: "problems", label: "Problems" },
        { value: "success", label: "Succeeded" },
        { value: "unchanged", label: "Unchanged" },
        { value: "stopped", label: "Cancelled or interrupted" },
    ];
</script>

<div class="act-filters">
    <label class="act-field">
        <span class="act-label">Folder</span>
        <select class="tb-select" value={m.filter.source} onchange={(e) => m.set({ source: e.currentTarget.value })}>
            <option value="">Every folder</option>
            {#each sources as s (s.id)}<option value={s.id}>{s.name}</option>{/each}
            {#if repos.length}
                <optgroup label="Checks and cleanups of a storage">
                    {#each repos as s (s.id)}<option value={s.id}>{s.name}</option>{/each}
                </optgroup>
            {/if}
        </select>
    </label>
    <label class="act-field">
        <span class="act-label">Action</span>
        <select class="tb-select" value={m.filter.action} onchange={(e) => m.set({ action: e.currentTarget.value })}>
            {#each ACTIONS as a (a.value)}<option value={a.value}>{a.label}</option>{/each}
        </select>
    </label>
    <div class="act-chips" role="group" aria-label="Outcome">
        {#each OUTCOMES as o (o.value)}
            <button type="button" class={["act-chip", m.filter.outcome === o.value && "on"]}
                aria-pressed={m.filter.outcome === o.value} onclick={() => m.set({ outcome: o.value })}>{o.label}</button>
        {/each}
    </div>
    <span class="act-count" aria-live="polite">
        {#if !m.error}{m.loading ? "Reading…" : plural(m.total, "run")}{/if}
    </span>
</div>

{#if m.error}
    <Empty title="The run history could not be read" hint={`${m.error}\nPress F5 to try again.`} />
{:else if !groups.length && m.filtered}
    <Empty title="No runs match these filters" hint="Nothing recorded matches all three. Clear them to see every run." />
    <div class="act-more"><button class="btn" type="button" onclick={() => m.clear()}>Clear filters</button></div>
{:else if !groups.length}
    <Empty title="No runs recorded yet"
        hint="Backups, archives and restores are all logged here with their throughput, so you can see whether things are getting slower." />
{:else}
    <VirtualTable items={groups}
        key={(g) => runKey(g.run)}
        columns={6} estimate={64} class="list fixed rows">
        {#snippet head()}
            <tr>
                <th class="c-when">Started</th>
                <th class="c-prio">Action</th>
                <th>Folder</th>
                <th class="c-size num">Size</th>
                <th class="outcome">Outcome</th>
                <th class="c-button"><span class="visually-hidden">Details</span></th>
            </tr>
        {/snippet}
        {#snippet row(g)}
            {const r = $derived(g.run)}
            {const out = $derived(runOutcome(r))}
            <td>
                <div>{stamp(r.started)}</div>
                {#if g.count > 1}<div class="sub-line">{plural(g.count, "time")} since {stamp(g.oldest.started)}</div>{/if}
            </td>
            <td>{sentence(runAction(r))}</td>
            <!-- The error goes under the source, not in the outcome column: a
                 restic failure is a paragraph, and in a column that narrow it
                 wraps into a tall thin ribbon that shoves every other row apart. -->
            <td>
                <div class="name" title={r.sourceName || ""}>{r.sourceName || "—"}</div>
                {#if places && runWhere(r)}<div class="sub-line">{runWhere(r)}</div>{/if}
                {#if r.error && r.outcome !== "cancelled"}<ErrorLine text={r.error} />{/if}
            </td>
            <!-- The rate sits under the size it was measured over: a column of
                 its own left the folder name too narrow to read. -->
            <td class="num">
                <div>{runBytes(r) ? human(runBytes(r)) : "—"}</div>
                {#if runRate(r) !== "—"}<div class="sub-line">{runRate(r)}</div>{/if}
            </td>
            <td>
                <span class={["pill", out.tone]}>{out.text}</span>
                {#if out.note}<div class="sub-line">{out.note}</div>{/if}
            </td>
            <td>
                <button class="btn sm" type="button" aria-label="Details of {runAction(r)} of {r.sourceName || 'this run'}, {stamp(r.started)}"
                    onclick={() => (m.detail = g)}>Details</button>
            </td>
        {/snippet}
    </VirtualTable>
    {#if m.more}
        <div class="act-more">
            <button class="btn" type="button" disabled={m.loading} onclick={() => m.load(true)}>
                Show {plural(Math.min(m.more, 200), "older run")}
            </button>
            <span class="hint">{count(m.more)} not shown yet</span>
        </div>
    {/if}
{/if}

{#if m.detail}
    <RunDetail {m} group={m.detail} />
{/if}

<style>
    /* As wide as "Gone from storage" is. */
    .outcome { width: 148px; }
    .act-filters {
        display: flex;
        flex-wrap: wrap;
        align-items: flex-end;
        gap: 10px 14px;
        margin-bottom: 14px;
    }
    .act-field {
        display: flex;
        flex-direction: column;
        gap: 4px;
        min-width: 0;
        max-width: 100%;
    }
    .act-label {
        font-size: 12px;
        color: var(--text-2);
    }
    .act-field select {
        max-width: 280px;
        min-width: 0;
        padding: 5px 9px;
        border-radius: var(--r);
        background: var(--surface);
        border: 1px solid var(--line);
        color: var(--text);
        font: inherit;
        transition: border-color var(--t-fast) var(--ease);
    }
    .act-field select:hover { border-color: var(--line-strong); }
    .act-field select:focus-visible { outline: 2px solid var(--accent); outline-offset: 1px; }
    .act-chips {
        display: flex;
        flex-wrap: wrap;
        gap: 6px;
    }
    .act-chip {
        padding: 4px 11px;
        border-radius: 999px;
        border: 1px solid var(--line);
        background: var(--surface-2);
        color: var(--text-2);
        font: inherit;
        font-size: 12.5px;
        white-space: nowrap;
        transition: background var(--t-fast) var(--ease), border-color var(--t-fast) var(--ease),
            color var(--t-fast) var(--ease);
    }
    .act-chip:hover { background: var(--surface-3); color: var(--text); }
    .act-chip.on {
        background: var(--accent);
        border-color: var(--accent-line);
        color: var(--on-accent);
    }
    @media (forced-colors: active) {
        .act-chip.on { background: Highlight; border-color: Highlight; color: HighlightText; forced-color-adjust: none; }
    }
    .act-chip:focus-visible { outline: 2px solid var(--accent); outline-offset: 2px; }
    .act-count {
        margin-left: auto;
        color: var(--text-3);
        font-size: 12px;
        font-variant-numeric: tabular-nums;
        white-space: nowrap;
    }
    .act-more {
        display: flex;
        align-items: center;
        justify-content: center;
        gap: 12px;
        margin: 14px 0 4px;
    }
    .visually-hidden {
        position: absolute;
        width: 1px;
        height: 1px;
        overflow: hidden;
        clip-path: inset(50%);
        white-space: nowrap;
    }
    @media (prefers-reduced-motion: reduce) {
        .act-field select,
        .act-chip { transition: none; }
    }
</style>
