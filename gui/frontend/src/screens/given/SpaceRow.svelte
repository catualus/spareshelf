<!--
  One space that somebody was given: who has it, how much of it they use, when they
  last backed up into it, and what can be done about it. What needs its owner is under
  that, over the whole width, with what to do next.
-->
<script lang="ts">
    import { day, human, stamp } from "../../dom";
    import { plural } from "../../format";
    import Icon from "../../ui/Icon.svelte";
    import Meter from "../../ui/Meter.svelte";
    import MidPath from "../../ui/MidPath.svelte";
    import RowMenu, { type MenuItem } from "../../ui/RowMenu.svelte";
    import * as flow from "./flows";
    import { binned, lost as isLost, type GivenModel, type Space } from "./model.svelte";

    let { m, v }: { m: GivenModel; v: Space } = $props();

    type Act = { label: string; run: () => void };
    type Note = { tone: "bad" | "warn" | "info"; title: string; body?: string; act?: Act };

    const nas = $derived(v.login.kind === "nas");
    const looking = $derived(m.looking.has(v.id));
    // Nothing can be changed in the place of a space that is not there any more, or that
    // Spareshelf does not get in to.
    const lost = $derived(isLost(v));
    const shut = $derived(v.noLogin || v.refused);
    // Being taken back, or left to them after all: that gets there by itself.
    const moving = $derived(v.state === "ending" || v.state === "keeping");

    const pill = $derived.by((): { tone: string; text: string } | null => {
        switch (v.state) {
            case "ending": return { tone: "info", text: "Being taken back" };
            case "keeping": return null;
            case "back": return { tone: "muted", text: "Taken back" };
        }
        if (lost) return { tone: "bad", text: "Not there any more" };
        if (v.state === "cut") return { tone: "bad", text: v.elsewhere ? "Not empty yet" : "Not taken back yet" };
        if (v.over) return { tone: "bad", text: "Over its size" };
        if (shut) return { tone: "warn", text: v.noLogin ? "No login" : "Login refused" };
        switch (v.state) {
            case "stopped": return { tone: "muted", text: "Stopped" };
            case "expired": return { tone: "warn", text: "Invitation ran out" };
            case "invited": return { tone: "info", text: "Invited" };
        }
        return v.used < v.limitBytes * 0.9 ? null : { tone: "warn", text: v.used < v.limitBytes ? "Nearly full" : "Full" };
    });

    const backups = $derived(v.use.backups ? `${plural(v.use.backups, "backup")}, the newest from ${stamp(v.use.newest ?? "")}` : "No backup in it yet");
    const line = $derived.by(() => {
        switch (v.state) {
            case "ending": return "Nothing more goes in. Spareshelf deletes what is in it once nothing else is running";
            case "keeping": return `${v.to} keeps it. Spareshelf is opening it again…`;
            case "cut": return v.elsewhere ? "It was taken back, but not from this PC" : `You began to take it back on ${stamp(v.backAt ?? "")}`;
            case "back": return v.elsewhere ? "It was taken back, but not from this PC" : `You took it back on ${stamp(v.backAt ?? "")}`;
        }
        const stopped = v.state === "stopped" ? `You stopped it on ${stamp(v.stoppedAt ?? "")}` : "";
        // What is there is not theirs any more, so it doesn't tell how they use the space.
        if (lost) return stopped;
        switch (v.state) {
            case "stopped": return `${stopped}. ${backups}`;
            case "expired": return `Nobody has moved in, and the invitation ran out on ${stamp(v.until ?? "")}`;
            case "invited": return `Nobody has moved in yet${v.until ? `. The invitation works until ${stamp(v.until)}` : ""}`;
            case "used": return backups;
        }
        return looking ? "Looking what is in it…" : "Not looked into yet";
    });

    // What is still to be done where the login was made, once a space is taken back.
    const leftover = $derived.by(() => {
        const wait = ` Until then that login still works. If ${v.to} doesn't know yet, wait a few days before you do: their Spareshelf finds a note there that tells them.`;
        switch (v.login.kind) {
            case "hetzner": return { at: "Hetzner", what: `Delete the sub-account ${v.login.user}, and then its folder on the box.${wait}` };
            case "sftp": return { at: "the server", what: `Delete the user ${v.login.user} and their folder, and take their lines out of /etc/ssh/sshd_config.${wait}` };
            case "s3": return { at: "your provider", what: `Delete the access key ${v.login.keyId}, and the bucket ${v.login.bucket} if nothing else is in it. `
                + `Older versions of their files can still be there, and on your bill.${wait}` };
        }
        return { at: "the NAS", what: `Delete their user, and the folder ${v.login.path ?? ""}. What was deleted can still be in a recycle bin there, so empty `
            + `that as well.${wait}` };
    });

    // A button's work. While something about a space is being changed, the next has to wait.
    const act = (work: (m: GivenModel, v: Space) => Promise<unknown>) => () => { if (!m.busy) void work(m, v); };
    const again: Act = { label: "Try again", run: act(flow.lookAgain) };
    const right: Act = { label: "Put it right", run: act(flow.putRight) };

    const notes = $derived.by((): Note[] => {
        const out: Note[] = [];
        if (v.state === "back") return [{ tone: "info", title: `What is left is at ${leftover.at}.`, body: leftover.what }];
        if (moving) return out;
        if (v.state === "cut" && !lost) {
            out.push(v.elsewhere ? { tone: "bad", title: "There is still something in it.",
                body: "The space says that it was taken back, and you didn't do that from here. Take it back again to delete what is left, or take it "
                    + "off this list and leave that to your other PC." }
                : { tone: "bad", title: "Taking it back did not get to the end.", body: v.cleared
                    ? `Part of it ${v.seen && !v.use.movedIn ? "is" : "may be"} deleted already, so ${v.to} can't keep it any more. Take it back again to delete the rest.`
                    : `Nothing is deleted yet, and nothing more can be stored in it. Take it back again, or let ${v.to} keep it.` });
        }
        if (v.noLogin) {
            out.push({ tone: "warn", title: "This PC doesn't have their login.",
                body: "Spareshelf needs it to look into the space, and to change anything about it. It keeps it on this PC, encrypted for your Windows account." });
        } else if (v.error) {
            out.push({ tone: "warn", title: "Spareshelf could not look into it.", body: v.error, act: v.refused ? undefined : again });
        }
        if (v.other) {
            out.push({ tone: "bad", title: "Something else is in its place.",
                body: `What is there now is not what you gave ${v.to}, and Spareshelf leaves it as it is. If you use the place for something else, take this space off the list.` });
        } else if (v.use.gone) {
            out.push({ tone: "bad", title: "Its folder is gone.", body: `${v.to} can't back up into it any more. If you deleted it, take this space off the list.` });
        }
        const beside = v.use.beside > v.limitBytes / 100 || (v.use.atLeast && v.use.beside)
            ? `${v.use.atLeast ? "At least " : ""}${human(v.use.beside)} of it was put there with another program, and Spareshelf has no say in that.` : "";
        if (v.use.part && !lost) {
            out.push({ tone: "warn", title: "Not all of it could be counted.",
                body: `Part of it is closed to this login, or there is more in it than Spareshelf gets through. ${v.to} may use more than it says here.` });
        }
        if (v.over) {
            out.push({ tone: "bad", title: `${v.to} has ${human(v.over)} more in it than you gave them.`,
                body: ["Spareshelf stores nothing more for them until there is room again.", beside, "Give them more room, or ask them to delete something."].filter(Boolean).join(" ") });
        } else if (beside) {
            out.push({ tone: "info", title: "Not all of it is backups.", body: beside });
        }
        const bin = binned(v);
        if (bin && !v.other) {
            out.push({ tone: v.use.binned > v.limitBytes / 10 ? "warn" : "info", title: "Deleted files still take up room there.",
                body: `A recycle bin has ${bin} of them, which ${v.to}'s Spareshelf takes for gone. That is in none of the figures here. Switch the bin off `
                    + "for their folder, or have it emptied every few days." });
        }
        if (v.note === "missing") {
            out.push({ tone: "warn", title: "The space doesn't say any more how large it is.",
                body: `Spareshelf left a note in it that ${v.to}'s Spareshelf goes by, and that is gone.`, act: right });
        } else if (v.note === "other") {
            const says = v.use.says;
            out.push({ tone: "warn", act: right, title: "The space says something else than this list.",
                body: `${!!says?.stopped !== !!v.stoppedAt ? `It says that ${says?.stopped ? "nothing more can be stored in it" : "it is not stopped"}`
                    : `It says ${human(says?.limitBytes ?? 0)}, and this list says ${human(v.limitBytes)}`}. `
                    + `${v.to}'s Spareshelf goes by what is in the space. You may have changed it from another PC.` });
        }
        return out;
    });

    const forget: MenuItem = { label: "Take it off this list…", run: act(flow.forget), danger: true, hint: "For when you have deleted the login yourself" };

    // The one thing that is most likely wanted, and the rest in the menu.
    const main = $derived.by((): Act | null => {
        if (moving) return null;
        if (v.state === "back" || lost) return { label: "Take it off the list", run: act(flow.forget) };
        if (shut) return { label: "Type the login…", run: act(flow.signIn) };
        if (v.state === "cut") return { label: "Take it back again", run: act(flow.takeBack) };
        if (v.state === "expired") return { label: "New invitation", run: act(flow.invite) };
        return { label: "Change the size…", run: act(flow.resize) };
    });
    const more = $derived.by((): MenuItem[] => {
        if (moving || v.state === "back" || lost) return [];
        if (shut) return [forget];
        if (v.state === "cut") return v.cleared || v.elsewhere ? [forget] : [{ label: `Let ${v.to} keep it`, run: act(flow.keep) }, forget];
        const items: MenuItem[] = v.state === "expired"
            ? [{ label: "Change the size…", run: act(flow.resize) }]
            : [{ label: nas ? "What to send them" : "New invitation", run: act(flow.invite),
                hint: v.state === "invited" ? "If the one before got lost" : nas ? "For another PC of theirs" : "For another PC of theirs, or a new login" }];
        items.push(v.state === "stopped"
            ? { label: "Let them store in it again", run: act(flow.goOn) }
            : { label: "Stop it…", run: act(flow.stop), hint: "Nothing more goes in, and what is there stays" });
        if (!nas) items.push({ label: "Type the login again…", run: act(flow.signIn), hint: "If you changed it where you made it" });
        items.push({ label: "Take it back…", run: act(flow.takeBack), danger: true, hint: "Deletes everything in it" }, forget);
        return items;
    });

    const SEV = { bad: "x", warn: "alert", info: "alert" } as const;
