<!--
  The recovery line: one dot per folder, placed by how old its newest good
  copy is, with now at the right. It answers "if this PC died now, what would
  I lose?" at a glance: everything bunched at the right is fine; a dot out on
  its own to the left is the folder to look at. The scale is logarithmic, so
  minutes and months both get room.
-->
<script lang="ts" module>
    export type Point = { id: string; ago: number | null; tone: "ok" | "warn" | "bad"; label: string };
</script>

<script lang="ts">
    let { points, head, aside = "", oldest = "", newest = "" }:
        { points: Point[]; head: string; aside?: string; oldest?: string; newest?: string } = $props();

    const MIN = 60000;
    const SPAN = Math.log1p(365 * 24 * 60); // a year, in minutes
    // 3% is "never"; the time scale runs from 9% (a year or more) to 97% (now).
    const x = (ago: number | null) => ago == null ? 3 : 97 - 88 * Math.min(1, Math.log1p(Math.max(0, ago) / MIN) / SPAN);
    const TICKS = [
        { at: x(60 * MIN), text: "1 hour" },
        { at: x(24 * 60 * MIN), text: "1 day" },
        { at: x(7 * 24 * 60 * MIN), text: "1 week" },
        { at: x(30 * 24 * 60 * MIN), text: "1 month" },
        { at: x(365 * 24 * 60 * MIN), text: "1 year" },
    ];

    // Dots closer than this, in percent of the width, go in lanes above one
    // another rather than on top of one another. Past three lanes they share.
    const placed = $derived.by(() => {
        const order = [...points].sort((a, b) => x(a.ago) - x(b.ago));
        const last: number[] = [];
        return order.map((p) => {
            const at = x(p.ago);
            let lane = last.findIndex((l) => at - l > 1.6);
            if (lane < 0) lane = last.length < 3 ? last.length : 0;
            last[lane] = at;
            return { ...p, at, lane };
        });
    });
    const anyNever = $derived(points.some((p) => p.ago == null));
</script>

<div class="rl">
    <div class="rl-head">
        <span>{head}</span>
        {#if aside}<span class="rl-aside">{aside}</span>{/if}
    </div>
    <div class="rl-track" role="img" aria-label={`${head}. ${[oldest, newest].filter(Boolean).join(". ")}`}>
        <span class="rl-line"></span>
        {#each TICKS as t (t.text)}
            <span class="rl-tick" style:left="{t.at}%"><span>{t.text}</span></span>
        {/each}
        {#if anyNever}<span class="rl-tick rl-never" style:left="3%"><span>never</span></span>{/if}
        <span class="rl-tick rl-now" style:left="97%"><span>now</span></span>
        {#each placed as p (p.id)}
            <span class={["rl-dot", p.tone]} style:left="{p.at}%" style:--lane={p.lane} title={p.label}></span>
        {/each}
    </div>
    {#if oldest || newest}
        <div class="rl-foot">
            <span>{oldest}</span>
            {#if newest}<span>{newest}</span>{/if}
        </div>
    {/if}
    <ul class="sr-only">
        {#each placed as p (p.id)}<li>{p.label}</li>{/each}
    </ul>
</div>

<style>
    .rl { grid-column: 1 / -1; margin-top: 22px; padding-top: 16px; border-top: 1px solid var(--line-soft); min-width: 0; }
    .rl-head { display: flex; flex-wrap: wrap; justify-content: space-between; gap: 2px 16px; font-size: 13px; color: var(--text-2); }
    .rl-aside { color: var(--text-3); font-size: 12px; }
    .rl-track { position: relative; height: 64px; margin-top: 6px; }
    .rl-line {
        position: absolute; left: 3%; right: 3%; bottom: 22px; height: 2px; border-radius: 1px;
        background: linear-gradient(to right, var(--line), color-mix(in srgb, var(--accent) 60%, var(--line)));
    }
    .rl-tick { position: absolute; bottom: 0; height: 30px; width: 1px; background: var(--line); }
    .rl-tick > span {
        position: absolute; bottom: 0; left: 50%; transform: translateX(-50%);
        font-size: 11px; color: var(--text-3); white-space: nowrap; line-height: 14px;
    }
    .rl-tick { background: linear-gradient(to bottom, var(--line) 0 12px, transparent 12px); }
    .rl-now > span { color: var(--text-2); }
    .rl-dot {
        position: absolute; bottom: calc(18px + var(--lane) * 13px); width: 10px; height: 10px; margin-left: -5px;
        border-radius: 50%; background: var(--ok); box-shadow: 0 0 0 2px var(--surface);
    }
    .rl-dot.warn { background: var(--warn); }
    .rl-dot.bad { background: var(--danger); width: 12px; height: 12px; margin-left: -6px; }
    .rl-foot { display: flex; flex-wrap: wrap; justify-content: space-between; gap: 2px 16px; font-size: 12px; color: var(--text-3); }
    .rl-foot span { min-width: 0; overflow-wrap: anywhere; }
    /* A contrast theme has no colours to spare, so a dot says by its shape how its folder is. */
    @media (forced-colors: active) {
        .rl-line, .rl-dot { background: CanvasText; }
        .rl-tick { background: none; }
        .rl-dot.warn { background: Canvas; border: 2px solid CanvasText; }
        .rl-dot.bad { border-radius: 0; }
    }
    @media (max-width: 700px) { .rl-tick:nth-of-type(3) > span, .rl-tick:nth-of-type(5) > span { display: none; } }
</style>
