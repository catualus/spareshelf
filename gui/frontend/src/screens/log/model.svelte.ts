import { App } from "../../../bindings/github.com/catualus/spareshelf/gui";

// What the shell lends the Log screen.
export type LogHost = {
    toast: (msg: string, kind?: "ok" | "bad") => void;
    go: (view: string) => void;
};

export type LogView = { path: string; text: string; error: string };

export class LogModel {
    host: LogHost;
    data = $state.raw<LogView>({ path: "", text: "", error: "" });
    loading = $state(false);
    // Newest first, because the question here is nearly always "what just
    // happened".
    lines = $derived(this.data.text.trimEnd() ? this.data.text.trimEnd().split("\n").reverse() : []);

    constructor(host: LogHost, first: LogView) {
        this.host = host;
        this.data = first;
    }

    // reload reads the log again in place, so the scroll position holds.
    async reload() {
        this.loading = true;
        try {
            this.data = (await App.LogTail()) as LogView;
        } catch (e) {
            this.host.toast(`Could not read the log: ${e}`, "bad");
        } finally {
            this.loading = false;
        }
    }

    async openFolder() {
        const err = await App.OpenLogFolder();
        if (err) this.host.toast(err, "bad");
    }
}
