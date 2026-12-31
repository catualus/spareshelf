export type Choice = { value: string; label: string; hint?: string };

// What the Snapshots screen borrows from the window.
export type SnapshotsHost = {
    toast(msg: string, kind?: "ok" | "bad" | "info"): void;
    ask(title: string, body: string, okLabel?: string, danger?: boolean): Promise<boolean>;
    askChoice(title: string, body: string, options: Choice[], current: string): Promise<string | null>;
    showJob(): Promise<void>;
    browseSnapshot(repo: string, snapshotID: string): Promise<void>;
    // restoreSnapshot puts a snapshot back where it came from, through the
    // same comparison with what is on disk as restoring from Files.
    restoreSnapshot(repo: string, snapshotID: string, name: string, when: string): Promise<void>;
};

// The filter's text outlives the screen. The listing is replaced whenever a
// fresher one arrives — often a few seconds after it is opened — and a filter
// that emptied itself while being typed into was worse than none.
let savedFilter = "";

// SnapshotsModel is the screen's data and its filter, shared by the table
// and the filter box in the header.
export class SnapshotsModel {
    data = $state.raw<any>(null);
    readonly host: SnapshotsHost;
    #filter = $state(savedFilter);

    constructor(host: SnapshotsHost, data: any) {
        this.host = host;
        this.data = data;
    }

    get filter() {
        return this.#filter;
    }
    set filter(v: string) {
        this.#filter = v;
        savedFilter = v;
    }
}
