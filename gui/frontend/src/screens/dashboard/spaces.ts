import { human, stamp } from "../../dom";
import { count, listed } from "../../format";

// Due is gui.SpaceDue: a space that somebody was given, and that its owner should look at.
export type Due = { id: string; to: string; storage: string; why: string; limitBytes: number; used: number; since?: string };
type Said = { title: string; body: string };

// What is said of one space that something is the matter with, and of several at once, in
// the order in which it matters. The page says more, and has what can be done about it.
const MATTERS: { why: string; one: (s: Due) => Said; all: (spaces: string, who: string) => Said }[] = [
    {
        why: "other",
        one: (s) => ({ title: `Something else is in the place of ${s.to}'s space.`,
            body: `What is there in “${s.storage}” now is not what you gave them, and Spareshelf leaves it as it is.` }),
        all: (spaces, who) => ({ title: `Something else is in the place of ${spaces}.`, body: `${who}. What is there now is not what you gave them, and Spareshelf leaves it as it is.` }),
    },
    {
        why: "gone",
        one: (s) => ({ title: `The folder of ${s.to}'s space is gone.`, body: `They can't back up into “${s.storage}” any more. If you deleted it, take the space off the list.` }),
        all: (spaces, who) => ({ title: `The folders of ${spaces} are gone.`, body: `${who}. They can't back up into them any more. If you deleted them, take the spaces off the list.` }),
    },
    {
        why: "cut",
        one: (s) => ({ title: `Taking back ${s.to}'s space did not get to the end.`, body: `What is left in it still takes up room in “${s.storage}”.` }),
        all: (spaces, who) => ({ title: `Taking back ${spaces} did not get to the end.`, body: `${who}. What is left in them still takes up room.` }),
    },
    {
        why: "over",
        one: (s) => ({ title: `${s.to} has more in “${s.storage}” than you gave them.`,
            body: `They use ${human(s.used)} of ${human(s.limitBytes)}. Nothing more of theirs is stored until you give them more room, or they delete some of it.` }),
        all: (spaces, who) => ({ title: `There is more in ${spaces} than you gave.`, body: `${who}. Nothing more of theirs is stored until they are below it.` }),
    },
    {
        why: "unseen",
        one: (s) => ({ title: `Spareshelf can't look into ${s.to}'s space.`,
            body: `${s.since ? `The last time it got in was ${stamp(s.since)}` : "It never got in since you gave it to them"}. Until it does, nobody knows how much they store there.` }),
        all: (spaces, who) => ({ title: `Spareshelf can't look into ${spaces}.`, body: `${who}. It has not got in for a week, and until it does, nobody knows how much they store there.` }),
    },
    {
        why: "part",
        one: (s) => ({ title: `Not all of ${s.to}'s space could be counted.`,
            body: `${s.used ? `There is over ${human(s.used)} of ${human(s.limitBytes)} in it. ` : ""}Part of it is closed to Spareshelf, or there is more in it than it gets through.` }),
        all: (spaces, who) => ({ title: `Not all of ${spaces} could be counted.`, body: `${who}. Part of them is closed to Spareshelf, or there is more in them than it gets through.` }),
    },
];

// aboutSpaces is what Home says of the spaces that others were given: a bar for each, or
// one for all with the same matter where there are more than many.
export function aboutSpaces(due: Due[], many: number): (Said & { key: string; one: boolean })[] {
    const out: (Said & { key: string; one: boolean })[] = [];
    for (const { why, one, all } of MATTERS) {
        const these = due.filter((s) => s.why === why);
        if (these.length > many) {
            const who = [...new Set(these.map((s) => s.to))]; // somebody can have several
            out.push({ ...all(`${count(these.length)} spaces`, listed(who)), key: why, one: false });
        } else for (const s of these) out.push({ ...one(s), key: `${why} ${s.id}`, one: true });
    }
    return out;
}
