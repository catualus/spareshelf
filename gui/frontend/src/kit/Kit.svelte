<!--
  The component sheet: every shared Svelte control, with ordinary text and with
  the worst case, on the app's own stylesheet. Served by `npm run mock` at
  /kit.html; not part of the built app.
-->
<script lang="ts">
    import ShellDialog from "../shell/ShellDialog.svelte";
    import { Shell } from "../shell/shell.svelte";
    import Field from "../ui/Field.svelte";
    import RadioCards from "../ui/RadioCards.svelte";
    import RowMenu, { type MenuItem } from "../ui/RowMenu.svelte";
    import Switch from "../ui/Switch.svelte";

    const LONG = "A setting whose name goes on far longer than the column was drawn for, with a superlongunbrokentokenthatmustwrapsomewhere";

    let scheduled = $state(true);
    let gaming = $state(false);
    // The app has one dialog, the shell's; the sheet shows that one.
    const shell = new Shell();
    async function confirmDelete() {
        const ok = await shell.ask(`Delete 3 backups of ${LONG}?`,
            "3 backups (1.0 GiB) in “personal” will be permanently deleted.\nOldest 2026-11-01, newest 2026-12-15.\n\n".repeat(6),
            "Delete", true);
        lastAction = ok ? "Deleted" : "Cancelled";
    }
    let lastAction = $state("nothing yet");
    let days = $state("2.5");
    let url = $state("https://hc-ping.example/" + "x".repeat(90));
    let password = $state("an example, not a password");
    let folder = $state("D:\\" + "a-folder-name-".repeat(12));
    let kind = $state("folder");
    let drive = $state("");
    const kinds = [
        { value: "folder", label: "Drive or folder", hint: "A USB drive, or a disk in this PC.", icon: "drive" },
        { value: "nas", label: "NAS", hint: "A shared folder in your own network.", icon: "nas" },
        { value: "long", label: LONG, hint: LONG, icon: "server" },
    ];

    const items: MenuItem[] = [
        { label: "Back up now", run: () => (lastAction = "Back up now") },
        { label: "Review what is backed up", hint: "Largest folders first", run: () => (lastAction = "Review") },
        { label: "Archive and free space…", hint: LONG, run: () => (lastAction = "Archive") },
        { label: "Remove from Spareshelf", disabled: true, run: () => {} },
        { label: "Delete stored backups…", danger: true, run: () => { confirmDelete(); } },
    ];
</script>

<main>
    <h1>Components</h1>
    <p class="lead">Shared Svelte controls on the app's stylesheet. Last action: <strong>{lastAction}</strong></p>

    <section>
        <h2>Switch</h2>
        <div class="card">
            <Switch bind:checked={scheduled} label="Scheduled backups" hint="Backs up each folder at its own time." />
            <Switch bind:checked={gaming} label={LONG} hint={LONG} />
            <Switch checked={true} disabled label="Disabled and on" />
        </div>
        <p class="note">Scheduled: {scheduled ? "on" : "off"} · second: {gaming ? "on" : "off"}</p>
    </section>

    <section>
        <h2>Field</h2>
        <div class="card">
            <Field type="number" label="Check storage every (days)" bind:value={days}
                error={/^\d+$/.test(days) ? "" : `“${days}” is not a whole number from 0 to 365.`}
                hint="0 turns it off." />
            <Field label={LONG} wide bind:value={url} hint={LONG} />
        </div>
        <div class="group">
            <Field label="Backup password" type="password" mid bind:value={password} hint="With an eye, to see what was typed." />
            <Field label="Backup password, wide" type="password" wide bind:value={password} error={LONG} />
            <Field label="Folder" wide bind:value={folder} hint={LONG}>
                <button class="btn field-act" type="button" onclick={() => (lastAction = "Choose a folder")}>Choose…</button>
            </Field>
        </div>
    </section>

    <section>
        <h2>Radio cards</h2>
        <RadioCards label="Kind of storage" tiles value={kind} options={kinds} onpick={(v) => (kind = v)} />
        <p class="note">Picked: {kind}</p>
        <RadioCards label="Drive" value={drive} options={kinds} error={drive ? "" : "Pick a drive to keep the backups on."}
            onpick={(v) => (drive = v)} />
    </section>

    <section>
        <h2>Row menu</h2>
        <div class="card row">
            <span class="name">Documents</span>
            <RowMenu {items} />
        </div>
    </section>

    <section>
        <h2>Confirm dialog</h2>
        <div class="card">
            <button class="btn danger" onclick={confirmDelete}>Delete stored backups…</button>
        </div>
        {#if shell.dialog}
            {#key shell.dialog.id}<ShellDialog {shell} d={shell.dialog} />{/key}
        {/if}
    </section>
</main>

<style>
    main {
        max-width: 720px;
        margin: 0 auto;
        padding: 32px 16px 96px;
        color: var(--text);
    }
    h1 {
        font-size: 22px;
        margin: 0 0 6px;
    }
    h2 {
        font-size: 12px;
        letter-spacing: 0.08em;
        text-transform: uppercase;
        color: var(--text-3);
        margin: 28px 0 10px;
    }
    .lead,
    .note {
        color: var(--text-2);
    }
    .card {
        display: flex;
        flex-direction: column;
        gap: 18px;
        padding: 16px;
        border-radius: var(--r-lg);
        border: 1px solid var(--line);
        background: var(--surface);
        box-shadow: var(--edge);
    }
    .card.row {
        flex-direction: row;
        align-items: center;
        justify-content: space-between;
    }
</style>
