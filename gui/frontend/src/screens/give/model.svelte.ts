import { App } from "../../../bindings/github.com/catualus/spareshelf/gui";
import { human } from "../../dom";
import { count, listed } from "../../format";
import { KINDS } from "../storage/model.svelte";

// What the page borrows from the window around it.
export type GiveHost = {
    go(view: string): void;
    toast(msg: string, kind?: "ok" | "bad" | "info"): void;
    // The storage that a part of is given away.
    spaceOf(): string;
};

export type GiveKind = "folder" | "nas" | "hetzner" | "sftp" | "s3";

// SHARED are the kinds of storage with logins, for one that Spareshelf cannot tell
// the kind of. A drive it always knows.
export const SHARED = KINDS.filter((k) => k.value !== "folder" && k.value !== "invite");

// gave is what others have of a storage, as the end of a sentence or all of one.
// Somebody with two logins there is one person.
export const gave = (given: { to: string; limitBytes: number }[]) =>
    `You gave ${human(given.reduce((n, g) => n + g.limitBytes, 0))} of it to ${listed([...new Set(given.map((g) => g.to))])}`;

// What a server takes as a name without a word, and what is put in a command.
const LOGIN = /^[a-z_][a-z0-9_-]{0,31}$/;

// loginOf makes a login of somebody's name: "Ann B." is ann, and "Zoë" is zoe.
export function loginOf(name: string): string {
    const first = name.normalize("NFKD").replace(/\p{M}/gu, "").toLowerCase().trim().split(/\s+/)[0].replace(/[^a-z0-9_-]/g, "");
    return LOGIN.test(first) ? first : "";
}

// bytesOf is a size the way people type one: "100", "1.5 TB", "0,5", "1,000". A
// number alone is in GiB, and what is no size is 0.
export function bytesOf(typed: string): number {
    const m = /^(\d[\d.,]*)\s*([tg])?(?:i?b)?$/i.exec(typed.trim());
    if (!m) return 0;
    const thousands = /^[1-9]\d{0,2}(,\d{3})+$/.test(m[1]);
    const n = Number(thousands ? m[1].replaceAll(",", "") : m[1].replace(",", ".")) || 0;
    // More than there is of anything still has to be a whole number to the Go side.
    return Math.min(Math.round(n * (m[2]?.toLowerCase() === "t" ? 1024 : 1) * 1024 ** 3), Number.MAX_SAFE_INTEGER);
}

// quotaFor is what a limit has to be that is set at the storage itself, in GiB: 1034
// for a terabyte, where "1.0 TiB" would be no more than the space. A cleanup stores
// again what is still needed of a file, up to 5 GiB of it, before it takes the file
// away. With a limit of just the size, a space that is full could never be cleaned up.
export const quotaFor = (limitBytes: number) => `${count(Math.ceil(limitBytes / 1024 ** 3) + 10)}\u00a0GiB`;

// Gift is gui.Gift: a part of a storage, and the login that somebody gets for it.
type Gift = {
    storage: string; to: string; from: string; limitBytes: number;
    login: { kind: string } & Record<string, string>;
};

// GiveModel is the page that gives a part of a storage away: what was typed, what
// the test of that login found, and the invitation that comes of it.
//
// It lives longer than the page does (mount.ts). The login is made somewhere else,
// and whoever comes back from there finds the form as it was.
export class GiveModel {
    readonly host: GiveHost;
    readonly storage: string;
    readonly start: any; // SpaceStart
    // Whether the page is up, and whether everything on it has been dealt with.
    shown = false;
    done = false;

    // ----------------------------------------------------------- the form

    to = $state("");
    from = $state("");
    size = $state("100");
    limitBytes = $derived(bytesOf(this.size));

    private picked = $state<GiveKind>("sftp");
    kind = $derived.by((): GiveKind => this.start.kind || this.picked);

    box = $state({ user: "", secret: "", folder: "" });
    server = $state({ host: "", port: "22", secret: "", folder: "" });
    bucket = $state({ endpoint: "", region: "", bucket: "", keyId: "", secret: "", folder: "" });
    share = $state("");

    // The login on a server is called what they are, until it is called something
    // else. The commands that make it use the same name.
    private named = $state<string | null>(null);
    user = $derived(this.named ?? loginOf(this.to));
    account = $derived(LOGIN.test(this.user) ? this.user : "ann");
    // A password that was made here is one to copy, and can be seen.
    private madeUp = $state("");
    visible = $derived(!!this.madeUp && this.madeUp === this.server.secret);

    private gift = $derived.by((): Gift => ({
        storage: this.storage, to: this.to, from: this.from, limitBytes: this.limitBytes, login: this.login(),
    }));

    // ----------------------------------------------------------- the test

    testing = $state(false);
    // What was tested last, and what came of it. That holds until the login or the
    // size is another one: a name with a slip in it is no reason to test again.
    private tested = $state.raw<Gift | null>(null);
    private trial = $state.raw<any>(null); // SpaceTrial
    private call: any = null;

