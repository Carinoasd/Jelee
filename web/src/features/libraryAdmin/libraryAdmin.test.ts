import { flushPromises, type VueWrapper } from "@vue/test-utils";
import { afterEach, describe, expect, it, vi } from "vitest";
import en from "@/i18n/en-US/libraryAdmin.json";
import { button, toastKeys } from "@/test/adminViews";
import { mountView, unmountAll } from "@/test/mountView";
import { adminUser, apiError, createRouteFetch, data, expectNoPlaybackMarkup, regularUser, type RouteFetch } from "@/test/routeFetch";
import type { ItemMetadataField, MetadataPreferences, RefreshSettings } from "./api";
import { chosenIds, fieldProblem, isRealDate, metadataEdits, metadataForm, moveChoice, orderedChoices, sourcesError, toggleChoice } from "./forms";

const text = en.libraryAdmin;
const libraryId = "00000000-0000-4000-8000-00000000c001";
const itemId = "30000000-0000-4000-8000-000000000001";

const preferences: MetadataPreferences = { libraryId, language: "zh-CN", revision: 4, imageLanguages: ["zh", "ja", "en", "null"] };
const refresh: RefreshSettings = { libraryId, auto: false, autoApply: "high", sources: ["nfo", "tmdb"] };

function field(name: ItemMetadataField["field"], value: string, overrides: Partial<ItemMetadataField> = {}): ItemMetadataField {
  return { field: name, value, source: "existing", locked: false, updatedAt: null, providerOrigin: null, nfoOrigin: null, nfoLockOrigin: null, ...overrides };
}

const fields: ItemMetadataField[] = [field("title", "Heat"), field("overview", "A crew.", { source: "tmdb" }), field("date", "1995-12-15", { source: "nfo", locked: true })];

function libraryRoutes(): RouteFetch {
  return createRouteFetch()
    .on("GET", "/api/v1/system", () => data({ name: "Jelee", devMode: false }))
    .on("GET", "/api/v1/libraries", () => data({ libraries: [{ id: libraryId, name: "Movies", roots: 1 }], pagination: { limit: 50, nextCursor: "" } }))
    .on("GET", "/api/v1/libraries/:id/metadata-preferences", () => data(preferences))
    .on("PUT", "/api/v1/libraries/:id/metadata-preferences", ({ body }) => data({ ...preferences, ...(body as object), revision: preferences.revision + 1 }))
    .on("GET", "/api/v1/libraries/:id/metadata/refresh/settings", () => data(refresh))
    .on("PUT", "/api/v1/libraries/:id/metadata/refresh/settings", ({ body }) => data({ libraryId, ...(body as object) }));
}

function card(wrapper: VueWrapper, title: string) {
  const heading = wrapper.findAll("h2").find((candidate) => candidate.text() === title);
  const section = heading?.element.closest("section");
  if (!section) {
    throw new Error("no card " + title);
  }
  return wrapper.findAll("section").find((candidate) => candidate.element === section)!;
}

afterEach(() => {
  unmountAll();
  vi.restoreAllMocks();
});

describe("library admin forms", () => {
  it("keeps the chosen entries in order and the others switched off", () => {
    const choices = orderedChoices(["en", "zh"], ["zh", "ja", "en", "null"]);
    expect(choices).toEqual([
      { id: "en", visible: true },
      { id: "zh", visible: true },
      { id: "ja", visible: false },
      { id: "null", visible: false },
    ]);
    expect(chosenIds(toggleChoice(moveChoice(choices, 3, 0), "null", true))).toEqual(["null", "en", "zh"]);
    expect(sourcesError(["nfo"])).toBe("sourcesRemote");
    expect(sourcesError(["tmdb"])).toBeNull();
  });

  it("checks dates and limits like the server", () => {
    expect(isRealDate("2024-02-29")).toBe(true);
    expect(isRealDate("2023-02-29")).toBe(false);
    expect(isRealDate("0000-01-01")).toBe(false);
    expect(isRealDate("2024-13-01")).toBe(false);
    expect(fieldProblem("title", "  ")).toBe("required");
    expect(fieldProblem("date", "")).toBeNull();
    expect(fieldProblem("date", "1995-12")).toBe("date");
    expect(fieldProblem("tagline", "é".repeat(513))).toBe("tooLong");
    expect(fieldProblem("overview", "é".repeat(513))).toBeNull();
    expect(fieldProblem("overview", "a\u0000b")).toBe("invalid");
  });

  it("sends only what changed", () => {
    const form = metadataForm(fields);
    expect(metadataEdits(fields, form)).toEqual([]);
    form.title = { value: "Heat (1995)", locked: true };
    form.date = { value: "1995-12-15", locked: false };
    form.tagline = { value: "", locked: true };
    expect(metadataEdits(fields, form)).toEqual([
      { field: "title", value: "Heat (1995)", locked: true },
      { field: "tagline", locked: true },
      { field: "date", locked: false },
    ]);
  });
});

