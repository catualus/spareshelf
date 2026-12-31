<!--
  What somebody has to be sent and told, now that there is a space for them. The
  file and its code go two ways, which is all that keeps the login in it from
  whoever else gets to see one of the two.
-->
<script lang="ts">
    import { stamp } from "../../dom";
    import CopyBlock from "../../ui/CopyBlock.svelte";
    import Icon from "../../ui/Icon.svelte";
    import type { GiveModel } from "./model.svelte";

    let { m }: { m: GiveModel } = $props();

    const g = $derived(m.given!);

    // The button that brought this up is gone, and the keyboard with it.
    function arrive(el: HTMLElement) {
        el.focus();
    }
</script>

<div class="settings-grid">
    {#if g.tell}
        <section class="group" aria-labelledby="gv-ready">
            <div class="group-head">
                <h2 id="gv-ready" class="big" tabindex="-1" {@attach arrive}>The space for {g.to} is ready</h2>
                <p class="lede">
                    Windows itself signs in to a NAS, so there is no invitation to open. Send {g.to} this text, and tell them the
                    user name and the password by phone or in person.
                </p>
            </div>
            <CopyBlock text={g.tell} what="The text" label="Copy the text" toast={m.host.toast} />
        </section>
    {:else}
        <section class="group" aria-labelledby="gv-ready">
            <div class="group-head">
                <h2 id="gv-ready" class="big" tabindex="-1" {@attach arrive}>The invitation for {g.to} is ready</h2>
                <p class="lede">
                    It is a file, and a code that opens it. Send the file one way and the code another: whoever has both gets into
                    the space.
                </p>
            </div>
            <div class="card part">
                <h3>1. Save the file and send it to {g.to}</h3>
                <p>By mail, in a chat or on a USB stick. Nobody gets anything out of it without the code.</p>
                <div>
                    <button class={["btn", !m.saved && "primary"]} type="button" aria-disabled={m.saving} onclick={m.save}>Save the invitation…</button>
                </div>
                <div role="status">
                    {#if m.saved}
                        <div class="infobar">
                            <span class="ib-sev" aria-hidden="true"><Icon name="check" /></span>
                            <div class="ib-text">Saved as {m.saved}</div>
                        </div>
                    {/if}
                </div>
            </div>
            <div class="card part">
                <h3>2. Tell {g.to} the code</h3>
                <p>By phone or in person, and never along with the file. Spareshelf shows it only now, and keeps it nowhere.</p>
                <CopyBlock big text={g.code ?? ""} what="The code" toast={m.host.toast} />
            </div>
            <div class="card part">
                <h3>3. {g.to} opens it in Spareshelf</h3>
                <p>
                    They install Spareshelf, choose “Add storage” and then “I have an invitation”. It works until
                    <span class="when">{stamp(g.until ?? "")}</span>. If they miss that, make them a new one.
                </p>
            </div>
        </section>
    {/if}

    <section class="group" aria-labelledby="gv-end">
        <div class="group-head">
            <h2 id="gv-end">What you can do later</h2>
            <p class="lede small">
                Under Settings, “Spaces you gave” shows how much {g.to} uses and when they last backed up. There you can also give
                them more room or less, {g.tell ? "get this text again" : "make another invitation"}, stop the space, and take it back.
                {g.tell ? "" : "Spareshelf keeps their login on this PC for that, encrypted for your Windows account."}
            </p>
        </div>
    </section>

    <div class="acts">
        <button class={["btn", (g.tell || m.saved) && "primary"]} type="button" onclick={() => m.finish()}>Done</button>
        {#if !g.tell && !m.saved}
            <span class="note">The file isn't saved yet, and without it there is nothing to send.</span>
        {/if}
    </div>
</div>

<style>
    .big {
        font: 600 20px/28px "Segoe UI Variable Display", "Segoe UI", system-ui, sans-serif;
        overflow-wrap: anywhere;
        outline: none;
    }
    .lede {
        margin: 4px 0 0;
        max-width: 76ch;
        color: var(--text-2);
        overflow-wrap: anywhere;
    }
    .lede.small {
        font-size: 13px;
    }
    .part {
        display: grid;
        grid-template-columns: minmax(0, 1fr);
        gap: 8px;
        overflow-wrap: anywhere;
    }
    .part h3 {
        margin: 0;
        font-size: 14px;
        font-weight: 600;
    }
    .part p {
        margin: 0;
        max-width: 76ch;
        color: var(--text-2);
    }
    .when {
        white-space: nowrap;
    }
    [role="status"]:empty {
        display: none;
    }
    .acts {
        display: flex;
        flex-wrap: wrap;
        align-items: center;
        gap: 8px 12px;
    }
    .note {
        font-size: 12px;
        color: var(--text-2);
    }
</style>
