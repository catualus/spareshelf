<!--
  Storage that has just been added: its recovery sheet first, which matters most
  and is easiest to put off, then what is backed up there from now on. Storage
  that was there before and has moved only needs a new sheet.
-->
<script lang="ts">
    import { human } from "../../dom";
    import { isAre, listed, plural } from "../../format";
    import { quoted } from "../../where";
    import Switch from "../../ui/Switch.svelte";
    import type { Going, StorageModel } from "./model.svelte";
    import Sheet from "./Sheet.svelte";

    let { m }: { m: StorageModel } = $props();

    const r = $derived(m.ready!);
    const paused = $derived(!!m.host.schedule()?.paused);
    // Every folder there is goes to other storage: a switch away, and not
    // something that choosing more folders changes.
    const elsewhere = $derived(!m.folders.length && m.going.some((c) => c.folders > 0));
    // What a second storage is best for. Bulk can be had again some other way, and on the
    // same device a second backup is none.
    const best = $derived(r.beside.length ? [] : m.going.filter((c) => c.folders && c.before.length && !c.here && !c.bulk));
    const names = $derived(listed(best.map((c) => c.name), best.length, 5));
    const bytes = $derived(best.reduce((sum, c) => sum + c.bytes, 0));
    const sized = $derived(best.every((c) => c.sized));
    // What goes there already needs its room as well.
    const taken = $derived(m.going.reduce((sum, c) => sum + (c.here ? c.bytes : 0), 0));
    const room = $derived(Math.max(0, r.free - taken));
    const tight = $derived(!!r.free && bytes > room);
    let said = $state<HTMLElement>();
    // Somebody else's storage takes nothing before its recovery sheet is kept: its
    // owner cannot help anybody who loses the password, and only they could clear
    // away what nobody can open.
    const shut = $derived(!!r.lentBy && r.created && !m.kept);
    // One that there is no sheet of yet, or that has just made the old one useless.
    const due = $derived(r.created || !!r.movedTo);

    // The button that brought this up is gone, and the keyboard with it.
    function arrive(el: HTMLElement) {
        el.focus();
    }

    // goes is where a category's folders are backed up to, besides here.
    function goes(c: Going): string {
        const go = c.folders === 1 ? "It goes" : c.folders ? "They go" : "New ones go";
        return [
            c.folders ? `${plural(c.folders, "folder")}${c.sized ? `, ${human(c.bytes)}` : ""}.` : "No folders yet.",
            c.before.length ? `${go} to ${quoted(c.before)}${c.here ? " as well" : ""}.` : `${go} nowhere else.`,
            c.apart && `${plural(c.apart, "other")} ${c.apart === 1 ? "goes" : "go"} where you chose in Folders.`,
        ].filter(Boolean).join(" ");
    }

    // The button is gone once it has done that, so the keyboard goes to what came of it.
    let asked = false;
    async function keepBest() {
        if (asked) return;
        asked = true;
        const there = await m.send(best, true).finally(() => { asked = false; });
        if (there) said?.focus();
    }
</script>

