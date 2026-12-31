<!--
  Add storage for somebody who is given a part of somebody else's. The file and
  the code say whose it is, where it is and how much of it there is. All of that
  is shown, with what the owner can and cannot do there, before anything is
  connected to.
-->
<script lang="ts">
    import { human, stamp } from "../../dom";
    import Field from "../../ui/Field.svelte";
    import { card, carryOn } from "../../ui/focus";
    import Icon from "../../ui/Icon.svelte";
    import HereAlready from "./HereAlready.svelte";
    import { KINDS, type StorageModel } from "./model.svelte";
    import SameStorage from "./SameStorage.svelte";
    import WhoseBackups from "./WhoseBackups.svelte";

    let { m }: { m: StorageModel } = $props();

    const v = $derived(m.invitation);
    const i = $derived(v.opened);
    const kind = $derived(KINDS.find((k) => k.value === i?.kind)?.label ?? "");

    let file = $state<HTMLFormElement>();
    let answer = $state<HTMLFormElement>();
    let same = $state<HTMLFormElement>();

    const first = (form: HTMLFormElement | undefined, what: string) => form?.querySelector<HTMLElement>(what);

    async function pick() {
        const before = v.file, err = await v.pick();
        if (err) m.host.toast(err, "bad");
        else if (v.file !== before) await carryOn([file], () => file?.querySelectorAll("input")[1]);
    }

    async function open(e: SubmitEvent) {
        e.preventDefault();
        await v.open();
        await carryOn([file, answer, same], () => first(answer, "input") ?? first(same, "h2") ?? first(file, "button[type=submit]"));
    }

    async function accept(e?: SubmitEvent) {
        e?.preventDefault();
        const { found } = v, { asks } = v.whose;
        await v.accept();
        if (m.ready) return;
        await carryOn([file, answer, same], () => first(same, "h2") ?? (v.whose.asks !== asks ? card(answer)
            : first(answer, v.found && !found ? "input[type=password]" : "button[type=submit]")));
    }
</script>