</script>

<li class="space" data-space={v.id}>
    <span class="srow-icon"><Icon name="person" /></span>
    <div class="who">
        <div class="name-line">
            <span class="name" title={v.to}>{v.to}</span>
            {#if pill}<span class={["pill", pill.tone]}>{pill.text}</span>{/if}
        </div>
        {#if line}<small>{line}</small>{/if}
        <MidPath path={v.where} cls="path small" after={v.givenAt ? `· given ${day(v.givenAt)}` : ""} />
    </div>
    <div class="use">
        {#if v.state !== "back"}
            {#if !lost && (v.seen || v.state !== "cut")}
                <div class="figures">{v.seen && (v.used || !v.use.part) ? `${v.use.part ? "over " : ""}${human(v.used)} of ` : "up to "}{human(v.limitBytes)}</div>
                <Meter wide used={v.used} total={v.limitBytes} tone={v.over ? "bad" : ""} />
            {/if}
            <small class="as-of">
                {#if looking}<span class="job-spinner" aria-hidden="true"></span>Looking…
                {:else if m.old(v)}as of {stamp(v.seen ?? "")}{/if}
            </small>
        {/if}
    </div>
    <div class="row-actions">
        {#if moving}
            <span class="job-spinner" aria-hidden="true"></span>
        {:else if main}
            <button class="btn sm" type="button" aria-disabled={!!m.busy} onclick={main.run} aria-label="{v.to}: {main.label}">{main.label}</button>
        {/if}
        {#if more.length}<RowMenu label="More about {v.to}'s space" items={more.map((i) => ({ ...i, disabled: !!m.busy }))} />{/if}
    </div>
    {#if notes.length}
        <ul class="infobars notes">
            {#each notes as n (n.title)}
                <li class={["infobar", n.tone]}>
                    <span class="ib-sev" aria-hidden="true"><Icon name={SEV[n.tone]} /></span>
                    <div class="ib-text"><strong>{n.title}</strong> {n.body ?? ""}</div>
                    {#if n.act}
                        {const { label, run } = $derived(n.act)}
                        <button class="btn sm" type="button" aria-disabled={!!m.busy || looking} onclick={() => { if (!looking) run(); }}>{label}</button>
                    {/if}
                </li>
            {/each}
        </ul>
    {/if}
</li>

<style>
    /* A row of Settings, with its bars and its buttons under those of the rows above. */
    .space {
        display: grid;
        grid-template-columns: 20px minmax(0, 1fr) 190px 176px;
        align-items: center;
        gap: 10px 16px;
        padding: 12px 16px;
        border: 1px solid var(--line-soft);
        border-radius: var(--r);
        background: var(--surface);
    }
    .who {
        display: grid;
        gap: 2px;
        min-width: 0;
        overflow-wrap: anywhere;
    }
    small {
        font-size: 12px;
        line-height: 16px;
        color: var(--text-2);
    }
    .who :global(.path.small) {
        font-size: 12px;
        line-height: 16px;
        color: var(--text-3);
    }
    .use {
        display: grid;
        gap: 6px;
        min-width: 0;
    }
    .figures {
        font-variant-numeric: tabular-nums;
        white-space: nowrap;
    }
    .as-of {
        display: flex;
        align-items: center;
        gap: 6px;
        min-height: 16px;
    }
    .as-of .job-spinner {
        width: 10px;
        height: 10px;
    }
    .notes {
        grid-column: 2 / -1;
    }
    @media (max-width: 760px) {
        .space {
            grid-template-columns: 20px minmax(0, 1fr);
        }
        .use,
        .row-actions,
        .notes {
            grid-column: 2;
        }
        .row-actions {
            justify-content: flex-start;
        }
    }
</style>
