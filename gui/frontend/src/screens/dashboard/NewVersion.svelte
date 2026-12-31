<!--
  That there is a newer Spareshelf, on Home and on the page of first steps. Nothing is wrong
  because of it, so it is no thing that needs attention and changes no verdict.
-->
<script lang="ts">
    import { App } from "../../../bindings/github.com/catualus/spareshelf/gui";

    let { version, mine, host }:
        { version: string; mine: string; host: { say(title: string, body: string): Promise<unknown> } } = $props();

    async function open() {
        const err = await App.OpenNewVersion();
        if (err) await host.say("Could not open the page in a browser", err);
    }
</script>

<h2>New version</h2>
<div class="infobar info">
    <span class="ib-sev" aria-hidden="true"><svg class="ic"><use href="#i-up" /></svg></span>
    <div class="ib-text">
        <strong>Spareshelf {version} is out</strong>
        <span>You have {mine}. Download the new one from GitHub and run it. Your settings and backups stay.</span>
    </div>
    <button class="btn" type="button" onclick={open}>Open the download page</button>
</div>

<style>
    h2 { margin: 28px 0 8px; font-size: 14px; font-weight: 600; color: var(--text); }
</style>
