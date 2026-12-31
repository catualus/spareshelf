<!--
  An error in a table row: clamped to two lines so one long restic message
  cannot stretch the row, and a click (or Enter) shows the whole of it. The
  full text used to be a tooltip, which the keyboard and screen readers
  never reach. A screen reader reads the whole text either way: the clamp
  is only visual.
-->
<script lang="ts">
    let { text }: { text: string } = $props();
    let open = $state(false);
</script>

<button type="button" class={["err-line", open && "open"]} aria-expanded={open}
    title={open ? "Show less" : "Show the whole error"} onclick={() => { open = !open; }}>{text}</button>
