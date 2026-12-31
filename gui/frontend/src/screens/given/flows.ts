import { App } from "../../../bindings/github.com/catualus/spareshelf/gui";
import { human, stamp } from "../../dom";
import { plural } from "../../format";
import { bytesOf, quotaFor } from "../give/model.svelte";
import { binned, type GivenModel, type Space } from "./model.svelte";

// What can be done about a space, each with the question it takes first. Whoever has it
// is somebody else, and what is in it may be the only copy they have: what a change
// means for them is said before it is made.

const GIB = 1024 ** 3;
// A size as it is typed, in GiB.
const typed = (bytes: number) => String(+(bytes / GIB).toFixed(2));

// toRow puts the keyboard back into a space's row, where the button that was pressed is
// gone together with what it was for.
const toRow = (m: GivenModel, id: string) =>
    m.host.afterRemoval(() => document.querySelector<HTMLElement>(`[data-space="${CSS.escape(id)}"] button`));

export async function lookAgain(m: GivenModel, v: Space) {
    await m.now(v.id);
    await toRow(m, v.id);
}

// change makes one change, and has the page show the space as it is afterwards. Where it
// did not work the space may not be what the page takes it for, so Spareshelf looks again.
async function change(m: GivenModel, v: Space, doing: string, about: string, call: () => Promise<any>): Promise<{ space: Space; changed?: boolean } | null> {
    if (m.busy) return null;
    m.busy = v.id;
    let r: any;
    try {
        r = await m.host.during(doing, call());
    } catch (e: any) {
        r = { error: String(e?.message ?? e) };
    } finally {
        m.busy = "";
    }
    const why = r?.error || Object.values(r?.wrong ?? {}).join(" ");
    if (!why) {
        m.put(r.space);
        void m.now(v.id); // the figures can be from minutes before
        await toRow(m, v.id);
        return r;
    }
    await m.host.say(about, why);
    if (m.shown) void m.now(v.id);
    return null;
}

export async function resize(m: GivenModel, v: Space) {
    const answer = await m.host.askText(`How much room does ${v.to} get?`,
        `They have ${human(v.limitBytes)}${v.seen ? `, and use ${human(v.used)} of it` : ""}. Another size counts from their next backup on.`,
        { label: "Room for them, in GiB", ok: "Change it", value: typed(v.limitBytes),
            check: (t) => (bytesOf(t) >= GIB ? "" : "Type how much room they get, from 1 GiB up.") });
    if (answer === null || answer === typed(v.limitBytes)) return;
    const bytes = bytesOf(answer), size = human(bytes);
    if (v.used > bytes && !await m.host.ask(`Give ${v.to} less than they use?`,
        `They have ${human(v.used)} in it, and would have room for ${size}. Nothing is deleted for that, and nothing more is stored either `
        + "until they have deleted enough themselves.", "Change it")) return;
    if (!await change(m, v, `Changing the size of ${v.to}'s space…`, `The size of ${v.to}'s space`, () => App.SetSpaceSize(v.id, bytes))) return;
    m.host.toast(`${v.to} has room for ${size} now.`);
    // Where the login was made, they were told to set a limit there too. The lower of the
    // two holds, so that one has to go up along with this one.
    const at = v.login.kind === "nas" ? "the NAS" : v.login.kind === "sftp" ? "the server" : "";
    if (at) {
        await m.host.say(`If ${at} has a limit for ${v.to} too`,
            `Make that one ${quotaFor(bytes)}. It is 10 GiB more than they get, because Spareshelf needs room to work in when it clears out old backups.`);
    }
}

// putRight writes what the list says of a space into the space again.
export async function putRight(m: GivenModel, v: Space) {
    if (await change(m, v, `Writing it into ${v.to}'s space…`, `${v.to}'s space`, () => App.SetSpaceSize(v.id, v.limitBytes))) {
        m.host.toast(`${v.to}'s space says what this list says.`);
    }
}

export async function stop(m: GivenModel, v: Space) {
    if (await m.host.ask(`Stop ${v.to}'s space?`,
        "From their next backup on nothing more is stored in it. A backup that is running now goes on to its end. What is in it stays, "
        + "and they can still restore it. Their Spareshelf tells them that you stopped it.", "Stop it")) await stopNow(m, v);
}

async function stopNow(m: GivenModel, v: Space) {
    if (await change(m, v, `Stopping ${v.to}'s space…`, `${v.to}'s space is not stopped`, () => App.StopSpace(v.id, true))) {
        m.host.toast(`${v.to}'s space is stopped.`);
    }
}

