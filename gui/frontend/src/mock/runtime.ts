// A stand-in for @wailsio/runtime in the browser preview (`npm run mock`).
//
// Only what the screens use is here. Events are local: a mock call that would
// make the Go side emit (a job starting, say) emits through this instead.

type Handler = (ev: { name: string; data: unknown }) => void;
const handlers = new Map<string, Set<Handler>>();

export const Events = {
    On(name: string, cb: Handler): () => void {
        let set = handlers.get(name);
        if (!set) handlers.set(name, (set = new Set()));
        set.add(cb);
        return () => set!.delete(cb);
    },
    Off(name: string): void {
        handlers.delete(name);
    },
    Emit(name: string, data?: unknown): void {
        for (const cb of handlers.get(name) ?? []) cb({ name, data });
    },
};

let maximised = false;
export const Window = {
    Close: async () => { console.info("[mock] Window.Close"); },
    Minimise: async () => { console.info("[mock] Window.Minimise"); },
    ToggleMaximise: async () => { maximised = !maximised; },
    IsMaximised: async () => maximised,
};
