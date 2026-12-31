<!-- A file's contents, read from storage: text, an image, or why not. -->
<script lang="ts">
    import { human } from "../../dom";
    import Empty from "../../ui/Empty.svelte";
    import Icon from "../../ui/Icon.svelte";
    import FxDialog from "./FxDialog.svelte";
    import { typeName } from "./kinds";
    import type { FilesModel } from "./model.svelte";

    let { m, p }: { m: FilesModel; p: NonNullable<FilesModel["preview"]> } = $props();

    const r = $derived(p.row);
    const sub = $derived([typeName(r), r.size >= 0 ? human(r.size) : "", p.whenLabel ? `backup from ${p.whenLabel}` : ""]
        .filter(Boolean).join(" · "));

    const data = $derived(p.data);
    const failed = $derived(p.error);
    const close = () => m.closePreview();
</script>

<FxDialog title={r.name} {sub} top={!!m.versions} onclose={close}>
    {#if failed}
        <Empty title="It could not be read" hint={failed} />
    {:else if !data}
        <div class="fx-loading"><span class="fx-spin"></span><span>Reading it from storage…</span></div>
    {:else if data.kind === "text"}
        <pre class="fx-pre">{data.text}</pre>
        {#if data.truncated}
            <div class="fx-modal-note">
                Showing the first {human(data.text.length)}{data.size > 0 ? ` of ${human(data.size)}` : ""}. Save a copy to see all of it.
            </div>
        {/if}
    {:else if data.kind === "image"}
        <div class="fx-img"><img src={data.data} alt={r.name} /></div>
    {:else}
        <Empty title={data.error ? "It could not be read" : "No preview"}
            hint={data.error || data.reason || "There is no preview for this kind of file."} />
    {/if}

    {#snippet foot()}
        <button class="btn" type="button" onclick={() => { close(); m.showVersions(r); }}><Icon name="history" />Versions…</button>
        <span class="fx-grow"></span>
        <button class="btn" type="button" onclick={() => { close(); m.saveItems(r.key, p.snap, [r.rel]); }}>
            <Icon name="download" />Save a copy…
        </button>
        <button class="btn primary" type="button" onclick={() => { close(); m.restoreItems(r.key, p.snap, [r.rel], r.name); }}>
            <Icon name="putback" />Restore
        </button>
    {/snippet}
</FxDialog>
