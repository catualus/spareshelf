<!--
  Add storage: where backups go. The page asks for what only a person can know,
  looks at what is there without changing any of it, and then makes the storage
  or opens the backups it found. An invitation knows all of that already, and has
  a way of its own (Invite.svelte). Storage that is on the list and has turned up
  somewhere else is not added again (SameStorage.svelte). What comes after any of
  them is Ready.svelte.
-->
<script lang="ts">
    import { tick } from "svelte";
    import { copy } from "../../clipboard";
    import { human } from "../../dom";
    import CopyBlock from "../../ui/CopyBlock.svelte";
    import Field from "../../ui/Field.svelte";
    import { card, carryOn, lost } from "../../ui/focus";
    import Icon from "../../ui/Icon.svelte";
    import RadioCards from "../../ui/RadioCards.svelte";
    import Invite from "./Invite.svelte";
    import { KINDS, OTHER, type StorageModel } from "./model.svelte";
    import Ready from "./Ready.svelte";
    import SameStorage from "./SameStorage.svelte";
    import WhoseBackups from "./WhoseBackups.svelte";

    let { m }: { m: StorageModel } = $props();

    const f = $derived(m.found);

    let where = $state<HTMLFormElement>();
    let next = $state<HTMLFormElement>();

    // The button that was pressed is gone while it works, and the keyboard with it.
    const checkButton = () => (lost() ? where?.querySelector<HTMLElement>("button[type=submit]") : null);
    // What is asked about storage that one has already: SameStorage.svelte.
    const same = () => (m.moving.asks ? next?.querySelector<HTMLElement>("h2") : null);

    async function check(e?: Event) {
        e?.preventDefault();
        await m.check();
        await carryOn([where, next], () => {
            const fields = [...(next?.querySelectorAll("input") ?? [])];
            return same() ?? fields.find((i) => !i.value) ?? fields[0] ?? checkButton();
        });
    }

    // With a drive picked from the list the keyboard stays there, for whoever
    // is still going through them.
    async function look(picking: Promise<void>) {
        await picking;
        await tick();
        next?.scrollIntoView({ block: "nearest" });
    }

    async function stop() {
        m.stop();
        await tick();
        checkButton()?.focus();
    }

    async function add(e: SubmitEvent) {
        e.preventDefault();
        const asked = m.whose.asks;
        await m.add();
        if (!m.ready) await carryOn([where, next], () => same() ?? (m.whose.asks !== asked ? card(next) : checkButton()));
    }

    // The button that makes the key is gone once there is one, and its line is
    // copied next.
    async function makeKey() {
        await m.makeKey();
        await tick();
        if (document.activeElement === document.body) where?.querySelector<HTMLElement>(".line button")?.focus();
    }
</script>

