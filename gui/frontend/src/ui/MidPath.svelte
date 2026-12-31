<!--
  A path cut in the middle when it does not fit: the start (the drive or
  share) and the last two segments stay, and what goes is in between. Cut at
  the end, D:\Projects\clientA\web\site and D:\Projects\clientB\web\site
  both showed as "D:\Projects\cli…". The full path is in the title.

  Two spans in a row: the head gives way first, then the tail. `after` is
  text that follows the path and is never cut (a count, a size).
-->
<script lang="ts">
    let { path, sep, after = "", cls = "path" }: { path: string; sep?: string; after?: string; cls?: string } = $props();

    const parts = $derived.by(() => {
        const s = sep ?? (path.includes("\\") ? "\\" : "/");
        const segs = path.split(s);
        if (segs.length <= 3) return { head: path, tail: "" };
        const tail = segs.slice(-2).join(s);
        return { head: path.slice(0, path.length - tail.length), tail };
    });
</script>

<div class={[cls, "mid"]} title={path}>
    <span class="mid-head">{parts.head}</span>{#if parts.tail}<span class="mid-tail">{parts.tail}</span>{/if}
    {#if after}<span class="mid-after">{after}</span>{/if}
</div>
