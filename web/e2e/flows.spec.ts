// End-to-end flows (G27.4, G34.5): keyboard-only browsing, the two-step
// confirmation of a dangerous action, the no-playback assertions on every key
// page and a dependency-free accessibility check. Every test also ends with
// the checks in fixtures/test.ts (no media element, no playback request, no
// unanswered API call).
import type { Locator, Page } from "@playwright/test";
import { detailItem, ids } from "./fixtures/data";
import { expect, expectNoMediaElements, settle, test } from "./fixtures/test";
import { visualPages } from "./fixtures/pages";

/** Presses Tab (or Shift+Tab) until target has focus; fails after max presses. */
async function tabTo(page: Page, target: Locator, { backwards = false, max = 60 } = {}): Promise<void> {
  for (let presses = 0; presses < max; presses++) {
    if (await target.evaluate((element) => element === document.activeElement)) {
      return;
    }
    await page.keyboard.press(backwards ? "Shift+Tab" : "Tab");
  }
  throw new Error("not reachable by keyboard within " + String(max) + " presses: " + target.toString());
}

/** The visible focus indicator: an outline or box shadow on the focused element. */
async function expectVisibleFocus(target: Locator): Promise<void> {
  const indicator = await target.evaluate((element) => {
    const style = getComputedStyle(element);
    return (style.outlineStyle !== "none" && Number.parseFloat(style.outlineWidth) > 0) || style.boxShadow !== "none";
  });
  expect(indicator, "focus indicator on " + target.toString()).toBe(true);
}

test.describe("keyboard", () => {
  test.use({ apiOptions: { signedIn: false } });

  test("signs in, opens a library and an item and goes back without a mouse", async ({ page, api }) => {
    await page.goto("/login");
    const name = page.getByLabel("User name");
    await tabTo(page, name);
    await expectVisibleFocus(name);
    await page.keyboard.type("admin");
    await page.keyboard.press("Tab");
    await expect(page.getByLabel("Password")).toBeFocused();
    await page.keyboard.type("not-a-real-password");
    await page.keyboard.press("Enter");

    await expect(page).toHaveURL(/\/libraries$/);
    // Navigation moves focus to the new page's heading.
    await expect(page.locator("#main h1")).toBeFocused();
    const movies = page.getByRole("link", { name: /Movies/ });
    await tabTo(page, movies);
    await expectVisibleFocus(movies);
    await page.keyboard.press("Enter");

    await expect(page).toHaveURL(new RegExp("/libraries/" + ids.movies));
    await expect(page.locator("#main h1")).toHaveText("Movies");
    await expect(page.locator("#main h1")).toBeFocused();
    const item = page.getByRole("link", { name: detailItem.title });
    await tabTo(page, item);
    await page.keyboard.press("Enter");

    await expect(page).toHaveURL(new RegExp("/items/" + detailItem.id));
    await expect(page.locator("#main h1")).toHaveText(detailItem.title);
    // Back through the breadcrumb. The detail heading renders only with its
    // data, so focus is not on it here (see the known-gap test below).
    const crumb = page.getByRole("link", { name: "Movies", exact: true });
    await tabTo(page, crumb);
    await expectVisibleFocus(crumb);
    await page.keyboard.press("Enter");
    await expect(page).toHaveURL(new RegExp("/libraries/" + ids.movies));
    await expect(page.locator("#main h1")).toBeFocused();
    // And with the browser's history.
    await page.goBack();
    await expect(page).toHaveURL(new RegExp("/items/" + detailItem.id));

    expect(api.writes.map((write) => write.method + " " + write.path)).toEqual(["POST /api/v1/auth/login"]);
  });

  test("skip link moves focus to the main content", async ({ page }) => {
    await page.goto("/login");
    await expect(page.locator("#main h1")).toBeVisible();
    await page.keyboard.press("Tab");
    const skip = page.locator(".jl-skip-link");
    await expect(skip).toBeFocused();
    await expect(skip).toBeVisible();
    await page.keyboard.press("Enter");
    await expect(page.locator("#main")).toBeFocused();
  });
});

test.describe("focus after navigation", () => {
  // The item detail heading only renders once the item has loaded; App.vue
  // waits for it (G34.5).
  test("focus moves to a heading that renders with its data", async ({ page }) => {
    await page.goto("/libraries/" + ids.movies);
    await expect(page.locator("#main h1")).toHaveText("Movies");
    await page.getByRole("link", { name: detailItem.title }).press("Enter");
    await expect(page.locator("#main h1")).toHaveText(detailItem.title);
    await expect(page.locator("#main h1")).toBeFocused({ timeout: 2000 });
  });
});

