<!--
  Give somebody a part of a storage: who it is for and how much, the login they
  get, and the invitation. The login is made by hand, somewhere else, so Spareshelf
  signs in with it first and looks how far it gets. Only one that opens their part
  and nothing besides can be given away.
-->
<script lang="ts">
    import { human } from "../../dom";
    import { count } from "../../format";
    import Field from "../../ui/Field.svelte";
    import { carryOn, lost } from "../../ui/focus";
    import Icon from "../../ui/Icon.svelte";
    import RadioCards from "../../ui/RadioCards.svelte";
    import Drive from "./Drive.svelte";
    import Given from "./Given.svelte";
    import { gave, quotaFor, SHARED, type GiveModel } from "./model.svelte";
    import Steps from "./Steps.svelte";

    let { m }: { m: GiveModel } = $props();

    const s = $derived(m.start);
    const t = $derived(m.result);
    const nas = $derived(m.kind === "nas");
    // Who it is for, as it goes into a sentence, before anybody was named too.
    const who = $derived(m.to.trim() || "them");
    const size = $derived(human(m.limitBytes));
    const stops = $derived(((t?.findings ?? []) as any[]).filter((f) => f.stops));
    const notes = $derived(((t?.findings ?? []) as any[]).filter((f) => !f.stops));

    const room = $derived.by(() => {
        const free: number = s.freeBytes ?? 0, given: any[] = s.given ?? [];
        return [
            `Spareshelf never stores more than ${m.limitBytes ? size : "this"} for them.`,
            !free ? "" : m.limitBytes > free ? `That is more than the ${human(free)} that is free there now.` : `${human(free)} is free there now.`,
            nas ? "Set a limit on the NAS as well, and that one holds whatever anybody does." : "Somebody who uses the login with another program could store more.",
            given.length ? `${gave(given)} before.` : "",
        ].filter(Boolean).join(" ");
    });

    let form = $state<HTMLFormElement>();
    let make = $state<HTMLFormElement>();

    const goOn = (f: HTMLFormElement | undefined) => f?.querySelector<HTMLElement>("button[type=submit]");

    async function test(e: SubmitEvent) {
        e.preventDefault();
        await m.test();
        // The button that was pressed is gone while it works, and the keyboard with it.
        await carryOn([form, make], () => (m.testing ? null : goOn(make) ?? (lost() ? goOn(form) : null)));
    }

    async function stop() {
        m.stop();
        await carryOn([form], () => goOn(form));
    }

    async function give(e: SubmitEvent) {
        e.preventDefault();
        await m.give();
        if (!m.given) await carryOn([form, make]);
    }
</script>