<div class="settings-grid">
    <section class="group" aria-labelledby="st-ready">
        <div class="group-head">
            <h2 id="st-ready" class="big" tabindex="-1" {@attach arrive}>
                {r.name} {r.movedTo ? "has moved" : r.created ? "is ready" : "is added"}
            </h2>
            {#if r.movedTo}
                <p class="lede">
                    Spareshelf uses it at <strong>{r.movedTo}</strong> from now on, and no longer at the old place.
                    {#if r.lacks}
                        It is checking now whether anything there is damaged.
                    {:else if r.lentBy}
                        It is checking now whether everything has arrived. Once that has gone well, {r.lentBy} can delete the old one.
                    {:else}
                        It is checking now whether everything has arrived. Keep the old one until that has gone well, then you can
                        delete it.
                    {/if}
                </p>
            {:else if r.created && r.lentBy}
                <p class="lede">
                    Save its recovery sheet now, and backups can begin. When this PC breaks or is stolen, the sheet is how you
                    get them back: without the password on it nobody can open them, and that goes for {r.lentBy} too.
                </p>
            {:else if r.created}
                <p class="lede">
                    Save its recovery sheet now. When this PC breaks or is stolen, the sheet is how you get your backups back:
                    without the password on it nobody can open them, and nobody can give you a new one.
                </p>
            {:else}
                <p class="lede">What is in it is under Files, and what this PC backs up is added beside it.</p>
            {/if}
        </div>
        {#if r.lacks}
            <div class="infobar warn">
                <span class="ib-sev" aria-hidden="true"><svg class="ic"><use href="#i-alert" /></svg></span>
                <div class="ib-text">
                    <strong>{r.lacks}</strong>
                    If the old place still exists, {r.lentBy ? `ask ${r.lentBy} to keep it and` : "keep it, and"} copy everything
                    from there into the new one once more, without deleting anything. Spareshelf finds what was missing by itself then.
                </div>
            </div>
        {/if}
        {#if r.sheetError}
            <div class="infobar bad" role="alert">
                <span class="ib-sev" aria-hidden="true"><svg class="ic"><use href="#i-x" /></svg></span>
                <div class="ib-text"><strong>The recovery sheet could not be made.</strong> <span>{r.sheetError}</span></div>
            </div>
        {:else if due}
            <Sheet name={r.name} sheet={r.sheet} bind:kept={m.kept} bind:amiss={m.amiss} toast={m.host.toast} />
        {/if}
    </section>

    {#if !r.movedTo}
        <section class="group" aria-labelledby="st-goes">
            <div class="group-head">
                <h2 id="st-goes">What is backed up there</h2>
                {#if m.going.length}
                    <div class="group-hint">
                        What you switch on is backed up there as well as where it goes now. To move it instead, untick the other
                        storage under Settings afterwards.
                    </div>
                {/if}
            </div>
            {#if r.lentBy}
                <div class="infobar warn">
                    <span class="ib-sev" aria-hidden="true"><svg class="ic"><use href="#i-alert" /></svg></span>
                    <div class="ib-text">
                        <strong>Don't keep the only copy of anything important there.</strong>
                        You have {human(r.limitBytes)} of {r.lentBy}'s storage. It can break, and {r.lentBy} can delete what is in it.
                    </div>
                </div>
            {/if}
            {#if r.beside.length}
                <div class="infobar warn">
                    <span class="ib-sev" aria-hidden="true"><svg class="ic"><use href="#i-alert" /></svg></span>
                    <div class="ib-text">
                        <strong>{quoted(r.beside)} {isAre(r.beside.length)} on the same device.</strong>
                        A fault there takes {r.beside.length === 1 ? "both" : "them all"}, so a folder that goes to
                        {r.beside.length === 1 ? "both" : "all of them"} isn't any safer for it.
                    </div>
                </div>
            {/if}
            {#if best.length}
                <div class="card goes">
                    <p>
                        <strong>Keep {best.every((c) => c.before.length === 1) ? "a second" : "one more"} backup of
                            {tight ? "what matters most" : names} there.</strong>
                        The usual rule for what can't be replaced is three copies, on two devices, one of them away from home.
                        {#if tight}
                            {names} {isAre(best.length)} {sized ? "" : "more than "}{human(bytes)}, and only {human(room)} are
                            {taken ? "left" : "free"} there. A single folder can go there too: where it goes is under “Edit” in its menu in Folders.
                        {:else if sized}
                            That is {human(bytes)}{r.free ? `, and ${human(room)} are ${taken ? "left" : "free"} there` : ""}.
                        {/if}
                    </p>
                    {#if !tight}
                        <button class="btn primary" type="button" onclick={keepBest}>Back {best.length === 1 ? "it" : "them all"} up there too</button>
                    {/if}
                </div>
            {/if}
            {#each m.going as c (c.id)}
                <!-- Whatever goes nowhere else has to go here: what is to be backed up nowhere
                     is switched off in Folders, and says there that it is. -->
                <Switch bind:checked={c.here} label={c.name} hint={goes(c)} disabled={c.here && !c.before.length}
                    onCheckedChange={(on) => m.send([c], on)} />
            {/each}
            <div class="card goes">
                <p bind:this={said} tabindex="-1">
                    {#if elsewhere}
                        No folder is backed up to {r.name} yet. Switch on what should go there.
                    {:else if !m.folders.length}
                        No folder is backed up to {r.name} yet.
                    {:else}
                        <strong>{listed(m.folders, m.folders.length, 5)}</strong> {isAre(m.folders.length)} backed up to {r.name} from now on.
                        {#if m.unscheduled.length === m.folders.length}
                            {m.unscheduled.length === 1 ? "It has no schedule, so its" : "They have no schedule, so their"} first backup starts
                            when you press “Back up now” in Folders{shut ? ", once you have saved the recovery sheet" : ""}.
                        {:else if paused}
                            Scheduled backups are paused, so the first one waits until you resume them.
                        {:else if shut}
                            The first backup starts as soon as you have saved the recovery sheet.
                        {:else}
                            The first backup starts by itself. With a lot to copy it can take hours, and you can go on using the PC.
                        {/if}
                        {#if m.unscheduled.length && m.unscheduled.length < m.folders.length}
                            {listed(m.unscheduled, m.unscheduled.length, 5)} {m.unscheduled.length === 1 ? "has" : "have"} no schedule and
                            {m.unscheduled.length === 1 ? "waits" : "wait"} until you press “Back up now” in Folders.
                        {/if}
                    {/if}
                </p>
                {#if !elsewhere}
                    <button class="btn" type="button" onclick={() => m.host.go("sources")}>Choose folders</button>
                {/if}
            </div>
        </section>
    {/if}

    <div class="acts">
        {#if due && !m.kept}
            <button class="btn" type="button" onclick={() => m.host.go("dashboard")}>Later</button>
            <span class="note">
                {shut ? "Nothing is backed up there until you have saved or copied the recovery sheet. Home goes on asking for it."
                    : "Home goes on asking for the recovery sheet until you have saved or copied it."}
            </span>
        {:else}
            <button class="btn primary" type="button" onclick={() => m.host.go("dashboard")}>Done</button>
            {#if !due}
                <button class="btn" type="button" onclick={() => m.host.showSheet(r.name)}>See its recovery sheet</button>
            {:else if m.amiss}
                <span class="note">Home reminds you until the recovery sheet is somewhere else as well.</span>
            {/if}
        {/if}
    </div>
</div>

<style>
    .big {
        font: 600 20px/28px "Segoe UI Variable Display", "Segoe UI", system-ui, sans-serif;
        overflow-wrap: anywhere;
        outline: none;
    }
    .lede {
        margin: 4px 0 0;
        max-width: 76ch;
        color: var(--text-2);
    }
    .goes {
        display: flex;
        flex-wrap: wrap;
        align-items: center;
        gap: 12px 24px;
    }
    .goes p {
        flex: 1 1 320px;
        min-width: 0;
        margin: 0;
        overflow-wrap: anywhere;
        outline: none;
    }
    .goes strong {
        font-weight: 600;
    }
    .acts {
        display: flex;
        flex-wrap: wrap;
        align-items: center;
        gap: 8px 12px;
    }
    .note {
        font-size: 12px;
        color: var(--text-2);
    }
</style>
