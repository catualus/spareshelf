<!--
  Home on a PC that has never finished a backup: what has to happen before
  backups here are real, each with the place to do it. Somewhere to put them
  comes first, since nothing works without it. With a key stick plugged in, all
  of it can come from the stick in one step: the old PC's keys, storage,
  passwords and settings.
-->
<script lang="ts">
    import { App } from "../../../bindings/github.com/catualus/spareshelf/gui";
    import { age, count, listed, reason } from "../../format";
    import NewVersion from "./NewVersion.svelte";
    import { setUpFrom } from "./stick";

    export type SetupHost = {
        go(view: string): void;
        // The recovery sheet of a storage, on a page of its own.
        showSheet(name: string): void;
        refresh(): void;
        say(title: string, body: string): Promise<unknown>;
        askSecret(title: string, body: string, okLabel: string): Promise<string | null>;
        askChoice(title: string, body: string,
            options: { value: string; label: string; hint?: string }[], current: string): Promise<string | null>;
        toast(msg: string, kind?: "ok" | "bad" | "info"): void;
    };

    let { s, host }: { s: any; host: SetupHost } = $props();

    const repos = $derived<any[]>(s.repos ?? []);
    const withPw = $derived(repos.filter((r) => r.password).length);
    const sticks = $derived<any[]>(s.sticks ?? []);
    const folders = $derived<string[]>(s.folders ?? []);
    // Somebody else's storage takes nothing until its recovery sheet is kept.
    const sheetsDue = $derived<string[]>(s.sheetsDue ?? []);
    const shut = $derived(new Set(repos.filter((r) => r.lentBy && sheetsDue.includes(r.name)).map((r) => r.name)));

    // What is being done with a stick, which its button says.
    let busy = $state.raw<{ root: string; what: string }>();

    const fromStick = (st: { root: string; label: string }) => setUpFrom(host, st, async (what, work) => {
        busy = { root: st.root, what };
        try {
            return await work;
        } finally {
            busy = undefined;
        }
    });

    async function autoStart() {
        const err = await App.SetAutoStart(true);
        if (err) host.toast(err, "bad");
        else host.refresh();
    }
</script>

