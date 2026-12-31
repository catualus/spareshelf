// Which data the browser preview shows, and the switch that changes it.
//
// The worst case is the point: WebView2 will not be screenshotted or driven
// by synthetic input, so this is where long names, huge counts and empty
// lists get looked at before a screen ships.

//
// pictures is what the README's pictures show: an ordinary PC on which all is well.
// It is not on the switch, and doesn't show it either.

export type Scenario = "demo" | "worst" | "empty" | "one" | "many" | "pictures";

export const SCENARIOS: { id: Scenario; label: string }[] = [
    { id: "demo", label: "Demo" },
    { id: "worst", label: "Worst case" },
    { id: "empty", label: "Empty" },
    { id: "one", label: "One" },
    { id: "many", label: "2,000 rows" },
];

export function currentScenario(): Scenario {
    const q = new URLSearchParams(location.search).get("data");
    return q === "pictures" || SCENARIOS.some((s) => s.id === q) ? (q as Scenario) : "demo";
}

// withoutStorage is ?storage=none: the same folders on a PC that has nowhere to
// back up to. Empty is a new install, so it never has any.
export function withoutStorage(): boolean {
    return currentScenario() === "empty" || new URLSearchParams(location.search).get("storage") === "none";
}

// mountSwitcher draws the scenario switch in a corner. It is outside the app's
// own DOM so no screen's layout depends on it.
export function mountSwitcher(): void {
    if (currentScenario() === "pictures") return;
    const box = document.createElement("div");
    box.setAttribute("role", "group");
    box.setAttribute("aria-label", "Mock data");
    // Bottom centre: the navigation pane's status sits bottom left and the
    // toasts bottom right.
    box.style.cssText = "position:fixed;left:50%;transform:translateX(-50%);bottom:12px;z-index:9999;display:flex;gap:4px;"
        + "padding:6px;border-radius:10px;background:#1c1d25;border:1px solid #3a3c4a;"
        + "font:12px/1 system-ui,sans-serif;box-shadow:0 6px 20px rgba(0,0,0,.4)";
    const q = new URLSearchParams(location.search);
    const pick = (label: string, key: string, value: string, on: boolean) => {
        const b = document.createElement("button");
        b.textContent = label;
        b.setAttribute("aria-pressed", String(on));
        b.style.cssText = "border:0;border-radius:6px;padding:6px 9px;cursor:pointer;"
            + (on ? "background:#6aa9ff;color:#0e0f13;font-weight:600" : "background:transparent;color:#c9ccd8");
        b.onclick = () => {
            const u = new URL(location.href);
            u.searchParams.set(key, value);
            location.href = u.toString();
        };
        box.append(b);
    };
    const now = currentScenario();
    for (const s of SCENARIOS) pick(s.label, "data", s.id, s.id === now);
    const gap = () => {
        const sep = document.createElement("span");
        sep.style.cssText = "width:1px;background:#3a3c4a;margin:0 4px";
        box.append(sep);
    };
    gap();
    pick("No storage", "storage", withoutStorage() ? "" : "none", withoutStorage());
    gap();
    const theme = q.get("theme") ?? "";
    pick("Light", "theme", "light", theme === "light");
    pick("Dark", "theme", "dark", theme === "dark");
    document.body.append(box);
}
