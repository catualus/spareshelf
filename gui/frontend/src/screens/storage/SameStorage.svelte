<!--
  Storage that is set up here already, found where somebody wanted to add some: a drive that was
  copied to a larger one, or a NAS that goes by another name now. Spareshelf goes on with it there
  once somebody has said so, and changes nothing before that.
-->
<script lang="ts">
    import type { Snippet } from "svelte";
    import { isAre, plural } from "../../format";
    import { quoted } from "../../where";
    import Icon from "../../ui/Icon.svelte";
    import { copyAll, type Moving, older } from "./moving.svelte";

    let { moving, form = $bindable(), again, children }: {
        moving: Moving;
        // The question itself, for the page to put the keyboard on.
        form?: HTMLFormElement;
        // again looks at the place once more, for whoever has copied the rest by then.
        again(): void;
        // What there is to say of the place.
        children?: Snippet;
    } = $props();

    const is = $derived(moving.asks!.is);
    const archived = $derived(quoted(is.archives.map((a) => a.name)));
    const one = $derived(is.archives.length === 1);
    const gone = $derived(is.archives.filter((a) => !a.when));

    function goOn(e: SubmitEvent) {
        e.preventDefault();
        moving.goOn();
    }
</script>

<form class="settings-grid" novalidate onsubmit={goOn} bind:this={form}>
    <section class="group" aria-labelledby="st-same">
        <div class="group-head">
            <h2 id="st-same" tabindex="-1">This is “{is.name}”</h2>
            <div class="group-hint">
                Spareshelf has used these backups at <strong>{is.from}</strong> until now. If
                {is.lentBy ? `${is.lentBy} has moved them` : "you have moved them, or copied them to a new place"}, it can go on with
                them here. The folders that go there {archived ? "" : "and what is archived in it"} stay as they are, and nothing is
                deleted at the old place.
            </div>
        </div>
        {@render children?.()}
        {#if is.archives.length}
            <div class="infobar bad">
                <span class="ib-sev" aria-hidden="true"><Icon name="alert" /></span>
                <div class="ib-text">
                    <strong>{archived} {isAre(is.archives.length)} archived in “{is.name}” and nowhere else, and
                        {one ? "that archive isn't" : "those archives aren't"} here.</strong>
                    {older(is)}
                    If the old place still exists, {copyAll(is.lentBy)}, without deleting anything here, then check again.
                    {#if gone.length}If it doesn't, {quoted(gone.map((a) => a.name))} {isAre(gone.length)} lost with it.{/if}
                </div>
            </div>
        {/if}
        {#if is.missing}
            <div class="infobar warn">
                <span class="ib-sev" aria-hidden="true"><Icon name="alert" /></span>
                <div class="ib-text">
                    <strong>{plural(is.missing, "backup")} that Spareshelf knows of {isAre(is.missing)} missing here.</strong>
                    {#if is.archives.length}
                        Copying everything once more brings {is.missing === 1 ? "it" : "them"} as well.
                    {:else}
                        {is.missing === 1 ? "It was" : "They were"} made after it was copied, or the copy isn't complete. If the old
                        place still exists, {copyAll(is.lentBy)}, without deleting anything here, then check again.
                    {/if}
                    Folders that are on this PC are backed up here by themselves in any case.
                </div>
            </div>
        {/if}
        {#each is.cautions as c (c)}
            <div class="infobar warn">
                <span class="ib-sev" aria-hidden="true"><Icon name="alert" /></span>
                <div class="ib-text">{c}</div>
            </div>
        {/each}
        {#if !is.lentBy}
            <p class="note">
                Did you copy them to have a second backup? Then choose an empty folder instead, and both stay on your list. Spareshelf
                fills the new one itself and keeps both up to date.
            </p>
        {/if}
        {#if moving.refused}
            <div class="infobar bad" role="alert">
                <span class="ib-sev" aria-hidden="true"><Icon name="x" /></span>
                <div class="ib-text"><strong>Nothing was changed.</strong> <span>{moving.refused}</span></div>
            </div>
        {/if}
        <div class="acts">
            <button class="btn primary" type="submit" aria-disabled={moving.working}>{moving.working ? "Going on there…" : "Use it here"}</button>
            {#if moving.working}
                <span class="job-spinner" aria-hidden="true"></span>
                <span role="status">This can take a minute over a slow connection.</span>
            {:else}
                <button class="btn" type="button" onclick={again}>Check again</button>
            {/if}
        </div>
    </section>
</form>

<style>
    h2 {
        overflow-wrap: anywhere;
        outline: none;
    }
    .group-hint {
        max-width: 90ch;
        overflow-wrap: anywhere;
    }
    .group-hint strong {
        font-weight: 600;
    }
    .note {
        max-width: 90ch;
        margin: 10px 0 0;
        color: var(--text-2);
    }
    .acts {
        display: flex;
        flex-wrap: wrap;
        align-items: center;
        gap: 8px 12px;
        padding-top: 10px;
    }
</style>
