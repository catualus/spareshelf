// Copying, for every button that does it.

import { App } from "../bindings/github.com/catualus/spareshelf/gui";

type Toast = (msg: string, kind?: "ok" | "bad" | "info") => void;

// copy puts text on the clipboard and reports whether it got there. If it did not, this
// has said so. what is what was copied, "The commands", for saying that it was.
export async function copy(text: string, toast: Toast, what = ""): Promise<boolean> {
    const err: string = await App.CopyText(text).catch((e: any) => String(e?.message ?? e));
    if (err) toast(`Not copied. ${err}`, "bad");
    else if (what) toast(`${what} copied.`);
    return !err;
}
