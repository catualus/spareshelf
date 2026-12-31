<!--
  How full something is: a thin bar, and for a screen reader the share. The figures
  it is drawn from are beside it in words.
-->
<script lang="ts">
    let { used, total, tone = "", wide = false }: {
        used: number;
        total: number;
        tone?: "" | "bad";
        // As wide as where it is, rather than one width everywhere.
        wide?: boolean;
    } = $props();

    const pct = $derived(Math.min(100, total ? (used / total) * 100 : 0));
</script>

<span class={["meter", tone, wide && "wide"]} role="meter" aria-valuemin={0} aria-valuemax={100} aria-valuenow={Math.round(pct)}
    aria-label="{Math.round(pct)}% used"><span style:transform="scaleX({pct / 100})"></span></span>

<style>
    .meter {
        position: relative;
        display: block;
        width: 120px;
        height: 4px;
        border-radius: 2px;
        background: var(--line);
        overflow: hidden;
    }
    .meter.wide {
        width: 100%;
    }
    .meter > span {
        position: absolute;
        inset: 0;
        background: var(--accent);
        border-radius: 2px;
        transform-origin: 0 50%;
    }
    .meter.bad > span {
        background: var(--danger);
    }
    @media (forced-colors: active) {
        .meter {
            height: 6px;
            border: 1px solid CanvasText;
        }
        .meter > span,
        .meter.bad > span {
            background: Highlight;
        }
    }
</style>
