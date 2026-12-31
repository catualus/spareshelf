<!--
  Add folder: the folder that was chosen, and how it is going to be backed up, with an answer to
  everything already. Whoever wants another one changes that row, and nobody has to.
-->
<script lang="ts">
    import { listed } from "../../format";
    import Icon from "../../ui/Icon.svelte";
    import MidPath from "../../ui/MidPath.svelte";
    import Choices from "../sources/Choices.svelte";
    import type { AddModel } from "./model.svelte";

    let { m }: { m: AddModel } = $props();

    const p = $derived(m.pick);
    const names = (all: string[]) => listed(all.map((n) => `“${n}”`));

    function add(e: SubmitEvent) {
        e.preventDefault();
        void m.add();
    }
</script>

<form class="settings-grid" novalidate onsubmit={add}>
    <section class="group" aria-labelledby="add-h">
        <div class="group-head">
            <h2 id="add-h" class="big">How should {m.name} be backed up?</h2>
            <div class="group-hint">What most folders have is filled in. Change any of it now, or later on the folder's own page.</div>
        </div>
        <div class="srows">
            <div class="srow">
                <span class="srow-icon"><Icon name="folder" /></span>
                <span class="srow-text"><MidPath path={p.path} /><small>{m.size}</small></span>
                <span class="srow-side"><button class="btn" type="button" onclick={m.another}>Choose another…</button></span>
            </div>
        </div>
        <ul class="infobars">
            {#if m.nowhere}
                <li class="infobar warn">
                    <span class="ib-sev" aria-hidden="true"><Icon name="alert" /></span>
                    <div class="ib-text"><strong>{m.nowhere}</strong> <span>It is backed up once there is somewhere to put it.</span></div>
                </li>
            {/if}
            {#if p.within?.length}
                <li class="infobar">
                    <span class="ib-sev" aria-hidden="true"><Icon name="alert" /></span>
                    <div class="ib-text"><strong>It is inside {names(p.within)}, which {p.within.length > 1 ? "are" : "is"} backed up already.</strong>
                        <span>Add it as well if it should be backed up more often, be kept longer or go somewhere else. What two folders
                            have in common takes up space only once in the same storage.</span></div>
                </li>
            {/if}
            {#if p.holds?.length}
                <li class="infobar">
                    <span class="ib-sev" aria-hidden="true"><Icon name="alert" /></span>
                    <div class="ib-text"><strong>{names(p.holds)} {p.holds.length > 1 ? "are" : "is"} inside it, and on the list already.</strong>
                        <span>What is in there is then backed up with both, and takes up space only once in the same storage. If it needs
                            nothing of its own, you can stop backing it up by itself in Folders.</span></div>
                </li>
            {/if}
        </ul>
    </section>

    <Choices rows={m.rows} label="How {m.name} is backed up" />

    <div class="acts">
        <button class={["btn", m.freeing ? "danger" : "primary"]} type="submit" aria-disabled={m.adding}>
            {m.freeing ? "Back up and delete here…" : m.nowhere ? "Add folder" : "Add and back up"}
        </button>
        <button class="btn" type="button" onclick={m.cancel}>Cancel</button>
    </div>
</form>

<style>
    .big {
        font: 600 20px/28px "Segoe UI Variable Display", "Segoe UI", system-ui, sans-serif;
        overflow-wrap: anywhere;
    }
    .infobars:empty {
        display: none;
    }
    .infobars {
        margin-top: 4px;
    }
    .acts {
        display: flex;
        flex-wrap: wrap;
        gap: 8px;
    }
</style>