test.describe("two-step confirmation", () => {
  test("deleting a webhook needs a second, explicit press", async ({ page, api }) => {
    await page.goto("/admin/webhooks");
    await settle(page);
    const deletes = () => api.writes.filter((write) => write.method === "DELETE");

    await page.getByRole("button", { name: "Delete", exact: true }).click();
    const confirm = page.getByRole("button", { name: "Delete webhook" });
    // The first press only opens the prompt and moves focus to the confirm button.
    await expect(confirm).toBeFocused();
    await expect(page.getByRole("alert").filter({ hasText: "cannot be undone" })).toBeVisible();
    expect(deletes()).toEqual([]);

    // Escape backs out and returns focus to the trigger.
    await page.keyboard.press("Escape");
    await expect(confirm).toBeHidden();
    await expect(page.getByRole("button", { name: "Delete", exact: true })).toBeFocused();
    expect(deletes()).toEqual([]);

    // Cancel backs out as well.
    await page.keyboard.press("Enter");
    await page.getByRole("button", { name: "Cancel" }).click();
    expect(deletes()).toEqual([]);

    // Only the second press sends the request.
    await page.getByRole("button", { name: "Delete", exact: true }).press("Enter");
    await page.getByRole("button", { name: "Delete webhook" }).press("Enter");
    await expect.poll(() => deletes().map((write) => write.path)).toEqual(["/api/v1/webhooks/" + ids.webhook]);
  });
});

test.describe("jobs page", () => {
  test("lists jobs with progress and cancels a running job only after confirmation", async ({ page, api }) => {
    await page.goto("/admin/jobs");
    await settle(page);
    await expect(page.locator("#main h1")).toHaveText("Jobs");
    const row = page.locator("tr", { hasText: "Metadata refresh" });
    await expect(row).toContainText("40 of 100");
    await expect(row).toContainText("About 10 min 0 s left");
    await expect(page.locator("tr", { hasText: "scan_root_unavailable" })).toContainText("Retry");
    await expect(page.getByText("Every 1 h")).toBeVisible();
    expect(await accessibilityProblems(page)).toEqual([]);
    expect(await contrastProblems(page)).toEqual([]);

    const cancels = () => api.writes.filter((write) => write.path.endsWith("/cancel"));
    await row.getByRole("button", { name: "Cancel job", exact: true }).press("Enter");
    const confirm = row.getByRole("button", { name: "Yes, cancel job" });
    await expect(confirm).toBeFocused();
    expect(cancels()).toEqual([]);
    await confirm.press("Enter");
    await expect.poll(() => cancels().map((write) => write.path)).toEqual(["/api/v1/jobs/" + ids.job + "/cancel"]);
    await expect(row).toContainText("(cancel requested)");
  });
});

test.describe("settings file", () => {
  test("a file of another format is refused with nothing sent", async ({ page, api }) => {
    await page.goto("/settings");
    await settle(page);
    await page.getByLabel("Import settings file").setInputFiles({
      name: "site.json",
      mimeType: "application/json",
      buffer: Buffer.from(JSON.stringify({ format: "jelee.site-settings", version: 1 })),
    });
    await expect(page.getByText("This file was not imported; nothing changed.")).toBeVisible();
    await expect(page.getByText("This is not a Jelee user settings file")).toBeVisible();
    expect(api.writes).toEqual([]);
  });
});

