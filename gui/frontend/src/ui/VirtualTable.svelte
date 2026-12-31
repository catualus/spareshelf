<!--
  A table that draws only the rows near the screen once it is long.

  Below `threshold` rows every row is drawn, exactly as a plain table. Above
  it, rows are windowed with @tanstack/virtual-core inside whatever already
  scrolls the page (the main view), so the table keeps the page's own
  scrollbar and header rather than becoming a box of its own. Each drawn row
  is measured, because rows here differ in height — tags, errors, a second
  line under the schedule — and a fixed guess would make the scrollbar jump.

  Spacer rows above and below stand in for the rows not drawn; with
  table-layout: fixed the columns come from the header, so they hold their
  widths whatever is drawn.
-->
<script lang="ts" generics="T">
    import {
        defaultRangeExtractor,
        elementScroll,
        measureElement,
        observeElementOffset,
        observeElementRect,
        Virtualizer,
    } from "@tanstack/virtual-core";
    import { type Snippet, untrack } from "svelte";

    let {
        items,
        key,
        columns,
        head,
        row,
        estimate = 64,
        threshold = 120,
        overscan = 10,
        class: cls = "list fixed",
    }: {
        items: T[];
        key: (item: T) => string;
        columns: number;
        head: Snippet;
        row: Snippet<[T]>;
        estimate?: number;
        threshold?: number;
        overscan?: number;
        class?: string;
    } = $props();

    const windowed = $derived(items.length > threshold);

    // Bumped whenever the virtualizer says what is visible has changed. Its
    // calls come from inside effects (mounting, measuring a row), and bumping
    // there would re-render inside the effect that measured, which measures
    // again: Svelte stops that as "maximum update depth exceeded". So the
    // bump waits for a microtask, and several calls in a row are one bump.
    let tick = $state(0);
    let queued = false;
    function changed() {
        if (queued) return;
        queued = true;
        queueMicrotask(() => {
            queued = false;
            tick++;
        });
    }
    let virtualizer = $state.raw<Virtualizer<HTMLElement, HTMLTableRowElement> | null>(null);

    function scrollParent(el: HTMLElement): HTMLElement {
        for (let p = el.parentElement; p; p = p.parentElement) {
            const oy = getComputedStyle(p).overflowY;
            if (oy === "auto" || oy === "scroll") return p;
        }
        return document.documentElement;
    }

    // Where the first row starts inside the scrolling element. Recomputed on
    // each scroll-container resize, since a banner above the table can come
    // and go.
    function marginOf(body: HTMLElement, scroller: HTMLElement): number {
        return body.getBoundingClientRect().top - scroller.getBoundingClientRect().top + scroller.scrollTop;
    }

    // The attachment runs once per tbody. Everything it reads is read
    // untracked: it builds an object outside Svelte, and tracking items or
    // key here rebuilt that object on every change to the list.
    //
    // The router builds a screen in a detached container and moves it into
    // the page once its data has arrived, so the tbody is not in the page when
    // this first runs: there is no scrolling parent to find yet. The
    // virtualizer is started once it is, within a few microtasks, falling back
    // to a timer.
    function attachBody(body: HTMLTableSectionElement) {
        let stop: (() => void) | undefined;
        let cancelled = false;
        let tries = 0;
        const start = () => {
            if (cancelled) return;
            if (!document.contains(body)) {
                if (++tries < 50) queueMicrotask(start);
                else setTimeout(start, 16);
                return;
            }
            stop = untrack(() => mountVirtualizer(body));
        };
        start();
        return () => {
            cancelled = true;
            stop?.();
        };
    }

    function mountVirtualizer(body: HTMLTableSectionElement) {
        const scroller = scrollParent(body);
        const v = new Virtualizer<HTMLElement, HTMLTableRowElement>({
            count: items.length,
            getScrollElement: () => scroller,
            estimateSize: () => estimate,
            overscan,
            scrollMargin: marginOf(body, scroller),
            getItemKey: (i) => key(items[i]),
            scrollToFn: elementScroll,
            rangeExtractor: withPinned(),
            observeElementRect: (inst, cb) => observeElementRect(inst, (rect) => {
                inst.setOptions({ ...inst.options, scrollMargin: marginOf(body, scroller) });
                cb(rect);
            }),
            observeElementOffset,
            measureElement,
            onChange: changed,
        });
        virtualizer = v;
        const cleanup = v._didMount();
        v._willUpdate();
        return () => {
            cleanup();
            virtualizer = null;
        };
    }

    // The list itself changes on every refresh; the virtualizer is told the
    // new count and keys without being rebuilt, so the scroll position holds.
    // It is an object outside Svelte, which is what an effect is for; its
    // answer comes back through onChange, not by setting state here.
    // The row holding focus is drawn wherever the page scrolls. Scrolled out
    // of the window it used to be unmounted, and focus fell to the page with
    // it. Rows drawn need not be contiguous, so the gaps between them are
    // spacer rows of the measured height (see `view`).
    let pinned: number | null = null;
    function withPinned() {
        const at = pinned;
        return (range: Parameters<typeof defaultRangeExtractor>[0]) => {
            const r = defaultRangeExtractor(range);
            if (at === null || at >= range.count || r.includes(at)) return r;
            return [...r, at].sort((a, b) => a - b);
        };
    }
    function pin(at: number | null) {
        const v = virtualizer;
        if (at === pinned || !v) return;
        pinned = at;
        v.setOptions({ ...v.options, rangeExtractor: withPinned() });
        v._willUpdate();
        changed();
    }
    function onfocusin(e: FocusEvent) {
        const tr = (e.target as HTMLElement).closest<HTMLTableRowElement>("tr[data-index]");
        pin(tr ? Number(tr.dataset.index) : null);
    }
    function onfocusout(e: FocusEvent) {
        const body = e.currentTarget as HTMLElement;
        const next = e.relatedTarget as Node | null;
        if (!next || !body.contains(next)) pin(null);
    }

    $effect.pre(() => {
        const v = virtualizer;
        const list = items;
        const keyOf = key;
        if (!v) return;
        untrack(() => {
            v.setOptions({ ...v.options, count: list.length, getItemKey: (i) => keyOf(list[i]) });
            v._willUpdate();
        });
    });

    const view = $derived.by(() => {
        void tick;
        const v = virtualizer;
        if (!windowed) return null;
        // Until the virtualizer starts, the first rows stand in, so the table
        // is never drawn empty for a frame.
        if (!v) {
            const first = Math.min(items.length, 30);
            return {
                rows: items.slice(0, first).map((item, index) => ({ index, item, gap: 0 })),
                bottom: (items.length - first) * estimate,
            };
        }
        const vis = v.getVirtualItems();
        if (!vis.length) return { rows: [], bottom: 0 };
        const margin = v.options.scrollMargin;
        const total = v.getTotalSize();
        // gap is the height of the rows not drawn above each one: the whole
        // top for the first, and between a pinned row and the rest.
        let end = margin;
        const rows: { index: number; item: T; gap: number }[] = [];
        for (const r of vis) {
            const item = items[r.index];
            if (item === undefined) continue;
            rows.push({ index: r.index, item, gap: Math.max(0, r.start - end) });
            end = r.end;
        }
        return { rows, bottom: Math.max(0, total - (end - margin)) };
    });

    // Reads the virtualizer tracked, so rows drawn before it started are
    // measured once it has; the measuring itself is untracked.
    // Tab past the last drawn row used to leave the table, as though the
    // list ended there: the next row is not in the page yet. So Tab from the
    // last control of the last drawn row (or Shift+Tab from the first of the
    // first) scrolls the next row in and moves focus to it.
    const FOCUSABLE = 'button:not([disabled]), input:not([disabled]), select, a[href], [tabindex="0"]';
    const frame = () => new Promise((r) => requestAnimationFrame(r));
    async function onkeydown(e: KeyboardEvent) {
        const v = virtualizer;
        if (e.key !== "Tab" || !v || !view) return;
        const tr = (e.target as HTMLElement).closest<HTMLTableRowElement>("tr[data-index]");
        if (!tr) return;
        const at = Number(tr.dataset.index);
        const drawn = view.rows;
        const controls = [...tr.querySelectorAll<HTMLElement>(FOCUSABLE)];
        const forward = !e.shiftKey;
        const edge = forward ? drawn[drawn.length - 1]?.index : drawn[0]?.index;
        const next = forward ? at + 1 : at - 1;
        if (at !== edge || next < 0 || next >= items.length) return;
        if (controls[forward ? controls.length - 1 : 0] !== e.target) return;
        e.preventDefault();
        v.scrollToIndex(next, { align: forward ? "end" : "start" });
        for (let i = 0; i < 6; i++) {
            await frame();
            const row = (tr.parentElement ?? document).querySelector<HTMLTableRowElement>(`tr[data-index="${next}"]`);
            const all = row ? [...row.querySelectorAll<HTMLElement>(FOCUSABLE)] : [];
            const target = forward ? all[0] : all[all.length - 1];
            if (target) { target.focus(); return; }
        }
    }

    function measure(el: HTMLTableRowElement) {
        const v = virtualizer;
        if (v) untrack(() => v.measureElement(el));
    }
</script>

<table class={cls}>
    <thead>{@render head()}</thead>
    {#if windowed}
        <!-- The keys are its controls' Tab, caught as it bubbles: the rows
             hold the buttons, the body only carries focus across the edge. -->
        <!-- svelte-ignore a11y_no_noninteractive_element_interactions -->
        <tbody {@attach attachBody} {onkeydown} {onfocusin} {onfocusout}>
            {#if view}
                {#each view.rows as r (key(r.item))}
                    {#if r.gap > 0}
                        <tr class="spacer" aria-hidden="true"><td colspan={columns} style:height="{r.gap}px"></td></tr>
                    {/if}
                    <tr data-index={r.index} {@attach measure}>{@render row(r.item)}</tr>
                {/each}
                {#if view.bottom > 0}
                    <tr class="spacer" aria-hidden="true"><td colspan={columns} style:height="{view.bottom}px"></td></tr>
                {/if}
            {/if}
        </tbody>
    {:else}
        <tbody>
            {#each items as item (key(item))}
                <tr>{@render row(item)}</tr>
            {/each}
        </tbody>
    {/if}
</table>

<style>
    .spacer td {
        padding: 0;
        border: 0;
    }
</style>
