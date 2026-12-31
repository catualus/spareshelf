<!--
  The details pane: the one row selected, how many are, or where you are when
  nothing is.
-->
<script lang="ts">
    import { human } from "../../dom";
    import { plural } from "../../format";
    import Icon from "../../ui/Icon.svelte";
    import { count, iconSpec, typeName, when } from "./kinds";
    import type { FilesModel } from "./model.svelte";

    let { m }: { m: FilesModel } = $props();

    const sel = $derived(m.selected);
    const one = $derived(sel.length === 1 ? sel[0] : null);
    const v = $derived(m.listing);
    const filesIn = (rows: typeof sel) => rows.reduce((s, r) => s + (r.kind === "file" ? 1 : Math.max(0, r.files)), 0);
    const bytesIn = (rows: typeof sel) => rows.reduce((s, r) => s + Math.max(0, r.size), 0);
</script>

{#snippet line(label: string, value: string, mono = false)}
    {#if value}
        <div class="fx-dl">
            <span class="fx-dt">{label}</span>
            <span class={["fx-dd", mono && "mono"]} title={value}>{value}</span>
        </div>
    {/if}
{/snippet}

{#snippet head(icon: { name: string; cls: string }, title: string, sub: string)}
    <div class="fx-dhead">
        <Icon name={icon.name} cls={["big", icon.cls].join(" ")} />
        <div class="fx-dtitle">
            <div class="fx-dname">{title}</div>
            <div class="fx-dsub">{sub}</div>
        </div>
    </div>
{/snippet}

<aside class="fx-details" aria-label="Details">
    {#if m.details}
        {#if one}
            {@render head(iconSpec(one), one.name, typeName(one))}
            {#if one.kind === "root"}
                {const x = $derived(one.root)}
                {@render line("Last backup", x.when ? `${x.when} (${x.ago})` : "")}
                {@render line("Backups", x.versions ? `${x.versions}` : "")}
                {@render line("Size", x.bytes ? human(x.bytes) : "")}
                {@render line("Files", x.files ? count(x.files) : "")}
                {@render line("Backed up from", (x.paths ?? []).join("\n"), true)}
                {@render line("Stored in", x.repo)}
                <div class="fx-dactions">
                    <button class="btn sm" type="button" onclick={() => m.openRow(one)}><Icon name="folder" />Open</button>
                    <button class="btn sm" type="button"
                        onclick={async () => { await m.navigate({ key: one.key, rel: "" }); m.pickBackup(); }}>
                        <Icon name="clock" />Older backups…
                    </button>
                </div>
            {:else}
                {#if one.kind === "dir"}
                    {@render line("Contains", one.files >= 0 ? plural(one.files, "file") : "")}
                    {@render line("Size", one.size >= 0 ? human(one.size) : "")}
                {:else}
                    {@render line("Size", one.size >= 0 ? `${human(one.size)} (${plural(one.size, "byte")})` : "")}
                {/if}
                {@render line("Modified", when(one.mtime))}
                {@render line("In backup", m.results ? one.group ?? "" : v?.when ? `${v.group} · ${v.when}` : "")}
                {@render line("Original location", m.localPathOf(one), true)}
                <div class="fx-dactions">
                    {#if one.kind === "dir"}
                        <button class="btn sm" type="button" onclick={() => m.openRow(one)}><Icon name="folder" />Open</button>
                    {:else}
                        <button class="btn sm" type="button" onclick={() => m.openRow(one)}><Icon name="eye" />Preview</button>
                        <button class="btn sm" type="button" onclick={() => m.showVersions(one)}><Icon name="history" />Versions</button>
                    {/if}
                </div>
            {/if}
        {:else if sel.length > 1}
            {@render head({ name: "files", cls: "" }, `${plural(sel.length, "item")} selected`, human(bytesIn(sel)))}
            {@render line("Files", count(filesIn(sel)))}
        {:else if !m.loc.key}
            {const roots = $derived(m.roots?.roots ?? [])}
            {const total = $derived(roots.reduce((s: number, r: any) => s + (r.bytes || 0), 0))}
            {@render head({ name: "cloud", cls: "" }, "Storage", `${count(roots.length)} saved`)}
            {@render line("Stored", total ? human(total) : "")}
            <p class="fx-dhint">
                Everything backed up or archived, each at its newest backup. Open one to browse it like a folder;
                search finds a file in all of them.
            </p>
        {:else if v}
            {@render head({ name: "folder", cls: "" }, v.crumbs?.[v.crumbs.length - 1]?.label ?? v.group, "File folder")}
            {#if v.mode === "index"}
                {@render line("Contains", plural(filesIn(m.rows), "file"))}
                {@render line("Size", human(bytesIn(m.rows)))}
            {/if}
            {@render line("In backup", v.when ? `${v.group} · ${v.when}` : "")}
            {@render line("Original location", v.local, true)}
        {/if}
    {/if}
</aside>
