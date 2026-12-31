<!--
  The toast stack at the bottom right. Five jobs failing at once (storage
  going offline does that) used to leave one readable message on top of four
  hidden ones; now they stack, newest at the bottom, and the stack is a live
  region a screen reader announces.
-->
<script lang="ts">
    import Icon from "../ui/Icon.svelte";
    import type { Shell, Toast } from "./shell.svelte";

    let { shell }: { shell: Shell } = $props();

    // Each toast's own clock: errors get longer, long messages longer again,
    // and it waits while the pointer or focus is on it. One about something
    // still going on has none.
    function timer(t: Toast) {
        return (el: HTMLElement) => {
            if (t.leaving || t.stays) return;
            let left = Math.min((t.kind === "bad" ? 10000 : 5000) + t.msg.length * 40, 30000);
            let started = Date.now();
            let id = 0;
            const run = () => { started = Date.now(); id = window.setTimeout(() => shell.dismissToast(t.id), left); };
            const hold = () => { clearTimeout(id); left = Math.max(left - (Date.now() - started), 1500); };
            el.addEventListener("mouseenter", hold);
            el.addEventListener("mouseleave", run);
            el.addEventListener("focusin", hold);
            el.addEventListener("focusout", run);
            run();
            return () => {
                clearTimeout(id);
                el.removeEventListener("mouseenter", hold);
                el.removeEventListener("mouseleave", run);
                el.removeEventListener("focusin", hold);
                el.removeEventListener("focusout", run);
            };
        };
    }

    // A dismissed toast lingers while it fades, so focus moves on at once:
    // to the next toast's ×, or the screen's title. Left on the fading
    // button, it fell to the page as the toast went.
    function close(id: number, btn: HTMLElement) {
        const had = document.activeElement === btn;
        const others = [...document.querySelectorAll<HTMLElement>(".toast:not(.leaving) .toast-close")];
        const at = others.indexOf(btn);
        const rest = others.filter((b) => b !== btn);
        const next = rest[Math.min(Math.max(at, 0), rest.length - 1)] ?? null;
        shell.dismissToast(id);
        if (!had) return;
        if (next) next.focus();
        else document.getElementById("view-title")?.focus();
    }
</script>

<div class="toasts" role="region" aria-label="Notifications" aria-live="polite">
    {#each shell.toasts as t (t.id)}
        <!-- An error interrupts; a confirmation or a progress note waits its turn. -->
        <div class={["toast", t.kind, t.leaving && "leaving"]} role={t.kind === "bad" ? "alert" : undefined} {@attach timer(t)}>
            <Icon name={t.kind === "ok" ? "check" : t.kind === "info" ? "clock" : "alert"} />
            <span class="toast-text">{t.msg}</span>
            <button class="toast-close" type="button" aria-label="Dismiss" title="Dismiss"
                onclick={(e) => close(t.id, e.currentTarget)}><Icon name="x" /></button>
        </div>
    {/each}
</div>
