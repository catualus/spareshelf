<!--
  An invitation to a space that is set up here already: the one it was accepted with, opened once
  more, or a new one that was sent because the login of the space is another one now. Spareshelf can
  take that over from the invitation, and nobody has to tell or type it.
-->
<script lang="ts">
    import type { Snippet } from "svelte";
    import { carryOn } from "../../ui/focus";
    import Icon from "../../ui/Icon.svelte";
    import type { Invitation } from "./invitation.svelte";

    let { v, form = $bindable(), showSheet, children }: {
        v: Invitation;
        // The question itself, for the page to put the keyboard on.
        form?: HTMLFormElement;
        showSheet(name: string): void;
        // Where the space is.
        children: Snippet;
    } = $props();

    const i = $derived(v.opened);
    const login = $derived(i.kind === "s3" ? "access key" : "password");

    async function renew(e: SubmitEvent) {
        e.preventDefault();
        await v.renew();
        await carryOn([form], () => form?.querySelector<HTMLElement>("button") ?? form?.querySelector<HTMLElement>("h2"));
    }
</script>

<form class="settings-grid" novalidate onsubmit={renew} bind:this={form}>
    <section class="group" aria-labelledby="st-has">
        <div class="group-head">
            <h2 id="st-has" class="big" tabindex="-1">You have this space already, as “{i.has}”</h2>
            <div class="group-hint">
                There is nothing more to accept. If {i.from} has changed its {login}, the new one is in this invitation, and Spareshelf
                can take it from here.
            </div>
        </div>
        {@render children()}
        {#if v.renewed}
            <div class="infobar" role="status">
                <span class="ib-sev" aria-hidden="true"><Icon name="check" /></span>
                <div class="ib-text">
                    <strong>Spareshelf signs in with the {login} from this invitation now.</strong>
                    {#if v.sheetOld}The recovery sheet of “{i.has}” still has the one before, so save it again.{/if}
                </div>
                {#if v.sheetOld}<button class="btn sm" type="button" onclick={() => showSheet(i.has)}>Save it</button>{/if}
            </div>
        {:else}
            {#if v.notRenewed}
                <div class="infobar bad" role="alert">
                    <span class="ib-sev" aria-hidden="true"><Icon name="x" /></span>
                    <div class="ib-text">{v.notRenewed}</div>
                </div>
            {/if}
            <div class="acts">
                <button class="btn primary" type="submit" aria-disabled={v.renewing}>
                    {v.renewing ? "Signing in…" : `Use the ${login} from this invitation`}
                </button>
                {#if v.renewing}
                    <span class="job-spinner" aria-hidden="true"></span>
                    <span role="status">This can take a minute over a slow connection.</span>
                {/if}
            </div>
        {/if}
    </section>
</form>

<style>
    .big {
        font: 600 20px/28px "Segoe UI Variable Display", "Segoe UI", system-ui, sans-serif;
        overflow-wrap: anywhere;
        outline: none;
    }
    .group-hint {
        max-width: 90ch;
        overflow-wrap: anywhere;
    }
    .acts {
        display: flex;
        flex-wrap: wrap;
        align-items: center;
        gap: 8px 12px;
        padding-top: 10px;
    }
</style>
