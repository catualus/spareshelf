<!--
  A larger dialog than a confirmation: a preview needs room, and a list of
  versions needs actions on every row. Bits UI traps focus, labels it by its
  title, and closes only the top one on Escape, so a preview opened from the
  list of versions goes back to that list, not past it.
-->
<script lang="ts">
    import { Dialog } from "bits-ui";
    import type { Snippet } from "svelte";
    import Icon from "../../ui/Icon.svelte";

    let { title, sub = "", top = false, onclose, children, foot }: {
        title: string;
        sub?: string;
        // top lifts a dialog opened over another, scrim and all.
        top?: boolean;
        onclose: () => void;
        children: Snippet;
        foot: Snippet;
    } = $props();
</script>

<Dialog.Root open onOpenChange={(o) => { if (!o) onclose(); }}>
    <Dialog.Portal>
        <Dialog.Overlay class={["fx-scrim", top && "fx-top"]} />
        <Dialog.Content class={["fx-modal", "wide", "fx-dialog", top && "fx-top"]}>
            <div class="fx-modal-head">
                <div class="fx-modal-titles">
                    <Dialog.Title level={2} title={title}>{title}</Dialog.Title>
                    {#if sub}<Dialog.Description class="fx-modal-sub">{sub}</Dialog.Description>{/if}
                </div>
                <Dialog.Close class="fx-iconbtn" aria-label="Close" title="Close (Esc)"><Icon name="x" /></Dialog.Close>
            </div>
            <div class="fx-modal-body">{@render children()}</div>
            <div class="fx-modal-foot">{@render foot()}</div>
        </Dialog.Content>
    </Dialog.Portal>
</Dialog.Root>

<style>
    /* Portalled to <body>, so not scoped. Centred on its own: the hand-made
       dialog sat inside its scrim, and Bits UI keeps the two apart. Centred
       by margin, not transform, because the pop it opens with animates
       transform and would throw it off centre while it plays. */
    :global(.fx-dialog) {
        position: fixed;
        inset: 0;
        margin: auto;
        height: fit-content;
        z-index: 56;
    }
    /* Above the title bar (40) and below the window's own dialogs (60),
       which a restore asks its questions in. Its own scrim, not
       the shell's .scrim, which sits above the title bar for window-wide
       questions. */
    :global(.fx-scrim) {
        position: fixed;
        inset: 0;
        z-index: 55;
        background: var(--scrim);
        backdrop-filter: blur(3px);
    }
    :global(.fx-scrim.fx-top) {
        z-index: 57;
    }
    :global(.fx-dialog.fx-top) {
        z-index: 58;
    }
</style>
