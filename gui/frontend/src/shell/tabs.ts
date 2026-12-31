import { tabbable } from "tabbable";

// roundWithTab keeps Tab in the page: from the last control it goes to the first, and back with
// Shift. Wails hands the focus to the window behind the page there. That one draws nothing and has
// nothing to focus, so the ring was gone, and no key did anything until Tab was pressed once more.
//
// It goes by where the focus is and not by whether that is the last control: an open menu's items
// and an empty flyout come after everything else in the page, and Tab skips both. Dialogs go round
// in themselves, and have dealt with the key before it gets here.
export function roundWithTab(e: KeyboardEvent) {
    if (e.key !== "Tab" || e.defaultPrevented || e.ctrlKey || e.altKey || e.metaKey) return;
    const at = document.activeElement;
    if (!at || at === document.body) return;
    const stops = tabbable(document.body);
    const ahead = e.shiftKey ? Node.DOCUMENT_POSITION_PRECEDING : Node.DOCUMENT_POSITION_FOLLOWING;
    if (!stops.length || stops.some((el) => at.compareDocumentPosition(el) & ahead)) return;
    e.preventDefault();
    stops.at(e.shiftKey ? -1 : 0)?.focus();
}
