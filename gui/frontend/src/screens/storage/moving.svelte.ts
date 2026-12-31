import { plural } from "../../format";
import { quoted } from "../../where";
import type { StorageHost } from "./model.svelte";

// Moved is storage that is set up here, and turned out to be in another place as well, or only
// there (gui/moved.go). lentBy is whose storage it is a part of. missing is how many of its
// backups are not in that place, and archives the folders that are archived in it alone and not
// there either. when is of an older backup that is.
export type Moved = {
    name: string; from: string; lentBy?: string; missing?: number;
    archives: { id: string; name: string; when?: string }[]; cautions: string[];
};

// Go has Spareshelf go on with it there. without is what it is to do without, by the folders' IDs.
type Go = (name: string, without: string[]) => Promise<any>; // AddedStorage

// What it borrows from the page it is on (StorageModel).
export type MovingPage = {
    host: Pick<StorageHost, "ask">;
    // What comes of storage that is there from now on.
    moved(is: Moved): Promise<void>;
    // Said to someone who has left the page while it was still at work.
    missed(msg: string): void;
};

// older says of which of those folders something is there all the same, that they would come
// back from.
export function older({ archives }: Moved): string {
    const some = archives.filter((a) => a.when);
    if (some.length === 1) return `There is an older backup of “${some[0].name}” here, from ${some[0].when}.`;
    return some.length ? `There are older backups of ${quoted(some.map((a) => a.name))} here.` : "";
}

// copyAll is how to have that here after all: "copy everything from there once more". In
// somebody else's storage only they get to both places.
export const copyAll = (lentBy = ""): string => `${lentBy ? `ask ${lentBy} to ` : ""}copy everything from there once more`;

// lacks says what is only where it was before, or "".
export function lacks({ archives, missing = 0 }: Moved): string {
    const one = archives.length === 1, of = one ? "archive" : "archives", names = quoted(archives.map((a) => a.name));
    if (!archives.length) return missing ? `${plural(missing, "backup")} ${missing === 1 ? "isn't" : "aren't"} there.` : "";
    return missing > archives.length ? `${plural(missing, "backup")} aren't there, among them the ${of} of ${names}.`
        : `The ${of} of ${names} ${one ? "isn't" : "aren't"} there.`;
}

// Moving is the question what to do about it. Added as a second storage it would look like
// another copy of everything, and deleting from one would delete from both. So it goes on there
// as what it is, once somebody has said so, or it stays where it was.
export class Moving {
    private readonly page: MovingPage;
    asks = $state.raw<{ is: Moved; go: Go } | null>(null);
    working = $state(false);
    refused = $state("");

    constructor(page: MovingPage) {
        this.page = page;
    }

    put(is: Moved, go: Go) {
        this.asks = { is, go };
        this.refused = "";
    }

    // drop is for a place that is another one from now on, or is looked at once more.
    drop() {
        this.asks = null;
        this.refused = "";
    }

    // goOn goes on without the page, as adding any storage does.
    goOn = async () => {
        const { asks } = this;
        if (!asks || this.working) return;
        const { name, archives } = asks.is;
        if (archives.length && !await this.agreed(asks.is)) return;
        this.working = true;
        this.refused = "";
        let r: any;
        try {
            r = await asks.go(name, archives.map((a) => a.id));
            if (r?.name) await this.page.moved(asks.is);
        } catch (e: any) {
            r = { error: String(e?.message ?? e) };
        } finally {
            this.working = false;
        }
        if (r?.name) return;
        if (r?.moved) this.asks = { ...asks, is: r.moved };
        this.refused = r?.moved ? "What is there has changed since it was checked, and now something else is missing."
            : r?.error || Object.values<string>(r?.wrong ?? {})[0] || "Spareshelf could not go on with it here.";
        this.page.missed(`Spareshelf goes on with “${name}” where it was. Add storage says why.`);
    };

    // agreed asks before Spareshelf goes by a place where an archive is missing. Nothing here
    // brings that one back but copying it over, or moving the storage back.
    private agreed(is: Moved): Promise<boolean> {
        const n = is.archives.length, one = n === 1;
        const names = quoted(is.archives.map((a) => a.name));
        const lost = is.archives.filter((a) => !a.when);
        return this.page.host.ask(one ? `Go on without the archive of ${names}?` : `Go on without ${plural(n, "archive")}?`,
            [
                one ? `It isn't here, and ${names} is stored nowhere else.` : `They aren't here, and ${names} are stored nowhere else.`,
                older(is) && `${older(is)} Spareshelf would bring back what is in ${n - lost.length === 1 ? "that one" : "those"}.`,
                lost.length && `Spareshelf can't bring ${quoted(lost.map((a) => a.name))} back then.`,
            ].filter(Boolean).join(" ")
                + `\n\nIf the old place still exists, ${copyAll(is.lentBy)} first.`,
            one ? "Go on without it" : "Go on without them", true);
    }
}
