<!-- A screen that could not load says so, in the place it would have been. -->
<script lang="ts">
    import Icon from "../ui/Icon.svelte";

    let { text }: { text: string } = $props();
</script>

<div class="banner bad" role="alert"><Icon name="alert" /><span>{text}</span></div>
