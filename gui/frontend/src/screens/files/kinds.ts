import { count, plural } from "../../format";

// What the Files screen shows about a row: its type, its icon, its dates.
// Pure functions, shared by the list, the tree, the details pane and the
// dialogs.

export type Kind = "dir" | "file" | "link" | "root";

export type Row = {
    name: string;
    kind: Kind;
    size: number; // -1: not known yet
    files: number; // files beneath a folder; -1: not known yet
    mtime: number; // Unix seconds, 0: unknown
    hasDirs: boolean;
    key: string; // which saved thing
    rel: string; // path inside it; "" for the thing itself
    group?: string; // search results: the saved thing's name
    snap?: string; // search results: the backup it was found in
    root?: any; // top level: the FilesRoot
};

export type Loc = { key: string; rel: string };
export type SortCol = "name" | "mtime" | "type" | "size" | "where";

export const rid = (r: { key: string; rel: string }) => `${r.key}\u0000${r.rel}`;
export const join = (a: string, b: string) => (a ? `${a}/${b}` : b);
export const parentOf = (rel: string) => (rel.includes("/") ? rel.slice(0, rel.lastIndexOf("/")) : "");
export const baseOf = (rel: string) => rel.slice(rel.lastIndexOf("/") + 1);

// inTwo parts a saved thing's name from what gui/files.go put behind it: the PC that it is
// from, and the storage it is in when another has the same. That is all that tells such
// rows apart, and a long name was cut there, so that they all read the same.
export function inTwo(name: string, root?: any): [string, string] {
    let end = name.length;
    for (const said of root ? [` (${root.repo})`, ` on ${root.pc}`] : []) {
        if (name.slice(0, end).endsWith(said)) end -= said.length;
    }
    return end ? [name.slice(0, end), name.slice(end).trim()] : [name, ""];
}

const TYPE_NAMES: Record<string, string> = {
    txt: "Text Document", md: "Markdown File", log: "Log File", json: "JSON File", jsonc: "JSON File",
    yml: "YAML File", yaml: "YAML File", toml: "TOML File", ini: "Configuration Settings",
    cfg: "Configuration File", conf: "Configuration File", xml: "XML Document", csv: "CSV File",
    html: "HTML Document", htm: "HTML Document", css: "CSS File", scss: "SCSS File",
    js: "JavaScript File", mjs: "JavaScript File", cjs: "JavaScript File", jsx: "JSX File",
    ts: "TypeScript File", tsx: "TSX File", vue: "Vue Component", svelte: "Svelte Component",
    go: "Go Source File", py: "Python File", lua: "Lua Script", cs: "C# Source File",
    c: "C Source File", h: "C Header File", cpp: "C++ Source File", hpp: "C++ Header File",
    rs: "Rust Source File", java: "Java Source File", php: "PHP File", rb: "Ruby File",
    sh: "Shell Script", ps1: "PowerShell Script", bat: "Windows Batch File", cmd: "Windows Command Script",
    sql: "SQL File", env: "Environment File",
    png: "PNG Image", jpg: "JPEG Image", jpeg: "JPEG Image", gif: "GIF Image", webp: "WebP Image",
    bmp: "Bitmap Image", ico: "Icon", svg: "SVG Image", psd: "Photoshop Image", tif: "TIFF Image", tiff: "TIFF Image",
    mp4: "MP4 Video", mkv: "MKV Video", mov: "QuickTime Video", avi: "AVI Video", webm: "WebM Video",
    mp3: "MP3 Audio", wav: "WAV Audio", flac: "FLAC Audio", ogg: "OGG Audio", m4a: "M4A Audio",
    pdf: "PDF Document", doc: "Word Document", docx: "Word Document", xls: "Excel Worksheet",
    xlsx: "Excel Worksheet", ppt: "PowerPoint Presentation", pptx: "PowerPoint Presentation",
    zip: "ZIP Archive", "7z": "7-Zip Archive", rar: "RAR Archive", gz: "GZ Archive", tar: "TAR Archive",
    exe: "Application", dll: "Application Extension", msi: "Windows Installer Package",
    ttf: "TrueType Font", otf: "OpenType Font", woff: "Web Font", woff2: "Web Font",
    gma: "Garry's Mod Addon", vpk: "Valve Pak", bsp: "Source Map", mdl: "Source Model",
    vmt: "Valve Material", vtf: "Valve Texture", vdf: "Valve Data File",
};

const KIND_OF: Record<string, string> = {};
for (const [k, exts] of Object.entries({
    fimg: "png jpg jpeg gif webp bmp ico svg psd tif tiff avif heic",
    fcode: "js mjs cjs jsx ts tsx vue svelte go py lua cs c h cpp hpp rs java kt php rb sh ps1 bat cmd sql json jsonc yml yaml toml xml html htm css scss",
    ftext: "txt md log ini cfg conf csv env vdf pdf doc docx odt rtf xls xlsx ppt pptx",
    fzip: "zip 7z rar gz tgz tar xz bz2 zst gma vpk pak cab iso",
    fmedia: "mp4 mkv mov avi webm wmv mp3 wav flac ogg m4a aac opus",
})) {
    for (const e of exts.split(" ")) KIND_OF[e] = k;
}