/** Problems a dependency-free scan finds; see docs/frontend-adr.md. */
async function accessibilityProblems(page: Page): Promise<string[]> {
  return page.evaluate(() => {
    const problems: string[] = [];
    const visible = (element: Element) => {
      const style = getComputedStyle(element);
      const box = element.getBoundingClientRect();
      return style.visibility !== "hidden" && style.display !== "none" && box.width > 0 && box.height > 0;
    };
    const describe = (element: Element) =>
      element.tagName.toLowerCase() + (element.id ? "#" + element.id : "") + " " + JSON.stringify((element.textContent || "").trim().slice(0, 40));
    const named = (element: Element) => {
      const labelledby = element.getAttribute("aria-labelledby");
      return (
        (element.getAttribute("aria-label") ?? "").trim() !== "" ||
        (labelledby !== null && labelledby.split(/\s+/).some((id) => (document.getElementById(id)?.textContent ?? "").trim() !== "")) ||
        ("labels" in element && ((element as HTMLInputElement).labels?.length ?? 0) > 0) ||
        (element.getAttribute("title") ?? "").trim() !== ""
      );
    };
    if ((document.documentElement.getAttribute("lang") ?? "") === "") {
      problems.push("html without lang");
    }
    if (document.querySelectorAll("#main h1").length !== 1) {
      problems.push("main content needs exactly one h1");
    }
    for (const element of document.querySelectorAll("input:not([type=hidden]), select, textarea")) {
      if (visible(element) && !named(element)) {
        problems.push("form control without a label: " + describe(element));
      }
    }
    for (const element of document.querySelectorAll("button, a[href], [role=button], [role=link], [role=tab]")) {
      const text = (element.textContent || "").trim() !== "" || Array.from(element.querySelectorAll("img[alt]")).some((image) => image.getAttribute("alt") !== "");
      if (visible(element) && !text && !named(element)) {
        problems.push("control without an accessible name: " + describe(element));
      }
    }
    for (const image of document.querySelectorAll("img:not([alt])")) {
      problems.push("image without alt: " + describe(image));
    }
    const seen = new Set<string>();
    for (const element of document.querySelectorAll("[id]")) {
      if (seen.has(element.id)) {
        problems.push("duplicate id " + element.id);
      }
      seen.add(element.id);
    }
    return problems;
  });
}

/** Text whose contrast against its background is below WCAG 2.1 AA (1.4.3). */
async function contrastProblems(page: Page): Promise<string[]> {
  return page.evaluate(() => {
    const parse = (value: string): [number, number, number, number] | null => {
      const match = /rgba?\(([\d.]+),?\s*([\d.]+),?\s*([\d.]+)(?:,?\s*\/?\s*([\d.]+%?))?\)/.exec(value);
      if (match === null) {
        return null;
      }
      const alpha = match[4] === undefined ? 1 : match[4].endsWith("%") ? Number.parseFloat(match[4]) / 100 : Number.parseFloat(match[4]);
      return [Number(match[1]), Number(match[2]), Number(match[3]), alpha];
    };
    const luminance = ([r, g, b]: number[]) => {
      const channel = (value: number) => {
        const c = value / 255;
        return c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4;
      };
      return 0.2126 * channel(r ?? 0) + 0.7152 * channel(g ?? 0) + 0.0722 * channel(b ?? 0);
    };
    const blend = (top: number[], bottom: number[]) => {
      const alpha = top[3] ?? 1;
      return [0, 1, 2].map((i) => (top[i] ?? 0) * alpha + (bottom[i] ?? 0) * (1 - alpha));
    };
    /** The opaque background behind element, or null over images or gradients. */
    const background = (element: Element | null): number[] | null => {
      const layers: number[][] = [];
      for (let current = element; current !== null; current = current.parentElement) {
        const style = getComputedStyle(current);
        if (style.backgroundImage !== "none") {
          return null;
        }
        const color = parse(style.backgroundColor);
        if (color !== null && color[3] > 0) {
          layers.push(color);
          if (color[3] >= 1) {
            break;
          }
        }
      }
      return layers.reduceRight<number[]>((under, layer) => blend(layer, under), [255, 255, 255]);
    };
    const problems: string[] = [];
    const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
    const checked = new Set<Element>();
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      const element = node.parentElement;
      if (element === null || checked.has(element) || (node.textContent ?? "").trim() === "") {
        continue;
      }
      checked.add(element);
      const style = getComputedStyle(element);
      const box = element.getBoundingClientRect();
      if (style.visibility === "hidden" || box.width === 0 || box.height === 0 || element.closest("[disabled], [aria-hidden=true], .jl-visually-hidden") !== null) {
        continue;
      }
      const color = parse(style.color);
      const behind = background(element);
      if (color === null || behind === null) {
        continue;
      }
      const front = blend([...color.slice(0, 3), color[3] * Number.parseFloat(style.opacity)], behind);
      const [light, dark] = [luminance(front), luminance(behind)].sort((a, b) => b - a) as [number, number];
      const ratio = (light + 0.05) / (dark + 0.05);
      const size = Number.parseFloat(style.fontSize);
      const large = size >= 24 || (size >= 18.66 && Number(style.fontWeight) >= 700);
      if (ratio < (large ? 3 : 4.5)) {
        problems.push(ratio.toFixed(2) + ":1 " + JSON.stringify((node.textContent ?? "").trim().slice(0, 40)) + " (" + style.color + " on rgb(" + behind.map(Math.round).join(", ") + "))");
      }
    }
    return problems;
  });
}

