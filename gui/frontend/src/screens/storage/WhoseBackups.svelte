<!--
  Whose backups are in storage that is being added: this PC's from before, those of one that
  it takes the place of, or somebody else's. Backups go by the name of a PC, and another's that
  are taken for this one's count as copies of its folders and are deleted along with them.
-->
<script lang="ts">
    import { day } from "../../dom";
    import { listed, plural } from "../../format";
    import RadioCards from "../../ui/RadioCards.svelte";
    import { NONE, one, type StoredPC, type Whose } from "./whose.svelte";

    let { whose }: { whose: Whose } = $props();

    const pcs = $derived(whose.asks?.pcs ?? []);
    // All of them of other people who use this PC.
    const accounts = $derived(pcs.every((p) => p.account));
    const me = $derived(accounts ? "account" : "PC");
    const title = $derived(`Does this ${me} carry on with the backups there?`);

    function yes(p: StoredPC): string {
        if (p.account && pcs.length === 1) return "Yes, it takes the place of the other account";
        return p.sameName && !p.account ? `Yes, this is the same ${p.name}` : `Yes, it takes the place of ${p.name}`;
    }

    const no = $derived.by(() => {
        const [p] = pcs;
        if (pcs.length > 1) return "No, it gets backups of its own";
        if (p.account) return "No, both accounts stay in use";
        return p.sameName ? "No, that is another PC with the same name" : `No, ${p.name} stays in use`;
    });

    const cards = $derived([
        ...pcs.map((p) => ({
            value: one(p), label: yes(p),
            hint: `${plural(p.folders?.length ?? 0, "folder")}: ${listed(p.folders ?? [])} · last backup ${day(p.at)}`,
        })),
        {
            value: NONE, label: no,
            hint: `This ${me}'s backups go by the name “${whose.asks?.apart}” there, and the others stay in Files as they are.`,
        },
    ]);
</script>

{#if pcs.length}
    <div class="whose">
        <div class="group-head">
            <h2>{title}</h2>
            <div class="group-hint">
                The password is right, and nothing has been added yet.
                {#if accounts}
                    The backups there are of another Windows account on this PC. If both stay in use, each needs backups of its own,
                    or one could delete the other's.
                {:else}
                    If this PC takes the place of another, it carries on with that one's backups, and the other must stop backing up
                    there. If both stay in use, each needs backups of its own, or one could delete the other's.
                {/if}
            </div>
        </div>
        <RadioCards label={title} value={whose.answer} options={cards} error={whose.wrong} onpick={whose.pick} />
    </div>
{/if}

<style>
    .whose {
        padding-top: 22px;
    }
    .group-hint {
        max-width: 90ch;
    }
</style>
