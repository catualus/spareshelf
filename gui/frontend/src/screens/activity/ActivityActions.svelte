<!-- The Activity header: the way to the application's own log. -->
<script lang="ts">
    import Icon from "../../ui/Icon.svelte";

    let { onlog }: { onlog: () => void } = $props();
</script>

<button class="btn" type="button" onclick={onlog}
    title="The application's own log: what the scheduler decided, and why things failed">
    <Icon name="file" />View log
</button>