export async function goOn(m: GivenModel, v: Space) {
    if (await change(m, v, `Opening ${v.to}'s space again…`, `${v.to}'s space is still stopped`, () => App.StopSpace(v.id, false))) {
        m.host.toast(`${v.to} can store in it again.`);
    }
}

// invite makes an invitation to a space that is there already, and shows what to send.
export async function invite(m: GivenModel, v: Space) {
    if (m.busy) return;
    m.busy = v.id;
    let r: any;
    try {
        r = await m.host.during(`Getting it ready for ${v.to}…`, App.InviteAgain(v.id));
    } catch (e: any) {
        r = { error: String(e?.message ?? e) };
    } finally {
        m.busy = "";
    }
    if (r?.code || r?.tell) {
        m.host.showInvitation(v.storage, { to: v.to, code: r.code, until: r.until, tell: r.tell });
        return;
    }
    await m.host.say(`There is no new invitation for ${v.to}`, r?.error || "That did not work.");
    if (m.shown) void m.now(v.id);
}

// signIn is for a login that this PC does not have, or that was changed where it was made.
export async function signIn(m: GivenModel, v: Space) {
    let id = "";
    if (v.login.kind === "s3") {
        const answer = await m.host.askText(`Access key for ${v.to}'s space`,
            `Type the key that you made for ${v.to}, and not your own. It has two halves. This is the one that is no secret; the other comes next.`,
            { label: "Access key ID", value: v.login.keyId ?? "", ok: "Next", check: (t) => (t.trim() ? "" : "Type the access key's ID.") });
        if (answer === null) return;
        id = answer;
    }
    const secret = await m.host.askSecret(id ? `Secret key for ${v.to}'s space` : `Password of ${v.login.user}`,
        `It is the one that ${v.to} signs in with, and not yours. Spareshelf signs in to ${v.where} with it before keeping it, encrypted for your `
        + "Windows account on this PC."
        + (v.noLogin ? `\n\nIf you don't have it any more, you can make a new one where you made it. ${v.to} needs that too, because the old one stops working: `
            + "send them a new invitation then." : ""), "Check and keep");
    if (secret === null) return;
    const r = await change(m, v, `Signing in to ${v.to}'s space…`, "Spareshelf did not keep that login", () => App.SetSpaceLogin(v.id, id, secret));
    if (!r) return;
    m.host.toast(`Spareshelf gets in to ${v.to}'s space with it.`);
    if (r.changed && m.shown) await sendNew(m, r.space, id ? "key" : "password");
}

// sendNew offers a new invitation where the login is another one now. Whoever has the space
// signs in with the one before, and so does the invitation of somebody who has not moved in.
async function sendNew(m: GivenModel, v: Space, what: string) {
    const how = v.state === "used" || v.state === "stopped"
        ? `Their Spareshelf still signs in with the old one. Send ${v.to} a new invitation: when they open it, their Spareshelf takes the new ${what} from there.`
        : v.state === "invited" || v.state === "expired" ? `The invitation you sent ${v.to} still has the old one in it. Send them a new invitation.` : "";
    if (how && await m.host.ask(`${v.to} needs the new ${what} too`, how, "New invitation")) await invite(m, v);
}

