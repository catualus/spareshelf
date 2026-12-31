<!--
  What has been decided about a folder, a row for each: how it is, what that means, and a
  button to change it. See choices.ts, which has the words and the questions.
-->
<script lang="ts">
    import type { Row } from "./choices";

    let { rows, label }: { rows: Row[]; label: string } = $props();
</script>

<ul class="srows" aria-label={label}>
    {#each rows as r (r.what)}
        <li class="srow">
            <span class="srow-text"><span>{r.what}</span><small>{r.about}</small></span>
            <span class="srow-side">
                {#if r.now}<span class="now">{r.now}</span>{/if}
                {#if r.change}
                    <button class="btn" type="button" aria-label="{r.button ?? 'Change'}: {r.what}" onclick={r.change}>{r.button ?? "Change"}</button>
                {/if}
            </span>
        </li>
    {/each}
</ul>

<style>
    .now {
        max-width: 44ch;
        overflow-wrap: anywhere;
        text-align: right;
    }
    .btn {
        min-width: 76px;
    }
    @media (max-width: 640px) {
        .now {
            text-align: left;
        }
    }
</style>
