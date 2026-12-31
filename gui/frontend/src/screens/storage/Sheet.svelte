<!--
  The recovery sheet of one storage: what opens its backups once this PC is
  gone. It comes right after storage is made, and from Settings and Home for as
  long as nobody has kept it, or not where it does any good.
-->
<script lang="ts">
    import { tick, untrack } from "svelte";
    import { App } from "../../../bindings/github.com/catualus/spareshelf/gui";
    import { copy } from "../../clipboard";
    import Icon from "../../ui/Icon.svelte";

    let { name, sheet, kept = $bindable(false), amiss = $bindable(""), toast }: {
        name: string;
        // The page itself, and what there is to say about the one that was kept.
        sheet: { text: string; note?: string };
        // Whether it has been saved or copied from here, and what is wrong with the one that
        // was kept: "here" for one that is on this PC only, "old" for one that is out of date.
        kept?: boolean;
        amiss?: string;
        toast(msg: string, kind?: "ok" | "bad" | "info"): void;
    } = $props();

    let saving = $state(false);
    // What came of it last, and what is still to be said about where it is.
    let done = $state<"" | "saved" | "copied" | "elsewhere">("");
    let path = $state("");
    let note = $state(untrack(() => sheet.note ?? ""));
    let said = $state<HTMLElement>();

    async function save() {
        saving = true;
        try {
            const r: any = await App.SaveStorageSheet(name);
            if (r?.error) toast(r.error, "bad");
            if (!r?.path) return;
            path = r.path;
            note = r.note ?? "";
            amiss = r.amiss ?? "";
            done = "saved";
            kept = true;
        } finally {
            saving = false;
        }
    }

    // copied and elsewhere are a sheet that is not on this PC alone.
    async function keep(how: "copied" | "elsewhere") {
        const err = await App.StorageSheetKept(name);
        if (err) {
            toast(err, "bad");
            return;
        }
        done = how;
        note = amiss = "";
        kept = true;
    }

    // The button goes with what it does, and the keyboard would go with it.
    async function hasOne() {
        await keep("elsewhere");
        await tick();
        if (!amiss) said?.focus();
    }
</script>

<div class="acts">
    <button class={["btn", !kept && "primary"]} type="button" aria-disabled={saving}
        onclick={() => { if (!saving) save(); }}>Save the recovery sheet…</button>
    <button class="btn" type="button" onclick={async () => { if (await copy(sheet.text, toast)) await keep("copied"); }}>Copy it</button>
</div>
<div role="status">
    {#if done}
        <div class="infobar" tabindex="-1" bind:this={said}>
            <span class="ib-sev" aria-hidden="true"><Icon name="check" /></span>
            <div class="ib-text">
                {#if done === "saved"}Saved as <span class="path">{path}</span>
                {:else if done === "copied"}Copied. Paste it into your password manager, or anywhere else that isn't only on this PC.
                {:else}Good. Home stops asking for it.{/if}
            </div>
        </div>
    {/if}
    {#if note}
        <div class="infobar warn">
            <span class="ib-sev" aria-hidden="true"><Icon name="alert" /></span>
            <div class="ib-text">{note}</div>
            {#if amiss === "here"}
                <button class="btn" type="button" onclick={hasOne}>I've done that</button>
            {/if}
        </div>
    {/if}
</div>
<pre class="sheet">{sheet.text}</pre>

<style>
    .acts {
        display: flex;
        flex-wrap: wrap;
        gap: 8px;
        padding: 4px 0 8px;
    }
    [role="status"] {
        display: grid;
        gap: 4px;
    }
    [role="status"]:not(:empty) {
        padding-bottom: 8px;
    }
    .infobar {
        outline: none;
    }
    .path {
        user-select: text;
    }
    .sheet {
        margin: 0;
        padding: 16px;
        border: 1px solid var(--line-soft);
        border-radius: var(--r);
        background: var(--surface);
        font: 12.5px/1.6 ui-monospace, "Cascadia Mono", Consolas, monospace;
        white-space: pre-wrap;
        overflow-wrap: anywhere;
        user-select: text;
    }
</style>
