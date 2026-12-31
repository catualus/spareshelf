<!-- The Log header: back to Activity, read again, and the folder in Explorer. -->
<script lang="ts">
    import Icon from "../../ui/Icon.svelte";
    import type { LogModel } from "./model.svelte";

    let { m }: { m: LogModel } = $props();
</script>

<button class="btn" type="button" onclick={() => m.host.go("activity")}><Icon name="activity" />Activity</button>
<button class="btn" type="button" disabled={m.loading} onclick={() => m.reload()}>
    <Icon name="refresh" />{m.loading ? "Refreshing…" : "Refresh"}
</button>
<button class="btn" type="button" onclick={() => m.openFolder()}><Icon name="folder" />Open folder</button>