for (const scheme of ["light", "dark"] as const) {
  test.describe(`key pages ${scheme}`, () => {
    test.use({ colorScheme: scheme });
    for (const entry of visualPages) {
      test.describe(entry.name, () => {
        test.use({ apiOptions: entry.api ?? {} });
        test(`${entry.name} ${scheme}: no playback, labelled, AA contrast`, async ({ page }) => {
          await page.goto(entry.path);
          await expect(page.locator("#main h1").first()).toBeVisible();
          await settle(page);
          await expectNoMediaElements(page);
          expect(await page.locator("a[href*='play' i], a[href*='stream' i], [data-action*='play' i]").count(), "playback entry points").toBe(0);
          expect(await accessibilityProblems(page)).toEqual([]);
          expect(await contrastProblems(page)).toEqual([]);
        });
      });
    }
  });
}

/** Section paths of the administration navigation, in its order (AdminLayout.vue). */
const adminSections = ["users", "access", "clients", "shares", "webhooks", "stats", "libraries", "jobs", "plugins", "appearance"] as const;

/** Measures the section links of the administration navigation on page. */
async function adminNavigationLayout(page: Page) {
  return page.getByRole("navigation", { name: "Administration sections" }).evaluate((nav) => {
    const boxes = Array.from(nav.querySelectorAll("a"), (link) => link.getBoundingClientRect());
    const gap = Number.parseFloat(getComputedStyle(nav).columnGap) || 0;
    return {
      density: document.documentElement.dataset.density ?? "comfortable",
      links: boxes.length,
      rows: new Set(boxes.map((box) => Math.round(box.top))).size,
      used: boxes.reduce((sum, box) => sum + box.width, 0) + gap * (boxes.length - 1),
      width: nav.clientWidth,
      minWidth: Math.min(...boxes.map((box) => box.width)),
      minHeight: Math.min(...boxes.map((box) => box.height)),
    };
  });
}

test.describe("administration navigation", () => {
  // At the 1280 px desktop width the ten section links stay on one row
  // whichever section is active, with at least 5% of the row to spare for
  // other fonts and translations (G34.5). Each link keeps its 44 px touch
  // target in both directions and in both densities (G33.6): the compact
  // density spaces the links by 4 px, so a short label such as "Jobs" needs
  // the minimum width. Developer mode adds an eleventh link that may still
  // wrap on two pages, an accepted residual (docs/frontend-adr.md).
  for (const density of ["comfortable", "compact"] as const) {
    test.describe(density + " density", () => {
      test.use({ apiOptions: { density } });

      test("keeps every section on one row at desktop width", async ({ page }) => {
        for (const section of adminSections) {
          await page.goto("/admin/" + section);
          await expect(page.locator("#main h1").first()).toBeVisible();
          await settle(page);
          const layout = await adminNavigationLayout(page);
          expect(layout.density, section + ": page density").toBe(density);
          expect.soft(layout.links, section + ": section links").toBe(adminSections.length);
          expect.soft(layout.rows, section + ": rows of section links").toBe(1);
          expect.soft(layout.used / layout.width, section + ": share of the row in use").toBeLessThanOrEqual(0.95);
          expect.soft(layout.minWidth, section + ": touch target width").toBeGreaterThanOrEqual(44);
          expect.soft(layout.minHeight, section + ": touch target height").toBeGreaterThanOrEqual(44);
        }
      });

      test("keeps 44 px section links at phone width", async ({ page }) => {
        await page.setViewportSize({ width: 390, height: 844 });
        await page.goto("/admin/users");
        await expect(page.locator("#main h1").first()).toBeVisible();
        await settle(page);
        const layout = await adminNavigationLayout(page);
        expect(layout.density, "page density").toBe(density);
        expect.soft(layout.minWidth, "touch target width").toBeGreaterThanOrEqual(44);
        expect.soft(layout.minHeight, "touch target height").toBeGreaterThanOrEqual(44);
      });
    });
  }

  test("section links keep a visible keyboard focus indicator", async ({ page }) => {
    await page.goto("/admin/users");
    await settle(page);
    const link = page.getByRole("navigation", { name: "Administration sections" }).getByRole("link", { name: "Custom CSS" });
    await tabTo(page, link);
    await expectVisibleFocus(link);
  });
});
