<!--
  Text that is for somewhere else, as it has to be there: commands, a line for a
  server's settings, what to write to somebody. It can be selected, and copied
  with a button, since typing it over is where mistakes come from.
-->
<script lang="ts">
    import { copy } from "../clipboard";

    let { text, what, label = "Copy", big = false, toast }: {
        text: string;
        // What was copied, for the message that says so: "The commands".
        what: string;
        label?: string;
        // For something short that is read out to somebody.
        big?: boolean;
        toast(msg: string, kind?: "ok" | "bad" | "info"): void;
    } = $props();
</script>

<div class={["copy-block", big && "big"]}>
    <pre>{text}</pre>
    <button class="btn sm" type="button" onclick={() => copy(text, toast, what)}>{label}</button>
</div>

<style>
    .copy-block {
        display: grid;
        gap: 6px;
        justify-items: end;
        min-width: 0;
    }
    pre {
        box-sizing: border-box;
        width: 100%;
        margin: 0;
        padding: 10px 12px;
        border: 1px solid var(--line);
        border-radius: var(--r);
        background: var(--bg);
        color: var(--text);
        font: 12px/1.5 ui-monospace, "Cascadia Mono", Consolas, monospace;
        white-space: pre-wrap;
        overflow-wrap: anywhere;
        user-select: text;
    }
    .big {
        display: flex;
        flex-wrap: wrap;
        align-items: center;
        gap: 8px 12px;
    }
    .big pre {
        width: auto;
        font-size: 18px;
        letter-spacing: 0.02em;
    }
</style>
