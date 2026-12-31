<!--
  Why nobody can be given a part of a drive, and what does work instead. Saying no
  more than "not possible" would leave people to share the whole drive, which is
  the one thing that ends badly.
-->
<script lang="ts">
    import type { GiveModel } from "./model.svelte";

    let { m }: { m: GiveModel } = $props();
</script>

<div class="settings-grid">
    <section class="group" aria-labelledby="gv-drive">
        <div class="group-head">
            <h2 id="gv-drive" class="big">{m.storage} can't be shared out</h2>
            <p class="lede">
                It is a drive, and a drive has no logins. Whoever can store something on it can also delete everything on it,
                your own backups too. These work instead:
            </p>
        </div>
        <ul class="srows">
            <li class="srow">
                <span class="srow-icon"><svg class="ic" aria-hidden="true"><use href="#i-nas" /></svg></span>
                <span class="srow-text">
                    <span>Storage that has logins</span>
                    <small>
                        A NAS, a server, a rented Storage Box or a bucket. Add it as storage of yours, and then give a part of
                        that away. A NAS at home reaches friends elsewhere over a VPN.
                    </small>
                </span>
                <span class="srow-side"><button class="btn" type="button" onclick={() => m.host.go("storage")}>Add storage</button></span>
            </li>
            <li class="srow">
                <span class="srow-icon"><svg class="ic" aria-hidden="true"><use href="#i-drive" /></svg></span>
                <span class="srow-text">
                    <span>A drive of their own, kept at your place</span>
                    <small>
                        They back up to a USB drive of theirs, and leave it with you. Spareshelf encrypts it, so you can't read
                        what is on it, and they have a copy away from home.
                    </small>
                </span>
            </li>
            <li class="srow">
                <span class="srow-icon"><svg class="ic" aria-hidden="true"><use href="#i-person" /></svg></span>
                <span class="srow-text">
                    <span>Somebody who uses this PC too</span>
                    <small>
                        In a Windows account of their own they can set up Spareshelf with another folder on the same drive. Neither
                        of you can read the other's backups. But whoever uses the PC can delete what is on a USB drive, so do it
                        only with somebody you would lend it to.
                    </small>
                </span>
            </li>
        </ul>
        <div class="acts">
            <button class="btn" type="button" onclick={() => m.finish("settings")}>Back to Settings</button>
        </div>
    </section>
</div>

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
    .acts {
        padding-top: 12px;
    }
</style>