describe("library settings page", () => {
  it("lists libraries and opens their settings", async () => {
    const server = libraryRoutes();
    const { wrapper, router } = await mountView("/admin/libraries", { fetch: server.fetch, user: adminUser, csrf: "c" });
    expect(wrapper.find("h1").text()).toBe(text.title);
    await wrapper.find("a[href$='/admin/libraries/" + libraryId + "']").trigger("click");
    await flushPromises();
    await vi.dynamicImportSettled();
    await flushPromises();
    expect(router.currentRoute.value.name).toBe("admin-libraries-settings");
    expect(wrapper.find("h1").text()).toBe("Settings of Movies");
    expectNoPlaybackMarkup(wrapper.html());
  });

  it("saves the text language and the ordered image languages with the revision", async () => {
    const server = libraryRoutes();
    const { wrapper } = await mountView("/admin/libraries/" + libraryId, { fetch: server.fetch, user: adminUser, csrf: "c" });
    const languages = card(wrapper, text.language.title);
    await languages.find("select").setValue("ja-JP");
    // Untick Chinese, then move untagged to the top.
    const chinese = languages.findAll("label").find((label) => label.text() === text.imageLanguages.zh)!;
    await languages.find(`[id="${chinese.attributes("for") ?? ""}"]`).setValue(false);
    const untaggedUp = languages.findAll("button").find((candidate) => candidate.attributes("aria-label")?.includes(text.imageLanguages.untagged) && candidate.attributes("data-move") === "up")!;
    for (let i = 0; i < 3; i++) {
      await untaggedUp.trigger("click");
    }
    await languages.find("form").trigger("submit");
    await flushPromises();
    expect(server.calls("PUT", `/api/v1/libraries/${libraryId}/metadata-preferences`)[0]?.body).toEqual({
      language: "ja-JP",
      imageLanguages: ["null", "ja", "en"],
      expectedRevision: 4,
    });
    expect(toastKeys(wrapper)).toContain("libraryAdmin.saved");
  });

  it("refuses an empty image language list without a request", async () => {
    const server = libraryRoutes().on("GET", "/api/v1/libraries/:id/metadata-preferences", () => data({ ...preferences, imageLanguages: ["en"] }));
    const { wrapper } = await mountView("/admin/libraries/" + libraryId, { fetch: server.fetch, user: adminUser, csrf: "c" });
    const languages = card(wrapper, text.language.title);
    const english = languages.findAll("label").find((label) => label.text() === text.imageLanguages.en)!;
    await languages.find(`[id="${english.attributes("for") ?? ""}"]`).setValue(false);
    await languages.find("form").trigger("submit");
    await flushPromises();
    expect(languages.text()).toContain(text.errors.imageLanguagesEmpty);
    expect(server.calls("PUT", `/api/v1/libraries/${libraryId}/metadata-preferences`)).toHaveLength(0);
  });

  it("reloads the stored values after a stale revision", async () => {
    let reads = 0;
    const server = libraryRoutes()
      .on("GET", "/api/v1/libraries/:id/metadata-preferences", () => data({ ...preferences, revision: 4 + reads++, language: reads > 1 ? "en-US" : "zh-CN" }))
      .on("PUT", "/api/v1/libraries/:id/metadata-preferences", () => apiError(409, "conflict"));
    const { wrapper } = await mountView("/admin/libraries/" + libraryId, { fetch: server.fetch, user: adminUser, csrf: "c" });
    await card(wrapper, text.language.title).find("form").trigger("submit");
    await flushPromises();
    expect(wrapper.text()).toContain(text.conflict);
    expect(reads).toBe(2);
    expect((card(wrapper, text.language.title).find("select").element as HTMLSelectElement).value).toBe("en-US");
  });

  it("says when the server has no TMDB key", async () => {
    const server = libraryRoutes().on("GET", "/api/v1/libraries/:id/metadata-preferences", () => apiError(503, "metadata_unavailable"));
    const { wrapper } = await mountView("/admin/libraries/" + libraryId, { fetch: server.fetch, user: adminUser, csrf: "c" });
    expect(card(wrapper, text.language.title).text()).toContain(text.errors.unavailable);
    // The other card stays usable.
    expect(card(wrapper, text.sources.title).find("form").exists()).toBe(true);
  });

  it("saves automatic refresh and the source order, keeping a provider", async () => {
    const server = libraryRoutes();
    const { wrapper } = await mountView("/admin/libraries/" + libraryId, { fetch: server.fetch, user: adminUser, csrf: "c" });
    const sources = card(wrapper, text.sources.title);
    const tmdb = sources.findAll("label").find((label) => label.text() === text.sources.tmdb)!;
    await sources.find(`[id="${tmdb.attributes("for") ?? ""}"]`).setValue(false);
    await sources.find("form").trigger("submit");
    await flushPromises();
    expect(sources.text()).toContain(text.errors.sourcesRemote);
    expect(server.calls("PUT", `/api/v1/libraries/${libraryId}/metadata/refresh/settings`)).toHaveLength(0);

    await sources.find(`[id="${tmdb.attributes("for") ?? ""}"]`).setValue(true);
    const auto = sources.findAll("label").find((label) => label.text() === text.sources.auto)!;
    await sources.find(`[id="${auto.attributes("for") ?? ""}"]`).setValue(true);
    await sources.find("select").setValue("medium");
    await sources.findAll("button").find((candidate) => candidate.attributes("aria-label")?.includes(text.sources.tmdb) && candidate.attributes("data-move") === "up")!.trigger("click");
    await sources.find("form").trigger("submit");
    await flushPromises();
    expect(server.calls("PUT", `/api/v1/libraries/${libraryId}/metadata/refresh/settings`)[0]?.body).toEqual({ auto: true, autoApply: "medium", sources: ["tmdb", "nfo"] });
  });
});