{#snippet icon(name: string)}
    <svg class="ic" aria-hidden="true"><use href="#i-{name}" /></svg>
{/snippet}

{#snippet mark(done: boolean)}
    <span class={["srow-icon", "mark", done && "done"]}>{@render icon(done ? "check" : "alert")}</span>
    <span class="visually-hidden">{done ? "Done:" : "To do:"}</span>
{/snippet}

<section class="setup" aria-labelledby="setup-title">
    <h2 id="setup-title">Set up this PC</h2>
    <p class="lede">Nothing has been backed up here yet. These are what backups need; each one says where to do it.</p>

    <ul class="srows">
        <!-- It comes with Spareshelf, so it is worth a word only once it is gone.
             Then it is the first thing to see to: storage needs it as well. -->
        {#if !s.restic}
            <li class="srow">
                {@render mark(false)}
                <span class="srow-text">
                    <span>Restic</span>
                    <small>{s.resticError}</small>
                </span>
            </li>
        {/if}
        {#if s.noStorage}
            <li class={["srow", !sticks.length && "primary"]}>
                <span class="srow-icon">{@render icon("drive")}</span>
                <span class="srow-text">
                    <span>Where should your backups go?</span>
                    <small>
                        A USB drive, a NAS, a server of your own or space online. Spareshelf sets it up with you. An invitation to
                        somebody else's storage is opened there too.
                    </small>
                </span>
                <span class="srow-side">
                    <button class={["btn", !sticks.length && "primary"]} type="button" onclick={() => host.go("storage")}>Add storage</button>
                </span>
            </li>
        {/if}
        <!-- Once this PC has copied its own, it no longer takes another's settings. -->
        {#if !s.keysCopied}
            <li class={["srow", sticks.length && "primary"]}>
                <span class="srow-icon">{@render icon("key")}</span>
                <span class="srow-text">
                    <span>Moving from another PC?</span>
                    <small>
                        {#if sticks.length}
                            Set this one up from your key stick: storage, keys, passwords and every setting, in one step.
                        {:else}
                            Plug in the USB stick that the key vault was copied to, and this PC can take everything from it in one step.
                        {/if}
                    </small>
                </span>
                {#if sticks.length}
                    <span class="srow-side">
                        {#each sticks as st (st.root)}
                            <button class="btn primary" type="button" disabled={!!busy} onclick={() => fromStick(st)}>
                                {busy?.root === st.root ? busy?.what : `Set up from ${st.label}`}
                            </button>
                        {/each}
                    </span>
                {/if}
            </li>
        {/if}
    </ul>

    {#if s.noStorage || !s.keysCopied}
        <h3 class="sec">{s.noStorage ? "After that" : "Or one at a time"}</h3>
    {/if}
    <ul class="srows">
        {#if !s.noStorage}
            <li class="srow">
                {@render mark(true)}
                <span class="srow-text">
                    <span>Storage</span>
                    <small>There is somewhere to put backups: {listed(repos.map((r) => r.name))}.</small>
                </span>
            </li>
        {/if}
        {#if withPw < repos.length}
            <li class="srow">
                {@render mark(false)}
                <span class="srow-text">
                    <span>Backup passwords</span>
                    <small>{repos.length === 1 ? "It can't be opened on this PC yet." : `${count(withPw)} of ${count(repos.length)} can be opened on this PC.`}</small>
                </span>
                <span class="srow-side"><button class="btn" type="button" onclick={() => host.go("settings")}>Set them in Settings</button></span>
            </li>
        {/if}
        {#each sheetsDue as name (name)}
            <li class="srow">
                {@render mark(false)}
                <span class="srow-text">
                    <span>Recovery sheet for {name}</span>
                    <small>
                        {shut.has(name) ? "Nothing is backed up there before it is saved. " : ""}Without it nobody can open the
                        backups there once this PC is gone.
                    </small>
                </span>
                <span class="srow-side"><button class="btn" type="button" onclick={() => host.showSheet(name)}>Save it</button></span>
            </li>
        {/each}
        <li class="srow">
            {@render mark(!!s.keysCopied)}
            <span class="srow-text">
                <span>Key vault</span>
                <small>{s.keysCopied ? "Copied. Keep the copy away from this PC, and a new one can take over from it."
                    : s.keyVault ? "Nothing is on a USB stick yet. Once your passwords and settings are, a new PC can take over in one step."
                    : "Puts your keys, passwords and settings on a USB stick, so a new PC can take over in one step."}</small>
            </span>
            {#if !s.keysCopied}
                <span class="srow-side"><button class="btn" type="button" onclick={() => host.go("keys")}>{s.keyVault ? "Copy them" : "Set it up"}</button></span>
            {/if}
        </li>
        <li class="srow">
            {@render mark(!!s.autoStart)}
            <span class="srow-text">
                <span>Start when you sign in</span>
                <small>{s.autoStart ? "Backups run on schedule without opening Spareshelf." : "Scheduled backups only run while Spareshelf is running."}</small>
            </span>
            {#if !s.autoStart}
                <span class="srow-side"><button class="btn" type="button" onclick={autoStart}>Turn it on</button></span>
            {/if}
        </li>
        <li class="srow">
            {@render mark(!!s.monitoring)}
            <span class="srow-text">
                <span>Monitoring</span>
                <small>{s.monitoring ? "Healthchecks.io hears when backups stop." : "Optional. Healthchecks.io emails you if backups stop, even when this PC is off."}</small>
            </span>
            {#if !s.monitoring}
                <span class="srow-side"><button class="btn" type="button" onclick={() => host.go("settings")}>Add it in Settings</button></span>
            {/if}
        </li>
        <!-- Most storage lets its old backups be deleted without one. -->
        {#if s.needsMaintenanceKey}
            <li class="srow">
                {@render mark(!!s.maintenanceKey)}
                <span class="srow-text">
                    <span>Maintenance key</span>
                    <small>{s.maintenanceKey ? "Old backups can be deleted to free space." : "Without it, old backups are never deleted and the storage only fills."}</small>
                </span>
                {#if !s.maintenanceKey}
                    <span class="srow-side"><button class="btn" type="button" onclick={() => host.go("settings")}>Set it in Settings</button></span>
                {/if}
            </li>
        {/if}
        <li class="srow">
            {@render mark(false)}
            <span class="srow-text">
                <span>First backup</span>
                {#if s.failed && !s.noStorage}
                    <small class="wrong">{s.failed.folder} failed {age(Date.now() - Date.parse(s.failed.at))} ago. {reason(s.failed.reason || "Activity has the details")}</small>
                {/if}
                <small>
                    {#if s.paused}
                        Scheduled backups are paused, so nothing starts by itself. You can resume them in Settings.
                    {:else if s.failed && !s.noStorage}
                        It is tried again by itself. In Folders you can try it at once.
                    {:else if folders.length}
                        It starts by itself{s.noStorage ? " once there is storage" : shut.size ? " once the recovery sheet is saved" : ""}, with {listed(folders)}. You can choose others.
                    {:else}
                        Choose your folders and back them up. Home shows how they're doing from then on.
                    {/if}
                </small>
            </span>
            <span class="srow-side"><button class="btn" type="button" onclick={() => host.go("sources")}>Go to Folders</button></span>
        </li>
    </ul>
</section>

<!-- It may be what keeps the first backup from working that the new one puts right. -->
{#if s.newVersion}<NewVersion version={s.newVersion} mine={s.version} {host} />{/if}

<style>
    .setup h2 {
        margin: 0 0 4px;
        font: 600 20px/28px "Segoe UI Variable Display", "Segoe UI", system-ui, sans-serif;
    }
    .lede {
        margin: 0 0 16px;
        color: var(--text-2);
    }
    .sec {
        margin: 24px 0 8px;
        font-size: 14px;
        font-weight: 600;
    }
    .srow.primary {
        border-color: var(--accent-line);
    }
    .wrong {
        color: var(--danger);
        overflow-wrap: anywhere;
    }
    .mark {
        color: var(--text-3);
    }
    .mark.done {
        color: var(--ok);
    }
    .visually-hidden {
        position: absolute;
        width: 1px;
        height: 1px;
        overflow: hidden;
        clip-path: inset(50%);
        white-space: nowrap;
    }
</style>
