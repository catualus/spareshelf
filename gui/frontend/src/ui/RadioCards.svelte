<!--
  One answer out of a few, all of them in view, each with what there is to know
  about it. Bits UI gives it the radio roles and the arrow keys. In a dialog the
  same question is askChoice (src/shell), where picking an answer gives it.
-->
<script lang="ts" module>
    export type RadioCard = { value: string; label: string; hint?: string; icon?: string };
</script>

<script lang="ts">
    import { RadioGroup } from "bits-ui";
    import Icon from "./Icon.svelte";

    let { value, options, label, tiles = false, error = "", onpick }: {
        value: string;
        options: RadioCard[];
        // What is being asked, for a screen reader.
        label: string;
        // Side by side where they fit, for a few answers with little to say.
        tiles?: boolean;
        // What is wrong with the answer given.
        error?: string;
        onpick: (value: string) => void;
    } = $props();

    const id = $props.id();
</script>

<div class={["radio-cards", tiles && "tiles"]}>
    <RadioGroup.Root class="rc-group" aria-label={label} aria-invalid={error ? "true" : undefined}
        aria-describedby={error ? `${id}-error` : undefined} {value} onValueChange={onpick}>
        {#each options as o (o.value)}
            <RadioGroup.Item value={o.value} class="rc" aria-labelledby="{id}-{o.value}"
                aria-describedby={o.hint ? `${id}-${o.value}-hint` : undefined}>
                {#snippet children({ checked })}
                    <span class={["dot", checked && "on"]} aria-hidden="true"></span>
                    <span class="text">
                        <span id="{id}-{o.value}">{o.label}</span>
                        {#if o.hint}<small id="{id}-{o.value}-hint">{o.hint}</small>{/if}
                    </span>
                    {#if o.icon}<span class="icon"><Icon name={o.icon} /></span>{/if}
                {/snippet}
            </RadioGroup.Item>
        {/each}
    </RadioGroup.Root>
    {#if error}<div class="error" id="{id}-error" role="alert">{error}</div>{/if}
</div>

<style>
    .radio-cards :global(.rc-group) {
        display: grid;
        grid-template-columns: minmax(0, 1fr);
        gap: 3px;
    }
    .radio-cards.tiles :global(.rc-group) {
        grid-template-columns: repeat(auto-fit, minmax(min(100%, 250px), 1fr));
        gap: 6px;
    }
    .radio-cards :global(.rc) {
        display: grid;
        grid-template-columns: auto minmax(0, 1fr) auto;
        align-items: center;
        gap: 0 12px;
        padding: 12px 16px;
        border: 1px solid var(--line-soft);
        border-radius: var(--r);
        background: var(--surface);
        color: var(--text);
        font: inherit;
        text-align: left;
        cursor: pointer;
        transition: background var(--t-fast) var(--ease), border-color var(--t-fast) var(--ease);
    }
    .radio-cards :global(.rc:hover) {
        background: var(--surface-2);
    }
    .radio-cards :global(.rc[data-state="checked"]) {
        background: var(--sel-bg);
        border-color: var(--accent-line);
    }
    .dot {
        width: 18px;
        height: 18px;
        border: 1px solid var(--text-3);
        border-radius: 50%;
        background: var(--ctl);
        transition: border-width var(--t-fast) var(--ease);
    }
    .dot.on {
        border: 5px solid var(--accent);
        background: var(--on-accent);
    }
    .text {
        display: flex;
        flex-direction: column;
        gap: 1px;
        min-width: 0;
        overflow-wrap: anywhere;
    }
    .text small {
        font-size: 12px;
        line-height: 16px;
        color: var(--text-2);
    }
    .icon {
        display: grid;
        place-items: center;
        color: var(--text-2);
    }
    .icon :global(.ic) {
        width: 20px;
        height: 20px;
    }
    .error {
        padding: 6px 2px 0;
        color: var(--danger);
        font-size: 12px;
        line-height: 1.5;
        overflow-wrap: anywhere;
    }
    @media (prefers-reduced-motion: reduce) {
        .radio-cards :global(.rc),
        .dot {
            transition: none;
        }
    }
</style>