<form class="settings-grid" novalidate inert={m.busy} onsubmit={open} bind:this={file}>
    <section class="group" aria-labelledby="st-file">
        <div class="group-head">
            <h2 id="st-file">Open your invitation</h2>
            <div class="group-hint">
                Whoever gives you the room has sent you a file, and tells you a code. Spareshelf shows what is in it before it
                connects to anything.
            </div>
        </div>
        <Field label="Invitation" wide bind:value={v.file} error={v.wrongFile} placeholder="Spareshelf invitation for Ann.fsinvite">
            <button class="btn field-act" type="button" onclick={pick}>Choose…</button>
        </Field>
        <Field label="Code" mid bind:value={v.code} error={v.wrongCode} placeholder="7kqm-x4tz-9hwe-c2nv"
            hint="It comes from whoever sent you the file, by phone or in person." />
        {#if v.trouble}
            <div class="infobar bad" role="alert">
                <span class="ib-sev" aria-hidden="true"><Icon name="x" /></span>
                <div class="ib-text">{v.trouble}</div>
            </div>
        {/if}
        <!-- What an invitation comes to changes with the storage on this PC, so it can be opened again. -->
        <div class="acts">
            <button class={["btn", !i && "primary"]} type="submit" aria-disabled={v.opening}>
                {v.opening ? "Opening…" : i ? "Open it again" : "Open the invitation"}</button>
        </div>
    </section>
</form>

<p class="sr-only" role="status">
    {#if i?.has}You have this space already, as “{i.has}”.{:else if i}{i.from} gives you {human(i.limitBytes)} of their storage.{/if}
</p>

<!-- Each on a line of its own: in one sentence, a user name could be made to look like the server. -->
{#snippet place(says: string)}
    <div class="card at">
        <p>{says}</p>
        <dl>
            {#each i.parts as p (p.label)}
                <dt>{p.label}</dt>
                <dd>{p.value}</dd>
            {/each}
            {#if kind}
                <dt>Kind</dt>
                <dd>{kind}</dd>
            {/if}
        </dl>
    </div>
{/snippet}

{#if i?.has}
    <HereAlready {v} bind:form={same} showSheet={m.host.showSheet}>{@render place("This is where your backups are.")}</HereAlready>
{:else if i}
    <form class="settings-grid" novalidate onsubmit={accept} bind:this={answer}>
        <section class="group" aria-labelledby="st-says">
            <div class="group-head">
                <h2 id="st-says" class="big">{i.from} gives you {human(i.limitBytes)} of their storage</h2>
                <div class="group-hint">
                    The invitation is for {i.to}, and can be accepted until {stamp(i.until)}. Accept one only from somebody you know.
                </div>
            </div>
            {@render place(`This is where your backups would go.${v.tried ? "" : " Spareshelf has not connected to it yet."}`)}
            <ul class="card terms">
                <li>
                    {#if v.found}
                        <strong>Whoever knows the password of the backups there can read yours.</strong>
                        What you add is encrypted with the same one before it leaves this PC.
                    {:else}
                        <strong>{i.from} can't read your backups.</strong>
                        They are encrypted before they leave this PC, with a password that only you get.
                    {/if}
                </li>
                <li>
                    <strong>{i.from} sees how much you keep there and when it changes,</strong>
                    and can delete all of it at any time.
                </li>
                <li>
                    <strong>{human(i.limitBytes)} is the most that fits.</strong>
                    A backup that would go over it is not sent, and Spareshelf says how much is missing.
                </li>
            </ul>
            <div class="infobar warn">
                <span class="ib-sev" aria-hidden="true"><Icon name="alert" /></span>
                <div class="ib-text">
                    <strong>Don't keep the only copy of anything important there.</strong>
                    The storage can break, and {i.from} can delete it. Three copies are the safe number: the one you use, and
                    two backups, one of them away from home.
                </div>
            </div>
            {#if !v.moving.asks}
                <Field label="Name" mid bind:value={v.name} error={v.wrongName} hint="What Spareshelf calls this storage." />
                {#if v.found}
                    <div class="infobar">
                        <span class="ib-sev" aria-hidden="true"><Icon name="check" /></span>
                        <div class="ib-text">
                            <strong>There are backups there already.</strong>
                            If you made them, on another PC or before, type the password they were made with. If you didn't, or
                            don't have it any more, ask {i.from} for another space. Don't use a password that somebody else tells
                            you: they could read everything you add.
                        </div>
                    </div>
                    <Field label="Backup password" mid type="password" bind:value={v.password} error={v.wrongPassword}
                        hint="It is on the recovery sheet of that storage." />
                {/if}
                <WhoseBackups whose={v.whose} />
                {#if v.refused}
                    <div class="infobar bad" role="alert">
                        <span class="ib-sev" aria-hidden="true"><Icon name="x" /></span>
                        <div class="ib-text"><strong>Not accepted.</strong> <span>{v.refused}</span></div>
                    </div>
                {/if}
                <div class="acts">
                    <button class="btn primary" type="submit" aria-disabled={v.accepting}>{v.accepting ? "Accepting…" : "Accept"}</button>
                    {#if v.accepting}
                        <span class="job-spinner" aria-hidden="true"></span>
                        <span role="status">This can take a minute over a slow connection.</span>
                    {/if}
                </div>
            {/if}
        </section>
    </form>
    {#if v.moving.asks}
        <SameStorage moving={v.moving} bind:form={same} again={() => accept()} />
    {/if}
{/if}

<style>
    .big {
        font: 600 20px/28px "Segoe UI Variable Display", "Segoe UI", system-ui, sans-serif;
        overflow-wrap: anywhere;
    }
    .group-hint {
        max-width: 90ch;
        overflow-wrap: anywhere;
    }
    .at p {
        margin: 0;
        color: var(--text-2);
    }
    .at dl {
        display: grid;
        grid-template-columns: max-content minmax(0, 1fr);
        gap: 4px 18px;
        margin: 10px 0 0;
        overflow-wrap: anywhere;
        user-select: text;
    }
    .at dt {
        color: var(--text-2);
    }
    .at dd {
        margin: 0;
    }
    /* The one that says whose machine it is. */
    .at dd:first-of-type {
        font-weight: 600;
    }
    .terms {
        display: grid;
        gap: 10px;
        padding: 14px 16px 14px 34px;
        line-height: 1.5;
        overflow-wrap: anywhere;
    }
    .terms strong {
        font-weight: 600;
    }
    .acts {
        display: flex;
        flex-wrap: wrap;
        align-items: center;
        gap: 8px 12px;
        padding-top: 10px;
    }
</style>
