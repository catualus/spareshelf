<!--
  The Files screen's one menu, opened at a point: under the pointer for a
  right-click, under the row for the context-menu key, under the button for
  the backup picker. Bits UI supplies the menu roles, arrow keys, typeahead
  and Escape, which the hand-made menu had to do itself.
-->
<script lang="ts">
    import { DropdownMenu } from "bits-ui";
    import Icon from "../../ui/Icon.svelte";
    import type { FilesModel, MenuEntry } from "./model.svelte";

    let { m }: { m: FilesModel } = $props();

    // Where focus goes when the menu closes. Kept apart from m.menu, which is
    // already gone by the time Bits asks.
    let back: Element | null = null;
    const entries = $derived(m.menu?.entries ?? []);
    // The id of the checked entry, when the menu is a set to pick one from.
    const radio = $derived.by(() => {
        const on = entries.find((e) => e.checked);
        return entries.some((e) => e.checked !== undefined) ? (on?.id ?? on?.label ?? "") : "";
    });
    $effect.pre(() => { if (m.menu) back = m.menu.from ?? null; });

    // A zero-sized box at the point, for the menu to hang from.
    const anchor = $derived.by(() => {
        const at = m.menu;
        return at ? { getBoundingClientRect: () => new DOMRect(at.x, at.y, 0, 0) } : null;
    });
</script>

<DropdownMenu.Root open={!!m.menu} onOpenChange={(o) => { if (!o) m.menu = null; }}>
    <DropdownMenu.Portal>
        <DropdownMenu.Content
            class="fs-menu fx-menu"
            customAnchor={anchor}
            side="bottom"
            align="start"
            sideOffset={2}
            collisionPadding={8}
            aria-label={m.menu?.label}
            onkeydown={(e) => {
                // Bits closes a menu on Tab only if a button opened it.
                if (e.key === "Tab") { e.preventDefault(); m.menu = null; }
            }}
            onCloseAutoFocus={(e) => {
                e.preventDefault();
                const from = back;
                back = null;
                if (from instanceof HTMLElement && from.isConnected && from !== document.body) from.focus();
                else m.list?.focus();
            }}
        >
            {#if radio}
                <!-- One of a set is the one on display: radio items, so a
                     screen reader says which. A "✓" in the label was visual. -->
                <DropdownMenu.RadioGroup value={radio}>
                    {#each entries as it (it.id ?? it.label)}
                        <DropdownMenu.RadioItem
                            class={["fs-menu-item", "fx-menu-item", it.danger && "danger"]}
                            value={it.id ?? it.label}
                            disabled={it.disabled}
                            onSelect={() => it.run?.()}
                        >
                            {@render body(it)}
                        </DropdownMenu.RadioItem>
                    {/each}
                </DropdownMenu.RadioGroup>
            {:else}
                {#each entries as it (it.id ?? it.label)}
                    {#if it.sep}
                        <DropdownMenu.Separator class="fx-menu-sep" />
                    {:else}
                        <DropdownMenu.Item
                            class={["fs-menu-item", "fx-menu-item", it.danger && "danger"]}
                            disabled={it.disabled}
                            onSelect={() => it.run?.()}
                        >
                            {@render body(it)}
                        </DropdownMenu.Item>
                    {/if}
                {/each}
            {/if}
        </DropdownMenu.Content>
    </DropdownMenu.Portal>
</DropdownMenu.Root>

{#snippet body(it: MenuEntry)}
    {#if it.checked}<span class="fx-menu-check" aria-hidden="true">✓</span>
    {:else if it.icon}<Icon name={it.icon} />{/if}
    <span class="fx-menu-text">
        <span class="fs-menu-label">{it.label}</span>
        {#if it.hint}<span class="fs-menu-hint">{it.hint}</span>{/if}
    </span>
{/snippet}

<style>
    /* Portalled to <body>, so not scoped, and outside the app's own text
       size and alignment: everything it looks like is set here. Doubled
       class selectors so these win over the shared row menu's .fs-menu
       rules, which stack an item's parts in a column. */
    :global(.fs-menu.fx-menu) {
        display: flex;
        flex-direction: column;
        gap: 1px;
        min-width: 232px;
        max-width: min(340px, calc(100vw - 16px));
        padding: 5px;
        background: var(--surface-3);
        border: 1px solid var(--line);
        border-radius: var(--r);
        box-shadow: var(--shadow-lg);
        font-size: 13px;
        line-height: 1.35;
        text-align: left;
        z-index: 60;
    }
    :global(.fs-menu-item.fx-menu-item) {
        display: flex;
        flex-direction: row;
        align-items: center;
        gap: 10px;
        padding: 6px 10px;
        border-radius: var(--r-sm);
        color: var(--text);
        cursor: pointer;
        outline: none;
    }
    :global(.fs-menu-item.fx-menu-item[data-highlighted]) {
        background: var(--surface-2);
    }
    :global(.fs-menu-item.fx-menu-item[data-disabled]) {
        opacity: 0.4;
        cursor: default;
    }
    :global(.fs-menu-item.fx-menu-item .ic) {
        width: 16px;
        height: 16px;
        flex: none;
        color: var(--text-3);
    }
    :global(.fs-menu-item.fx-menu-item .fx-menu-check) {
        width: 16px;
        flex: none;
        text-align: center;
        color: var(--accent);
    }
    :global(.fx-menu-item .fx-menu-text) {
        display: flex;
        flex-direction: column;
        gap: 1px;
        min-width: 0;
    }
    :global(.fx-menu-item .fs-menu-label) {
        font-size: 13px;
        overflow-wrap: anywhere;
    }
    :global(.fx-menu-item .fs-menu-hint) {
        font-size: 11.5px;
        color: var(--text-3);
        overflow-wrap: anywhere;
    }
    /* Destructive reads as destructive before it is clicked. */
    :global(.fs-menu-item.fx-menu-item.danger),
    :global(.fs-menu-item.fx-menu-item.danger .ic) {
        color: var(--danger);
    }
    :global(.fs-menu-item.fx-menu-item.danger[data-highlighted]) {
        background: var(--bad-bg);
    }
    :global(.fs-menu.fx-menu .fx-menu-sep) {
        height: 1px;
        margin: 4px 6px;
        background: var(--line);
    }
</style>
