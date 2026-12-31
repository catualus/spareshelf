<!--
  A labelled text or number field with its hint and, when it is wrong, the
  reason under it. The error is tied to the input with aria-describedby and
  aria-invalid, so it is read out with the field rather than in a dialog that
  has to be dismissed before the field can be fixed.
-->
<script lang="ts">
    import type { Snippet } from "svelte";

    let {
        value = $bindable(""),
        label,
        hint = "",
        error = "",
        type = "text",
        placeholder = "",
        min,
        max,
        wide = false,
        mid = false,
        input = $bindable(),
        children,
    }: {
        value?: string;
        label: string;
        hint?: string;
        error?: string;
        type?: "text" | "number" | "password";
        placeholder?: string;
        min?: number;
        max?: number;
        // The box under its label over the full width, for a path or a URL.
        wide?: boolean;
        // The box beside its label with room for a few words.
        mid?: boolean;
        input?: HTMLInputElement;
        children?: Snippet;
    } = $props();

    const id = $props.id();
    // A password copied off paper, thirty characters of it, cannot be typed
    // blind.
    let shown = $state(false);
    // A number field is a text input that asks for a numeric keyboard. With
    // type="number" Svelte binds a number, so "2.5" or an emptied field could
    // not be told apart from a real value, and the browser's own validation
    // message replaced ours.
    const numeric = $derived(type === "number");
    const described = $derived([error && `${id}-error`, hint && `${id}-hint`].filter(Boolean).join(" ") || undefined);
</script>

<div class="field">
    <label for={id}>{label}</label>
    <input
        {id}
        name={id}
        type={numeric || shown ? "text" : type}
        inputmode={numeric ? "numeric" : undefined}
        {placeholder}
        data-min={min}
        data-max={max}
        class={{ wide, mid, numeric, secret: type === "password" }}
        bind:value
        bind:this={input}
        autocomplete="off"
        spellcheck="false"
        aria-invalid={error ? "true" : undefined}
        aria-describedby={described}
    />
    {#if type === "password"}
        <button class="reveal" type="button" aria-pressed={shown} aria-label="Show {label}"
            title={shown ? "Hide it" : "Show it"} onclick={() => (shown = !shown)}>
            <svg class="ic" aria-hidden="true"><use href="#i-eye" /></svg>
        </button>
    {/if}
    {@render children?.()}
    {#if error}<div class="error" id="{id}-error">{error}</div>{/if}
    {#if hint}<div class="hint" id="{id}-hint">{hint}</div>{/if}
</div>

<style>
    /* The rest comes from .field in style.css. */
    input.wide {
        width: 100%;
    }
    input.numeric {
        max-width: 120px;
        font-variant-numeric: tabular-nums;
    }
    input.secret {
        padding-right: 38px;
    }
    /* Edge draws an eye of its own, in some boxes and not in others. */
    input::-ms-reveal {
        display: none;
    }
    .reveal {
        display: grid;
        place-items: center;
        width: 30px;
        height: 26px;
        padding: 0;
        border: 0;
        border-radius: var(--r-sm);
        background: none;
        color: var(--text-2);
        cursor: pointer;
        transition: background var(--t-fast) var(--ease);
    }
    .reveal:hover {
        background: var(--surface-3);
    }
    .reveal[aria-pressed="true"] {
        color: var(--accent);
    }
    .reveal .ic {
        width: 16px;
        height: 16px;
    }
    input[aria-invalid="true"] {
        border-color: var(--danger);
    }
    .error {
        color: var(--danger);
        font-size: 12px;
        line-height: 1.5;
        overflow-wrap: anywhere;
    }
    .hint {
        overflow-wrap: anywhere;
    }
</style>
