<!--
  The foot of the navigation pane: one line on what Spareshelf is doing, and a
  second on what comes next. It replaces the job bar that took a strip
  across every screen and the schedule chip in the old rail. Pressing it
  opens the whole picture beside it: every job running, what is waiting
  (each one can be dropped), and why the schedule is held if it is.
-->
<script lang="ts">
    import { Popover } from "bits-ui";
    import { human } from "../dom";
    import { count, left, plural, sentence } from "../format";
    import JobPanel, { VERBS, pct } from "./JobPanel.svelte";
    import type { Shell } from "./shell.svelte";

    let { shell }: { shell: Shell } = $props();

    let open = $state(false);

    // The scheduler's state stays in view rather than buried in Settings,
    // because the failure that matters is a schedule that has quietly
    // stopped: "Paused" or "held" has to be visible without looking for it.
    const sched = $derived.by(() => {
        const st = shell.schedule;
        if (st?.paused) return { text: "Scheduled backups are paused", why: "Resume them in Settings.", tone: "warn" };
        if (st?.holding) return { text: sentence(st.reason), why: st.dueCount ? `${plural(st.dueCount, "folder")} due.` : "", tone: "warn" };
        if (st?.nextRun) return { text: `Next: ${st.nextName ? `${st.nextName}, ` : ""}${st.nextRun}`, why: "", tone: "" };
        if (!Object.keys(st ?? {}).length) return { text: "", why: "", tone: "" };
        if (st.away) {
            return { text: st.away === 1 ? "Waiting for a folder that isn't on this PC" : `Waiting for ${count(st.away)} folders that aren't on this PC`,
                why: "Plug the drive in, and backups go on.", tone: "warn" };
        }
        return { text: "Nothing is scheduled", why: "Set a time on a folder, under Folders, to schedule it.", tone: "" };
    });

    const j = $derived(shell.jobShown ? shell.job : null);
    const running = $derived(j?.running ? [j, ...shell.more] : shell.more);

    // The first line: what is happening, or how things stand.
    const head = $derived.by(() => {
        if (running.length > 1) return { text: `${count(running.length)} jobs running`, tone: "run" };
        if (running.length === 1) {
            const l = running[0];
            return { text: `${VERBS[l.kind] ?? l.kind} ${l.target}`, tone: "run" };
        }
        if (j?.failed) return { text: j.message || "The last job failed", tone: "bad" };
        // Until a screen has said how things stand, the schedule leads.
        if (!health) return { text: sched.text || "Nothing running", tone: "" };
        return { text: health, tone: shell.shownStatus.tone };
    });
    const health = $derived(shell.shownStatus.text === "—" ? "" : shell.shownStatus.text);

    // The second: how far along, or what comes next.
    const sub = $derived.by(() => {
        const waiting = shell.queue.length ? `${count(shell.queue.length)} waiting` : "";
        if (running.length === 1) {
            const l = running[0];
            // Nothing is what a job says that has not begun to count, or never does: what
            // it is at tells more than 0%.
            const far = Math.round(pct(l.percent));
            const at = far ? `${l.counting ? "About " : ""}${far}%`
                : l.counting && l.bytesDone ? `${human(l.bytesDone)} so far` : sentence(l.phase || "Starting");
            return [at, left(l.eta), waiting].filter(Boolean).join(", ");
        }
        if (running.length > 1) return waiting || "Press for details";
        return health ? sched.text : sched.why;
    });
    const front = $derived(running.length ? pct(running[0].percent) : 0);
    const label = $derived([head.text, sub, "Show what's running and what's next"].filter(Boolean).map((t) => t.replace(/\.$/, "")).join(". "));
</script>

<Popover.Root bind:open>
    <Popover.Trigger class={["nav-status", head.tone, sched.tone && !running.length && "sched-" + sched.tone]}
        id="nav-status" aria-label={label} title={label}>
        <span class="ns-icon" aria-hidden="true">
            {#if running.length}<span class="ns-spin"></span>{:else}<span class={["dot", head.tone]}></span>{/if}
        </span>
        <span class="ns-text">
            <span class="ns-head" aria-live="polite">{head.text}</span>
            {#if sub}<span class="ns-sub">{sub}</span>{/if}
        </span>
        {#if running.length}
            <span class="ns-bar" aria-hidden="true"><span style:transform={`scaleX(${front / 100})`}></span></span>
        {/if}
    </Popover.Trigger>
    <Popover.Portal>
        <Popover.Content class="fs-flyout job-flyout" side="right" align="end" sideOffset={8} collisionPadding={8}
            aria-label="What's running and what's next">
            <JobPanel {shell} />
            {#if sched.text}
                <div class={["jf-sched", sched.tone]}>
                    <strong>{sched.text}</strong>
                    {#if sched.why}<span>{sched.why}</span>{/if}
                </div>
            {/if}
        </Popover.Content>
    </Popover.Portal>
</Popover.Root>
