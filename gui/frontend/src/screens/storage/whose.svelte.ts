// StoredPC is a PC that has backups in storage which is being added, as gui/whose.go has it:
// sameName is this PC being called that too, and account the folders being those of somebody
// else who has an account on it.
export type StoredPC = { name: string; at: string; folders: string[] | null; sameName?: boolean; account?: boolean };

// WhichPC is what there is to ask about them. apart is the name that this PC's backups get
// there if it is none of them, and likely the answer to begin with.
export type WhichPC = { pcs: StoredPC[]; apart: string; likely?: string };

// The answers, as the Go side takes them.
export const NONE = "none";
export const one = (pc: StoredPC) => `pc:${pc.name}`;

// Whose is the question whether this PC carries on with the backups in storage that is being
// added. Only the person knows, and nothing is added before they have said so. It is asked on
// the page and not in a dialog: whoever leaves to look something up finds it there again.
export class Whose {
    asks = $state.raw<WhichPC | null>(null);
    answer = $state("");
    // What is the matter with the answer, for as long as there is none.
    private pressed = $state(false);
    wrong = $derived(this.pressed && !this.answer ? "Choose one." : "");

    put(asks: WhichPC) {
        this.asks = asks;
        this.answer = asks.likely ?? "";
        this.pressed = false;
    }

    // drop is for storage that is another one from now on.
    drop() {
        this.asks = null;
        this.answer = "";
        this.pressed = false;
    }

    pick = (answer: string) => { this.answer = answer; };

    // settled is whether it can go on, with an answer or with nothing to ask.
    settled(): boolean {
        this.pressed = true;
        return !this.asks || !!this.answer;
    }
}
