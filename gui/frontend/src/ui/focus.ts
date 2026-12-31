import { tick } from "svelte";

// lost is the keyboard being nowhere: the button that had it is gone.
export const lost = () => !document.activeElement || document.activeElement === document.body;

// card is the answer to be on among the first few that are in there: the one given, or else
// the first.
export function card(within: HTMLElement | undefined): HTMLElement | null {
    return within?.querySelector<HTMLElement>("[role=radio][aria-checked=true]") ?? within?.querySelector<HTMLElement>("[role=radio]") ?? null;
}

// carryOn puts the keyboard where there is something to do in these forms: on the
// first thing that is wrong, or else on what comes next. Someone who has gone on to
// something else by then is left alone.
export async function carryOn(forms: (HTMLElement | undefined)[], next?: () => HTMLElement | null | undefined) {
    await tick();
    if (!lost() && !forms.some((f) => f?.contains(document.activeElement))) return;
    for (const f of forms) {
        const wrong = f?.querySelector<HTMLElement>("[aria-invalid=true]");
        if (wrong) {
            // A question with a few answers can't have the keyboard itself.
            (card(wrong) ?? wrong).focus();
            return;
        }
    }
    next?.()?.focus();
}
