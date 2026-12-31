<!--
  How to make a login that opens one part of a storage and nothing else, for each
  kind there is. Spareshelf cannot make it: that takes the right to change the whole
  storage, and it does not ask for that. It tests what comes of these steps, and
  what the test says to change refers to them.
-->
<script lang="ts">
    import CopyBlock from "../../ui/CopyBlock.svelte";
    import type { GiveKind } from "./model.svelte";

    let { kind, who, account, quota, toast }: {
        kind: GiveKind;
        // Who it is for, as it goes into a sentence.
        who: string;
        // What the login is called in the commands that make it.
        account: string;
        // The limit to set at the storage itself, see quotaFor.
        quota: string;
        toast(msg: string, kind?: "ok" | "bad" | "info"): void;
    } = $props();

    // The top of what a login is locked into has to belong to the server, so what
    // is theirs is a folder in it, and that is where they start.
    const make = $derived([
        `sudo useradd --no-create-home --home-dir /data --shell /usr/sbin/nologin ${account}`,
        `sudo passwd ${account}`,
        `sudo install -d -o root -g root -m 755 /srv/spareshelf /srv/spareshelf/${account}`,
        `sudo install -d -o ${account} -m 700 /srv/spareshelf/${account}/data`,
    ].join("\n"));
    const lock = $derived([
        `Match User ${account}`,
        `    ChrootDirectory /srv/spareshelf/${account}`,
        "    ForceCommand internal-sftp",
        "    DisableForwarding yes",
        "    PasswordAuthentication yes",
    ].join("\n"));
    const reload = "sudo sshd -t && sudo systemctl reload ssh";
</script>

{#snippet vpn()}
    If they live elsewhere, connect them with a VPN, such as WireGuard or Tailscale.
{/snippet}

{#snippet spare()}
    It is 10 GiB more than they get, because Spareshelf needs room to work in when it clears out old backups.
{/snippet}

<ol class="card steps">
    {#if kind === "hetzner"}
        <li>
            In Hetzner's console, open the Storage Box and make a <strong>sub-account</strong>. As its base directory, give it a
            folder of its own with nothing in it, such as <code>{account}</code>.
        </li>
        <li>
            Turn on <strong>external reachability</strong> for it. Leave the rest off: Samba, WebDAV, SSH and read-only.
        </li>
        <li>Type its user name and password in below. The name ends in <code>-sub</code> and a number.</li>
    {:else if kind === "nas"}
        <li>On the NAS, make a user for {who}, with a password of their own.</li>
        <li>
            Make a <strong>shared folder</strong> that is only for them, with nothing in it. Let their user read and write there,
            and yours too: Spareshelf leaves a note in it that says how much room they have. Their user opens no other folder.
        </li>
        <li>
            Leave its <strong>recycle bin</strong> off. Old backups that Spareshelf deletes would go there, and take up room until
            somebody empties it.
        </li>
        <li>
            Give that user, or that folder, a limit of <strong>{quota}</strong>. Look for “quota” in the settings of the NAS. That
            one holds whatever anybody does. {@render spare()}
        </li>
        <li>{@render vpn()} Don't open the NAS to the internet for this.</li>
    {:else if kind === "sftp"}
        <li>
            On the server, make the login and its folders. It asks for the password, which is the one you type in below.
            <CopyBlock text={make} what="The commands" label="Copy the commands" {toast} />
        </li>
        <li>
            Lock the login into its folder. These lines go at the <strong>end</strong> of <code>/etc/ssh/sshd_config</code>. If
            there is an <code>AllowUsers</code> or <code>AllowGroups</code> line in that file, let {account} in there as well.
            <CopyBlock text={lock} what="The lines" label="Copy the lines" {toast} />
        </li>
        <li>
            Have the server check that file and use it. On Fedora, Arch and openSUSE, write <code>sshd</code> in place of the
            last word.
            <CopyBlock text={reload} what="The command" label="Copy the command" {toast} />
        </li>
        <li>
            If the disk has quotas switched on, give {account} one of <strong>{quota}</strong> as well. That one holds whatever
            anybody does. {@render spare()}
        </li>
        <li>They have to reach the server. {@render vpn()} That is safer than opening a server at home to the internet.</li>
    {:else}
        <li>
            At your provider, make a <strong>bucket</strong> that is only for {who}, with nothing in it. Have it keep only the
            <strong>last version</strong> of each file: older ones take up room, and are on your bill.
        </li>
        <li>
            Make an <strong>access key</strong> that opens only that bucket, and may list, read, write and delete in it. At
            Hetzner a key opens every bucket of its project, so make them a project of their own there.
        </li>
        <li>What they store and what they download is on your bill.</li>
    {/if}
</ol>

<style>
    .steps {
        display: grid;
        grid-template-columns: minmax(0, 1fr);
        gap: 12px;
        margin: 0;
        padding: 14px 16px 14px 38px;
        line-height: 1.5;
        overflow-wrap: anywhere;
    }
    .steps :global(.copy-block) {
        padding-top: 8px;
    }
    strong {
        font-weight: 600;
    }
    code {
        font-family: ui-monospace, "Cascadia Mono", Consolas, monospace;
        font-size: 12.5px;
        user-select: text;
    }
</style>
