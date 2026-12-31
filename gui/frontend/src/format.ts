// Numbers and words for numbers, in one place.
//
// Counts were written by hand in template strings across the screens, which
// gave "1 errors", "1 games" and "48213/50000 files". These use the system's
// own digit grouping and say one or many by the number, not by guesswork.

const grouped = new Intl.NumberFormat(undefined, { maximumFractionDigits: 0 });
// The words are English for everybody. By the rules of a Japanese Windows it was "1 folders",
// and by those of a Russian one "21 file is".
const rules = new Intl.PluralRules("en");

// count groups digits: 48213 → "48,213" (or "48 213", by the system locale).
export function count(n: number): string {
    return grouped.format(Number.isFinite(n) ? n : 0);
}

// plural is a count and its noun: plural(1, "game") → "1 game",
// plural(1200, "game") → "1,200 games". many is for nouns that do not just
// take an s.
export function plural(n: number, one: string, many = `${one}s`): string {
    return `${count(n)} ${rules.select(n) === "one" ? one : many}`;
}

// isAre is the verb for a count: "1 file is", "2 files are".
export function isAre(n: number): string {
    return rules.select(n) === "one" ? "is" : "are";
}

// listed names a few things and counts the rest: "a", "a and b", "a, b, c and
// 4 more". total is how many there are when names holds only some of them.
export function listed(names: string[], total = names.length, shown = 3): string {
    const some = names.slice(0, shown);
    if (total > some.length) return `${some.join(", ")} and ${count(total - some.length)} more`;
    return some.length > 1 ? `${some.slice(0, -1).join(", ")} and ${some.at(-1)}` : some[0] ?? "";
}

// sentence is text that starts one: Go gives its reasons as they read in the
// middle of a sentence, "no storage has been set up yet".
export function sentence(s: string): string {
    return s ? s[0].toUpperCase() + s.slice(1) : s;
}

// reason is such a text that is all there is to say, as a whole sentence.
export function reason(s: string): string {
    return sentence(s).replace(/[^.!?]$/, "$&.");
}

// ofTotal is progress through a count: "48,213 of 50,000 files".
export function ofTotal(done: number, total: number, noun: string, nouns = `${noun}s`): string {
    return `${count(done)} of ${count(total)} ${total === 1 ? noun : nouns}`;
}

// left is how long a job still takes, from what Go makes of it: "about 4 min
// left". "Under a minute" is no exact figure to begin with.
export function left(eta: string | undefined): string {
    return eta ? `${/^\d/.test(eta) ? "about " : ""}${eta} left` : "";
}

// span is how long something took, from seconds: "under a second", "42 s",
// "3 min 5 s", "2 h 4 min". Seconds stop mattering once it runs to hours.
export function span(seconds: number): string {
    const s = Math.round(Number.isFinite(seconds) ? seconds : 0);
    if (s < 1) return "under a second";
    if (s < 60) return `${s}\u00a0s`;
    const m = Math.floor(s / 60);
    if (m < 60) return s % 60 ? `${m}\u00a0min ${s % 60}\u00a0s` : `${m}\u00a0min`;
    const h = Math.floor(m / 60);
    return m % 60 ? `${count(h)}\u00a0h ${m % 60}\u00a0min` : `${count(h)}\u00a0h`;
}

// age is a stretch of time in words, rounded the way people say it: "a few
// minutes", "40 minutes", "6 hours", "2 days", "3 weeks", "5 months". For
// how old a backup is, where "6 h 12 min" is precision nobody asked for.
export function age(ms: number): string {
    const min = Math.max(0, ms) / 60000;
    if (min < 5) return "a few minutes";
    if (min < 60) return plural(Math.round(min), "minute");
    const h = min / 60;
    if (h < 36) return plural(Math.round(h), "hour");
    const d = h / 24;
    if (d < 14) return plural(Math.round(d), "day");
    if (d < 60) return plural(Math.round(d / 7), "week");
    if (d < 730) return plural(Math.round(d / 30.4), "month");
    return plural(Math.round(d / 365), "year");
}
