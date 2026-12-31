<!--
  The row's "…" menu. Bits UI supplies the menu roles, arrow keys, typeahead,
  Escape, and focus back to the button on close.
-->
<script lang="ts" module>
    export type MenuItem = {
        label: string;
        hint?: string;
        danger?: boolean;
        disabled?: boolean;
        run: () => void;
    };
</script>

<script lang="ts">
    import { DropdownMenu } from "bits-ui";

    let { items, label = "More actions" }: { items: MenuItem[]; label?: string } = $props();
</script>

<DropdownMenu.Root>
    <DropdownMenu.Trigger class="more" aria-label={label} title={label}>…</DropdownMenu.Trigger>
    <DropdownMenu.Portal>
        <DropdownMenu.Content class="fs-menu" align="end" sideOffset={6} collisionPadding={8}>
            {#each items as item (item.label)}
                <DropdownMenu.Item
                    class={["fs-menu-item", item.danger && "danger"]}
                    disabled={item.disabled}
                    onSelect={item.run}
                >
                    <span class="fs-menu-label">{item.label}</span>
                    {#if item.hint}<span class="fs-menu-hint">{item.hint}</span>{/if}
                </DropdownMenu.Item>
            {/each}
        </DropdownMenu.Content>
    </DropdownMenu.Portal>
</DropdownMenu.Root>

<style>
    :global(.more) {
        min-width: 30px;
        height: 28px;
        border-radius: var(--r-sm);
        border: 1px solid var(--line);
        background: var(--ctl);
        color: var(--text);
        box-shadow: var(--edge);
        cursor: pointer;
        transition: background var(--t-fast) var(--ease), border-color var(--t-fast) var(--ease);
    }
    :global(.more:hover),
    :global(.more[data-state="open"]) {
        background: var(--ctl-hover);
        border-color: var(--line-strong);
    }
    @media (prefers-reduced-motion: reduce) {
        :global(.more) { transition: none; }
    }
    :global(.more:focus-visible) {
        outline: 2px solid var(--accent);
        outline-offset: 2px;
    }
    /* Portalled to <body>, so these cannot be scoped to the component. */
    :global(.fs-menu) {
        min-width: 200px;
        max-width: min(360px, calc(100vw - 16px));
        /* A folder has ten of these with a line each, which is more than fits below or above
           a row in a small window. The last ones were off the screen. */
        max-height: var(--bits-floating-available-height);
        overflow-y: auto;
        overscroll-behavior: contain;
        padding: 4px;
        border-radius: var(--r);
        border: 1px solid var(--line);
        background: var(--surface-2);
        box-shadow: var(--shadow-lg), var(--edge);
        z-index: 50;
    }
    :global(.fs-menu-item) {
        display: flex;
        flex-direction: column;
        gap: 2px;
        padding: 7px 10px;
        border-radius: var(--r-sm);
        color: var(--text);
        cursor: pointer;
        outline: none;
    }
    :global(.fs-menu-item[data-highlighted]) {
        background: var(--surface-3);
    }
    /* In a contrast theme every background is the same. This is for the menu in Files as well. */
    @media (forced-colors: active) {
        :global(.fs-menu-item[data-highlighted][data-highlighted]) {
            outline: 2px solid Highlight;
            outline-offset: -2px;
        }
    }
    :global(.fs-menu-item[data-disabled]) {
        opacity: 0.5;
        cursor: not-allowed;
    }
    :global(.fs-menu-item.danger) {
        color: var(--danger);
    }
    :global(.fs-menu-label) {
        overflow-wrap: anywhere;
    }
    :global(.fs-menu-hint) {
        color: var(--text-3);
        font-size: 12px;
        overflow-wrap: anywhere;
    }
</style>
