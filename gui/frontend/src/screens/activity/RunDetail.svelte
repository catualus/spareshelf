<!--
  One run in full: the whole error rather than two lines of it, what restic
  found, the snapshot it made, and the warnings a run that worked still had.
  Those warnings went only to the log before, where nobody reading Activity
  looks.
-->
<script lang="ts">
    import { human, stamp } from "../../dom";
    import { count, plural, span } from "../../format";
    import { noticed, runFreed, runOutcome, runRate, runSaid, runTitle } from "../../runs";
    import Icon from "../../ui/Icon.svelte";
    import FxDialog from "../files/FxDialog.svelte";
    import type { ActivityModel } from "./model.svelte";

    let { m, group }: { m: ActivityModel; group: { run: any; count: number; oldest: any } } = $props();

    const r = $derived(group.run);
    const out = $derived(runOutcome(r));
    const secs = $derived((r.duration ?? 0) / 1e9);
    // A backup that failed made no snapshot, and a restore's is the one it
    // read from; either way, one that is named can be looked inside. Unless it is
    // named for being gone.
    const canBrowse = $derived(!!(r.snapshotId && r.repo && r.outcome !== "failed" && r.action !== "delete"));
    // restic's account of a backup: only shown when restic ran and said it.
    // The same warning twice says nothing more, and is one line.
    const warnings = $derived<string[]>([...new Set<string>(r.warnings ?? [])]);
    const counted = $derived((r.filesNew ?? 0) + (r.filesChanged ?? 0) + (r.filesUnmodified ?? 0) > 0);

    const close = () => (m.detail = null);
    async function browse() {
        close();
        await m.host.browseSnapshot(r.repo, r.snapshotId);
    }
</script>

<FxDialog title={runTitle(r)} sub={stamp(r.started)} onclose={close}>
    <div class="rd">
        <div class="rd-outcome">
            <span class={["pill", out.tone]}>{out.text}</span>
            {#if out.note}<span class="hint">{out.note}</span>{/if}
        </div>
        {#if group.count > 1}
            <p class="hint">The same happened {plural(group.count, "time")} in a row, the first on {stamp(group.oldest.started)}.</p>
        {/if}

        {#if r.error}
            <section aria-label="What happened">
                <h3 class="fx-dt">{runSaid(r)}</h3>
                <p class="rd-error">{r.error}</p>
            </section>
        {/if}

        <dl class="rd-grid">
            <div><dt class="fx-dt">{noticed(r) ? "Noticed" : "Started"}</dt><dd class="fx-dd">{stamp(r.started)}</dd></div>
            {#if secs > 0}
                <div><dt class="fx-dt">Took</dt><dd class="fx-dd">{span(secs)}</dd></div>
            {/if}
            {#if r.repo}
                <div><dt class="fx-dt">Storage</dt><dd class="fx-dd">{r.repo}</dd></div>
            {/if}
            {#if r.snapshotId}
                <div><dt class="fx-dt">Backup ID</dt><dd class="fx-dd mono" title={r.snapshotId}>{r.snapshotId.slice(0, 8)}</dd></div>
            {/if}
            {#if r.unchanged}
                <div class="rd-wide"><dt class="fx-dt">Stored</dt>
                    <dd class="fx-dd">Nothing: every file is as this backup already has it, so there was no need for another.</dd></div>
            {:else}
                {#if r.files}
                    <div><dt class="fx-dt">Files</dt><dd class="fx-dd num">{count(r.files)}</dd></div>
                {/if}
                {#if r.bytesTotal}
                    <div><dt class="fx-dt">Size</dt><dd class="fx-dd num">{human(r.bytesTotal)}</dd></div>
                {/if}
                {#if r.bytesStored}
                    <div><dt class="fx-dt">Uploaded</dt><dd class="fx-dd num">{human(r.bytesStored)}</dd></div>
                {/if}
                {#if runRate(r) !== "—"}
                    <div><dt class="fx-dt">Rate</dt><dd class="fx-dd num">{runRate(r)}</dd></div>
                {/if}
                {#if r.bytesFreed}
                    <div><dt class="fx-dt">{runFreed(r)}</dt><dd class="fx-dd num">{human(r.bytesFreed)}</dd></div>
                {/if}
                {#if counted}
                    <div class="rd-wide"><dt class="fx-dt">Its files</dt>
                        <!-- One line in the code: the value keeps its line breaks. -->
                        <dd class="fx-dd">{`${count(r.filesNew ?? 0)} new, ${count(r.filesChanged ?? 0)} changed, ${count(r.filesUnmodified ?? 0)} the same as last time`}</dd></div>
                {/if}
            {/if}
            {#if r.errorCount}
                <div><dt class="fx-dt">Could not be read</dt><dd class="fx-dd num">{plural(r.errorCount, "item")}</dd></div>
            {/if}
        </dl>

        {#if r.missing?.length}
            <section aria-label="Folders not found">
                <h3 class="fx-dt">Not found, so not in this backup</h3>
                <ul class="rd-list">
                    {#each r.missing as p (p)}<li class="fx-dd mono">{p}</li>{/each}
                </ul>
            </section>
        {/if}
        {#if warnings.length}
            <section aria-label="Warnings">
                <h3 class="fx-dt">{plural(warnings.length, "warning")}</h3>
                <ul class="rd-list">
                    {#each warnings as w (w)}<li class="fx-dd">{w}</li>{/each}
                </ul>
            </section>
        {/if}
    </div>

    {#snippet foot()}
        <button class="btn" type="button" onclick={() => { close(); m.host.onlog(); }}>
            <Icon name="file" />View log
        </button>
        <span class="fx-grow"></span>
        {#if canBrowse}
            <button class="btn" type="button" onclick={browse}><Icon name="folder" />Browse this backup</button>
        {/if}
        <button class="btn primary" type="button" onclick={close}>Close</button>
    {/snippet}
</FxDialog>

<style>
    .rd {
        display: flex;
        flex-direction: column;
        gap: 14px;
        min-width: 0;
    }
    .rd-outcome {
        display: flex;
        align-items: center;
        gap: 10px;
        flex-wrap: wrap;
    }
    .rd p {
        margin: 0;
    }
    .rd h3 {
        margin: 0 0 4px;
        font-weight: 400;
    }
    .rd-error {
        white-space: pre-wrap;
        overflow-wrap: anywhere;
        user-select: text;
        font-size: 13px;
        line-height: 1.5;
        max-height: 40vh;
        overflow: auto;
        color: var(--text);
    }
    .rd-grid {
        display: grid;
        grid-template-columns: repeat(auto-fill, minmax(150px, 1fr));
        gap: 12px 18px;
        margin: 0;
    }
    .rd-grid > div {
        min-width: 0;
        display: flex;
        flex-direction: column;
        gap: 1px;
    }
    .rd-grid dd {
        margin: 0;
        overflow-wrap: anywhere;
    }
    .rd-wide {
        grid-column: 1 / -1;
    }
    .num {
        font-variant-numeric: tabular-nums;
    }
    .rd-list {
        margin: 0;
        padding-left: 18px;
        display: flex;
        flex-direction: column;
        gap: 3px;
    }
    .rd-list li {
        overflow-wrap: anywhere;
    }
</style>
