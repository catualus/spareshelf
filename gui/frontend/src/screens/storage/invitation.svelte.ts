import { App } from "../../../bindings/github.com/catualus/spareshelf/gui";
import { Moving, type MovingPage } from "./moving.svelte";
import { Whose } from "./whose.svelte";

// What it borrows from the page it is on (StorageModel).
type Page = MovingPage & {
    // What becomes of the storage once it is there: created is one that was made
    // new, and not somebody's own backups that were there already.
    landed(name: string, created: boolean): Promise<void>;
    // What comes of storage here that has the login of an invitation from now on.
    renewed(name: string): void;
};

// Invitation is the answer "I have an invitation" on the Add storage page: the
// file somebody was sent, the code they were told, and what the two of them say.
//
// It is read before anything is connected to. Where it leads is somebody else's
// choice, and they may be nobody one knows.
export class Invitation {
    private readonly page: Page;

    file = $state("");
    code = $state("");

    // ------------------------------------------------------- opening it

    opening = $state(false);
    // What was opened last, and what came of it. It holds for as long as it is
    // still the file and the code on the page.
    private asked = $state.raw({ file: "", code: "" });
    private answer = $state.raw<any>(null); // Invited
    private same = $derived(this.asked.file === this.file && this.asked.code === this.code);
    opened = $derived(this.same && this.answer?.id ? this.answer : null);
    trouble = $derived<string>((this.same && this.answer?.error) || "");
    wrongFile = $derived<string>((this.asked.file === this.file && this.answer?.wrong?.file) || "");
    wrongCode = $derived<string>((this.same && this.answer?.wrong?.code) || "");

    // ----------------------------------------------------- accepting it

    name = $state("");
    // Whether Spareshelf has connected to it by now. Before Accept it never does.
    tried = $state(false);
    // Backups that are there already, and what opens them. A new space gets a
    // password that Spareshelf makes, and nobody is asked for one.
    found = $state(false);
    password = $state("");
    readonly whose = new Whose();
    // Room that one has already, which its owner has moved and sent again.
    readonly moving: Moving;

    accepting = $state(false);
    private sent = $state.raw({ name: "", password: "" });
    private refusal = $state.raw<any>(null); // Accepted
    refused = $derived<string>(this.refusal?.error ?? "");
    wrongName = $derived<string>((this.sent.name === this.name && this.refusal?.wrong?.name) || "");
    wrongPassword = $derived<string>((this.sent.password === this.password && this.refusal?.wrong?.password) || "");

    // ------------------------------ or having it already (HereAlready.svelte)

    renewing = $state(false);
    private renewal = $state.raw<{ of: unknown; error: string; sheetOld: boolean } | null>(null);
    private came = $derived(this.renewal?.of === this.opened ? this.renewal : null);
    renewed = $derived(!!this.came && !this.came.error);
    notRenewed = $derived(this.came?.error ?? "");
    // Whether its recovery sheet still has the login from before.
    sheetOld = $derived(!!this.came?.sheetOld);

    constructor(page: Page) {
        this.page = page;
        this.moving = new Moving(page);
    }

    pick = async (): Promise<string> => {
        const r: any = await App.PickInvitation();
        if (r?.path) this.file = r.path;
        return r?.error ?? "";
    };

    open = async () => {
        if (this.opening) return;
        const asked = { file: this.file, code: this.code };
        this.opening = true;
        this.answer = this.refusal = null;
        this.whose.drop();
        this.moving.drop();
        let r: any;
        try {
            r = await App.OpenInvitation(asked.file, asked.code);
        } catch (e: any) {
            r = { error: String(e?.message ?? e) };
        }
        this.opening = false;
        this.asked = asked;
        this.answer = r;
        if (!r?.id) return;
        this.name = r.name;
        this.password = "";
        this.found = this.tried = false;
    };

    // renew has the storage here sign in with the login of the invitation, once that has
    // proved to get in.
    renew = async () => {
        const { opened } = this;
        if (!opened?.has || this.renewing) return;
        this.renewal = null;
        this.renewing = true;
        let error: string, sheetOld = false;
        try {
            error = await App.RenewLogin(opened.id);
            const now: any = error ? null : await App.Settings().catch(() => null);
            sheetOld = (now?.storage ?? []).some((r: any) => r.name === opened.has && r.sheetAmiss === "old");
        } catch (e: any) {
            error = String(e?.message ?? e);
        } finally {
            this.renewing = false;
        }
        this.renewal = { of: opened, error, sheetOld };
        if (error) this.page.missed(error);
        else this.page.renewed(opened.has);
    };

    // accept goes on without the page, as adding any storage does.
    accept = async () => {
        const { opened, name, password, whose } = this;
        if (!opened || this.accepting || !whose.settled()) return;
        this.refusal = null;
        this.moving.drop();
        if (this.found && !password.trim()) {
            this.sent = { name, password };
            this.refusal = { wrong: { password: "Type the password." } };
            return;
        }
        this.accepting = this.tried = true;
        let r: any;
        try {
            r = await App.AcceptInvitation(opened.id, name, password, whose.answer);
            if (r?.name) await this.page.landed(r.name, !password.trim());
        } catch (e: any) {
            r = { error: String(e?.message ?? e) };
        } finally {
            this.accepting = false;
        }
        if (r?.name) return;
        if (r?.found) {
            this.found = true;
            this.page.missed(`There are backups in the space from ${opened.from} already. Add storage asks for their password.`);
            return;
        }
        if (r?.ask) {
            whose.put(r.ask);
            this.page.missed(`The space from ${opened.from} is not added yet. Add storage asks whose backups are in it.`);
            return;
        }
        if (r?.moved) {
            this.moving.put(r.moved, (name, without) => App.MoveInvited(opened.id, name, password, without));
            this.page.missed(`That is “${r.moved.name}”, which you have already. Add storage asks whether to go on with it there.`);
            return;
        }
        this.sent = { name, password };
        this.refusal = r;
        this.page.missed(r?.error || "The invitation was not accepted. Add storage says why.");
    };
}