// takeBack deletes what is in a space. One that is not stopped could be stopped first, so
// that whoever has it gets the time to fetch what they still need.
export async function takeBack(m: GivenModel, was: Space) {
    if (m.busy) return;
    m.busy = was.id;
    const v = await m.host.during(`Looking what is in ${was.to}'s space…`, m.now(was.id)).finally(() => { m.busy = ""; });
    if (!v || !m.shown) return;
    if (v.error) {
        await m.host.say(`${v.to}'s space can't be taken back right now`, v.error);
        return;
    }
    if (v.state === "back" || v.other || v.use.gone) {
        m.host.toast(`There is nothing of ${v.to}'s left there.`, "info");
        return;
    }
    const { files, held, part, backups, movedIn } = v.use, bin = binned(v);
    // A bin is in the space itself, or beside it for all of the storage. One is hardly ever in both.
    const inside = v.use.binnedIn > v.use.binned / 2;
    // Where a part of it is gone already, what is left is no copy of anything, and neither is
    // a first backup that is still on its way.
    const rest = (v.cleared || !!v.use.says?.takenBack) && !(movedIn && backups), copies = !rest && backups > 0;
    const size = `${part ? "more than " : ""}${human(held)}`; // without what they put beside it with another program
    const inIt = !files ? "what is in it" : copies ? `${size} in ${plural(backups, "backup")}, the newest from ${stamp(v.use.newest ?? "")}` : size;
    const lost = (part ? "Spareshelf could not see all of it. " : "")
        + (copies ? `Nobody can bring it back after that, and it may be the only copy ${v.to} has.`
            : rest ? "That is no backup any more."
            : movedIn ? "No backup in it is complete yet."
            : "It is not from Spareshelf, and nobody can bring it back after that.")
        + (!bin ? "" : inside ? ` A recycle bin in it has ${bin} of deleted files, and that is deleted as well.`
            : ` A recycle bin there has ${bin} of deleted files already. What is deleted now can end up in it too, and takes up room until somebody empties it.`);
    // What is deleted in the end is what was said here. The Go side is told if that is nothing.
    const empty = !files && !part;
    if (empty) {
        if (!await m.host.ask(`Take back ${v.to}'s space?`,
            `There is nothing in it${!bin ? "" : inside ? ` but a recycle bin with ${bin} of deleted files, and that is deleted for good`
                : `, but a recycle bin there has ${bin} of deleted files`}. Once it is taken back nothing can be stored in it any `
            + "more, and their invitation is of no use.",
            "Take it back", true)) return;
    } else {
        if (copies && v.state !== "stopped" && v.state !== "cut") {
            const how = await m.host.askChoice(`Take back ${v.to}'s space?`,
                `That deletes ${inIt}. ${lost}`, [
                    { value: "stop", label: "Stop it first",
                        hint: "Nothing more goes in, and their Spareshelf tells them. They can restore what they still need before you take it back." },
                    { value: "now", label: "Delete everything in it now", hint: "Spareshelf asks you once more." },
                ], "stop");
            if (how === null) return;
            if (how === "stop") return stopNow(m, v);
        }
        if (!await m.host.askTyped(`Delete everything in ${v.to}'s space?`,
            `This deletes ${rest ? "what is left, " : ""}${inIt}${rest || copies ? "," : ""} from ${v.storage}. ${lost}`,
            v.to, "Delete all of it")) return;
    }
    // The space says from now on that nothing more goes in, so the storage has to answer first.
    m.busy = v.id;
    const began = await m.host.start(() => m.host.during(`Stopping ${v.to}'s space…`, App.TakeBackSpace(v.id, empty)))
        .finally(() => { m.busy = ""; });
    await m.reload();
    if (!began && m.shown) void m.now(v.id);
    await toRow(m, v.id);
}

export async function keep(m: GivenModel, v: Space) {
    const now = await change(m, v, `Opening ${v.to}'s space again…`, `${v.to} can't keep it`, () => App.KeepSpace(v.id));
    if (now) m.host.toast(`${v.to} keeps the space${now.space.state === "stopped" ? ", and it stays stopped" : ""}.`);
}

// forget takes a space off the list. What was taken back is over, and any other goes on
// without anybody watching it.
export async function forget(m: GivenModel, v: Space) {
    const nas = v.login.kind === "nas"; // Windows has the login for that, and not Spareshelf
    const what = v.other || v.use.gone ? `What is there now stays as it is.${nas ? "" : " Spareshelf forgets their login."}`
        : v.state === "cut" ? "What is left in it stays, and takes up room until you delete it at the storage yourself. "
            + `Spareshelf ${nas ? "" : "forgets their login, and "}can't delete it for you any more.`
        : `Nothing changes at the storage: what is in it stays, and ${v.to} can go on storing there until you delete the login where you made it. `
            + `Spareshelf ${nas ? "" : "forgets that login, "}doesn't show any more how much they use, and can't take the space back.`;
    if (v.state !== "back" && !await m.host.ask(`Take ${v.to}'s space off the list?`, what, "Take it off the list", true)) return;
    const next = m.list[m.list.findIndex((o) => o.id === v.id) + 1]?.id;
    m.busy = v.id;
    const err = await App.ForgetSpace(v.id).finally(() => { m.busy = ""; });
    if (err) {
        await m.host.say(`${v.to}'s space is still on the list`, err);
        return;
    }
    m.host.toast(`${v.to}'s space is off the list.`);
    await m.reload();
    await toRow(m, next ?? "");
}

// give asks which storage it is to be a part of, where there are several.
export async function give(m: GivenModel) {
    const name = m.canGive.length === 1 ? m.canGive[0]
        : await m.host.askChoice("Give somebody a part of which storage?", "It has to be one that they can reach from where they are.",
            m.canGive.map((n) => ({ value: n, label: n })), "");
    if (name) m.host.giveSpace(name);
}
