<!--
  The window's one dialog: confirm, tell, ask for a password, ask for a name
  to be typed, ask for a short answer, pick one of a few choices, or tick
  some boxes. Bits UI traps
  focus inside it, closes it on Escape and outside clicks, and labels it by
  its title; this decides where focus starts and what Enter does.
-->
<script lang="ts">
    import { Dialog } from "bits-ui";
    import { untrack } from "svelte";
    import Field from "../ui/Field.svelte";
    import { type DialogReq, sameWords, type Shell } from "./shell.svelte";

    let { shell, d }: { shell: Shell; d: DialogReq } = $props();

    // The dialog is remade for each question, so what starts ticked is read
    // once, when it opens.
    const req = $derived(d);
    let value = $state(untrack(() => (d.kind === "text" ? d.text.value ?? "" : "")));
    // What is wrong with a typed answer, or with what is ticked, shown once OK
    // is pressed and kept until the answer is changed.
    let wrong = $state("");
    let ticked = $state.raw(untrack(() => new Set(d.kind === "checks" ? d.options.filter((o) => o.checked).map((o) => o.value) : [])));
    let okBtn = $state<HTMLButtonElement | null>(null);
    let cancelBtn = $state<HTMLButtonElement | null>(null);
    let field = $state<HTMLInputElement | null>(null);
    let textField = $state<HTMLInputElement | undefined>();
    let choices = $state<HTMLElement | null>(null);
    let boxes = $state<HTMLElement | null>(null);

    const okDisabled = $derived(req.kind === "typed" && !sameWords(value, req.phrase));
    const inOrder = () => (req.kind === "checks" ? req.options.map((o) => o.value).filter((v) => ticked.has(v)) : []);

    function check(): string {
        if (req.kind === "text") return req.text.check?.(value.trim()) ?? "";
        return req.kind === "checks" ? req.check?.(inOrder()) ?? "" : "";
    }

    function finish(ok: boolean) {
        if (ok && okDisabled) return;
        wrong = ok ? check() : "";
        if (wrong) {
            (textField ?? boxes?.querySelector("input"))?.focus();
            return;
        }
        shell.closeDialog(req.kind === "checks" ? { ok, values: inOrder() } : { ok, value });
    }

    function pick(v: string) {
        shell.closeDialog({ ok: true, value: v });
    }

    function toggle(v: string, on: boolean) {
        const next = new Set(ticked);
        if (on) next.add(v); else next.delete(v);
        ticked = next;
        wrong = "";
    }

    // Where focus starts: the field when there is one to fill; the current
    // choice; Cancel for a destructive question, so Space and Enter both do
    // the harmless thing; otherwise the button that answers it.
    function firstFocus(e: Event) {
        e.preventDefault();
        const target = field
            ?? textField
            ?? choices?.querySelector<HTMLElement>(".choice.current")
            ?? choices?.querySelector<HTMLElement>(".choice")
            ?? (req.danger ? cancelBtn : okBtn ?? cancelBtn);
        target?.focus();
    }

    // Enter answers yes, except where a focused button answers for itself
    // (Tab to Cancel then Enter must cancel) and for a destructive question,
    // which has to be clicked: a stray Enter left over from a moment ago must
    // not do something that cannot be taken back.
    function onkeydown(e: KeyboardEvent) {
        if (e.key !== "Enter" || e.target instanceof HTMLButtonElement) return;
        e.preventDefault();
        if (!req.danger && req.kind !== "choice") finish(true);
    }
</script>

<Dialog.Root open onOpenChange={(o) => { if (!o) finish(false); }}>
    <Dialog.Portal>
        <Dialog.Overlay class="scrim" />
        <Dialog.Content class="dialog shell-dialog" onOpenAutoFocus={firstFocus} onCloseAutoFocus={(e) => e.preventDefault()} {onkeydown}>
            <Dialog.Title id="dlg-title">
                {#snippet child({ props })}<h2 {...props}>{req.title}</h2>{/snippet}
            </Dialog.Title>
            <div class="dlg-body">
                <Dialog.Description>{req.body}</Dialog.Description>

                {#if req.kind === "secret"}
                    <div class="field" style:margin-top="12px">
                        <!-- The dialog's title says what the password is for. -->
                        <input type="password" autocomplete="off" spellcheck="false" aria-labelledby="dlg-title"
                            bind:value bind:this={field} />
                    </div>
                {:else if req.kind === "text"}
                    <div class="dlg-text" oninput={() => (wrong = "")}>
                        <Field label={req.text.label} placeholder={req.text.placeholder ?? ""} hint={req.text.hint ?? ""}
                            error={wrong} bind:value bind:input={textField} />
                    </div>
                {:else if req.kind === "typed"}
                    <div class="sub" id="dlg-typed-hint">Type {req.phrase} to confirm.</div>
                    <input class="dlg-input" type="text" autocomplete="off" spellcheck="false" placeholder={req.phrase}
                        aria-labelledby="dlg-typed-hint" bind:value bind:this={field} />
                {:else if req.kind === "choice"}
                    <!-- The options are the answer, so a separate confirm button
                         would be a second click for nothing. -->
                    <div class="choices" bind:this={choices}>
                        {#each req.options as o (o.value)}
                            <button type="button" class={["choice", o.value === req.current && "current"]} onclick={() => pick(o.value)}>
                                <span class="choice-label">{o.label}</span>
                                {#if o.hint}<span class="choice-hint">{o.hint}</span>{/if}
                            </button>
                        {/each}
                    </div>
                {:else if req.kind === "checks"}
                    <div class="checks" bind:this={boxes}>
                        {#each req.options as o (o.value)}
                            <label class="check-row">
                                <input type="checkbox" checked={ticked.has(o.value)}
                                    onchange={(e) => toggle(o.value, e.currentTarget.checked)} />
                                <span class="check-text">
                                    <span class="check-head">
                                        <span class="choice-label">{o.label}</span>
                                        {#if o.aside}<span class="review-share">{o.aside}</span>{/if}
                                    </span>
                                    {#if o.hint}<span class="choice-hint">{o.hint}</span>{/if}
                                </span>
                            </label>
                        {/each}
                    </div>
                    {#if wrong}<div class="dlg-wrong" role="alert">{wrong}</div>{/if}
                {/if}
            </div>
            <div class="dlg-actions">
                {#if req.cancel}
                    <button class="btn" type="button" bind:this={cancelBtn} onclick={() => finish(false)}>Cancel</button>
                {/if}
                {#if req.kind !== "choice"}
                    <button class={["btn", req.danger ? "danger" : "primary"]} type="button" disabled={okDisabled}
                        bind:this={okBtn} onclick={() => finish(true)}>{req.ok}</button>
                {/if}
            </div>
        </Dialog.Content>
    </Dialog.Portal>
</Dialog.Root>

<style>
    /* Portalled to <body>, so not scoped. Bits UI keeps the dialog and its
       scrim apart, so the dialog centres itself; by margin, because the pop
       it opens with animates transform. */
    :global(.dialog.shell-dialog) {
        position: fixed;
        inset: 0;
        margin: auto;
        height: fit-content;
        z-index: 61;
    }
    .dlg-text {
        margin-top: 12px;
    }
    .dlg-wrong {
        margin-top: 10px;
        color: var(--danger);
        font-size: 13px;
    }
    :global(.shell-dialog .check-head) {
        display: flex;
        align-items: baseline;
        gap: 8px;
        min-width: 0;
    }
    :global(.shell-dialog .check-head .choice-label) {
        min-width: 0;
        overflow-wrap: anywhere;
    }
</style>
