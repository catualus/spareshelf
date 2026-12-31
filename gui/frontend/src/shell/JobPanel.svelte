<!--
  What is running and waiting, inside the navigation pane's status flyout:
  the job in front with its progress, the jobs running beside it, and the
  queue behind them, each of which can be stopped or dropped.
-->
<script lang="ts" module>
    export const VERBS: Record<string, string> = {
        backup: "Backing up", archive: "Archiving", restore: "Restoring",
        check: "Checking", prune: "Cleaning up", delete: "Deleting", repair: "Repairing",
    };

    // A NaN or negative percent used to be written as "NaN%", which the
    // browser ignores, so the bar silently kept its old width.
    export const pct = (f: number | undefined) => (Number.isFinite(f) ? Math.min(1, Math.max(0, f as number)) : 0) * 100;
</script>

<script lang="ts">
    import { human } from "../dom";
    import { count, left, ofTotal, plural } from "../format";
    import type { Shell } from "./shell.svelte";

    let { shell }: { shell: Shell } = $props();

    const WAIT_VERBS: Record<string, string> = {
        backup: "Back up", archive: "Archive", restore: "Restore",
        check: "Check", prune: "Clean up", delete: "Delete", repair: "Repair",
    };

    // Each figure is its own sentence part, joined with commas: the middle
    // dots this used to have read as decoration, not as a list.
    function stats(j: any): string {
        const bits: string[] = [];
        if (j.counting) {
            // How much there is of either grows for as long as that lasts.
            const done = [j.bytesDone && human(j.bytesDone), j.filesDone && plural(j.filesDone, "file")].filter(Boolean);
            if (done.length) bits.push(`${done.join(" and ")} so far`);
        } else {
            if (j.bytes) bits.push(`${human(j.bytesDone)} of ${human(j.bytes)}`);
            if (j.files) bits.push(ofTotal(j.filesDone ?? 0, j.files, "file"));
        }
        if (j.eta) bits.push(left(j.eta));
        if (j.errors) bits.push(plural(j.errors, "error"));
        return bits.join(", ");
    }

    const doing = (l: any) => `${VERBS[l.kind] ?? l.kind} ${l.target}${l.phase ? `: ${l.phase}` : ""}`;

    const j = $derived(shell.jobShown ? shell.job : null);
    const label = $derived(j ? (j.running ? doing(j) : j.message || (j.failed ? "Failed" : j.cancelled ? "Cancelled" : "Done")) : "");
    const outcome = $derived(j?.failed ? "failed" : j?.cancelled ? "cancelled" : j?.done ? "done" : "");

    // The × that took the removed one's place, or the one before it.
    const nextDrop = (i: number) => {
        const all = document.querySelectorAll<HTMLElement>("#job-queue .queue-drop");
        return all[Math.min(i, all.length - 1)] ?? document.getElementById("job-cancel") ?? document.getElementById("nav-status");
    };

    // Lanes already asked to stop, so their button cannot be pressed twice.
    let stopping = $state.raw(new Set<number>());
    async function stop(id: number) {
        stopping = new Set([...stopping, id]);
        if (!await shell.cancelLane(id)) stopping = new Set([...stopping].filter((x) => x !== id));
    }
</script>

{#snippet lane(l: any, front: boolean)}
    {const p = $derived(l.running ? pct(l.percent) : 100)}
    <div class={["job-row", front && outcome]} id={front ? "jobbar" : undefined}>
        <span class="job-label" id={front ? "job-label" : undefined} title={front ? label : doing(l)}>{front ? label : doing(l)}</span>
        {#if l.running}<span class="job-stats">{stats(l)}</span>{/if}
        {#if front}
            <button class="btn sm" id="job-cancel" type="button" disabled={shell.jobCancelling}
                aria-label={l.running ? `Stop: ${label}` : undefined}
                onclick={async () => { await shell.cancelOrDismiss(); shell.afterRemoval(() => document.getElementById("nav-status")); }}>{l.running ? "Stop" : "Dismiss"}</button>
        {:else}
            <button class="btn sm" type="button" disabled={stopping.has(l.jobId)}
                onclick={async () => { await stop(l.jobId); shell.afterRemoval(() => document.getElementById("job-cancel") ?? document.getElementById("nav-status")); }}
                aria-label={`Stop: ${doing(l)}`}>Stop</button>
        {/if}
        <div class="bar" role="progressbar" aria-label={front ? undefined : doing(l)} aria-labelledby={front ? "job-label" : undefined}
            aria-valuemin="0" aria-valuemax="100" aria-valuenow={l.counting && !p ? undefined : Math.round(p)}><span style:transform={`scaleX(${p / 100})`}></span></div>
    </div>
{/snippet}

<div class="job-panel">
    <h2 class="jf-title">Right now</h2>
    {#if j}{@render lane(j, true)}{/if}
    {#each shell.more as l (l.jobId)}{@render lane(l, false)}{/each}
    {#if !j && !shell.more.length}
        <p class="jf-none">Nothing is running.</p>
    {/if}

    <!-- What is waiting behind the running job. Without this, adding a
         second folder while the first is backing up looks like the second
         was ignored. -->
    {#if shell.queue.length}
        <h2 class="jf-title">{count(shell.queue.length)} waiting</h2>
        <ul class="job-queue" id="job-queue">
            {#each shell.queue as w, i (w.id)}
                {const verb = $derived(WAIT_VERBS[w.kind] ?? w.kind)}
                <li class="queue-row">
                    <span class="queue-verb">{verb}</span>
                    <span class="queue-target" title={w.target}>{w.target}</span>
                    <button class="queue-drop" type="button" title={`Remove ${w.target} from the queue`}
                        aria-label={`Remove ${w.target} from the queue`}
                        onclick={async () => { await shell.dropQueued(w.id); shell.afterRemoval(() => nextDrop(i)); }}>×</button>
                </li>
            {/each}
        </ul>
    {/if}
</div>
