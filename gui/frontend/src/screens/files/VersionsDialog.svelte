<!-- Every backed-up version of one file, newest first, each with what can be
     done with it. -->
<script lang="ts">
    import { human } from "../../dom";
    import { plural } from "../../format";
    import Empty from "../../ui/Empty.svelte";
    import Icon from "../../ui/Icon.svelte";
    import FxDialog from "./FxDialog.svelte";
    import { when } from "./kinds";
    import type { FilesModel } from "./model.svelte";

    let { m, v }: { m: FilesModel; v: NonNullable<FilesModel["versions"]> } = $props();

    const r = $derived(v.row);
    const data = $derived(v.data);
    const failed = $derived(v.error);

    const close = () => m.closeVersions();
    const onDisk = $derived(data?.onDisk === "matches" ? "The file on disk now is one of these versions."
        : data?.onDisk === "differs" ? "The file on disk now differs from every backed-up version."
        : "The file is not on disk now.");
</script>

<FxDialog title={`Versions of ${r.name}`} onclose={close}>
    {#if failed || data?.error}
        <Empty title="The versions could not be listed" hint={failed || data.error} />
    {:else if !data}
        <div class="fx-loading"><span class="fx-spin"></span><span>Looking through every backup…</span></div>
    {:else}
        <div class="fx-vintro">
            <div class="fx-vpath">{data.local}</div>
            <div class="fx-dim">{onDisk}</div>
        </div>
        <div class="fx-vlist">
            {#each data.versions ?? [] as ver, i (ver.snapshotId)}
                <div class={["fx-vrow", ver.viewing && "viewing"]}>
                    <div class="fx-vmain">
                        <div class="fx-vwhen">
                            {ver.backups > 1 ? `${ver.firstWhen} – ${ver.when}` : ver.when}
                            <span class="fx-vbadges">
                                {#if i === 0}<span class="pill info">Newest</span>{/if}
                                {#if ver.onDisk}<span class="pill ok">On disk now</span>{/if}
                                {#if ver.viewing}<span class="pill muted">Viewing</span>{/if}
                            </span>
                        </div>
                        <div class="fx-dim">{human(ver.size)} · modified {when(ver.mtime)} · in {plural(ver.backups, "backup")}</div>
                    </div>
                    <div class="fx-vacts">
                        <button class="btn sm" type="button" onclick={() => m.openPreview(r, ver.snapshotId, ver.when)}>
                            <Icon name="eye" />Preview
                        </button>
                        <button class="btn sm" type="button" onclick={() => { close(); m.saveItems(r.key, ver.snapshotId, [r.rel]); }}>
                            <Icon name="download" />Save a copy…
                        </button>
                        <button class="btn sm" type="button" aria-disabled={!!ver.onDisk}
                            title={ver.onDisk ? "This version is already on disk" : "Put this version back where the file belongs"}
                            onclick={() => {
                                if (ver.onDisk) { m.host.toast("This version is already on disk", "info"); return; }
                                close(); m.restoreItems(r.key, ver.snapshotId, [r.rel], r.name);
                            }}>
                            <Icon name="putback" />Restore
                        </button>
                    </div>
                </div>
            {:else}
                <Empty title="No versions found" hint="The file may have been excluded from backups." />
            {/each}
        </div>
    {/if}

    {#snippet foot()}
        <span class="fx-grow"></span>
        <button class="btn" type="button" onclick={close}>Close</button>
    {/snippet}
</FxDialog>