{#snippet head(title: string, hint: string)}
    <div class="group-head">
        <h2 id="st-what">{title}</h2>
        <div class="group-hint">{hint}</div>
    </div>
{/snippet}

<!-- What was found there, and what to know of the place. -->
{#snippet at(says: string)}
    <div class="infobar">
        <span class="ib-sev" aria-hidden="true"><Icon name="check" /></span>
        <div class="ib-text">
            {says} <strong>{f.where}</strong>
            {#if f.totalBytes}<p class="ib-detail">{human(f.freeBytes)} free of {human(f.totalBytes)}</p>{/if}
        </div>
    </div>
    {#each f.cautions ?? [] as c (c)}
        <div class="infobar warn">
            <span class="ib-sev" aria-hidden="true"><Icon name="alert" /></span>
            <div class="ib-text">{c}</div>
        </div>
    {/each}
{/snippet}

{#if m.ready}
    <Ready {m} />
{:else}
    <div class="settings-grid">
        <form class="settings-grid" novalidate inert={m.busy} onsubmit={check} oninput={m.stop} bind:this={where}>
            <section class="group" aria-labelledby="st-where">
                <div class="group-head">
                    <h2 id="st-where" class="big">Where should your backups go?</h2>
                    <div class="group-hint">
                        A USB drive is the quickest start. Storage away from home also survives a fire or a burglary.
                        Everything is encrypted before it leaves this PC, and you can add more storage later.
                    </div>
                </div>
                <RadioCards tiles label="Where should your backups go?" value={m.kind} options={KINDS} onpick={m.setKind} />
            </section>

            {#if m.kind !== "invite"}
                <section class="group" aria-labelledby="st-what">
                    {#if m.kind === "folder"}
                        {@render head("Which drive?", m.places.length
                            ? "Spareshelf keeps to a folder of its own there and leaves everything else on the drive alone."
                            : "No USB drive or second disk is plugged in. Plug one in and it shows up here, or choose a folder.")}
                        {#if m.places.length}
                            <RadioCards label="Which drive?" value={m.chosen} options={m.placeCards}
                                error={m.chosen === OTHER ? "" : m.wrong("path")} onpick={(v) => look(m.pick(v))} />
                        {/if}
                        {#if m.chosen === OTHER}
                            <Field label="Folder" wide bind:value={m.folder} error={m.wrong("path")} placeholder="E:\Backups">
                                <button class="btn field-act" type="button" onclick={() => look(m.pickFolder())}>Choose…</button>
                            </Field>
                        {/if}
                    {:else if m.kind === "nas"}
                        {@render head("Which folder?", "Spareshelf can use any folder that File Explorer can open.")}
                        <Field label="Folder" wide bind:value={m.share} error={m.wrong("path")} placeholder="\\nas\backups"
                            hint="When Windows asks for a user name and password there, have it remember them. Spareshelf gets in with those, also after a restart.">
                            <button class="btn field-act" type="button" onclick={() => look(m.pickFolder())}>Choose…</button>
                        </Field>
                    {:else if m.kind === "hetzner"}
                        {@render head("Which Storage Box?", "In Hetzner's console, turn on External reachability for the box. Without it, nothing outside of Hetzner gets in.")}
                        <Field label="User name" mid bind:value={m.box.user} error={m.wrong("user")} placeholder="u123456"
                            hint="Hetzner shows it beside the box. That of a sub-account works too." />
                        <Field label="Password" mid type="password" bind:value={m.box.secret} error={m.wrong("secret")} />
                        <Field label="Folder (optional)" mid bind:value={m.box.folder} error={m.wrong("folder")} placeholder="spareshelf"
                            hint="Where in the box the backups go." />
                    {:else if m.kind === "sftp"}
                        {@render head("Which server?", "Whatever you sign in to it with now works here as well.")}
                        <Field label="Server" mid bind:value={m.server.host} error={m.wrong("host")} placeholder="nas.local"
                            hint="Its name or its address." />
                        <Field label="Port" type="number" min={1} max={65535} bind:value={m.server.port} error={m.wrong("port")}
                            hint="22, unless the server was set up otherwise." />
                        <Field label="User name" mid bind:value={m.server.user} error={m.wrong("user")} />
                        <div class="how">
                            <RadioCards tiles label="How do you sign in?" value={m.server.byKey ? "key" : "password"}
                                options={[
                                    { value: "password", label: "With a password", hint: "Kept encrypted on this PC." },
                                    { value: "key", label: "With an SSH key", hint: "One without a passphrase: backups run with nobody there to type it." },
                                ]}
                                onpick={(v) => { m.stop(); m.server.byKey = v === "key"; }} />
                        </div>
                        {#if m.server.byKey}
                            <Field label="Private key" wide bind:value={m.server.keyFile} error={m.wrong("keyFile")}
                                hint="Spareshelf can also make a key for this PC, which you then add on the server.">
                                <button class="btn field-act" type="button" onclick={m.pickKey}>Choose…</button>
                                {#if m.ownKey.public && m.server.keyFile === m.ownKey.path}
                                    <div class="line">
                                        <p>
                                            Add this line on the server, to the file <code>.ssh/authorized_keys</code> of that user or where your
                                            provider asks for a public key. It is no secret.
                                        </p>
                                        <CopyBlock text={m.ownKey.public} what="The line" label="Copy the line" toast={m.host.toast} />
                                    </div>
                                {:else}
                                    <div class="field-acts"><button class="btn sm" type="button" onclick={makeKey}>Make a key for this PC</button></div>
                                {/if}
                            </Field>
                        {:else}
                            <Field label="Password" mid type="password" bind:value={m.server.secret} error={m.wrong("secret")} />
                        {/if}
                        <Field label="Folder (optional)" mid bind:value={m.server.folder} error={m.wrong("folder")} placeholder="spareshelf"
                            hint="Counted from where you land when you sign in. Begin with / to count from the top of the server." />
                    {:else}
                        {@render head("Which bucket?", "Your provider shows these where you make a bucket and an access key. A bucket used for nothing else is best.")}
                        <Field label="Address" mid bind:value={m.bucket.endpoint} error={m.wrong("endpoint")}
                            placeholder="s3.eu-central-1.amazonaws.com" hint="Providers call it the endpoint." />
                        <Field label="Bucket" mid bind:value={m.bucket.bucket} error={m.wrong("bucket")} />
                        <Field label="Access key ID" mid bind:value={m.bucket.keyId} error={m.wrong("keyId")} />
                        <Field label="Secret key" mid type="password" bind:value={m.bucket.secret} error={m.wrong("secret")}
                            hint="Providers show it once, when the key is made." />
                        <Field label="Region (optional)" mid bind:value={m.bucket.region} error={m.wrong("region")}
                            hint="Only if your provider names one, such as eu-central-1." />
                        <Field label="Folder (optional)" mid bind:value={m.bucket.folder} error={m.wrong("folder")} placeholder="spareshelf"
                            hint="Where in the bucket the backups go." />
                    {/if}
                    {#if m.trouble}
                        <div class="infobar bad" role="alert">
                            <span class="ib-sev" aria-hidden="true"><Icon name="x" /></span>
                            <div class="ib-text">{m.trouble}</div>
                        </div>
                    {/if}
                    {#if m.checking}
                        <div class="acts">
                            <span class="job-spinner" aria-hidden="true"></span>
                            <span>Looking at what is there…</span>
                            <button class="btn" type="button" onclick={stop}>Stop</button>
                        </div>
                    {:else if !f && (m.kind !== "folder" || m.chosen)}
                        <div class="acts">
                            <button class="btn primary" type="submit">{m.trouble ? "Check again" : "Check"}</button>
                        </div>
                    {/if}
                </section>
            {/if}
        </form>

        {#if m.kind === "invite"}
            <Invite {m} />
        {/if}

        <p class="sr-only" role="status">
            {#if m.checking}
                Looking at what is there.
            {:else if f}
                {f.unused ? "There is storage already at" : f.found ? "There are backups at" : "New storage can be made at"} {f.where}.
            {/if}
        </p>

        {#if f && m.moving.asks}
            <SameStorage moving={m.moving} bind:form={next} again={() => check()}>
                {@render at("Now they are at")}
            </SameStorage>
        {:else if f}
            <form class="settings-grid" novalidate onsubmit={add} bind:this={next}>
                <section class="group" aria-labelledby="st-next">
                    <div class="group-head">
                        <h2 id="st-next">
                            {f.unused ? "There is storage there already" : f.found ? "There are backups there already" : "New storage"}
                        </h2>
                        <div class="group-hint">
                            {#if f.unused}
                                Nothing is stored in it yet. Type the password it was made with. If nobody has that, delete the folder,
                                then check again.
                            {:else if f.found}
                                Type the password they were made with. What is there stays, and what this PC backs up is added beside it.
                            {:else if m.goesOn}
                                Spareshelf began to make this storage before and was interrupted. The button below finishes it.
                            {:else}
                                Nothing has been made yet. The button below does that.
                            {/if}
                        </div>
                    </div>
                    {@render at(f.unused ? "It is at" : f.found ? "They are at" : "The backups go to")}
                    <Field label="Name" mid bind:value={m.name} error={m.wrongName} hint="What Spareshelf calls this storage." />
                    {#if f.found}
                        <Field label="Backup password" mid type="password" bind:value={m.oldPassword} error={m.wrongPassword}
                            hint={f.password ? "Spareshelf still has it from when it made this storage."
                                : f.unused ? "Whoever made this storage has it."
                                : "It is on the recovery sheet of that storage."} />
                    {:else}
                        <Field label="Backup password" mid bind:value={m.newPassword} error={m.wrongPassword}
                            hint="Nobody can read the backups without it. You don't have to remember it: it goes on the recovery sheet, which comes next.">
                            <div class="field-acts">
                                <button class="btn sm" type="button" onclick={() => copy(m.newPassword, m.host.toast, "The password")}>Copy</button>
                                {#if !m.goesOn}
                                    <button class="btn sm" type="button" onclick={m.anotherPassword}>Make another</button>
                                {/if}
                            </div>
                        </Field>
                    {/if}
                    <WhoseBackups whose={m.whose} />
                    {#if m.refused}
                        <div class="infobar bad" role="alert">
                            <span class="ib-sev" aria-hidden="true"><Icon name="x" /></span>
                            <div class="ib-text"><strong>{f.found ? "Not added." : "Not created."}</strong> <span>{m.refused}</span></div>
                            <button class="btn" type="button" onclick={() => check()}>Check again</button>
                        </div>
                    {/if}
                    <div class="acts">
                        <button class="btn primary" type="submit" aria-disabled={m.adding}>
                            {#if m.adding}
                                {f.found ? "Adding…" : "Creating…"}
                            {:else}
                                {f.found ? "Add storage" : m.goesOn ? "Finish creating storage" : "Create storage"}
                            {/if}
                        </button>
                        {#if m.adding}
                            <span class="job-spinner" aria-hidden="true"></span>
                            <span role="status">This can take a minute over a slow connection.</span>
                        {:else if f.unused && !m.refused}
                            <button class="btn" type="button" onclick={() => check()}>Check again</button>
                        {/if}
                    </div>
                </section>
            </form>
        {/if}
    </div>
{/if}

<style>
    .big {
        font: 600 20px/28px "Segoe UI Variable Display", "Segoe UI", system-ui, sans-serif;
    }
    .group-hint {
        max-width: 90ch;
    }
    .how {
        padding: 5px 0;
    }
    .acts {
        display: flex;
        flex-wrap: wrap;
        align-items: center;
        gap: 8px 12px;
        padding-top: 10px;
    }
    .line {
        display: grid;
        gap: 6px;
        padding-top: 10px;
        font-size: 13px;
        color: var(--text-2);
    }
    .line p {
        margin: 0;
    }
    .line code {
        font-family: ui-monospace, "Cascadia Mono", Consolas, monospace;
        font-size: 12px;
    }
</style>