function extOf(name: string): string {
    const i = name.lastIndexOf(".");
    return i > 0 ? name.slice(i + 1).toLowerCase() : "";
}

// APART is what is said of a kind of saved thing whose backups each hold a part of it, and are
// shown as one: what was old enough to go, and what was left as its folder was archived.
export const APART: Record<string, { all: string; gone: string; too: string } | undefined> = {
    aged: { all: "All archived recordings", gone: "These recordings were deleted from disk once they were archived", too: "some" },
    rest: { all: "All that was archived later", gone: "These files were archived after the rest of their folder, and then deleted from this disk", too: "copies" },
};

export function rootType(root: any): string {
    if (!root) return "";
    if (root.pc) return root.archived ? "Another PC's archive" : "Another PC's backup";
    if (root.gone) return "Removed from backups";
    switch (root.kind) {
        case "source": return root.archived ? "Archived folder" : "Backed-up folder";
        case "aged": return "Archived recordings";
        case "rest": return "Archived later";
        default: return "Backup";
    }
}

export function typeName(r: Row): string {
    if (r.kind === "root") return rootType(r.root);
    if (r.kind === "dir") return "File folder";
    if (r.kind === "link") return "Link";
    const e = extOf(r.name);
    return TYPE_NAMES[e] ?? (e ? `${e.toUpperCase()} File` : "File");
}

// iconSpec is the symbol and tint for a row: a saved thing is tinted by
// whether it is archived, gone or another PC's, a folder in the accent, a file
// by its kind.
export function iconSpec(r: { kind: Kind; name: string; root?: any }): { name: string; cls: string } {
    if (r.kind === "root") {
        return { name: "folder", cls: r.root?.archived ? "warn" : r.root?.gone || r.root?.pc ? "muted" : "accent" };
    }
    if (r.kind === "dir") return { name: "folder", cls: "accent" };
    if (r.kind === "link") return { name: "link", cls: "" };
    return { name: KIND_OF[extOf(r.name)] ?? "file", cls: "" };
}

const dateFmt = new Intl.DateTimeFormat(undefined, { dateStyle: "short", timeStyle: "short" });
export const when = (t: number) => (t ? dateFmt.format(new Date(t * 1000)) : "");
// count is format.ts's, kept here for the screen's own imports.
export { count };

// progress is how far an index build has got, as a clause to append.
export function progress(st: any): string {
    if (!st) return "";
    switch (st.state) {
        case "building":
            return st.total > 0 ? ` — ${Math.min(99, Math.floor((st.done / st.total) * 100))}%` : ` — ${plural(st.done, "file")} so far`;
        case "waiting": return " — waiting for the running job to finish";
        case "failed": return ` — it failed: ${st.error}`;
        default: return "";
    }
}

// badgeOf is the note beside a saved thing's name while its newest backup is
// being indexed, or when indexing it failed.
export function badgeOf(st: any): { text: string; bad: boolean } | null {
    if (!st) return null;
    if (st.state === "building" || st.state === "queued" || st.state === "waiting") {
        return {
            text: st.state === "building" && st.total
                ? `indexing ${Math.min(99, Math.floor((st.done / st.total) * 100))}%` : "indexing",
            bad: false,
        };
    }
    if (st.state === "failed") return { text: "index failed", bad: true };
    return null;
}

// sortRows sorts a listing. Folders stay above files whichever way, as in
// every file manager, except at the top level where everything is a saved
// thing and there is nothing to separate.
export function sortRows(rows: Row[], col: SortCol, dir: number): Row[] {
    const name = (a: Row, b: Row) => a.name.localeCompare(b.name, undefined, { numeric: true, sensitivity: "base" });
    const by: Record<SortCol, (a: Row, b: Row) => number> = {
        name,
        mtime: (a, b) => a.mtime - b.mtime,
        type: (a, b) => typeName(a).localeCompare(typeName(b)),
        size: (a, b) => a.size - b.size,
        where: (a, b) => (a.group ?? "").localeCompare(b.group ?? "") || a.rel.localeCompare(b.rel),
    };
    const cmp = by[col];
    return [...rows].sort((a, b) => {
        const fa = a.kind === "dir" || a.kind === "root", fb = b.kind === "dir" || b.kind === "root";
        if (fa !== fb) return fa ? -1 : 1;
        return (cmp(a, b) || name(a, b)) * dir;
    });
}

export function readPref(name: string, fallback: string): string {
    try { return localStorage.getItem(name) ?? fallback; } catch { return fallback; }
}

export function writePref(name: string, value: string) {
    try { localStorage.setItem(name, value); } catch { /* private mode */ }
}
