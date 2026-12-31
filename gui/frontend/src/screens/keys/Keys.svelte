<!--
  The Keys screen: copies of secret keys on USB sticks, with the passwords of the
  storage and Spareshelf's settings beside them, each under a vault password that is
  typed when needed and never saved. A copy online as well is there only for whoever
  wrote its address into the settings. The flows behind each button are in flows.ts.
-->
<script lang="ts">
    import { App } from "../../../bindings/github.com/catualus/spareshelf/gui";
    import { human, stamp } from "../../dom";
    import { listed, plural } from "../../format";
    import Empty from "../../ui/Empty.svelte";
    import MidPath from "../../ui/MidPath.svelte";
    import Switch from "../../ui/Switch.svelte";
    import * as flow from "./flows";
    import type { KeysModel } from "./model.svelte";

    let { m }: { m: KeysModel } = $props();

    const v = $derived(m.data ?? {});
    const items = $derived<any[]>(v.items ?? []);
    const sticks = $derived<any[]>(v.sticks ?? []);
    const loose = $derived<{ path: string; for: string[] }[]>(v.loose ?? []);
    const busy = $derived(!!m.busy);
    // Nothing in the app can set one up, so nobody else is told that they have none.
    const hasOnline = $derived(!!v.url || !!v.online);

    // Where things stand. Most people have no key file of their own, and the passwords of
    // their storage to lose all the same.
    const standing = $derived.by((): [title: string, about: string] => {
        const todo = items.filter((i) => i.state !== "ok").length, first: string = v.summary?.[0] ?? "";
        if (todo) return [`${plural(todo, "key")} need${todo === 1 ? "s" : ""} something`, first];
        if (v.state !== "ok") return [first || "Something needs doing", ""];
        if (items.length) return ["Every key is safe", "Each has the copies it should."];
        return v.passwordsOnUsb ? ["The passwords of your storage are safe", "They are on a USB stick, with Spareshelf's settings."]
            : ["There is nothing to keep safe yet", "The passwords of your storage are kept here once you have added some."];
    });

    function statePill(it: any): { cls: string; text: string } {
        const cls = it.state === "bad" ? "bad" : it.state === "warn" ? "warn" : "ok";
        const text = it.state === "ok" ? (it.usbOnly && !it.onPc ? "USB only" : "safe")
            : it.state === "bad" ? "at risk" : "to do";
        return { cls, text };
    }

    async function setUp() {
        const err = await App.SetUpKeys();
        if (err) return m.host.toast(err, "bad");
        await m.reload();
        await m.host.afterRemoval();
    }

    // Looking into the storage for the question can show that there is less to delete than the
    // warning says, or nothing.
    async function deleteLeak(l: any) {
        await m.host.confirmKeyDelete(l);
        await m.reload();
        const still = (m.data?.leaks ?? []).some((x: any) => x.itemId === l.itemId && x.sourceId === l.sourceId && x.repo === l.repo);
        if (!still) await m.host.afterRemoval();
    }

    async function stopSource(l: any) {
        const ok = await m.host.ask(`Stop backing up “${l.sourceName}”?`,
            "Every file in it is a key the vault looks after, so it need not be backed up as well. "
            + "This takes it off the list in Folders. The backups it has stay: "
            + "“Delete those backups” deletes them.", "Stop backing it up");
        if (!ok) return;
        const err = await App.RemoveSource(l.sourceId);
        if (err) m.host.toast(err, "bad");
        else await m.reload();
    }

    async function forget(it: any) {
        const ok = await m.host.ask(`Stop looking after ${it.name}?`,
            "The file stays where it is, and copies already made stay too. Spareshelf just stops "
            + "copying it and stops warning about it.", "Stop looking after it");
        if (!ok) return;
        const err = await App.RemoveKey(it.id);
        if (err) m.host.toast(err, "bad");
        else await m.reload();
    }

    async function addKey(folder: boolean) {
        const err = await App.AddKey(folder);
        if (err) m.host.toast(err, "bad");
        else await m.reload();
    }

    // A switch shows the saved value, or the one just chosen while it is
    // being applied. When the change is refused or cancelled the override
    // goes and the switch falls back to what is saved, which a plain prop
    // would not do: the switch would keep showing the refused value.
    let pending = $state<Record<string, boolean>>({});

    async function toggleUSBOnly(it: any, on: boolean) {
        pending[it.id] = on;
        try {
            await flow.setUSBOnly(m, it, on, v.covering?.[it.id] ?? []);
        } finally {
            delete pending[it.id];
        }
    }

    async function setRepoPasswords(on: boolean) {
        pending["#passwords"] = on;
        try {
            const err = await App.SetKeysRepoPasswords(on);
            if (err) m.host.toast(err, "bad");
            await m.reload();
        } finally {
            delete pending["#passwords"];
        }
    }