describe("item metadata editor", () => {
  function itemRoutes(): RouteFetch {
    return createRouteFetch()
      .on("GET", "/api/v1/libraries", () => data({ libraries: [], pagination: { nextCursor: "", limit: 50 } }))
      .on("GET", "/api/v1/items/:id/details", () => data({ id: itemId, libraryId, kind: "Movie", title: "Heat", genres: [], externalIds: [], nfo: { status: "unread", fields: [] } }))
      .on("GET", "/api/v1/items/:id/sources", () => data({ itemId, sources: [] }))
      .on("GET", "/api/v1/items/:id/metadata", () => data({ itemId, libraryId, revision: 2, kind: "Movie", fields, facts: [], lastConfirmedNFOObservation: null }))
      .on("PUT", "/api/v1/items/:id/metadata", ({ body }) => {
        const edits = (body as { fields: { field: string; value?: string; locked?: boolean }[] }).fields;
        const next = fields.map((entry) => {
          const edit = edits.find((candidate) => candidate.field === entry.field);
          return edit ? { ...entry, value: edit.value ?? entry.value, locked: edit.locked ?? entry.locked, source: edit.value === undefined ? entry.source : "manual" } : entry;
        });
        return data({ itemId, libraryId, revision: 3, kind: "Movie", fields: next, facts: [], lastConfirmedNFOObservation: null });
      });
  }

  async function open(server: RouteFetch, admin = true): Promise<VueWrapper> {
    const { wrapper } = await mountView("/items/" + itemId, { fetch: server.fetch, user: admin ? adminUser : regularUser, csrf: "c" });
    for (let i = 0; i < 3; i++) {
      await flushPromises();
      await vi.dynamicImportSettled();
    }
    await flushPromises();
    return wrapper;
  }

  function input(wrapper: VueWrapper, label: string) {
    const element = wrapper.findAll("label").find((candidate) => candidate.text() === label);
    return wrapper.find<HTMLInputElement>(`[id="${element?.attributes("for") ?? ""}"]`);
  }

  it("is offered to administrators only and reads nothing until opened", async () => {
    const server = itemRoutes();
    const user = await open(server, false);
    expect(user.text()).not.toContain(text.metadata.title);
    unmountAll();
    const wrapper = await open(server);
    expect(wrapper.text()).toContain(text.metadata.title);
    expect(server.calls("GET", `/api/v1/items/${itemId}/metadata`)).toHaveLength(0);
    await button(wrapper, text.metadata.open).trigger("click");
    await flushPromises();
    expect(server.calls("GET", `/api/v1/items/${itemId}/metadata`)).toHaveLength(1);
    expect(input(wrapper, text.fields.title).element.value).toBe("Heat");
    expect(wrapper.find("[data-field=date]").text()).toContain(text.fieldSources.nfo);
  });

  it("saves the changed fields with their locks and the revision", async () => {
    const server = itemRoutes();
    const wrapper = await open(server);
    await button(wrapper, text.metadata.open).trigger("click");
    await flushPromises();
    await input(wrapper, text.fields.title).setValue("Heat (1995)");
    await input(wrapper, "Lock Title").setValue(true);
    await input(wrapper, "Lock Release date").setValue(false);
    wrapper.find("[data-field=title]").element.closest("form")!.dispatchEvent(new Event("submit"));
    await flushPromises();
    expect(server.calls("PUT", `/api/v1/items/${itemId}/metadata`)[0]?.body).toEqual({
      expectedRevision: 2,
      fields: [
        { field: "title", value: "Heat (1995)", locked: true },
        { field: "date", locked: false },
      ],
    });
    expect(toastKeys(wrapper)).toContain("libraryAdmin.metadata.saved");
  });

  it("refuses a blank title without a request", async () => {
    const server = itemRoutes();
    const wrapper = await open(server);
    await button(wrapper, text.metadata.open).trigger("click");
    await flushPromises();
    await input(wrapper, text.fields.title).setValue(" ");
    wrapper.find("[data-field=title]").element.closest("form")!.dispatchEvent(new Event("submit"));
    await flushPromises();
    expect(wrapper.text()).toContain(text.errors.required);
    expect(input(wrapper, text.fields.title).attributes("aria-invalid")).toBe("true");
    expect(server.calls("PUT", `/api/v1/items/${itemId}/metadata`)).toHaveLength(0);
  });

  it("says when nothing changed and reloads after a conflict", async () => {
    const server = itemRoutes().on("PUT", "/api/v1/items/:id/metadata", () => apiError(409, "conflict"));
    const wrapper = await open(server);
    await button(wrapper, text.metadata.open).trigger("click");
    await flushPromises();
    const form = () => wrapper.find("[data-field=title]").element.closest("form")!;
    form().dispatchEvent(new Event("submit"));
    await flushPromises();
    expect(wrapper.text()).toContain(text.metadata.nothing);
    await input(wrapper, text.fields.tagline).setValue("Tagline");
    form().dispatchEvent(new Event("submit"));
    await flushPromises();
    expect(wrapper.text()).toContain(text.conflict);
    expect(server.calls("GET", `/api/v1/items/${itemId}/metadata`)).toHaveLength(2);
    expect(input(wrapper, text.fields.tagline).element.value).toBe("");
  });
});
