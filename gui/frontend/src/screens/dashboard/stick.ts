// Setting this PC up from a key stick: which PC's settings it takes, and what it is to
// that one. Only the person knows either, and nothing has been changed before both are
// answered. Backups go by a PC's name, so taking the wrong one for granted would start the
// history of every folder again, or mix two PCs' backups into one.

import { App } from "../../../bindings/github.com/catualus/spareshelf/gui";
import { day } from "../../dom";
import { listed, plural, reason } from "../../format";
import type { SetupHost } from "./Setup.svelte";

// StickPC is one that copied its settings to the stick, as gui/setup.go has it.
type StickPC = {
    name: string; at: string; folders?: string[]; problem?: string;
    // This PC is called that too, and account is that the folders are those of somebody
    // else who has an account on it.
    sameName?: boolean; account?: boolean;
    // What this one's backups are called where both stay in use, and the answer to go by.
    apart: string; likely?: string;
};

// setUpFrom does it, with the answers that it needs. during shows what is going on while
// the stick is read.
export async function setUpFrom(host: SetupHost, st: { root: string; label: string },
    during: (what: string, work: Promise<any>) => Promise<any>): Promise<void> {
    const pw = await host.askSecret(`Set this PC up from ${st.label}?`,
        "Spareshelf puts back the keys on the stick, stores the passwords of your storage, and takes the settings of the PC "
        + "that wrote it: its folders, schedules and key vault. A folder in the old user folder moves to yours. "
        + "Folders, storage and keys you have added on this PC already stay, and its other settings are replaced."
        + "\n\nType the key vault's password.",
        "Next");
    if (pw === null) return;

    let r = await during("Reading the stick…", App.SetUpFromStick(st.root, pw, "", ""));
    while (r?.ask?.length) {
        const pc = await whose(host, st.label, r.ask);
        const as = pc ? await relation(host, pc) : null;
        if (!pc || as === null) return;
        r = await during("Setting up…", App.SetUpFromStick(st.root, pw, pc.name, as));
    }
    if (r?.error) {
        await host.say("This PC was not set up", reason(r.error));
        return;
    }
    let body = r?.message ?? "";
    if (r?.missing?.length) {
        const one = r.missing.length === 1;
        body += `\n\nNot on this PC yet: ${listed(r.missing)}. ${one ? "Its" : "Their"} backups are safe where they are stored: `
            + `bring ${one ? "it" : "them"} back from ${one ? "its" : "each one's"} page in Folders, or remove what you don't need here.`;
    }
    await host.say("This PC is set up", body);
    host.refresh();
}

// whose is the PC to go by: the only one there is, or the one that is chosen. One whose
// settings can't be read is said to be there, and is no choice.
async function whose(host: SetupHost, stick: string, pcs: StickPC[]): Promise<StickPC | undefined> {
    const some = pcs.filter((pc) => !pc.problem);
    const lost = pcs.filter((pc) => pc.problem).map((pc) => `${pc.name}: ${pc.problem}.`).join("\n");
    if (!some.length) {
        await host.say("This PC was not set up", lost);
        return undefined;
    }
    if (pcs.length === 1) return some[0];
    const name = await host.askChoice("Whose setup should this PC take?",
        `${plural(pcs.length, "PC")} copied theirs to ${stick}.${lost && `\n\n${lost}`}`,
        some.map((pc) => ({
            value: pc.name, label: pc.name,
            hint: `copied ${day(pc.at)} · ${pc.folders?.length ? `${plural(pc.folders.length, "folder")}: ${listed(pc.folders)}` : "no folders"}`,
        })), "");
    return some.find((pc) => pc.name === name);
}

// relation asks what this PC is to that one: "replaces", "beside", or null.
function relation(host: SetupHost, pc: StickPC): Promise<string | null> {
    const since = "What was changed there after that isn't in it.";
    if (pc.account) {
        return host.askChoice("Does this account replace the other one?",
            `The copy was made on ${day(pc.at)} from another Windows account on this PC, and its folders are still here. ${since} `
            + "Its settings, keys and passwords come to this account either way.",
            [
                { value: "beside", label: "No, both stay in use", hint: `each has backups of its own, and yours go by the name “${pc.apart}”` },
                { value: "replaces", label: "Yes, this one takes its place",
                    hint: "its backups carry on here, so Spareshelf must not go on backing up in the other account" },
            ], pc.likely ?? "");
    }
    const comes = "Its folders, keys and passwords come to this PC either way.";
    if (pc.sameName) {
        return host.askChoice(`Is this the same ${pc.name}?`,
            `The copy was made on ${day(pc.at)} by a PC with the same name as this one. ${since} ${comes}`,
            [
                { value: "replaces", label: "Yes, it is the same PC", hint: "its backups carry on here" },
                { value: "beside", label: "No, another PC with that name", hint: `each has backups of its own, and yours go by the name “${pc.apart}”` },
            ], pc.likely ?? "");
    }
    return host.askChoice(`Does this PC replace ${pc.name}?`, `The copy was made on ${day(pc.at)} by ${pc.name}. ${since} ${comes}`,
        [
            { value: "replaces", label: `Yes, it replaces ${pc.name}`, hint: `its backups carry on here, so ${pc.name} must not go on backing up` },
            { value: "beside", label: "No, both stay in use", hint: `each has backups of its own, and ${pc.name}'s are in Files under its name` },
        ], pc.likely ?? "");
}