    private same = $derived(!!this.tested && this.tested.limitBytes === this.gift.limitBytes
        && JSON.stringify(this.tested.login) === JSON.stringify(this.gift.login));
    result = $derived(this.same && this.trial?.where ? this.trial : null);
    trouble = $derived<string>((this.same && this.trial?.error) || "");

    // ----------------------------------------------------- the invitation

    giving = $state(false);
    refused = $state("");
    // What was sent last, and what was wrong with it, field by field.
    private sent = $state.raw<Gift | null>(null);
    private wrongs = $state.raw<Record<string, string>>({});
    // The invitation, or what to write to them instead, and to whom.
    given = $state.raw<{ to: string; code?: string; until?: string; tell?: string } | null>(null);
    saving = $state(false);
    saved = $state("");

    constructor(host: GiveHost, storage: string, start: any) {
        this.host = host;
        this.storage = storage;
        this.start = start;
        this.from = start.from ?? "";
        if (start.kind === "sftp") Object.assign(this.server, { host: start.host ?? "", port: start.port || "22" });
        if (start.kind === "s3") Object.assign(this.bucket, { endpoint: start.endpoint ?? "", region: start.region ?? "" });
    }

    private login(): Gift["login"] {
        switch (this.kind) {
            case "hetzner": return { kind: "hetzner", ...this.box };
            case "sftp": return { kind: "sftp", user: this.user, ...this.server };
            case "s3": return { kind: "s3", ...this.bucket };
            default: return { kind: "folder", path: this.share };
        }
    }

    // wrong is what is the matter with one field, until it is changed.
    wrong(field: string): string {
        const { sent, gift, wrongs } = this;
        if (!sent || !wrongs[field]) return "";
        const same = field === "to" ? sent.to === gift.to
            : field === "owner" ? sent.from === gift.from
            : field === "limit" ? sent.limitBytes === gift.limitBytes
            : sent.login.kind === gift.login.kind && sent.login[field] === gift.login[field];
        return same ? wrongs[field] : "";
    }

    setKind = (kind: string) => {
        this.stop();
        this.picked = kind as GiveKind;
    };

    setUser = (name: string) => { this.named = name; };

    makePassword = async () => {
        this.stop();
        this.server.secret = this.madeUp = await App.SuggestPassword();
    };

    pickFolder = async () => {
        const r: any = await App.PickStorageFolder();
        if (r?.error) this.host.toast(r.error, "bad");
        if (!r?.path) return;
        this.stop();
        this.share = r.path;
    };

    // stop gives up on a test, for a change that makes it one of something else,
    // or because someone tired of waiting for a server that is not there.
    stop = () => {
        const call = this.call;
        this.call = null;
        this.testing = false;
        call?.cancel?.();
    };

    test = async () => {
        this.stop();
        // By now that login exists, and a slip in their name put right does not
        // rename it.
        if (this.user) this.named = this.user;
        const gift = this.gift;
        const call = this.call = App.TrySpace(gift as any);
        this.trial = null;
        this.wrongs = {};
        this.refused = "";
        this.testing = true;
        let r: any;
        try {
            r = await call;
        } catch (e: any) {
            r = { error: String(e?.message ?? e) };
        }
        if (this.call !== call) return;
        this.call = null;
        this.testing = false;
        this.tested = this.sent = gift;
        this.trial = r;
        this.wrongs = r?.wrong ?? {};
    };

    // give goes on without the page: the size of the space is on the storage
    // before there is an invitation to it.
    give = async () => {
        if (!this.result?.passed || this.giving) return;
        const gift = this.gift;
        this.giving = true;
        this.refused = "";
        let r: any;
        try {
            r = await App.GiveSpace(gift as any);
        } catch (e: any) {
            r = { error: String(e?.message ?? e) };
        } finally {
            this.giving = false;
        }
        const to = gift.to.trim();
        if (r?.code || r?.tell) {
            this.given = { to, code: r.code, until: r.until, tell: r.tell };
            if (!this.shown) this.host.toast(`The space for ${to} is ready. Settings has what to send them, under “Give someone space” of ${this.storage}.`);
            return;
        }
        this.sent = gift;
        this.wrongs = r?.wrong ?? {};
        this.refused = r?.error ?? "";
        if (!this.shown) this.host.toast(r?.error || `The space for ${to} is not ready. Give someone space says why.`, "bad");
    };

    save = async () => {
        if (this.saving) return;
        this.saving = true;
        try {
            const r: any = await App.SaveInvitation();
            if (r?.error) this.host.toast(r.error, "bad");
            if (r?.path) this.saved = r.path;
        } finally {
            this.saving = false;
        }
    };

    // finish goes on to where the space is from now on, among the others that were given.
    finish = (to = "given") => {
        this.done = true;
        this.host.go(to);
    };
}
