<!--
  The folder tree. It is one tab stop: Tab lands on one row, and the arrows
  move between rows the way Explorer's navigation pane does.
-->
<script lang="ts">
    import { tick } from "svelte";
    import Icon from "../../ui/Icon.svelte";
    import { iconSpec, inTwo } from "./kinds";
    import { type FilesModel, type TNode, TOP } from "./model.svelte";

    let { m }: { m: FilesModel } = $props();

    let tree: HTMLElement;
    let chosen = $state("");
    // The row that takes the tab stop: the last one moved to, while it is
    // still shown, else where you are.
    const stop = $derived(
        m.nodes.some((n) => n.id === chosen) ? chosen : m.nodes.some((n) => n.id === m.current) ? m.current : TOP,
    );

    async function focusRow(id: string) {
        chosen = id;
        await tick();
        const row = [...tree.querySelectorAll<HTMLElement>(".fx-node")].find((r) => r.dataset.id === id);
        row?.focus();
        row?.scrollIntoView({ block: "nearest" });
    }

    function onkeydown(e: KeyboardEvent) {
        const nodes = m.nodes;
        const i = nodes.findIndex((n) => n.id === stop);
        if (i < 0) return;
        const n = nodes[i];
        const open = m.open.has(n.id);
        let to = -1;
        switch (e.key) {
            case "ArrowDown": to = Math.min(i + 1, nodes.length - 1); break;
            case "ArrowUp": to = Math.max(i - 1, 0); break;
            case "Home": to = 0; break;
            case "End": to = nodes.length - 1; break;
            case "ArrowRight":
                if (n.kids && !open) m.toggleNode(n);
                else if (n.kids && nodes[i + 1]?.depth === n.depth + 1) to = i + 1;
                break;
            case "ArrowLeft":
                if (n.kids && open) m.toggleNode(n);
                else for (let j = i - 1; j >= 0; j--) if (nodes[j].depth < n.depth) { to = j; break; }
                break;
            case "Enter":
            case " ":
                m.openNode(n);
                break;
            default:
                return;
        }
        e.preventDefault();
        if (to >= 0) focusRow(nodes[to].id);
    }

    // One click opens the folder, and opening it also expands it here, so the
    // second click of a double-click has nothing left to do. Letting it toggle
    // would collapse the folder that was just expanded.
    function open(e: MouseEvent, n: TNode) {
        if (e.detail >= 2) return;
        chosen = n.id;
        m.openNode(n);
    }

    function iconOf(n: TNode): { name: string; cls: string } {
        if (n.kind === "top") return { name: "cloud", cls: "" };
        if (n.kind === "root") return iconSpec({ kind: "root", name: n.name, root: n.root });
        return { name: "folder", cls: "accent" };
    }

    // The folder you are in stays in view as the tree opens down to it.
    const reveal = (el: HTMLElement) => { el.scrollIntoView({ block: "nearest" }); };
</script>

<nav class="fx-tree" aria-label="Folders" bind:this={tree}>
    <div role="tree" aria-label="Folders">
        {#each m.nodes as n (n.id)}
            {const isOpen = $derived(m.open.has(n.id))}
            {const failed = $derived(m.failed.get(n.id))}
            {const ic = $derived(iconOf(n))}
            {const [name, from] = $derived(inTwo(n.name, n.root))}
            <div
                class={["fx-node", n.id === m.current && "current"]}
                style:padding-left={`${6 + Math.min(n.depth, 8) * 14}px`}
                data-id={n.id}
                role="treeitem"
                aria-level={n.depth + 1}
                aria-selected={n.id === m.current}
                aria-expanded={n.kids ? isOpen : undefined}
                tabindex={n.id === stop ? 0 : -1}
                title={failed ? `${n.name} — its folders could not be listed: ${failed}` : n.name}
                onclick={(e) => open(e, n)}
                {onkeydown}
                onfocus={() => { chosen = n.id; }}
                {@attach n.id === m.current ? reveal : undefined}
            >
                <!-- Pointer-only: the arrow keys open and close a node, and
                     aria-expanded says which it is. As a named button inside
                     the treeitem it made every node read "Expand Foo Foo". -->
                <!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_static_element_interactions -->
                <span
                    class={["fx-chev", isOpen && "open", !n.kids && "none", m.loadingKids.has(n.id) && "loading"]}
                    aria-hidden="true"
                    onclick={(e) => { e.stopPropagation(); if (n.kids) m.toggleNode(n); }}
                >
                    {#if n.kids}<Icon name="chev" />{/if}
                </span>
                <Icon name={ic.name} cls={ic.cls} />
                <span class="fx-node-label">{name}</span>
                {#if from}<span class="fx-from">{from}</span>{/if}
            </div>
        {/each}
    </div>
</nav>
