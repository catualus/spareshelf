// The Keys screen's flows: each one a run of dialogs and one or two calls to
// the Go side.
//
// A password typed here goes straight to the Go side for the one operation it
// was asked for. A flow holds one past that call only where the same password
// opens the same copy twice in a row — listing a copy then restoring from it,
// or copying to a stick then checking that stick before a key comes off the PC
// — and drops it when the second call returns.

import { App } from "../../../bindings/github.com/catualus/spareshelf/gui";
import { human, stamp } from "../../dom";
import { listed, plural, reason } from "../../format";
import { quoted } from "../../where";
import type { Check, Choice, KeysModel } from "./model.svelte";

export const PASSWORD_NOTE = "Spareshelf never saves the vault password. Write it down and keep it apart "
    + "from your USB sticks: without it, no copy can be opened.";

// askNewPassword is the second prompt for a vault that does not exist yet.
function askNewPassword(m: KeysModel, where: string): Promise<string | null> {
    return m.host.askSecret(`Create the key vault ${where}`,
        `There is no key vault ${where} yet. Type the same password again to create one. `
        + "Use at least 12 characters, and the same password for every copy.\n\n" + PASSWORD_NOTE,
        "Create");
}

export async function backUpOnline(m: KeysModel) {
    const pw = await m.host.askSecret("Back up keys online",
        "Type the vault password. Spareshelf copies your keys (not the USB-only ones) to the "
        + "online key vault, then reads them back to check them.", "Back up");
    if (pw === null) return;
    let r: any = await m.working("Backing up keys online…", () => App.BackUpKeys(pw, ""));
    if (r?.needConfirm) {
        const again = await askNewPassword(m, "online");
        if (again === null) return;
        r = await m.working("Creating the online key vault…", () => App.BackUpKeys(pw, again));
    }
    if (r?.error) { await m.host.say("Keys not backed up", reason(r.error)); return; }
    m.host.toast(r.message, "ok");
}

function driveHint(d: any): string {
    const bits = [d.removable ? "USB stick" : "external USB disk",
        `${human(d.freeBytes)} free`];
    if (d.hasVault) bits.push("already has a copy");
    return bits.join(" · ");
}

export async function copyToUSB(m: KeysModel) {
    const drives = await m.drives();
    if (!drives.length) {
        await m.host.say("No USB stick found",
            "Plug in a USB stick, then try again. Spareshelf only adds a \"Spareshelf Keys\" folder to it; "
            + "everything else on the stick stays as it is.");
        return;
    }
    const root = await m.host.askChoice("Copy to a USB stick",
        "Pick the stick. Spareshelf puts the encrypted copy, restic.exe and a page on how to restore into a "
        + "\"Spareshelf Keys\" folder, or into the \"FileSync Keys\" folder on a stick that has one, "
        + "and leaves everything else on the stick alone.",
        drives.map((d) => ({ value: d.root, label: d.name, hint: driveHint(d) })), "");
    if (!root) return;
    const drive = drives.find((d) => d.root === root);
    const name = drive?.name ?? root;

    // Somebody without a key of their own still has passwords and settings to lose.
    const what = listed([
        ...(m.data?.items?.length ? ["every key (the USB-only ones too)"] : []),
        ...(m.data?.repoPasswords ? ["the passwords of your storage"] : []),
        "Spareshelf's settings",
    ]);
    const pw = await m.host.askSecret(`Copy to ${name}`,
        `Type the vault password. Spareshelf copies ${what}, and reads the copy back to check it.`, "Copy");
    if (pw === null) return;
    let r: any = await m.working(`Copying to ${name}…`, () => App.CopyKeysToUSB(root, pw, ""));
    if (r?.needConfirm) {
        const again = await askNewPassword(m, `on ${name}`);
        if (again === null) return;
        r = await m.working(`Copying to ${name}…`, () => App.CopyKeysToUSB(root, pw, again));
    }
    if (r?.error) { await m.host.say("Not copied", reason(r.error)); return; }
    await m.host.say(`Copied to ${name}`, r.message);

    for (const k of r.removable ?? []) await offerRemove(m, k, root, name, pw);
}

