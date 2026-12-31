<!--
  A placeholder shaped like the screen that is loading. The alternative, the
  word "Loading…" centred in a blank page, makes every navigation feel like a
  full reload even when the data arrives in 80 ms.
-->
<script lang="ts">
    import type { Shape } from "./shell.svelte";

    let { shape }: { shape: Shape } = $props();
    const four = [1, 2, 3, 4];
    const five = [1, 2, 3, 4, 5];
    const six = [1, 2, 3, 4, 5, 6];
</script>

<div aria-hidden="true">
    {#if shape === "cards"}
        <div class="cards">
            {#each four as n (n)}<div class="skel skel-card"></div>{/each}
        </div>
    {/if}
    {#if shape === "cards" || shape === "table"}
        <div class="section">
            <div class="skel skel-line" style:width="160px"></div>
            <div style:margin-top="14px">
                {#each six as n (n)}<div class="skel skel-row"></div>{/each}
            </div>
        </div>
    {/if}
    {#if shape === "form"}
        <div class="form">
            {#each five as n (n)}
                <div class="field">
                    <div class="skel skel-line" style:width="180px"></div>
                    <div class="skel skel-row"></div>
                </div>
            {/each}
        </div>
    {/if}
</div>