</script>

{#snippet alertIcon()}
    <svg class="ic" aria-hidden="true"><use href="#i-alert" /></svg>
{/snippet}
{#snippet btnIcon(name: string)}
    <svg class="ic" aria-hidden="true"><use href="#i-{name}" /></svg>
{/snippet}

{#if v.error}
    <div class="banner bad">{@render alertIcon()}<span>{v.error}</span></div>
{:else}
    {#if m.busy}
        <div class="banner" role="status"><span class="job-spinner"></span><span>{m.busy}</span></div>
    {/if}

    {#if !v.setUp}
        <Empty centered title="Keep your keys and passwords safe"
            hint={"Spareshelf puts your secret keys, the passwords of your storage and its own settings on a USB stick, encrypted, and reads them back to check. "
                + "A new PC can take over from the stick in one step.\n\nYou type the vault password each time; Spareshelf never saves it."}>
            <button class="btn primary" type="button" onclick={setUp}>{@render btnIcon("key")}Set up the key vault</button>
        </Empty>
    {:else}
        <!-- Keys that are in a backup and should not be. First, because nothing
             else on the screen matters as much, and the fix is two clicks away. -->
        {#each v.leaks ?? [] as l (l.itemId + "/" + l.sourceId + "/" + l.repo)}
            <div class={["banner", !l.plain && "bad"]}>
                {@render alertIcon()}
                <span class="prose">
                    {#if l.plain}
                        <!-- A policy key that has its password now, in source backups from
                             before: anyone who can open them can use it without one. -->
                        <strong>Older backups hold {l.itemName} without its password. </strong>
                        “{l.sourceName}” was backed up to “{l.repo}” with it before it had one
                        ({plural(l.backups, "backup")}, last {stamp(l.last)}). Anyone who can open those backups
                        can use the key without the password.
                        {l.gone ? "Delete them." : `Delete them, or have ${l.sourceName} leave its folder out, now that the vault looks after it.`}
                    {:else}
                        <strong>{l.itemName} is in a backup. </strong>
                        “{l.sourceName}” was backed up to “{l.repo}” with it
                        ({plural(l.backups, "backup")}, last {stamp(l.last)}). It should only be on USB. Copy it to a
                        USB stick first, then delete those backups. If the storage keeps snapshots of its own,
                        those hold a copy until they expire.
                    {/if}
                    {#if l.forgotten}
                        “{l.repo}” is no longer in Spareshelf. Add that storage again in Settings to delete them there.
                    {/if}
                    <!-- Not row-actions: those are dimmed until their table row is
                         hovered, and this is the most important button on the screen. -->
                    <span class="key-actions leak-actions">
                        <!-- The delete runs as a job in the bar; this banner goes
                             when it has finished and the run is recorded. -->
                        {#if !l.forgotten}
                            <button class="btn sm danger" type="button"
                                onclick={() => deleteLeak(l)}>
                                {@render btnIcon("trash")}Delete those backups
                            </button>
                        {/if}
                        {#if l.onlyKeys}
                            <button class="btn sm" type="button" title="Everything in it is looked after here now"
                                onclick={() => stopSource(l)}>Stop backing it up</button>
                        {/if}
                    </span>
                </span>
            </div>
        {/each}

        <!-- Where they stand, then the two kinds of copy, each with the act
             that makes it. Rows, as in Settings: the accent is kept for the
             one thing on the page that needs doing, when there is one. -->
        <div class="srows">
            <div class="srow">
                <span class={["srow-icon", "state", v.state === "ok" ? "ok" : v.state === "bad" ? "bad" : "warn"]}>{@render btnIcon(v.state === "ok" ? "check" : "alert")}</span>
                <span class="srow-text">
                    <span>{standing[0]}</span>
                    {#if standing[1]}<small>{standing[1]}</small>{/if}
                </span>
            </div>
            {#if hasOnline}
                <div class="srow">
                    <span class="srow-icon">{@render btnIcon("cloud")}</span>
                    <span class="srow-text">
                        <span>Online copy</span>
                        <small>{v.online ? `Made ${stamp(v.online.at)}. It holds every key except the USB-only ones.`
                            : "None yet. It would hold every key except the USB-only ones."}</small>
                        {#if v.url}<small class="mono" title={v.url}>{v.url}</small>{/if}
                    </span>
                    {#if v.url}
                        <span class="srow-side">
                            <button class="btn" type="button" disabled={busy} onclick={() => flow.backUpOnline(m)}>
                                {@render btnIcon("cloud")}Back up now
                            </button>
                        </span>
                    {/if}
                </div>
            {/if}
            {#each loose as k (k.path)}
                <div class="srow">
                    <span class="srow-icon state warn">{@render btnIcon("alert")}</span>
                    <span class="srow-text">
                        <span>{k.path.split("\\").at(-1)}</span>
                        <small>Spareshelf signs in with it for {listed(k.for)}. The key vault doesn't look after it, so no stick has it.</small>
                        <small class="mono" title={k.path}>{k.path}</small>
                    </span>
                    <span class="srow-side">
                        <button class="btn" type="button" disabled={busy} onclick={() => flow.lookAfter(m, k.path)}
                            title="Adds it to the keys below. The next copy to a stick has it.">Look after it</button>
                    </span>
                </div>
            {/each}
            {#each sticks as s (s.serial)}
                <div class="srow">
                    <span class={["srow-icon", s.fault && "state bad"]}>{@render btnIcon(s.fault ? "alert" : "download")}</span>
                    <span class="srow-text">
                        <span>{s.label}{s.root ? " (plugged in)" : ""}</span>
                        <small>{flow.stickLine(s)}</small>
                    </span>
                    <span class="srow-side">
                        {#if s.root && s.fault !== "gone"}
                            <button class="btn" type="button" disabled={busy} onclick={() => flow.checkStick(m, s)}
                                aria-label={`Check ${s.label}`}
                                title="Reads every byte of the copy back and looks for each key. Writes nothing.">Check</button>
                        {/if}
                        <button class="btn" type="button" disabled={busy} onclick={() => flow.forgetStick(m, s)}
                            aria-label={`Forget ${s.label}`}
                            title="For a stick that is lost, broken or formatted. Changes nothing on it.">Forget</button>
                    </span>
                </div>
            {/each}
            <div class="srow">
                <span class="srow-icon">{@render btnIcon("download")}</span>
                <span class="srow-text">
                    <span>{sticks.length ? "Copy to another USB stick" : "Copy to a USB stick"}</span>
                    <small>{!sticks.length ? "No stick holds a copy yet. A stick kept away from this PC survives what the PC doesn't."
                        : sticks.length === 1 ? "A second stick, kept in another place, is safer."
                        : "Or bring one of the sticks above up to date."}</small>
                </span>
                <span class="srow-side">
                    <button class={["btn", !sticks.length && "primary"]} type="button" disabled={busy} onclick={() => flow.copyToUSB(m)}>
                        {@render btnIcon("download")}Copy to USB…
                    </button>
                </span>
            </div>
        </div>

        <div class="section">
            <h2>Keys</h2>
            {#if !items.length}
                <Empty title="No keys" hint="Most people have none. If you sign in somewhere with a key file, such as an SSH key, add it below." />
            {:else}
                <table class="list fixed rows">
                    <thead>
                        <tr>
                            <th class="c-toggle">USB only</th>
                            <th>Key</th>
                            {#if hasOnline}<th class="c-copy">Online</th>{/if}
                            <th class="c-copy">USB</th>
                            <th class="c-status">State</th>
                            <th class="c-keyact"><span class="visually-hidden">Actions</span></th>
                        </tr>
                    </thead>
                    <tbody>
                        {#each items as it (it.id)}
                            {const pill = $derived(statePill(it))}
                            <tr>
                                <td>
                                    <Switch hideLabel label="Keep {it.name} on USB only"
                                        bind:checked={() => pending[it.id] ?? !!it.usbOnly, (on) => toggleUSBOnly(it, on)}
                                        disabled={busy}
                                        title={it.usbOnly
                                            ? "USB only: never online, and Spareshelf offers to remove it from this PC once a USB copy is checked"
                                            : v.url ? "Kept online and on USB"
                                            : "Kept on USB, and in the backups of its folder if that is backed up"} />
                                </td>
                                <td>
                                    <!-- The name wraps and the pill stays whole: with the pill
                                         inside a truncating name, "no password" was cut off first. -->
                                    <div class="name-line">
                                        <span class="name key-name" title={it.name}>{it.name}</span>
                                        {#if it.policy && it.password}
                                            <span class={["pill", it.password === "yes" ? "ok" : "warn"]}>
                                                {it.password === "yes" ? "password" : "no password"}
                                            </span>
                                        {/if}
                                    </div>
                                    <!-- The count, size and "not on this PC" sat at the end of
                                         the path, so a long path cut them off. -->
                                    <MidPath path={it.path}
                                        after={`· ${it.onPc ? `${plural(it.files, "file")}, ${human(it.bytes)}` : "not on this PC"}`} />
                                    {#each it.problems ?? [] as why (why)}<div class="sub-line">{why}</div>{/each}
                                </td>
                                {#if hasOnline}<td>{flow.onlineCell(it)}</td>{/if}
                                <td>{flow.usbCell(it)}</td>
                                <td><span class={["pill", pill.cls]}>{pill.text}</span></td>
                                <td>
                                    <div class="row-actions wrap">
                                        {#if it.protect}
                                            <button class="btn sm primary" type="button" disabled={busy}
                                                onclick={() => flow.addPassword(m, it)}>Add password</button>
                                        {/if}
                                        {#if it.staleIn?.length}
                                            <button class="btn sm danger" type="button" disabled={busy}
                                                title="Take the copies without a password out of {it.staleIn.map((p: any) => p.where === 'online' ? 'the online copy' : p.label).join(', ')}"
                                                onclick={() => flow.cleanupLater(m, it)}>Remove old copies</button>
                                        {/if}
                                        {#if it.online === "held"}
                                            <button class="btn sm danger" type="button" disabled={busy}
                                                onclick={() => flow.purgeOnline(m, it)}>Remove from online copy</button>
                                        {/if}
                                        {#if it.removable}
                                            <button class="btn sm danger" type="button" disabled={busy}
                                                onclick={() => flow.removeLater(m, it)}>Remove from PC</button>
                                        {/if}
                                        <!-- A USB-only key says why it stays when pressed:
                                             disabled, the reason was hover-only. -->
                                        <button class="btn sm" type="button" disabled={busy} aria-disabled={!!it.guarded}
                                            title={it.guarded
                                                ? "A USB-only key can't be forgotten: the vault is what keeps it out of every backup"
                                                : "Stop looking after this key. Its file and its copies stay."}
                                            aria-label="Forget {it.name}"
                                            onclick={() => it.guarded
                                                ? m.host.say(`${it.name} can't be forgotten`,
                                                    "It is a USB-only key: the vault is what keeps it out of every backup.")
                                                : forget(it)}>Forget</button>
                                    </div>
                                </td>
                            </tr>
                        {/each}
                    </tbody>
                </table>
            {/if}
            <div class="key-actions add-actions">
                <button class="btn" type="button" disabled={busy} onclick={() => addKey(false)}>{@render btnIcon("file")}Add key file…</button>
                <button class="btn" type="button" disabled={busy} onclick={() => addKey(true)}>{@render btnIcon("folder")}Add folder of keys…</button>
            </div>
        </div>

        <!-- What goes on the sticks besides the keys. -->
        <div class="section">
            <h2>On every USB copy</h2>
            <div class="srows">
                <div class="srow">
                    <span class="srow-icon">{@render btnIcon("key")}</span>
                    <span class="srow-text">
                        <span>The passwords of your storage</span>
                        <small>
                            What opens your backups is on this PC and on the recovery sheets, and nowhere else. With it on the
                            stick too, a dead PC doesn't take every backup with it. The stick's restic.exe and HOW TO
                            RESTORE.txt are enough to get at it without Spareshelf.
                        </small>
                        <small>{flow.PASSWORD_NOTE}</small>
                    </span>
                    <span class="srow-side">
                        <Switch hideLabel label="Put the passwords of your storage on every USB copy"
                            bind:checked={() => pending["#passwords"] ?? !!v.repoPasswords, setRepoPasswords} />
                    </span>
                </div>
            </div>
        </div>
    {/if}
{/if}

<style>
    .state.ok { color: var(--ok); }
    .state.warn { color: var(--warn); }
    .state.bad { color: var(--danger); }
    .mono {
        font-family: ui-monospace, "Cascadia Mono", Consolas, monospace;
        overflow: hidden; text-overflow: ellipsis; white-space: nowrap;
    }
    .leak-actions {
        display: flex;
        margin-top: 8px;
    }
    .add-actions {
        margin-top: 12px;
    }
    .sub {
        overflow-wrap: anywhere;
    }
    /* A key's name wraps to two lines rather than being cut: the end of a
       name is often what tells two keys apart. */
    .key-name {
        white-space: normal;
        overflow-wrap: anywhere;
        display: -webkit-box;
        -webkit-line-clamp: 2;
        line-clamp: 2;
        -webkit-box-orient: vertical;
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