// offerRemove takes a USB-only key off this PC. The Go side reads the stick
// again and compares it byte for byte before deleting anything, so it needs
// the stick and its password — straight after a copy, the ones just used.
async function offerRemove(m: KeysModel, k: any, root: string, stickName: string, pw: string) {
    const ok = await m.host.ask(`Remove ${k.name} from this PC?`,
        `${k.path}\n\nSpareshelf reads the copy on ${stickName} once more and removes the file only if `
        + "it matches exactly. After that, the USB sticks are the only place it exists: keep at "
        + "least one somewhere safe, apart from the vault password.\n\n"
        + "Spareshelf overwrites the file before deleting it. On an SSD that is not a guaranteed wipe.",
        "Remove from this PC", true);
    if (!ok) return;
    const err = await m.working(`Checking ${stickName} and removing ${k.name}…`,
        () => App.RemoveKeyFromPC(k.id, root, pw));
    if (err) { await m.host.say(`${k.name} is still on this PC`, reason(err)); return; }
    m.host.toast(`${k.name} removed from this PC. It is kept on USB only.`, "ok");
}

// removeLater is the table's "Remove from PC": the stick has to be plugged in
// and opened again, since removal is checked against it rather than a record.
export async function removeLater(m: KeysModel, it: any) {
    const withCopy = (await m.drives()).filter((d) => d.hasVault);
    if (!withCopy.length) {
        await m.host.say("Plug in the stick", `To remove ${it.name}, Spareshelf first checks the copy on the `
            + "USB stick. Plug in a stick that holds it, then try again.");
        return;
    }
    const root = withCopy.length === 1 ? withCopy[0].root
        : await m.host.askChoice(`Remove ${it.name} from this PC`, "Which stick holds the copy to check against?",
            withCopy.map((d) => ({ value: d.root, label: d.name, hint: driveHint(d) })), "");
    if (!root) return;
    const name = withCopy.find((d) => d.root === root)?.name ?? root;
    let pw = await m.host.askSecret(`Open ${name}`, "Type the vault password.", "Open");
    if (pw === null) return;
    try {
        await offerRemove(m, { id: it.id, name: it.name, path: it.path }, root, name, pw);
    } finally {
        pw = null;
    }
}

// checkStick reads a stick's copy back without writing to it. A stick that
// only ever sits in a drawer is otherwise never read, and may be the only
// home of a USB-only key.
export async function checkStick(m: KeysModel, s: { serial: string; label: string }) {
    let pw = await m.host.askSecret(`Check ${s.label}`,
        "Spareshelf reads every byte of the copy back and looks for each key it recorded there. "
        + "Nothing on the stick changes.\n\nType the vault password.", "Check");
    if (pw === null) return;
    try {
        const r: any = await m.working(`Checking ${s.label}…`, () => App.CheckKeyStick(s.serial, pw!));
        if (r?.error) { await m.host.say(`${s.label} ${r.faulty ? "did not pass" : "was not checked"}`, reason(r.error)); return; }
        m.host.toast(r?.message ?? `${s.label} read back whole.`, "ok");
    } finally {
        pw = null;
    }
}

// stickLine is what a stick holds, or why it is no copy to count on.
export function stickLine(s: any): string {
    const copied = `Copied ${stamp(s.at)}`;
    if (s.fault === "gone") return `${copied}, and there is no copy on it any more. Copy to it again, or forget it.`;
    if (s.fault) {
        const lost: string[] = s.lost ?? [], others: string[] = s.others ?? [];
        return `${copied}. Some of that is damaged, so it doesn't count as a copy. `
            + (others.length ? `${quoted(others)} copied to it too: look there first whether this stick is the only place that has one of its keys. ` : "")
            + (lost.length ? `It is the only place that has ${listed(lost)}: see first whether Restore still brings ${lost.length > 1 ? "them" : "it"} back. Then delete` : "Delete")
            + ` its ${s.folder ? `“${s.folder}”` : "“Spareshelf Keys” or “FileSync Keys”"} folder and copy to it again, or better to another stick.`;
    }
    const checked = s.readBack && s.readBack > s.at ? ` Checked ${stamp(s.readBack)}.` : "";
    return `${copied}${s.passwords ? ", with the passwords of your storage" : ""}.${checked}`;
}