{#if s.error}
    <div class="infobar bad" role="alert">
        <span class="ib-sev" aria-hidden="true"><Icon name="x" /></span>
        <div class="ib-text">{s.error}</div>
        <button class="btn" type="button" onclick={() => m.finish("settings")}>Open Settings</button>
    </div>
{:else if m.given}
    <Given {m} />
{:else if m.kind === "folder"}
    <Drive {m} />
{:else}
    <div class="settings-grid">
        <form class="settings-grid" novalidate inert={m.giving} onsubmit={test} oninput={m.stop} bind:this={form}>
            <section class="group" aria-labelledby="gv-who">
                <div class="group-head">
                    <h2 id="gv-who" class="big">Give somebody a part of {m.storage}</h2>
                    <p class="lede">
                        They back up into it from their own PC, which encrypts everything first. You see how much they keep and
                        when it changes, and never what it is. It stays your storage, in your name, so give a part of it only to
                        people you trust.
                    </p>
                </div>
                <Field label="Their name" mid bind:value={m.to} error={m.wrong("to")} placeholder="Ann" />
                <Field label="Your name" mid bind:value={m.from} error={m.wrong("owner")}
                    hint="They see it beside the storage, and know whose it is." />
                <Field label="Room for them, in GiB" type="number" bind:value={m.size} error={m.wrong("limit")} hint={room} />
            </section>

            <section class="group" aria-labelledby="gv-login">
                <div class="group-head">
                    <h2 id="gv-login">{nas ? `A folder for ${who}` : `A login for ${who}`}</h2>
                    <div class="group-hint">
                        {#if nas}
                            It has to be one that only their user and yours can open. You make it on the NAS.
                        {:else}
                            It has to open their part and nothing else. You make it, and Spareshelf tests it before anybody gets it.
                        {/if}
                    </div>
                </div>
                {#if !s.kind}
                    <RadioCards tiles label="What kind of storage is {m.storage}?" value={m.kind} options={SHARED} onpick={m.setKind} />
                {/if}
                <Steps kind={m.kind} {who} account={m.account} toast={m.host.toast}
                    quota={m.limitBytes ? quotaFor(m.limitBytes) : "the size above and 10\u00a0GiB"} />
                {#if m.kind === "hetzner"}
                    <Field label="User name" mid bind:value={m.box.user} error={m.wrong("user")} placeholder="u123456-sub1" />
                    <Field label="Password" mid type="password" bind:value={m.box.secret} error={m.wrong("secret")}
                        hint="The one of the sub-account, not of the box." />
                    <Field label="Folder (optional)" mid bind:value={m.box.folder} error={m.wrong("folder")} placeholder="spareshelf"
                        hint="Where in their folder the backups go." />
                {:else if nas}
                    <Field label="Folder" wide bind:value={m.share} error={m.wrong("path")} placeholder="\\nas\ann">
                        <button class="btn field-act" type="button" onclick={m.pickFolder}>Choose…</button>
                    </Field>
                {:else if m.kind === "sftp"}
                    <Field label="Server" mid bind:value={m.server.host} error={m.wrong("host")} placeholder="203.0.113.5"
                        hint="The address that reaches it from their home." />
                    <Field label="Port" type="number" min={1} max={65535} bind:value={m.server.port} error={m.wrong("port")}
                        hint="22, unless the server was set up otherwise." />
                    <Field label="User name" mid bind:value={() => m.user, m.setUser} error={m.wrong("user")} placeholder="ann"
                        hint="The commands above use it." />
                    <Field label="Password" mid type={m.visible ? "text" : "password"} bind:value={m.server.secret} error={m.wrong("secret")}
                        hint="It is in the invitation, so they never have to type it.">
                        <div class="field-acts"><button class="btn sm" type="button" onclick={m.makePassword}>Make one up</button></div>
                    </Field>
                    <Field label="Folder (optional)" mid bind:value={m.server.folder} error={m.wrong("folder")} placeholder="spareshelf"
                        hint="Counted from where they land when they sign in." />
                {:else}
                    <Field label="Address" mid bind:value={m.bucket.endpoint} error={m.wrong("endpoint")}
                        placeholder="s3.eu-central-1.amazonaws.com" hint="Providers call it the endpoint." />
                    <Field label="Bucket" mid bind:value={m.bucket.bucket} error={m.wrong("bucket")} />
                    <Field label="Access key ID" mid bind:value={m.bucket.keyId} error={m.wrong("keyId")} />
                    <Field label="Secret key" mid type="password" bind:value={m.bucket.secret} error={m.wrong("secret")}
                        hint="Providers show it once, when the key is made." />
                    <Field label="Region (optional)" mid bind:value={m.bucket.region} error={m.wrong("region")}
                        hint="Only if your provider names one, such as eu-central-1." />
                    <Field label="Folder (optional)" mid bind:value={m.bucket.folder} error={m.wrong("folder")} placeholder="spareshelf"
                        hint="Where in the bucket their backups go." />
                {/if}
                {#if m.trouble}
                    <div class="infobar bad" role="alert">
                        <span class="ib-sev" aria-hidden="true"><Icon name="x" /></span>
                        <div class="ib-text">{m.trouble}</div>
                    </div>
                {/if}
                {#each stops as f (f.what)}
                    <div class="infobar bad">
                        <span class="ib-sev" aria-hidden="true"><Icon name="x" /></span>
                        <div class="ib-text"><strong>{f.what}</strong> {f.do ?? ""}</div>
                    </div>
                {/each}
                {#if m.testing}
                    <div class="acts">
                        <span class="job-spinner" aria-hidden="true"></span>
                        <span>{nas ? "Looking at that folder…" : "Signing in with it and looking around…"}</span>
                        <button class="btn" type="button" onclick={stop}>Stop</button>
                    </div>
                {:else if !t?.passed}
                    <div class="acts">
                        <button class="btn primary" type="submit">
                            {t || m.trouble ? "Test it again" : nas ? "Test the folder" : "Test the login"}
                        </button>
                        {#if stops.length}
                            <span class="note">Nobody can be given this {nas ? "folder" : "login"} while that is so.</span>
                        {/if}
                    </div>
                {/if}
            </section>
        </form>

        <p class="sr-only" role="status">
            {#if m.testing}Testing it.{:else if t?.passed}It passed the test.{:else if stops.length}It can't be given away yet. Things to change: {count(stops.length)}.{/if}
        </p>

        {#if t?.passed}
            <form class="settings-grid" novalidate onsubmit={give} bind:this={make}>
                <section class="group" aria-labelledby="gv-give">
                    <div class="group-head">
                        <h2 id="gv-give">{size} for {who}</h2>
                        <div class="group-hint">
                            {#if nas}
                                Spareshelf leaves a note in the folder that says how much room they have, and writes down for you what
                                they need to know.
                            {:else}
                                The invitation is a file with the address, that login and the size in it, locked with a code.
                                Nothing else of yours is in it. Spareshelf keeps the login on this PC too, encrypted for your Windows
                                account, so that you can see how much they use and take the space back.
                            {/if}
                        </div>
                    </div>
                    <div class="infobar">
                        <span class="ib-sev" aria-hidden="true"><Icon name="check" /></span>
                        <div class="ib-text">
                            {#if nas}
                                <strong>That folder is good to give away.</strong> Nothing is in {t.where}, and Spareshelf can store there.
                            {:else}
                                <strong>That login is good to give away.</strong> It can store and delete in {t.where}, and gets to
                                nothing of yours.
                            {/if}
                        </div>
                    </div>
                    {#each notes as f (f.what)}
                        <div class="infobar warn">
                            <span class="ib-sev" aria-hidden="true"><Icon name="alert" /></span>
                            <div class="ib-text"><strong>{f.what}</strong> {f.do ?? ""}</div>
                        </div>
                    {/each}
                    {#if m.refused}
                        <div class="infobar bad" role="alert">
                            <span class="ib-sev" aria-hidden="true"><Icon name="x" /></span>
                            <div class="ib-text"><strong>Not done.</strong> <span>{m.refused}</span></div>
                        </div>
                    {/if}
                    <div class="acts">
                        <button class="btn primary" type="submit" aria-disabled={m.giving}>
                            {#if m.giving}Getting it ready…{:else}{nas ? "Give them the folder" : "Make the invitation"}{/if}
                        </button>
                        {#if m.giving}<span class="job-spinner" aria-hidden="true"></span>{/if}
                    </div>
                </section>
            </form>
        {/if}
    </div>
{/if}

<style>
    .big {
        font: 600 20px/28px "Segoe UI Variable Display", "Segoe UI", system-ui, sans-serif;
        overflow-wrap: anywhere;
    }
    .lede {
        margin: 4px 0 0;
        max-width: 76ch;
        color: var(--text-2);
    }
    .group-head {
        overflow-wrap: anywhere;
    }
    .group-hint {
        max-width: 90ch;
    }
    .acts {
        display: flex;
        flex-wrap: wrap;
        align-items: center;
        gap: 8px 12px;
        padding-top: 10px;
        overflow-wrap: anywhere;
    }
    .note {
        font-size: 12px;
        color: var(--text-2);
    }
</style>
