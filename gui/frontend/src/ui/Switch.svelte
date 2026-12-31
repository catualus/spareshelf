<!--
  A labelled on/off switch. Bits UI gives it role="switch", Space and Enter,
  and aria-checked; the label is a real <label for>, so clicking the words
  works and a screen reader names the control by them.
-->
<script lang="ts">
    import { Label, Switch } from "bits-ui";

    let {
        checked = $bindable(false),
        label,
        hint = "",
        disabled = false,
        hideLabel = false,
        title,
        onCheckedChange,
    }: {
        checked?: boolean;
        label: string;
        hint?: string;
        disabled?: boolean;
        // For a switch in a table cell, where the column says what it is:
        // the label is still there for screen readers, just not drawn.
        hideLabel?: boolean;
        title?: string;
        onCheckedChange?: (checked: boolean) => void;
    } = $props();

    const id = $props.id();
</script>

<div class="row" {title}>
    <div class={["text", hideLabel && "hidden"]}>
        <Label.Root for={id} class="label">{label}</Label.Root>
        {#if hint}<div class="hint" id="{id}-hint">{hint}</div>{/if}
    </div>
    <Switch.Root
        {id}
        bind:checked
        {disabled}
        {onCheckedChange}
        aria-describedby={hint ? `${id}-hint` : undefined}
        class="track"
    >
        <Switch.Thumb class="thumb" />
    </Switch.Root>
</div>

<style>
    /* Matches the hand-made .switch in style.css, so a migrated screen and an
       old one look the same while both exist. */
    .row {
        display: flex;
        align-items: center;
        justify-content: space-between;
        gap: 11px;
        min-width: 0;
    }
    .text {
        min-width: 0;
        flex: 1 1 auto;
    }
    .text.hidden {
        position: absolute;
        width: 1px;
        height: 1px;
        overflow: hidden;
        clip-path: inset(50%);
        white-space: nowrap;
    }
    .row :global(.label) {
        display: block;
        font-size: 13.5px;
        font-weight: 500;
        color: var(--text);
        overflow-wrap: anywhere;
        cursor: pointer;
    }
    .hint {
        color: var(--text-3);
        font-size: 12px;
        line-height: 1.5;
        margin-top: 3px;
        overflow-wrap: anywhere;
    }
    .row :global(.track) {
        position: relative;
        flex: 0 0 auto;
        width: 36px;
        height: 20px;
        padding: 0;
        border-radius: 999px;
        border: 1px solid var(--line);
        background: var(--surface-2);
        cursor: pointer;
        transition: background var(--t) var(--ease), border-color var(--t) var(--ease);
    }
    .row :global(.track:hover) {
        border-color: var(--switch-line);
    }
    .row :global(.track[data-state="checked"]) {
        background: var(--accent-dim);
        border-color: var(--accent-line);
    }
    .row :global(.track[data-disabled]) {
        opacity: 0.5;
        cursor: not-allowed;
    }
    .row :global(.track:focus-visible) {
        outline: 2px solid var(--accent);
        outline-offset: 2px;
    }
    .row :global(.thumb) {
        position: absolute;
        left: 2px;
        top: 2px;
        width: 14px;
        height: 14px;
        border-radius: 50%;
        background: var(--text-3);
        /* The same slight overshoot as the old switch. */
        transition: transform var(--t) var(--ease-spring), background var(--t) var(--ease);
    }
    .row :global(.thumb[data-state="checked"]) {
        transform: translateX(16px);
        background: var(--switch-knob-on);
    }
    /* A contrast theme of Windows takes every colour away but its own, and with them the thumb. */
    @media (forced-colors: active) {
        .row :global(.track) {
            border-color: ButtonText;
        }
        .row :global(.thumb) {
            background: ButtonText;
        }
        .row :global(.track[data-state="checked"]) {
            background: Highlight;
            border-color: Highlight;
        }
        .row :global(.thumb[data-state="checked"]) {
            background: HighlightText;
        }
        .row :global(.track[data-disabled]) {
            border-color: GrayText;
            opacity: 1;
        }
        .row :global(.track[data-disabled] .thumb) {
            background: GrayText;
        }
        .row :global(.track[data-disabled][data-state="checked"]) {
            background: Canvas;
        }
    }
    @media (prefers-reduced-motion: reduce) {
        .row :global(.track),
        .row :global(.thumb) {
            transition: none;
        }
    }
</style>