// forgetStick is for one that is lost, broken or formatted, which went on counting as a safe
// copy. What nothing else has is named first.
export async function forgetStick(m: KeysModel, s: any) {
    const lost: string[] = s.lost ?? [], bare: string[] = s.bare ?? [], it = lost.length > 1 ? "them" : "it";
    const ok = await m.host.ask(`Forget ${s.label}?`, [
        "Spareshelf stops counting it as a copy. Nothing on the stick changes, and the next copy to it puts it back on the list.",
        lost.length ? `It is the only place that has ${listed(lost)}: not this PC, and no other stick. `
            + (s.root ? `Restore ${it} from there first, if you still need ${it}.` : `If you find the stick again, Restore still brings ${it} back.`) : "",
        [bare.length ? `${listed(bare)} would then be on this PC only.` : "",
            s.lastPasswords ? "The passwords of your storage would then be on this PC and on your recovery sheets only." : ""].filter(Boolean).join(" "),
    ].filter(Boolean).join("\n\n"), "Forget this stick", lost.length > 0);
    if (!ok) return;
    const err = await App.ForgetKeyStick(s.serial);
    if (err) m.host.toast(err, "bad");
    else await m.reload();
}

// lookAfter adds a key that Spareshelf signs in with, and that no copy has so far.
export async function lookAfter(m: KeysModel, path: string) {
    const err = await App.LookAfterKey(path);
    if (err) return m.host.toast(err, "bad");
    await m.reload();
    await m.host.afterRemoval();
}

export async function purgeOnline(m: KeysModel, it: any) {
    const pw = await m.host.askSecret(`Remove ${it.name} from the online copy`,
        "It was copied online before it was marked USB only. Spareshelf takes it out of every online "
        + "copy this PC made, keeps the other keys and their history, and checks it is gone. If the storage keeps "
        + "snapshots of its own, those hold the old files until they expire.\n\nType the vault password.",
        "Remove it");
    if (pw === null) return;
    const r: any = await m.working(`Removing ${it.name} from the online copy…`, () => App.PurgeOnlineKey(it.id, pw));
    if (r?.error) { await m.host.say(`${it.name} was not removed from the online copy`, reason(r.error)); return; }
    // Said in a dialog rather than a toast: if it is the same key, it is still
    // online, which is the one thing this was meant to end.
    if (r?.otherPCs?.length) {
        const many = r.otherPCs.length > 1;
        await m.host.say(`${it.name} is out of this PC's online copies`,
            `${listed(r.otherPCs)} ${many ? "keep" : "keeps"} a key at the same place in the same online vault:\n`
            + `${it.path}\n\nSpareshelf left ${many ? "those" : "that"} alone, because it may be a different key. `
            + `If it is the same one, it is still online until you mark it USB only on ${many ? "those PCs" : "that PC"} `
            + "and remove it from the online copy there too.");
        return;
    }
    m.host.toast(`${it.name} is no longer in the online copy.`, "ok");
}

// setUSBOnly asks before a key may go online. Switching it on is always safe;
// switching it off lets the vault's online copy take it, and every source
// covering its folder too, from the next backup on.
export async function setUSBOnly(m: KeysModel, it: any, on: boolean, covering: string[]): Promise<boolean> {
    if (!on) {
        const vault = !!m.data?.url;
        const what = [
            vault ? "From the next backup, the online key vault will hold it." : "",
            covering.length
                ? `${vault ? "It then" : "It"} goes online with the backups of ${listed(covering)}${vault ? " too" : ""}.`
                : "",
        ].filter(Boolean).join(" ");
        const ok = await m.host.ask(`Let ${it.name} go online?`,
            what || "Nothing would take it online now, but a backup of its folder would from then on.", "Let it go online", true);
        if (!ok) return false;
    }
    const err = await App.SetKeyUSBOnly(it.id, on);
    if (err) { m.host.toast(err, "bad"); return false; }
    await m.reload();
    return true;
}

// What restores a key, or the passwords that a PC copied, by the name that Go gives them.
const PASSWORDS = "#passwords|";

