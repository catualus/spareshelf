<!--
  Home. It answers one question before anything else: is my stuff safe? The
  verdict at the top says so in a sentence, and the recovery line under it
  shows how old the newest good copy of each folder is. Below that, what
  needs attention, most harmful first, then how many copies there are of
  everything, space, keys and the latest runs as Settings-style rows.
-->
<script lang="ts" module>
    import type { AddingHost } from "../sources/flows";

    export type DashboardHost = AddingHost & {
        statusFrom(fn: () => { tone: "ok" | "warn" | "bad" | ""; text: string }): void;
        // at is one of the headings there, for what is about that part of the screen.
        go(view: string, at?: string): void;
        // The recovery sheet of a storage, on a page of its own.
        showSheet(name: string): void;
        start(fn: () => Promise<string>): Promise<unknown>;
        repairStorage(repo: string): Promise<boolean>;
        refresh(): void;
    };
    export type DashboardData = {
        d: any; // DashboardView
        gaps: any[]; // []CoverageGap
        keys: any | null; // vault.Status
        schedule: any; // ScheduleStatus, for the sign-in problem
    };
</script>

<script lang="ts">
    import { onMount, untrack } from "svelte";
    import { App } from "../../../bindings/github.com/catualus/spareshelf/gui";
    import { collapseRuns, day, human, stamp } from "../../dom";
    import { age, count, isAre, listed, plural, reason, sentence } from "../../format";
    import { manyPlaces, runBytes, runName, runOutcome, runWhere } from "../../runs";
    import { NOT_HERE, notPutBack, quoted, whyNone } from "../../where";
    import Empty from "../../ui/Empty.svelte";
    import Meter from "../../ui/Meter.svelte";
    import { addFolder, addThat } from "../sources/flows";
    import Copies from "./Copies.svelte";
    import type { Row } from "./copies";
    import NewVersion from "./NewVersion.svelte";
    import RecoveryLine, { type Point } from "./RecoveryLine.svelte";
    import { aboutSpaces } from "./spaces";

    let { data, host }: { data: DashboardData; host: DashboardHost } = $props();

    const d = $derived(data.d ?? {});
    const hostUse = $derived(d.host ?? {});
    // Storage that whoever lent it has taken back, with everything in it. The folders that
    // went there are not backed up from then on, and what was archived there is lost.
    // Known as it is now, where the figures of the rest may be from before that.
    const taken = $derived<any[]>(d.lost ?? []);
    const takenNames = $derived(new Set<string>(taken.map((r) => r.name)));
    const perished = $derived(new Set<string>(taken.flatMap((r) => r.archived)));
    // Folders whose archive is gone from storage it was moved to. Some come back from other
    // storage or an older backup all the same, and of the others nothing is left.
    const astray = $derived<any[]>(d.lostArchives ?? []);
    const nowhere = $derived(astray.filter((l) => !l.in.length && !l.from.some((f: any) => f.when)));
    const aged = $derived(astray.filter((l) => !l.in.length && !nowhere.includes(l)));
    const fewer = $derived(astray.filter((l) => l.in.length));
    const repos = $derived<any[]>((d.repos ?? []).filter((r: any) => !takenNames.has(r.name)));
    // Or they have only stopped it, and then what is there is all there will be. Should they
    // take it back next, what is archived there and nowhere else goes with it.
    const stopped = $derived(repos.filter((r) => r.stopped));
    const only = $derived(new Map<string, any[]>((d.stopped ?? []).map((r: any) => [r.name, r.archived])));
    const stuck = $derived(stopped.flatMap((r) => only.get(r.name) ?? []));
    const sources = $derived<any[]>(d.protection ?? []);
    const cats = $derived<any[]>((d.categories ?? []).filter((c: any) => c.bytes > 0 || c.sources > 0));
    const catTotal = $derived(cats.reduce((a, c) => a + c.bytes, 0) || 1);
    const catName = $derived(new Map<string, string>((d.categories ?? []).map((c: any) => [c.id, c.name])));
    const recent = $derived(collapseRuns(d.recent ?? []).slice(0, 6));
    const places = $derived(manyPlaces(d.recent ?? []));
    const disks = $derived<any[]>(d.localDisks ?? []);
    // Under a tenth free is where Windows starts to struggle.
    const low = (k: any) => k.freeBytes < k.totalBytes * 0.1;
    // Whether any repository has a size, read now or remembered. Without one
    // the storage figures are not known, which is not the same as 0 B.
    const known = (r: any) => r.reachable || r.remembered;
    const storageKnown = $derived(repos.some(known));
    const loading = $derived(!!d.loading);
    // The server that says how full it is answers for every repository on it.
    // Each of the others is a drive, a shared folder or a bucket of its own.
    const boxed = $derived(repos.filter((r) => r.host && r.host === hostUse.host));
    const others = $derived(repos.filter((r) => !boxed.includes(r)));
    const kindOf = (url: string) => (/^[\\/]{2}/.test(url) ? "nas" : /^[a-z]:/i.test(url) ? "drive" : "cloud");
    // What there is to say about one of those, in the order it matters.
    function held(r: any): string {
        if (!known(r)) {
            return r.absent ? "It isn't plugged in." : r.needs ? `It needs its ${r.needs}.` : loading ? "Reading it…"
                : r.error ? "It can't be opened right now." : "What is in it isn't known yet.";
        }
        const free = r.totalBytes ? `, ${human(r.freeBytes)} free of ${human(r.totalBytes)}` : r.capacityBytes ? ` of ${human(r.capacityBytes)}` : "";
        const stored = r.lentBy ? `${human(r.bytes)} of your ${human(r.limitBytes)}` : `${human(r.bytes)} stored${free}`;
        return `${stored}${r.remembered ? `, as of ${stamp(r.measuredAt)}` : ""}${r.absent ? ". It isn't plugged in" : r.stopped ? `. Stopped by ${r.lentBy}` : ""}`;
    }
    // How full one of those is, where there is a line to stay under: the end of
    // the disk, or what the owner of somebody else's storage gave.
    function filled(r: any): { used: number; total: number } | null {
        if (!known(r) || r.absent) return null;
        if (r.lentBy) return r.limitBytes ? { used: r.bytes, total: r.limitBytes } : null;
        return r.totalBytes ? { used: r.totalBytes - r.freeBytes, total: r.totalBytes } : null;
    }
    // How much more goes into one: nothing where its owner stopped it, or where it can't be
    // opened and nobody knows what is in it, and no end of it where there is no telling.
    function leftIn(r: any): number {
        if (r.stopped || (r.error && !known(r))) return 0;
        if (boxed.includes(r)) return hostUse.available ? hostUse.freeBytes : Infinity;
        if (r.lentBy && r.limitBytes) return r.limitBytes - r.bytes;
        return r.totalBytes ? r.freeBytes : r.capacityBytes ? r.capacityBytes - r.bytes : Infinity;
    }
    const room = $derived(new Map<string, number>(repos.map((r) => [r.name, leftIn(r)])));

    // Somebody else's storage takes nothing until its recovery sheet is kept: its
    // owner can't help whoever loses the password.
    const sheetsDue = $derived<string[]>(d.sheetsDue ?? []);
    const shut = $derived(repos.filter((r) => r.lentBy && sheetsDue.includes(r.name)));

    // ------------------------------------------------------------ verdict

    // Go sends a zero time as year 1.
    const when = (t: string) => { const v = Date.parse(t); return Number.isFinite(v) && v > 0 ? v : 0; };
    // Nothing else draws Home anew while nothing happens, and its ages went on standing still.
    let now = $state(Date.now());
    onMount(() => {
        const tick = setInterval(() => { now = Date.now(); }, 60_000);
        return () => clearInterval(tick);
    });

    // What is to be backed up at all: switched on and not archived. An archived
    // folder is kept, not backed up, so it cannot be behind.
    const wanted = $derived(sources.filter((s) => s.enabled && !s.archived));
    // Those that went to storage which was taken back wait for some other, and are told of
    // together. What their last run did counts for nothing now.
    const homeless = $derived(wanted.filter((s) => takenNames.has(s.repo)));
    // With nowhere to back up to none is, and that is one thing to say, not one
    // per folder.
    const live = $derived(d.noStorage ? [] : wanted);
    const housed = $derived(live.filter((s) => !takenNames.has(s.repo)));
    // A folder whose drive isn't plugged in, or that somebody moved or deleted. There is
    // nothing to back up, so its backup gets old and is none the worse for it: that is no
    // folder behind schedule, and no button here brings it up to date.
    const isHere = (s: any) => s.missing !== "all";
    const missing = $derived(housed.filter((s) => !isHere(s) && when(s.lastGood)));
    // This PC made no backup of it and can't tell whether there is one, as when it was set up
    // in the place of another and the storage has yet to answer.
    const unread = $derived(housed.filter((s) => s.unread));
    const unseen = $derived([...new Set<string>(unread.flatMap((s) => s.copies.filter((c: any) => c.unread).map((c: any) => c.repo)))]);
    const settled = $derived(housed.filter((s) => !s.unread && !missing.includes(s)));
    // No backup, though nothing went wrong, so it is no alarm: a new folder whose
    // turn is still to come, or one whose backups someone deleted.
    const fresh = $derived(data.schedule?.paused ? [] : settled.filter((s) => s.waiting && !s.deleted));
    const emptied = $derived(settled.filter((s) => s.deleted && s.neverRun && !s.vanished));
    const bare = $derived([...emptied, ...fresh]);
    // Unless it wasn't this PC that deleted them.
    const robbed = $derived(settled.filter((s) => s.vanished && !when(s.lastGood)));
    const never = $derived(settled.filter((s) => !when(s.lastGood) && !bare.includes(s) && !robbed.includes(s)));
    const failed = $derived(settled.filter((s) => when(s.lastGood) && !s.neverRun && !s.lastOk));
    const unsafe = $derived([...robbed, ...never, ...failed]);
    const late = $derived(settled.filter((s) => s.overdue && !unsafe.includes(s) && !bare.includes(s)));
    const partial = $derived(settled.filter((s) => s.partial && !unsafe.includes(s) && !late.includes(s)));
    // A drive that isn't plugged in is no failure: kept in a drawer, it is safe
    // from what happens to the PC.
    const away = $derived(repos.filter((r) => r.absent));
    const down = $derived(repos.filter((r) => r.error && !r.absent));
    // Storage that could not be opened and has no remembered figure might be
    // gone; with one, it was there an hour ago.
    const gone = $derived(down.some((r) => !r.remembered));
    // Storage in which something turned out to be damaged, in a check or when it was to
    // come back. A backup there may be missing some of its files however new it is, because
    // what restic takes for stored it doesn't send again. What another machine keeps isn't
    // part of the verdict.
    const damaged = $derived<any[]>(d.damaged ?? []);
    const broken = $derived(damaged.filter((r) => !r.external));
    // All of the above goes by the best backup of a folder: with a good one it is safe,
    // whatever went wrong in other storage. There it is a copy fewer than it was to have. A
    // first one that is still to come is no news, and storage that takes nothing right now
    // has an entry of its own.
    const lagging = $derived.by(() => {
        const closed = new Set<string>([...down, ...stopped].map((r) => r.name)), out = new Map<string, { s: any; c: any }[]>();
        for (const s of settled) {
            if (unsafe.includes(s) || late.includes(s) || bare.includes(s)) continue;
            for (const c of s.copies ?? []) {
                if (c.gone || c.waiting || c.unread || closed.has(c.repo) || !c.overdue && (c.neverRun || c.lastOk)) continue;
                if (!out.has(c.repo)) out.set(c.repo, []);
                out.get(c.repo)!.push({ s, c });
            }
        }
        return [...out].map(([repo, of]) => ({ repo, of }));
    });
    const behindN = $derived(new Set(lagging.flatMap(({ of }) => of.map(({ s }) => s.sourceId))).size);
    // Backups that went from some storage without this PC having deleted them, by whether any
    // older ones are left there. That is until there is a new one, which is due at once.
    const swept = $derived.by(() => {
        const out = new Map<string, { repo: string; all: boolean; of: { s: any; c: any }[] }>();
        for (const s of housed) for (const c of s.copies ?? []) {
            if (!c.vanished) continue;
            const all = !when(c.lastGood), k = JSON.stringify([c.repo, all]);
            if (!out.has(k)) out.set(k, { repo: c.repo, all, of: [] });
            out.get(k)!.of.push({ s, c });
        }
        return [...out.values()];
    });

    const list = (parts: string[]) => parts.length < 2 ? parts.join("") : `${parts.slice(0, -1).join(", ")} and ${parts.at(-1)}`;
    const folders = (n: number) => plural(n, "folder");
    const have = (n: number) => (n === 1 ? "has" : "have");
    const wentTo = (s: any, repo: string) => (s.copies ?? []).some((c: any) => c.repo === repo);
    // In quotes, since a storage can be called "Your space from Ann".
    const q = (r: { name: string }) => `“${r.name}”`;
    const owners = (rs: any[]) => listed([...new Set<string>(rs.map((r) => r.lentBy))]);
    const closed = $derived(`${down.length < repos.length ? list(down.map(q)) : "your storage"} can't be opened`);

    // A backup on the device that its folder is on brings back what was deleted or
    // overwritten. What happens to that device happens to both, and for that it is none:
    // the storage it is so with, by folder.
    const beside = $derived(new Map<string, string[]>(((d.copies ?? []) as Row[]).flatMap((r) => {
        const here = r.out.filter((o) => o.why === "here").map((o) => o.repo);
        return here.length ? r.folders.map((f): [string, string[]] => [f.id, here]) : [];
    })));
    // When the newest backup was made that would still be there then.
    const kept = (s: any): number => {
        const here = beside.get(s.sourceId);
        return !here ? when(s.lastGood)
            : Math.max(0, ...s.copies.filter((c: any) => !c.gone && !here.includes(c.repo)).map((c: any) => when(c.lastGood)));
    };
    const here = $derived(live.filter(isHere));
    const exposed = $derived(here.filter((s) => beside.has(s.sourceId) && !kept(s)));

    // Files that no backup has, because only a link to them is in one.
    const gapFiles = $derived(d.noStorage ? 0 : (data.gaps as any[]).reduce((n, g) => n + g.files, 0));

    // Storage whose recovery sheet nobody has, or that has it on this PC alone. What opens it
    // goes with this PC, and so does whatever is backed up nowhere else.
    const sealed = $derived(new Set<string>([...sheetsDue,
        ...(d.sheetsAmiss ?? []).filter((r: any) => r.why !== "old").map((r: any) => r.name)]));
    const outlast = (s: any): string[] => (s.copies ?? []).filter((c: any) => !c.gone && when(c.lastGood)
        && !beside.get(s.sourceId)?.includes(c.repo)).map((c: any) => c.repo);
    const locked = $derived(here.filter((s) => outlast(s).length && outlast(s).every((r) => sealed.has(r))));

    // How much a lost disk would cost now: the oldest newest-copy among the
    // folders that run on a schedule, what no backup has because it was left out,
    // and all of those that have none elsewhere. Unknown while one has none at
    // all, or while there is no telling what of a copy is still there. What isn't
    // on this PC doesn't go with it.
    const loss = $derived.by(() => {
        if (homeless.length || perished.size || nowhere.length || broken.length || robbed.length || never.length || bare.length || unread.length || !here.length) return "";
        const many = exposed.length > 1, safe = here.filter((s) => !exposed.includes(s));
        if (exposed.length === live.length) {
            return `If the device ${many ? "they are on failed now, you'd lose the folders and their backups" : "it is on failed now, you'd lose the folder and its backup"}.`;
        }
        if (locked.length) {
            const where = [...new Set(locked.flatMap(outlast))];
            return `If this PC failed now, nobody could open the backups in ${quoted(where)}, because what opens them is only on this PC.`;
        }
        const timed = safe.filter((s) => s.scheduled), asked = safe.filter((s) => !s.scheduled);
        const oldest = (ss: any[]) => age(ss.reduce((a, s) => Math.max(a, now - kept(s)), 0));
        const lost = [
            timed.length && `at most ${oldest(timed)} of changes`,
            safe.some((s) => s.partial) && "whatever was left out of the last backup",
            gapFiles && `${plural(gapFiles, "file")} that no backup has`,
            exposed.length && `all of ${listed(exposed.map((s) => s.name))}, whose only ${many ? "backups are" : "backup is"} on the same device`,
        ].filter(Boolean) as string[];
        const said = lost.length ? `If this PC failed now, you'd lose ${list(lost)}.` : "";
        if (!asked.length) return said;
        // No schedule says how old their backups may get, so the figure can't speak for them.
        const one = asked.length === 1, who = listed(asked.map((s) => s.name));
        return `${said ? `${said} That doesn't count ${who}, which ${one ? "is" : "are"}` : `${who} ${one ? "is" : "are"}`} backed up only when you ask: `
            + `${one ? "its backup" : "the oldest of their backups"} is ${oldest(asked)} old.`;
    });

    const verdict = $derived.by(() => {
        // Nothing of what follows is known then, and an empty list is no "nothing is backed up yet".
        if (d.error) {
            return { tone: "bad", title: "Your settings can't be read",
                sub: "Until they can be, nothing is backed up, and Home can't tell how your backups stand." };
        }
        if (d.noStorage) {
            const before = taken.length || sources.some((s) => when(s.lastGood));
            return { tone: sources.length ? "bad" : "", title: before ? "Nothing is being backed up" : "Nothing is backed up yet",
                sub: (taken.length ? `${owners(taken)} took back the only storage you had. The next` : "There is nowhere to put your backups yet. That")
                    + " can be a USB drive, a NAS, a server of your own or space online." };
        }
        if (!sources.length) {
            return { tone: "", title: "Nothing is backed up yet", sub: "Add a folder and Spareshelf backs it up on a schedule." };
        }
        // The headline names the worst thing; the line under it says why, and
        // what else is wrong, without saying the headline twice.
        const why: { key: string; text: string }[] = [];
        if (robbed.length) why.push({ key: "unsafe", text: `${folders(robbed.length)} ${have(robbed.length)} no backup left` });
        if (never.length) why.push({ key: "unsafe", text: `${folders(never.length)} ${have(never.length)} no backup that worked` });
        if (failed.length) why.push({ key: "unsafe", text: `${folders(failed.length)} failed the last time ${failed.length === 1 ? "it" : "they"} ran` });
        if (unread.length) why.push({ key: "unread", text: `it isn't known yet whether ${folders(unread.length)} ${have(unread.length)} a backup` });
        if (missing.length) why.push({ key: "missing", text: `${folders(missing.length)} ${isAre(missing.length)}n't on this PC` });
        if (emptied.length) why.push({ key: "bare", text: `${folders(emptied.length)} ${have(emptied.length)} no backup any more` });
        if (fresh.length) why.push({ key: "bare", text: `${folders(fresh.length)} ${have(fresh.length)} no backup yet` });
        if (late.length) why.push({ key: "late", text: `${folders(late.length)} ${late.length === 1 ? "is" : "are"} behind schedule` });
        // Three names in the middle of a sentence are no longer one: each has its bar below.
        if (behindN) {
            const where = lagging.length < 3 ? quoted(lagging.map((l) => l.repo)) : `${count(lagging.length)} places`;
            why.push({ key: "lagging", text: `${folders(behindN)} ${isAre(behindN)}n't up to date in ${where}` });
        }
        if (aged.length) why.push({ key: "aged", text: `of ${listed(aged.map((l) => l.name))} only an older backup is left` });
        if (fewer.length) why.push({ key: "fewer", text: `${fewer.length === 1 ? "an archive isn't where it was" : `${count(fewer.length)} archives aren't where they were`}` });
        if (partial.length) why.push({ key: "partial", text: `${folders(partial.length)} left files out` });
        if (gapFiles) why.push({ key: "gaps", text: `${plural(gapFiles, "file")} that your folders only link to ${isAre(gapFiles)} in no backup` });
        if (down.length) why.push({ key: "down", text: `${closed} right now, so nothing new is stored there` });
        if (stopped.length) why.push({ key: "stopped", text: `nothing more can be stored in ${listed(stopped.map(q))}` });
        if (stuck.length) why.push({ key: "stuck", text: `${listed(stuck.map((a) => a.name))} ${isAre(stuck.length)} archived nowhere else` });
        const sub = (...heads: string[]) => {
            const rest = why.filter((w) => !heads.includes(w.key) || w.key === "unsafe").map((w) => w.text);
            return [rest.length ? sentence(`${list(rest)}.`) : "", loss].filter(Boolean).join(" ");
        };

        // First, because this has happened, and the rest of it may still turn out well.
        if (homeless.length || perished.size) {
            const sore = taken.filter((r) => r.archived.length || homeless.some((s) => wentTo(s, r.name)));
            return { tone: "bad", sub: `${owners(sore)} took back ${listed(sore.map(q))}, and what was stored there is deleted. ${sub("")}`.trim(),
                title: homeless.length ? `${folders(homeless.length)} ${isAre(homeless.length)} no longer backed up` : "Something you archived is lost" };
        }
        if (nowhere.length) {
            const one = nowhere.length === 1;
            return { tone: "bad", title: "Something you archived is lost",
                sub: `${listed(nowhere.map((l) => l.name))} ${one ? "is" : "are"} gone from storage, and nothing else has ${one ? "it" : "them"}. ${sub("")}`.trim() };
        }
        // Before folders that have no backup: those say so themselves, and
        // these look as if all were well.
        if (broken.length) {
            return { tone: "bad", title: "Some of your backups are damaged",
                sub: `Files may not come back from ${list(broken.map(q))}. ${sub("")}`.trim() };
        }
        // Also where another storage has them: whatever deleted these can get at that as well.
        const cleared = swept.filter((w) => w.all);
        if (cleared.length) {
            const whose = [...new Map(cleared.flatMap((w) => w.of.map(({ s }) => [s.sourceId, s.name]))).values()];
            return { tone: "bad", title: "Some of your backups are gone",
                sub: `${quoted(cleared.map((w) => w.repo))} ${have(cleared.length)} none of ${listed(whose)} any more, and ${NOT_HERE}. ${sub("")}`.trim() };
        }
        if (unsafe.length) {
            return { tone: "bad", sub: sub("unsafe"),
                title: unsafe.length === 1 ? "1 folder isn't protected" : `${count(unsafe.length)} folders aren't protected` };
        }
        if (gone) return { tone: "bad", title: sentence(closed), sub: `Nothing new is stored there until that changes. ${sub("down")}`.trim() };
        // The files of all that follows are on this PC as well.
        if (stuck.length) {
            const at = stopped.filter((r) => only.get(r.name)?.length);
            return { tone: "warn", title: "Something you archived could be lost",
                sub: `${listed(stuck.map((a) => a.name))} ${isAre(stuck.length)} archived only in ${listed(at.map(q))}, `
                    + `and nothing more can be stored there. ${at.length === stopped.length ? sub("stopped", "stuck") : sub("stuck")}`.trim() };
        }
        // A folder whose archive was lost is switched off too, and may be the only one.
        if (!wanted.length && sources.some((s) => !s.archived)) {
            return { tone: "", title: "No folder is switched on", sub: `Nothing more is backed up until you switch one on in Folders. ${sub("")}`.trim() };
        }
        if (unread.length) {
            const one = unread.length === 1;
            return { tone: "warn", title: `It isn't known yet whether ${one ? "1 folder is" : `${count(unread.length)} folders are`} backed up`,
                sub: `This PC has made no backup of ${one ? "it" : "them"}, and Spareshelf hasn't been able to look into ${quoted(unseen)} yet. ${sub("unread")}`.trim() };
        }
        if (missing.length) {
            return { tone: "warn", title: missing.length === 1 ? "1 folder isn't on this PC" : `${count(missing.length)} folders aren't on this PC`, sub: sub("missing") };
        }
        if (bare.length) {
            // The new ones have no bar below: there is nothing to do about them,
            // unless it is a recovery sheet they wait for.
            const next = !fresh.length ? ""
                : shut.length ? `Backups to ${list(shut.map(q))} begin once ${shut.length === 1 ? "its recovery sheet is" : "their recovery sheets are"} saved.`
                : emptied.length ? `${count(fresh.length)} of them ${fresh.length === 1 ? "is" : "are"} new.`
                : fresh.length === 1 ? `The first backup of ${fresh[0].name} comes by itself.` : "Their first backups come by themselves.";
            return { tone: "warn", sub: [next, sub("bare")].filter(Boolean).join(" "),
                title: `${folders(bare.length)} ${have(bare.length)} no backup${emptied.length ? "" : " yet"}` };
        }
        if (late.length) return { tone: "warn", sub: sub("late"),
            title: late.length === 1 ? "1 folder is behind schedule" : `${count(late.length)} folders are behind schedule` };
        if (gapFiles) return { tone: "warn", title: "Not everything is backed up", sub: sub("") };
        if (aged.length) return { tone: "warn", sub: sub(""),
            title: `Everything is backed up, but ${aged.length === 1 ? "an archive is" : `${count(aged.length)} archives are`} gone` };
        if (behindN || fewer.length) return { tone: "warn", title: "Everything is backed up, but not everywhere", sub: sub("") };
        if (partial.length) return { tone: "warn", sub: sub("partial"),
            title: partial.length === 1 ? "1 folder left files out" : `${count(partial.length)} folders left files out` };
        if (down.length || stopped.length) return { tone: "warn", title: "Everything was backed up", sub: sub("") };

        // What is bulk can be had again some other way.
        const risky = exposed.some((s) => s.priority !== "bulk");
        if (!risky && locked.length) {
            return { tone: "warn", sub: loss, title: locked.length === here.length ? "Backed up, but only this PC can open it"
                : "Backed up, but only this PC can open some of it" };
        }
        return { tone: risky ? "warn" : "ok", sub: loss,
            title: `Everything is backed up${!risky ? "" : exposed.length === live.length ? ", but on the same device" : ", but some of it on the same device"}` };
    });

    // The navigation pane's status line speaks for Home's figures while it
    // is shown. Handed over once, at mount: the shell reads it as they change.
    untrack(() => host.statusFrom(() => ({
        tone: verdict.tone as "ok" | "warn" | "bad" | "",
        text: verdict.title,
    })));

    const dueCount = $derived([...late, ...unsafe, ...bare].filter(isHere).length
        + lagging.flatMap(({ of }) => of).filter(({ c }) => c.overdue && !c.absent).length);
    const backUpDue = () => host.start(() => App.RunDueNow());

    // The one whose files are being deleted, which can take minutes.
    let dropping = $state("");

    // much is how much had come, if that is known.
    async function dropRestore(r: any, much: string) {
        if (!r.kept) {
            const why = await App.DropRestore(r.id); // nothing is deleted: what came is where it belongs
            if (why) await host.say(`${r.name} is still on Home`, sentence(why));
            host.refresh();
            return;
        }
        const where = r.folder ? ` It is in ${r.folder}.` : "";
        if (!await host.ask(`Delete what came of ${r.name}?`,
            `${much ? `${much} had come` : "Some of it had come"} when restoring it was cut off, and this deletes that from this PC.${where} `
            + `Its backups stay in “${r.repo}”, and you can restore it from there anew.`, "Delete what came", true)) return;
        dropping = r.id;
        try {
            const why = await App.DropRestore(r.id);
            if (why) await host.say(`What came of ${r.name} is still there`, sentence(why));
        } finally {
            dropping = "";
            host.refresh();
        }
    }

    // ------------------------------------------------------- recovery line

    // A folder backed up only when asked has no "behind", so it stays off
    // the line unless it has no backup at all. One that isn't on this PC is not
    // lost with it, and of one that nobody has looked for there is nothing to draw.
    const lastGood = (s: any) => takenNames.has(s.repo) ? 0 : when(s.lastGood);
    const onLine = $derived(live.filter((s) => (s.scheduled || !lastGood(s)) && !missing.includes(s) && !unread.includes(s)));
    const toneOf = (s: any): Point["tone"] => takenNames.has(s.repo) || unsafe.includes(s) ? "bad"
        : late.includes(s) || partial.includes(s) || bare.includes(s) ? "warn" : "ok";
    // Past a couple of dozen dots the line is a smear, so it shows one per
    // category instead, at its oldest folder.
    const grouped = $derived(onLine.length > 24);
    const points = $derived.by((): Point[] => {
        if (!grouped) {
            return onLine.map((s) => {
                const g = lastGood(s);
                const ago = g ? now - g : null;
                return { id: s.sourceId, ago, tone: toneOf(s),
                    label: ago == null ? `${s.name}, ${takenNames.has(s.repo) ? "no longer backed up" : s.deleted ? "no backup" : "never backed up"}`
                        : `${s.name}, ${age(ago)} old${toneOf(s) === "bad" ? "; the last run failed" : ""}` };
            });
        }
        const groups = new Map<string, any[]>();
        for (const s of onLine) groups.set(s.category, [...(groups.get(s.category) ?? []), s]);
        return [...groups].map(([cat, ss]) => {
            const g = Math.min(...ss.map(lastGood));
            const ago = g ? now - g : null;
            const tones = ss.map(toneOf);
            const tone = tones.includes("bad") ? "bad" : tones.includes("warn") ? "warn" : "ok";
            const name = catName.get(cat) || cat || "No category";
            const without = ss.filter((s) => !lastGood(s)).length;
            return { id: cat || "-", ago, tone,
                label: `${name} (${folders(ss.length)}), ${ago == null ? `${count(without)} without a backup` : `${age(ago)} old`}` };
        });
    });
    const oldest = $derived(points.reduce<Point | null>((a, p) => (!a || (a.ago != null && (p.ago == null || p.ago > a.ago)) ? p : a), null));
    const newest = $derived(points.filter((p) => p.ago != null).reduce<Point | null>((a, p) => (!a || p.ago! < a.ago! ? p : a), null));
    // What is not on the line, and why, so a missing folder is not a mystery.
    const offLine = $derived.by(() => {
        const archived = sources.filter((s) => s.archived).length;
        const off = sources.filter((s) => !s.enabled && !s.archived).length;
        const manual = here.filter((s) => !s.scheduled && when(s.lastGood)).length;
        const parts = [archived && `${count(archived)} archived`, off && `${count(off)} switched off`, manual && `${count(manual)} backed up only when you ask`,
            missing.length && `${count(missing.length)} not on this PC`, unread.length && `${count(unread.length)} not known yet`].filter(Boolean) as string[];
        return parts.length ? `Not shown: ${list(parts)}` : "";
    });

    // ------------------------------------------------------------ problems

    // Past this many folders with the same problem, they share one bar that
    // names a few: a page of identical bars buries everything else.
    const MANY = 3;
    const names = (ss: any[]) => `${list(ss.length > MANY ? [...ss.slice(0, MANY).map((s) => s.name), `${count(ss.length - MANY)} more`] : ss.map((s) => s.name))}.`;

    // key tells two with the same title apart: folders and people share names.
    type Problem = { tone: "bad" | "warn" | "info"; title: string; key?: string; body?: string; detail?: string; act?: Act; other?: Act };
    type Act = { label: string; run: () => void; off?: boolean };
    const problems = $derived.by((): Problem[] => {
        const out: Problem[] = [];
        const openSettings = { label: "Open Settings", run: () => host.go("settings") };
        if (d.error) out.push({ tone: "bad", title: "Spareshelf couldn't open its settings.", detail: reason(d.error) });
        if (d.configNote) out.push({ tone: "bad", title: "Your settings were read from an older copy.", body: d.configNote });
        // Someone who finds Spareshelf not running opens it by hand, and this
        // is where they land: a sign-in entry that will not work is said here.
        if (data.schedule?.autoStartStale || data.schedule?.signInFailedAt) {
            out.push({ tone: "bad",
                title: data.schedule.autoStartStale ? "Spareshelf will not start when you sign in." : "Spareshelf did not start when you signed in.",
                body: "Scheduled backups only run while it is open.", act: openSettings });
        }
        for (const r of taken) {
            const here = homeless.filter((s) => wentTo(s, r.name)).map((s) => s.name);
            const lost: string[] = r.archived, fewer: number = r.fewer ?? 0;
            const one = here.length === 1, they = one ? "this folder is" : "these folders are";
            // They go where their category does once it is off the list, or to the first of the
            // others: Settings says which, when it asks.
            const next = !here.length ? "Remove it in Settings, and this goes away."
                : d.noStorage ? `Add other storage, and ${they} backed up again.`
                : `Remove “${r.name}” in Settings, and ${they} backed up to ${repos.length === 1 ? q(repos[0]) : "other storage"} from then on.`;
            out.push({ tone: here.length || lost.length ? "bad" : fewer ? "warn" : "info", title: `${r.lentBy} has taken back “${r.name}”.`,
                body: ["The backups that were in it are deleted.",
                    lost.length && `${listed(lost)} ${lost.length === 1 ? "was" : "were"} archived there and nowhere else, and ${isAre(lost.length)} lost.`,
                    here.length && `${listed(here)} ${one ? "is" : "are"} no longer backed up.`,
                    here.length && next,
                    fewer && `${sentence(folders(fewer))} that ${here.length ? "also went" : "went"} there ${have(fewer)} a copy fewer now, and ${isAre(fewer)} still in your other storage.`,
                    !here.length && next].filter(Boolean).join(" "),
                act: here.length && d.noStorage ? undefined : openSettings });
        }
        // Who can have done that, in some storage.
        const owner = (repo: string): string => repos.find((r) => r.name === repo)?.lentBy ?? "";
        const whoever = (repo: string) => (owner(repo) ? `Ask ${owner(repo)} about it, whose storage it is.`
            : "Another PC or person that uses that storage can have done it, or the storage was set back to an earlier state.");
        const show = (l: any) => ({ label: "Show the folder", run: () => host.openFolder(l.id, l.name) });
        const from = (l: any) => quoted(l.from.map((f: any) => f.repo));
        // Storage that has moved since may still have the archive where it was.
        const moved = (l: any): string => l.from.find((f: any) => f.moved)?.repo ?? "";
        const oldPlace = (repo: string) => `If the old place still exists, ${owner(repo) ? `ask ${owner(repo)} to ` : ""}copy everything `
            + "from there into the new one once more, without deleting anything, and Spareshelf finds";
        if (nowhere.length > MANY) {
            const some = [...new Set(nowhere.map(moved).filter(Boolean))];
            out.push({ tone: "bad", title: `The archives of ${folders(nowhere.length)} are gone from storage.`,
                body: `${names(nowhere)} No older backup of them is left either. ` + (some.length
                    ? `${quoted(some)} ${some.length === 1 ? "has" : "have"} moved since they were made. ${oldPlace(some[0])} what is still there.`
                    : "If the storage keeps snapshots of its own, they may still be in one."),
                act: { label: "Open Folders", run: () => host.go("sources") } });
        } else for (const l of nowhere) {
            out.push({ tone: "bad", key: l.id, title: `The archive of ${l.name} is gone from ${from(l)}.`,
                body: "No older backup of it is left either. " + (moved(l)
                    ? `It wasn't copied along when “${moved(l)}” moved, or somebody has deleted it since. ${oldPlace(moved(l))} it there. `
                    : `${whoever(l.from[0].repo)} If it keeps snapshots of its own, the archive may still be in one, `
                        + "so Spareshelf cleans nothing up there for now. ")
                    + "If not, “Stop backing up” in the folder's menu takes it off the list, and this goes away.",
                act: show(l) });
        }
        const back = [...aged, ...fewer];
        if (back.length > MANY) {
            out.push({ tone: "warn", title: `The archives of ${folders(back.length)} aren't where they were.`,
                body: `${names(back)} Each comes back from other storage or an older backup, and its row in Folders says from which.`,
                act: { label: "Open Folders", run: () => host.go("sources") } });
        } else for (const l of back) {
            const older = l.from.find((f: any) => f.when);
            out.push({ tone: "warn", key: l.id, title: `The archive of ${l.name} is gone from ${from(l)}.`,
                body: l.in.length ? `It is still in ${quoted(l.in)}, and comes back from there. That is one copy fewer.`
                    : `An older backup of it, from ${older.when}, is still in “${older.repo}”, and that one comes back instead.`,
                act: show(l) });
        }
        for (const { repo, all, of } of swept) {
            const one = of.length === 1, [{ s, c }] = of, drive = of.find((x) => x.c.absent)?.c.absent;
            const timed = of.every((x) => x.s.scheduled && isHere(x.s)), again = `${one ? "it is" : "they are"} backed up there again`;
            out.push({ tone: all ? "bad" : "warn", key: JSON.stringify([repo, all]),
                title: `The ${all ? "" : "newest "}backups of ${one ? s.name : folders(of.length)} are gone from “${repo}”.`,
                body: [!one && names(of.map((x) => x.s)), `${NOT_HERE}. ${whoever(repo)}`,
                    !all && (one ? `The last one left there is from ${stamp(c.lastGood)}.` : "Older ones are still there."),
                    drive ? `Plug ${drive} in, and ${again}.` : timed && !data.schedule?.paused && `${sentence(again)} as soon as possible.`].filter(Boolean).join(" "),
                act: drive ? undefined : timed ? { label: "Back up what's due", run: backUpDue } : { label: "Open Folders", run: () => host.go("sources") } });
        }
        for (const r of damaged) {
            // Whether a repair got all of it is for the checks to say, which read a part each.
            if (r.checking) {
                out.push({ tone: "bad", title: `Some of what is stored in “${r.name}” was damaged.`,
                    body: "It was repaired, and is being checked part by part. Until that is through, keep everything you still have on this PC.",
                    act: openSettings });
                continue;
            }
            // No check comes by itself.
            if (r.mended) {
                out.push({ tone: "bad", title: `Some of what is stored in “${r.name}” was damaged.`,
                    body: "It was repaired. Check it to make sure. Until that is through, keep everything you still have on this PC.",
                    act: { label: "Check now", run: () => host.start(() => App.StartCheck(r.name)) } });
                continue;
            }
            if (r.lost) {
                out.push({ tone: "bad", title: `Some of what is stored in “${r.name}” is damaged.`,
                    body: `It was repaired as far as there were copies. ${notPutBack(r.lost).join(" ")} Settings has what you can do about it.`,
                    act: openSettings });
                continue;
            }
            out.push({ tone: "bad", title: `Some of what is stored in “${r.name}” is damaged.`,
                body: `That was found on ${stamp(r.found)}. Files may not come back from there`
                    + (r.external ? "." : ", not even from newer backups, so keep everything you still have on this PC.")
                    + (r.lentBy ? ` Tell ${r.lentBy} too, whose storage it is.` : ""),
                act: r.repairable ? { label: "Repair…", run: () => { void host.repairStorage(r.name); } } : openSettings });
        }
        for (const r of stopped) {
            const at = only.get(r.name) ?? [], one = at.length === 1;
            out.push({ tone: at.length ? "bad" : "warn", title: `${r.lentBy} has stopped “${r.name}”.`,
                body: !at.length ? `Nothing more is stored there. What is in it stays, and you can restore it. Ask ${r.lentBy} about it, or back up to other storage.`
                    : `Nothing more is stored there. ${listed(at.map((a) => a.name))} ${isAre(at.length)} archived there and nowhere else, and would be lost `
                        + `if ${r.lentBy} took the space back. Bring ${one ? "it" : "them"} back while you can, or ask ${r.lentBy} about it.`,
                act: one && at[0].id ? show(at[0])
                    : at.some((a) => a.id) ? { label: "Open Folders", run: () => host.go("sources") }
                    : at.length ? { label: "Open Files", run: () => host.go("files") } // recordings that a folder moved to its archive
                    : repos.length > 1 ? openSettings : { label: "Add storage", run: () => host.go("storage") } });
        }
        for (const r of down) {
            // Trying again brings nothing while this PC doesn't have what opens it.
            if (r.needs) {
                out.push({ tone: "bad", title: `“${r.name}” needs its ${r.needs}.`,
                    body: "This PC doesn't have it, so nothing is backed up there until you give it.", act: openSettings });
                continue;
            }
            // A NAS that is off for an evening has not moved.
            const elsewhere = r.notFound && d.movable?.includes(r.name) && !(r.remembered && now - when(r.measuredAt) < 24 * 3600e3);
            out.push({ tone: r.remembered ? "warn" : "bad",
                title: `“${r.name}” can't be opened right now.`,
                body: (r.remembered ? `Its figures below are from ${stamp(r.measuredAt)}.` : "Its figures below are missing.")
                    + (!elsewhere ? "" : r.lentBy ? ` If ${r.lentBy} has moved it, ask for a new invitation and open it under Add storage, and Spareshelf goes on with it there.`
                        : " If it is somewhere else now, choose its new place under Add storage, and Spareshelf goes on with it there."),
                detail: r.error, act: { label: "Try again", run: host.refresh } });
        }
        for (const r of away) {
            // A drawer is a good place for it, as long as the folders go somewhere else as well.
            if (!housed.some((s) => (s.copies ?? []).every((c: any) => c.gone || c.repo === r.name))) continue;
            out.push({ tone: "info", key: r.name, title: `${sentence(r.absent)} isn't plugged in.`, // two of them can be on one drive
                body: `Backups to “${r.name}” wait for it, and go on by themselves once it is.` });
        }
        for (const r of d.restores ?? []) {
            const much = r.bytes ? `${human(r.bytes)}${r.total > r.bytes ? ` of ${human(r.total)}` : ""}` : "";
            const busy = dropping === r.id;
            const drop: Act = { label: !r.kept ? "Leave it at that" : busy ? "Deleting…" : "Delete what came", off: busy, run: () => dropRestore(r, much) };
            const kept = r.folder ? `What came is in ${r.folder}, where files may still be incomplete.` : `What came is kept until ${day(r.until)}.`;
            const title = `Restoring ${r.name} was cut off.`;
            if (r.settled) {
                out.push({ tone: "info", key: r.id, title, act: drop,
                    body: `${r.settled} So nothing is left to go on with. ${much ? `The ${much} that came` : "What came"} can go, and does by itself on ${day(r.until)}.` });
                continue;
            }
            out.push({ tone: "info", key: r.id, title,
                body: !r.kept ? "Some of it is where it belongs already, and going on fetches the rest."
                    : `${much ? `${much} had come by then, and going on fetches only the rest.` : "Going on fetches only what hadn't come by then."} ${kept}`,
                detail: r.why || undefined,
                act: { label: "Go on", off: busy, run: () => host.start(() => App.GoOnRestoring(r.id)) },
                other: drop });
        }
        // Nothing is wrong with the backups for all that anybody knows, and that is the matter.
        for (const r of d.unchecked ?? []) {
            out.push({ tone: "warn", title: `No check of “${r.name}” has got to its end ${r.last ? `since ${day(r.last)}` : "yet"}.`,
                body: "A check reads part of what is stored there back, to find damage before you need a file. "
                    + "One that is cut off goes on where it was, so it can be enough to leave this PC on for an evening.",
                detail: r.why && sentence(r.why), act: { label: "Check now", run: () => host.start(() => App.StartCheck(r.name)) } });
        }
        // Whoever was given a part of this PC's storage: that is its owner's to deal with.
        for (const { one, ...about } of aboutSpaces(d.spaces ?? [], MANY)) {
            out.push({ tone: "warn", ...about, act: { label: one ? "See the space" : "See the spaces", run: () => host.go("given") } });
        }
        const openFolders = { label: "Open Folders", run: () => host.go("sources") };
        if (never.length > MANY) {
            out.push({ tone: "bad", title: `${folders(never.length)} have ${never.some((s) => s.deleted) ? "no backup" : "never been backed up"}.`, body: names(never), act: openFolders });
        } else for (const s of never) {
            out.push({ tone: "bad", key: s.sourceId, title: `${s.name} has ${s.deleted ? "no backup, and the last run failed" : "never been backed up"}.`, detail: s.lastError || undefined, act: openFolders });
        }
        if (failed.length > MANY) {
            out.push({ tone: "bad", title: `${folders(failed.length)} failed when they last ran.`, body: names(failed), act: openFolders });
        } else for (const s of failed) {
            out.push({ tone: "bad", key: s.sourceId, title: `${s.name} failed when it last ran, ${stamp(s.lastRun)}.`,
                body: `Its newest good copy is ${age(now - when(s.lastGood))} old.`, detail: s.lastError || undefined, act: openFolders });
        }
        if (missing.length > MANY) {
            out.push({ tone: "warn", title: `${folders(missing.length)} aren't on this PC.`,
                body: `${names(missing)} Nothing new of them is backed up. What was backed up is still there, and can be put back from Folders.`, act: openFolders });
        } else for (const s of missing) {
            out.push({ tone: "warn", key: s.sourceId, title: `${s.name} isn't on this PC.`,
                body: `If it is on a drive, plug that in. If it is gone, its backup from ${stamp(s.lastGood)} can bring it back. Nothing new of it is backed up until then.`,
                act: { label: "Show the folder", run: () => host.openFolder(s.sourceId, s.name) } });
        }
        // Data that looks backed up and is not: restic stores a link as a
        // link, so what is behind one is in no backup while looking present.
        // Most are followed, and these are the ones that cannot be.
        for (const g of d.noStorage ? [] : data.gaps) {
            out.push({ tone: "bad", key: `${g.source}|${g.path}`, title: `${plural(g.files, "file")} in ${g.source} ${isAre(g.files)} not being backed up.`,
                body: g.links ? `${count(g.links)} links in it lead to ${g.target}, and what is there, ${human(g.bytes)}, is in no backup. Add the folder that it is in.`
                    : `${g.path} is only a link. It leads to ${g.target}, and what is there, ${human(g.bytes)}, is in no backup.`
                        + (g.file ? " Put the file itself there to have it backed up." : ""),
                act: g.links ? { label: "Add folder", run: () => addFolder(host) }
                    : g.file ? undefined : { label: "Add that folder", run: () => addThat(host, g.target) } });
        }
        for (const why of new Set(emptied.map(whyNone))) {
            const these = emptied.filter((s) => whyNone(s) === why);
            if (these.length > MANY) {
                out.push({ tone: "warn", key: why, title: `${folders(these.length)} have no backup.`, body: `Their backups ${why}: ${names(these)}`, act: openFolders });
            } else for (const s of these) {
                out.push({ tone: "warn", key: s.sourceId, title: `${s.name} has no backup.`,
                    body: `Its backups ${why}.${s.waiting ? " It is backed up again when it is next due." : ""}`, act: openFolders });
            }
        }
        // What is late or missing for its backups being gone has a bar already.
        const behind = late.filter((s) => !s.vanished);
        if (behind.length) {
            out.push({ tone: "warn",
                title: behind.length === 1 ? `${behind[0].name} is behind schedule.` : `${folders(behind.length)} are behind schedule.`,
                body: behind.length === 1 ? `Its newest copy is ${age(now - when(behind[0].lastGood))} old.` : names(behind),
                act: { label: "Back up what's due", run: backUpDue } });
        }
        for (const { repo, of: every } of lagging) {
            const of = every.filter(({ c }) => !c.vanished);
            if (!of.length) continue;
            const one = of.length === 1, drive = of.find(({ c }) => c.absent)?.c.absent;
            const broke = of.filter(({ c }) => !c.neverRun && !c.lastOk), said = new Set<string>(broke.map(({ c }) => c.lastError ?? ""));
            out.push({ tone: "warn", key: repo,
                title: one ? `${of[0].s.name} isn't up to date in “${repo}”.` : `${folders(of.length)} aren't up to date in “${repo}”.`,
                body: [!one && names(of.map(({ s }) => s)), `${one ? "It has" : "Each has"} a newer backup in other storage, so this is one copy fewer, and no loss.`,
                    drive && `Plug ${drive} in, and ${one ? "it is" : "they are"} backed up there again.`].filter(Boolean).join(" "),
                detail: said.size === 1 ? [...said][0] || undefined : undefined,
                act: drive ? undefined : broke.length ? openFolders : { label: "Back up what's due", run: backUpDue } });
        }
        // What opens it is on this PC and nowhere else, so it would be lost
        // together with what it is a backup of.
        for (const name of sheetsDue) {
            const owner = shut.find((r) => r.name === name)?.lentBy;
            out.push({ tone: "warn", title: `The recovery sheet for “${name}” isn't saved yet.`,
                body: owner ? `Nothing is backed up there before that. Once this PC is gone, nobody can open the backups without it, and that goes for ${owner} too.`
                    : "Without it nobody can open the backups there once this PC is gone.",
                act: { label: "Save it", run: () => host.showSheet(name) } });
        }
        for (const { name, why } of d.sheetsAmiss ?? []) {
            const old = why === "old";
            out.push({ tone: old || locked.some((s) => outlast(s).includes(name)) ? "warn" : "info", title: `The recovery sheet for “${name}” is ${old ? "out of date" : "only on this PC"}.`,
                body: old ? "Where that storage is, or what opens it, has changed since you saved the sheet. Save it again, and throw the old one away."
                    : "It is for when this PC is gone, so it has to be somewhere else too. Print it, or copy it to a USB stick or your phone.",
                act: { label: old ? "Save it" : "Open it", run: () => host.showSheet(name) } });
        }
        // Keys with a copy missing: nobody opens Keys to check on keys that
        // have not changed in months.
        if (data.keys?.summary?.length) {
            const more = data.keys.summary.length - 1;
            out.push({ tone: data.keys.state === "bad" ? "bad" : "warn", title: data.keys.summary[0],
                body: more ? `And ${plural(more, "more thing")} about keys.` : undefined,
                act: { label: "Open Keys", run: () => host.go("keys") } });
        }
        if (partial.length > MANY) {
            out.push({ tone: "warn", title: `${folders(partial.length)} left files out.`,
                body: `${names(partial)} Spareshelf tries again next time each runs.`, act: openFolders });
        } else for (const s of partial) {
            out.push({ tone: "warn", key: s.sourceId, title: `${s.name} left ${s.skipped ? plural(s.skipped, "item") : "something"} out.`,
                body: "Spareshelf tries again next time it runs.", detail: s.lastError || undefined });
        }
        // What restic prints is what Spareshelf reads failures from, and a
        // release it was not tested with may print them differently.
        if (d.resticNote) out.push({ tone: "info", title: "restic may report differently.", body: d.resticNote });
        // Most harmful first: what loses data, then what might, then notes.
        const rank = { bad: 0, warn: 1, info: 2 };
        return out.sort((a, b) => rank[a.tone] - rank[b.tone]);
    });
    const SHOWN = 5;
    let allProblems = $state(false);
    const shownProblems = $derived(allProblems ? problems : problems.slice(0, SHOWN));
    // A detail (a restic error) is two lines until it is asked for whole.
    let openDetail = $state.raw(new Set<string>());
    const toggleDetail = (k: string) => {
        const n = new Set(openDetail);
        if (!n.delete(k)) n.add(k);
        openDetail = n;
    };

    const SEV = { bad: "x", warn: "alert", info: "alert" } as const;
</script>

{#snippet icon(name: string)}
    <svg class="ic" aria-hidden="true"><use href="#i-{name}" /></svg>
{/snippet}

<section class={["verdict", verdict.tone]} aria-labelledby="verdict-title">
    <div class="v-mark" aria-hidden="true">
        <span class="v-tile">{@render icon("mark")}</span>
        {#if verdict.tone}
            <span class="v-badge">{@render icon(verdict.tone === "ok" ? "check" : verdict.tone === "bad" ? "x" : "alert")}</span>
        {/if}
    </div>
    <div class="v-words">
        <h2 class="v-title" id="verdict-title">{verdict.title}</h2>
        {#if verdict.sub}<p class="v-sub">{verdict.sub}</p>{/if}
    </div>
    <div class="v-act">
        {#if d.noStorage}
            <button class="btn primary" type="button" onclick={() => host.go("storage")}>Add storage</button>
        {:else if !sources.length && !d.error}
            <button class="btn primary" type="button" onclick={() => host.go("sources")}>Add a folder</button>
        {:else if d.error || gone && !unsafe.length}
            <button class="btn primary" type="button" onclick={host.refresh}>Try again</button>
        {:else if dueCount}
            <button class="btn primary" type="button" onclick={backUpDue}>Back up what's due</button>
        {/if}
    </div>
    {#if points.length}
        <RecoveryLine {points}
            head={grouped ? "How old the oldest copy in each category is" : "How old the newest copy of each folder is"}
            aside={offLine}
            oldest={oldest ? `Oldest: ${oldest.label}` : ""}
            newest={newest && newest !== oldest ? `Newest: ${newest.label}` : ""} />
    {/if}
</section>

{#if problems.length}
    <h2 class="home-h">{problems.length === 1 ? "Needs your attention" : `${count(problems.length)} things need your attention`}</h2>
    <ul class="infobars">
        {#each shownProblems as p (p.tone + p.title + (p.key ?? ""))}
            {const k = $derived(p.tone + p.title + (p.key ?? ""))}
            <li class={["infobar", p.tone]}>
                <span class="ib-sev" aria-hidden="true">{@render icon(SEV[p.tone])}</span>
                <div class="ib-text">
                    <strong>{p.title}</strong>
                    {#if p.body}<span>{p.body}</span>{/if}
                    {#if p.detail}
                        <p class={["ib-detail", !openDetail.has(k) && "clamp"]}>{p.detail}</p>
                        {#if p.detail.length > 140}
                            <button class="linkbtn small" type="button" aria-expanded={openDetail.has(k)} onclick={() => toggleDetail(k)}>
                                {openDetail.has(k) ? "Show less" : "Show the whole message"}</button>
                        {/if}
                    {/if}
                </div>
                {#if p.act && p.other}
                    {const act = $derived(p.act)}
                    {const other = $derived(p.other)}
                    <div class="ib-acts">
                        <button class="btn" type="button" disabled={act.off} onclick={act.run}>{act.label}</button>
                        <button class="btn" type="button" disabled={other.off} onclick={other.run}>{other.label}</button>
                    </div>
                {:else if p.act}
                    {const act = $derived(p.act)}
                    <button class="btn" type="button" disabled={act.off} onclick={act.run}>{act.label}</button>
                {/if}
            </li>
        {/each}
    </ul>
    {#if problems.length > SHOWN}
        <button class="linkbtn below" type="button" aria-expanded={allProblems} onclick={() => (allProblems = !allProblems)}>
            {allProblems ? "Show fewer" : `Show ${count(problems.length - SHOWN)} more`}</button>
    {/if}
{/if}

{#if d.newVersion}<NewVersion version={d.newVersion} mine={d.version} {host} />{/if}

{#if !d.noStorage && d.copies?.length}
    <h2 class="home-h">Copies</h2>
    <Copies rows={d.copies} {room} {host} />
{/if}

{#if !d.error}<h2 class="home-h">Space</h2>{/if}
<div class="srows">
    <!-- The server's own figure where it gives one: restic's accounting omits
         overhead the server counts, and its number is the one that runs out. -->
    {#if boxed.length}
        <div class="srow">
            <span class="srow-icon">{@render icon("cloud")}</span>
            <span class="srow-text">
                <span>Storage server</span>
                <small>
                    {#if hostUse.available}
                        {human(hostUse.usedBytes)} of {human(hostUse.totalBytes)} used, {human(hostUse.freeBytes)} free{#if hostUse.remembered}, as of {stamp(hostUse.measuredAt)}{/if}
                    {:else if !boxed.some(known)}
                        {loading ? "Reading the storage server…" : "The storage server did not answer. Press F5 to try again."}
                    {:else}
                        {human(boxed.reduce((a, r) => a + r.bytes, 0))} stored, counted from the backups{loading ? ". Reading the storage server…" : ", because the storage server did not answer"}
                    {/if}
                </small>
            </span>
            {#if hostUse.available}<span class="srow-side"><Meter used={hostUse.usedBytes} total={hostUse.totalBytes} /></span>{/if}
        </div>
    {/if}
    {#each others as r (r.name)}
        {const f = $derived(filled(r))}
        <div class="srow">
            <span class="srow-icon">{@render icon(kindOf(r.url))}</span>
            <span class="srow-text">
                <span class="srow-name" title={r.name}>{r.name}</span>
                <small>{held(r)}</small>
            </span>
            {#if f}
                {const full = $derived(f.used > f.total * 0.9)}
                <span class="srow-side">
                    {#if full}<span class="srow-flag">{f.used < f.total ? "Nearly full" : "Full"}</span>{/if}
                    <Meter used={f.used} total={f.total} tone={full ? "bad" : ""} />
                </span>
            {/if}
        </div>
    {/each}
    {#if d.noStorage}
        <button class="srow" type="button" onclick={() => host.go("storage")}>
            <span class="srow-icon">{@render icon("drive")}</span>
            <span class="srow-text">
                <span>Add storage</span>
                <small>There is nowhere to put backups {taken.length ? "any more" : "yet"}.</small>
            </span>
            <span class="srow-chev" aria-hidden="true">{@render icon("chev")}</span>
        </button>
    {/if}
    <!-- Every disk in the PC, not only the one Windows is on: a second SSD
         holds half the space and some of the folders. -->
    {#each disks as k (k.root)}
        <div class="srow">
            <span class="srow-icon">{@render icon("folder")}</span>
            <span class="srow-text">
                <span class="srow-name" title={k.name}>{k.name}</span>
                <small>{human(k.freeBytes)} free of {human(k.totalBytes)}{k.system ? ". Windows is on it" : ""}{k.external ? ". It's a USB drive" : ""}. {k.sources ? `${sentence(folders(k.sources))} ${d.noStorage ? "to back up" : "backed up"} from it` : "Nothing is backed up from it"}</small>
            </span>
            <span class="srow-side">
                {#if low(k)}<span class="srow-flag">Nearly full</span>{/if}
                <Meter used={k.totalBytes - k.freeBytes} total={k.totalBytes} tone={low(k) ? "bad" : ""} />
            </span>
        </div>
    {/each}
    {#if d.reclaimableBytes}
        <button class="srow" type="button" onclick={() => host.go("space")}>
            <span class="srow-icon">{@render icon("download")}</span>
            <span class="srow-text">
                <span>You could free up {human(d.reclaimableBytes)}</span>
                <small>by archiving folders: their files leave this PC and are then only in storage</small>
            </span>
            <span class="srow-chev" aria-hidden="true">{@render icon("chev")}</span>
        </button>
    {/if}
    {#if cats.length && storageKnown}
        <!-- Deduplication makes per-folder attribution ambiguous, so this
             says it is an estimate. -->
        <div class="srow">
            <span class="srow-icon">{@render icon("snapshots")}</span>
            <span class="srow-text">
                <span>Stored, by category</span>
                <small>An estimate: folders that share data share its size.</small>
                <span class="catbar" aria-hidden="true">
                    {#each cats as c (c.id)}<span style:flex-grow={c.bytes / catTotal} style:background={c.colour || "var(--text-3)"}></span>{/each}
                </span>
                <span class="catlegend">
                    {#each cats as c (c.id)}
                        <span><i style:background={c.colour || "var(--text-3)"}></i>{c.name}, {human(c.bytes)}</span>
                    {/each}
                </span>
            </span>
        </div>
    {/if}
</div>

<!-- Without its settings Spareshelf knows of none of this, and an empty list would say that
     there are no keys to copy and that nothing ever ran. -->
{#if !d.error}
    <h2 class="home-h">Keys</h2>
    <div class="srows">
        <button class="srow" type="button" onclick={() => host.go("keys")}>
            <span class="srow-icon">{@render icon("key")}</span>
            <span class="srow-text">
                <span>Keys and passwords</span>
                <small>
                    {#if !data.keys?.setUp}Keep a copy of them on a USB stick, so a lost PC doesn't lock you out.
                    {:else if data.keys.summary?.length}{data.keys.summary[0]}
                    {:else if data.keys.items?.length}Every key has the copies it should.
                    {:else if data.keys.passwordsOnUsb}The passwords of your storage are on a USB stick.
                    {:else}Nothing to look after yet.{/if}
                </small>
            </span>
            <span class="srow-chev" aria-hidden="true">{@render icon("chev")}</span>
        </button>
    </div>

    <div class="home-h home-h-row">
        <h2>Latest runs</h2>
        <button class="linkbtn" type="button" onclick={() => host.go("activity")}>See all in Activity</button>
    </div>
    {#if !recent.length}
        <div class="srows"><div class="srow"><Empty title="Nothing has run yet" hint="Back up a folder and its result will appear here." /></div></div>
    {:else}
        <ul class="srows">
            {#each recent as g (g.run.started + g.run.action + (g.run.sourceId ?? "") + "|" + (g.run.repo ?? ""))}
                {const r = $derived(g.run)}
                {const out = $derived(runOutcome(r))}
                <li class="srow">
                    <span class="srow-text">
                        <span class="srow-name" title={r.sourceName || ""}>{runName(r)}</span>
                        <small>{places && runWhere(r) ? `${sentence(runWhere(r))}. ` : ""}{stamp(r.started)}{g.count > 1 ? `, and ${plural(g.count - 1, "time")} before that since ${stamp(g.oldest.started)}` : ""}{runBytes(r) ? `, ${human(runBytes(r))}` : ""}{out.note ? `. ${out.note}` : ""}</small>
                    </span>
                    <span class="srow-side"><span class={["pill", out.tone]}>{out.text}</span></span>
                </li>
            {/each}
        </ul>
    {/if}
{/if}

<style>
    /* The verdict is the one bold thing on Home: the answer, large, on a card
       lit from the corner in its own colour. */
    .verdict {
        display: grid;
        grid-template-columns: 56px minmax(0, 1fr) auto;
        gap: 0 20px;
        padding: 24px 24px 16px;
        border-radius: var(--r-lg);
        border: 1px solid var(--line);
        --lit: var(--accent);
        background:
            radial-gradient(120% 150% at 0% 0%, color-mix(in srgb, var(--lit) 14%, transparent), transparent 55%),
            var(--surface);
    }
    .verdict.ok { --lit: var(--ok); }
    .verdict.warn { --lit: var(--warn); }
    .verdict.bad { --lit: var(--danger); }
    .v-mark { position: relative; width: 56px; height: 56px; margin-top: 2px; }
    .v-tile {
        display: grid; place-items: center; width: 56px; height: 56px; border-radius: 14px;
        background: var(--accent); color: var(--on-accent);
    }
    .v-tile :global(.ic) { width: 32px; height: 32px; }
    .v-badge {
        position: absolute; right: -6px; bottom: -6px; width: 24px; height: 24px; border-radius: 50%;
        display: grid; place-items: center; color: var(--surface);
        background: var(--lit); box-shadow: 0 0 0 3px var(--surface);
    }
    .v-badge :global(.ic) { width: 14px; height: 14px; }
    .v-words { min-width: 0; }
    .v-title {
        margin: 0; font: 600 40px/52px "Segoe UI Variable Display", "Segoe UI", system-ui, sans-serif;
        letter-spacing: -0.01em; overflow-wrap: anywhere;
    }
    .v-sub { margin: 4px 0 0; color: var(--text-2); max-width: 70ch; overflow-wrap: anywhere; }
    .v-act { display: flex; gap: 8px; align-items: flex-start; padding-top: 12px; }
    @media (max-width: 1100px) {
        .verdict { grid-template-columns: 56px minmax(0, 1fr); }
        .v-act { grid-column: 2; padding-top: 14px; }
        .v-act:empty { display: none; }
        .v-title { font-size: 32px; line-height: 40px; }
    }

    .home-h { margin: 28px 0 8px; font-size: 14px; font-weight: 600; color: var(--text); }
    .home-h-row { display: flex; align-items: baseline; justify-content: space-between; gap: 12px; }
    .home-h-row h2 { margin: 0; font: inherit; }
    .linkbtn { font-weight: 400; }
    .linkbtn.small { font-size: 13px; margin-top: 2px; }
    .linkbtn.below { margin-top: 8px; font-size: 13px; }

    .srow-flag { color: var(--danger); font-size: 12px; white-space: nowrap; }

    .catbar { display: flex; height: 6px; margin: 10px 0 8px; border-radius: 3px; overflow: hidden; gap: 2px; max-width: 520px; }
    .catbar > span { flex: 1 1 0; min-width: 3px; }
    .catlegend { display: flex; flex-wrap: wrap; gap: 4px 16px; font-size: 12px; color: var(--text-2); }
    .catlegend i { display: inline-block; width: 8px; height: 8px; border-radius: 2px; margin-right: 6px; }
</style>