function filesOf(g: { files: number; damaged?: number }): string {
    const all = plural(g.files, "file");
    if (!g.damaged) return all;
    return g.damaged < g.files ? `${all}, ${g.damaged} of them damaged` : `${all}, damaged in this copy`;
}

// restoreChecks is what a copy holds, to tick what should come back. Several PCs can have
// copied to one stick. Only what is this PC's own is ticked, unless there is nothing but
// another's, as on a new PC. A key that is kept on sticks alone is not on this PC on purpose.
function restoreChecks(c: any): Check[] {
    const groups: any[] = c.groups ?? [], passwords: any[] = c.passwords ?? [];
    const one = new Set([...groups, ...passwords].map((x) => x.pc ?? "")).size === 1;
    return [
        ...groups.map((g) => ({
            value: g.id,
            label: g.pc ? `${g.name} on ${g.pc}` : g.name,
            hint: [
                g.path, filesOf(g), `copied ${stamp(g.at)}`,
                g.locked && "has a password",
                g.onPc && g.pcLocked && !g.locked && "this copy has no password, and the key on this PC does",
                g.usbOnly && "kept on USB only",
                g.onPc ? "on this PC already: a file that differs is replaced, and the old one kept beside it" : "not on this PC",
            ].filter(Boolean).join(" · "),
            checked: !g.onPc && !g.usbOnly && (!g.pc || one) && g.damaged !== g.files,
        })),
        ...passwords.map((p) => ({
            value: PASSWORDS + (p.pc ?? ""),
            label: p.pc && !one ? `The passwords of ${p.pc}'s storage` : "The passwords of your storage",
            hint: `copied ${stamp(p.at)}${p.pc && one ? ` by ${p.pc}` : ""} · those that this PC lacks are stored, so the backups open here again`,
            checked: false,
        })),
    ];
}

// told says how a restore went. What did come back is said beside what did not.
async function told(m: KeysModel, r: any): Promise<void> {
    if (!r?.error) await m.host.say(r?.partly ? "Only some of it came back" : "Restored", r?.message ?? "");
    else if (r.message) await m.host.say("Only some of it came back", `${reason(r.error)}\n\n${r.message}`);
    else await m.host.say("Nothing came back", reason(r.error));
}

export async function restore(m: KeysModel) {
    const drives = (await m.drives()).filter((d) => d.hasVault);
    const url: string = m.data?.url ?? "";
    // Nothing in Spareshelf sets up a copy on a server. Whoever wrote the address of one into
    // the settings has to be able to get at it from a new PC, which does not have those.
    const sources: Choice[] = [
        ...drives.map((d) => ({ value: d.root, label: d.name, hint: "a copy on USB" })),
        url ? { value: "online", label: "Online copy", hint: "the one this PC copies its keys to" }
            : { value: "online", label: "A copy on a server", hint: "only if you set one up by hand: you type its address" },
    ];
    const from = await m.host.askChoice("Restore keys and passwords",
        drives.length ? "Where should they come from?" : "Plug in the USB stick with your copy, then choose Restore again.",
        sources, drives[0]?.root ?? "");
    if (!from) return;
    const where = from === "online" ? "online" : "usb";
    const label = sources.find((s) => s.value === from)?.label ?? from;
    // The address is used for this restore alone.
    let root = from === "online" ? "" : from;
    if (from === "online" && !url) {
        const at = await m.host.askText("Where is the copy?", "The PC that made it shows its address on the Keys page, under Online copy.",
            { label: "Address", placeholder: "sftp:you@server:key-vault", ok: "Next",
                check: (t) => t.trim() ? "" : "Type the address of the copy." });
        if (at === null) return;
        root = at;
    }

    let pw = await m.host.askSecret(`Restore from ${label}`, "Type the vault password.", "Open");
    if (pw === null) return;
    try {
        const c: any = await m.working(`Reading ${label}…`, () => App.KeyCopyContents(where, root, pw!));
        if (c?.error) { await m.host.say("The copy could not be read", reason(c.error)); return; }

        const picked = await m.host.askChecks(`Restore from ${label}`,
            `${c.at ? `This copy was written ${stamp(c.at)}. ` : ""}Each key goes back where it belongs on this PC.`, restoreChecks(c), "Restore");
        if (!picked?.length) return;

        const r: any = await m.working("Restoring…", () => App.RestoreKeys(where, root, pw!,
            picked.filter((id) => !id.startsWith(PASSWORDS)),
            picked.filter((id) => id.startsWith(PASSWORDS)).map((id) => id.slice(PASSWORDS.length)), false));
        // A copy without a password over a key that has one: never without a
        // clear yes, and the protected file is kept beside it either way.
        const bare: { id: string; path: string }[] = r?.unprotect ?? [];
        if (r?.error || r?.message) await told(m, r);
        if (!bare.length) return;
        const one = bare.length === 1;
        const ok = await m.host.ask(`Put back ${one ? "a copy" : "copies"} without a password?`,
            `${bare.map((k) => k.path).join("\n")}\n\n`
            + (one ? "The key on this PC has a password, and this copy of it has none. Putting it back leaves the key in use without one. "
                : "The keys on this PC have a password, and these copies of them have none. Putting them back leaves the keys in use without one. ")
            + `The protected ${one ? "file is" : "files are"} kept beside ${one ? "it" : "them"}, as .before-restore.`,
            one ? "Put it back anyway" : "Put them back anyway", true);
        if (ok) await told(m, await m.working("Restoring…", () => App.RestoreKeys(where, root, pw!, bare.map((k) => k.id), [], true)));
    } finally {
        pw = null;
    }
}

export function onlineCell(it: any): string {
    switch (it.online) {
        case "never": return "never — USB only";
        case "held": return "still there — remove it";
        case "current": return stamp(it.onlineAt);
        case "changed": return "out of date";
        case "nopassword": return "no password yet";
        case "off": return "not set up";
    }
    return "none";
}

export function usbCell(it: any): string {
    const sticksNoPw = (it.noPassword ?? []).filter((p: string) => p !== "online").length;
    if (sticksNoPw > 0) return `${plural(sticksNoPw, "stick")} without a password`;
    if (it.usbCurrent > 0) return `${plural(it.usbCurrent, "stick")} · ${stamp(it.usbAt)}`;
    if (it.usbOlder > 0) return "out of date";
    return "none";
}

// pickStick asks which plugged-in stick holding a copy to use, or says to plug
// one in. Resolves to the drive, or null.
async function pickStick(m: KeysModel, why: string): Promise<any | null> {
    const withCopy = (await m.drives()).filter((d) => d.hasVault);
    if (!withCopy.length) {
        await m.host.say("Plug in the stick", `${why} Plug in a stick that holds your key vault, then try again.`);
        return null;
    }
    if (withCopy.length === 1) return withCopy[0];
    const root = await m.host.askChoice("Which stick?", why,
        withCopy.map((d) => ({ value: d.root, label: d.name, hint: driveHint(d) })), "");
    return withCopy.find((d) => d.root === root) ?? null;
}

// addPassword puts a password on a policy key: on this PC ("pc"), or, for a
// key kept on sticks only ("usb"), on the stick, through memory. Three
// passwords are asked for — the new one twice, then the vault's to update the
// copies — and all three are dropped when it returns.
export async function addPassword(m: KeysModel, it: any) {
    const usb = it.protect === "usb";
    let stick: any = null;
    if (usb) {
        stick = await pickStick(m, `${it.name} is kept on USB only, so its password is added on the stick.`);
        if (!stick) return;
    }
    const what = usb
        ? `Spareshelf takes ${it.name} off ${stick.name} into memory — never onto this PC's disk — adds the `
          + "password there, and writes it back to that stick and any other plugged-in stick that has a copy, "
          + "reading each one back. It never goes online."
        : `Spareshelf puts the password on ${it.name}, checks it opens as the same key, then writes `
          + `${m.data?.url ? "the online copy and " : ""}every plugged-in stick again, so each holds the protected file. `
          + "A stick that is not plugged in is named afterwards; copy to it when it is.";
    const go = await m.host.ask(`Add a password to ${it.name}?`,
        `${what}\n\nFrom then on, whatever signs with this key asks for this password. Give it its own `
        + "password — not the vault password, and not another key's. Write it down: if it is lost, "
        + "the key is gone.", "Choose a password");
    if (!go) return;

    // Both checks happen here, before the vault password is asked for. A
    // typo used to surface only after all three were typed and the work had
    // run, and then all three had to be typed again.
    let pw1: string | null = null, pw2: string | null = null;
    let hint = "The new password, at least 12 characters.";
    for (;;) {
        pw1 = await m.host.askSecret(`Password for ${it.name}`, hint, "Next");
        if (pw1 === null) return;
        if ([...pw1].length < 12) {
            hint = `That has ${[...pw1].length} characters. The password needs at least 12.`;
            continue;
        }
        pw2 = await m.host.askSecret(`Password for ${it.name}`, "The same password again.", "Next");
        if (pw2 === null) { pw1 = null; return; }
        if (pw2 === pw1) break;
        hint = "The two did not match. Type the new password again, at least 12 characters.";
    }
    let vpw = await m.host.askSecret("Vault password",
        "The vault password, to open the copies Spareshelf writes again.", "Add password");
    if (vpw === null) { pw1 = pw2 = null; return; }
    try {
        const r: any = await m.working(`Adding a password to ${it.name}…`, () => usb
            ? App.ProtectUSBKey(it.id, stick.root, pw1!, pw2!, vpw!)
            : App.ProtectKey(it.id, pw1!, pw2!, vpw!));
        if (r?.error) { await m.host.say(`No password was added to ${it.name}`, reason(r.error)); return; }
        await m.host.say(`${it.name} has a password`, r.message);
        if (r.stale?.length) await offerCleanup(m, it, r.stale, pw1!, vpw!);
    } finally {
        pw1 = pw2 = vpw = null;
    }
}

// offerCleanup removes the older copies without a password from each place,
// once the new one is in place and checked. It needs the key's password: the
// Go side opens the new copy with it first, so that a mistyped or forgotten
// password is found out while the old way in still exists, and it removes
// only old copies of that same key.
async function offerCleanup(m: KeysModel, it: any, places: any[], keyPw: string, vpw: string) {
    const names = places.map((p) => p.where === "online" ? "the online copy" : p.label);
    const joined = names.length > 1 ? `${names.slice(0, -1).join(", ")} and ${names[names.length - 1]}` : names[0];
    const labels = joined.charAt(0).toUpperCase() + joined.slice(1);
    const online = places.some((p) => p.where === "online");
    const ok = await m.host.ask("Remove the old copies without a password?",
        `${labels} still ${names.length > 1 ? "hold" : "holds"} older copies of ${it.name} without a password. `
        + "Spareshelf removes only those. "
        + "It keeps the new copy with the password, and checks it is still there afterwards."
        + (online ? " If the storage keeps snapshots of its own, those hold the old online copy until they expire." : "")
        + "\n\nDo this only once the key's password is written down. After this, the password is the only way "
        + "into the key. You can also do it later, from the key's row.",
        "Remove old copies", true);
    if (!ok) return;
    const failed: string[] = [];
    const notes: string[] = [];
    for (const p of places) {
        const r: any = await m.working(`Removing old copies from ${p.label}…`,
            () => App.RemoveOldKeyCopies(it.id, p.where, p.serial ?? "", keyPw, vpw));
        if (r?.error) failed.push(`${p.label}: ${r.error}`);
        else if (r?.kept > 0) notes.push(r.message);
    }
    if (failed.length) await m.host.say("Some old copies are still there", failed.join("\n"));
    else if (notes.length) await m.host.say("Old copies removed", notes.join("\n"));
    else m.host.toast(`The old copies of ${it.name} without a password are gone.`, "ok");
}

export async function cleanupLater(m: KeysModel, it: any) {
    let keyPw = await m.host.askSecret(`Remove old copies of ${it.name}`,
        `Type ${it.name}'s password. Spareshelf opens the new copy with it before removing anything.`, "Next");
    if (keyPw === null) return;
    let vpw = await m.host.askSecret(`Remove old copies of ${it.name}`,
        "Now the vault password. A stick needs to be plugged in for its own old copies to go.", "Next");
    if (vpw === null) { keyPw = null; return; }
    try {
        await offerCleanup(m, it, it.staleIn ?? [], keyPw, vpw);
    } finally {
        keyPw = vpw = null;
    }
}
