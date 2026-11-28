import { flushPromises, type VueWrapper } from "@vue/test-utils";
import { afterEach, describe, expect, it, vi } from "vitest";
import en from "@/i18n/en-US/userSettings.json";
import { usePreferencesStore } from "@/stores/preferences";
import { button, toastKeys } from "@/test/adminViews";
import { captureDownloads } from "@/test/downloads";
import { mountView, unmountAll } from "@/test/mountView";
import { apiError, createRouteFetch, data, regularUser, type RouteFetch } from "@/test/routeFetch";
import type { UserPreferences } from "./api";
import { buildUserSettings, parseUserSettings, previewChanges, userSettingsMaxBytes, type UserSettingsSnapshot } from "./userSettingsFile";

const text = en.userSettings;

const layout = {
  current: { home: [{ id: "welcome", visible: true }], detail: [{ id: "overview", visible: false }] },
  presets: [{ id: "custom-1", name: "Mine", layout: { home: [], detail: [] } }],
};
const storedPreferences: UserPreferences = { theme: "system", density: "comfortable", layout: null, display: null };
// The answers of GET /users/me/track-preferences and /version-preferences as
// the server encodes them: every member, null when unset (no omitempty).
const serverTrack = { audioLanguage: "ja", audioCommentary: null, audioTrack: null, subtitleMode: "always", subtitleLanguage: null, subtitleSdh: true, subtitleTrack: null };
const serverVersion = { maxHeight: 1080, dynamicRange: null, preferSmaller: null, maxBitrate: null };
const snapshot: UserSettingsSnapshot = { locale: "en-US", preferences: storedPreferences, trackDefaults: null, versionDefaults: {} };

/** A complete, valid file. */
function file(overrides: Record<string, unknown> = {}) {
  return {
    format: "jelee.user-settings",
    version: 1,
    exportedAt: "2026-11-01T00:00:00Z",
    locale: "ja-JP",
    preferences: {
      theme: "dark",
      density: "compact",
      layout,
      display: { palette: "contrast", density: "compact", posterRatio: "square", posterSize: "large", listDensity: "compact", view: "list" },
    },
    trackDefaults: { audioLanguage: "ja", subtitleMode: "always", subtitleSdh: true },
    versionDefaults: { maxHeight: 1080, dynamicRange: "sdr", maxBitrate: 20_000_000, preferSmaller: null },
    ...overrides,
  };
}

function codes(value: unknown): string[] {
  const result = parseUserSettings(JSON.stringify(value));
  return result.ok ? [] : result.issues.map((issue) => issue.path + ":" + issue.code);
}

afterEach(() => {
  unmountAll();
  vi.restoreAllMocks();
  document.documentElement.removeAttribute("data-theme");
  document.documentElement.removeAttribute("data-palette");
  document.documentElement.removeAttribute("data-density");
  document.documentElement.removeAttribute("data-poster");
  document.documentElement.removeAttribute("data-poster-size");
  document.documentElement.removeAttribute("data-list-density");
  document.documentElement.lang = "";
});

describe("user settings file", () => {
  it("round-trips an exported file", () => {
    const exported = buildUserSettings({ ...snapshot, preferences: { ...storedPreferences, layout } }, "2026-11-01T00:00:00Z");
    const parsed = parseUserSettings(JSON.stringify(exported));
    expect(parsed).toEqual({ ok: true, document: { ...exported, exportedAt: undefined } });
  });

  it("round-trips the full shape the server answers", () => {
    const current = { ...snapshot, trackDefaults: serverTrack as UserSettingsSnapshot["trackDefaults"], versionDefaults: serverVersion as UserSettingsSnapshot["versionDefaults"] };
    const exported = buildUserSettings(current, "2026-11-01T00:00:00Z");
    // Unset members are left out of the file.
    expect(exported.trackDefaults).toEqual({ audioLanguage: "ja", subtitleMode: "always", subtitleSdh: true });
    expect(exported.versionDefaults).toEqual({ maxHeight: 1080 });
    const parsed = parseUserSettings(JSON.stringify(exported));
    expect(parsed.ok).toBe(true);
    if (parsed.ok) {
      expect(previewChanges(current, parsed.document)).toEqual([]);
    }
    // A file holding the server's nulls verbatim is read as well.
    expect(parseUserSettings(JSON.stringify(file({ trackDefaults: serverTrack, versionDefaults: serverVersion }))).ok).toBe(true);
  });

  it("accepts the optional sections left out and fills unset display members", () => {
    const parsed = parseUserSettings(JSON.stringify({ format: "jelee.user-settings", version: 1, preferences: { theme: "light", density: "comfortable", layout: null, display: { view: "list" } } }));
    expect(parsed.ok && parsed.document).toEqual({
      format: "jelee.user-settings",
      version: 1,
      preferences: { theme: "light", density: "comfortable", layout: null, display: { palette: null, density: null, posterRatio: null, posterSize: null, listDensity: null, view: "list" } },
    });
  });

  it("rejects files that are not this format", () => {
    expect(codes("x")).toEqual([":notObject"]);
    expect(parseUserSettings("{")).toEqual({ ok: false, issues: [{ path: "", code: "notJson" }] });
    expect(codes({ format: "jelee.site-settings", version: 1 })).toEqual(["format:format"]);
    expect(codes(file({ version: 2 }))).toEqual(["version:newerVersion"]);
    expect(codes(file({ version: "1" }))).toEqual(["version:version"]);
    expect(parseUserSettings(" ".repeat(userSettingsMaxBytes + 1))).toEqual({ ok: false, issues: [{ path: "", code: "tooLarge" }] });
  });

  it("names every member outside the whitelist", () => {
    const bad = file({ extra: true, locale: "fr-FR" });
    const preferences = bad.preferences as Record<string, unknown>;
    preferences.display = { posterSize: "huge", view: 1, palette: "neon", glow: true };
    preferences.theme = "sepia";
    expect(codes(bad)).toEqual([
      "extra:unknown",
      "locale:value",
      "preferences.theme:value",
      "preferences.display.glow:unknown",
      "preferences.display.palette:value",
      "preferences.display.posterSize:value",
      "preferences.display.view:type",
    ]);
  });

  it("checks the layout like the server", () => {
    const duplicate = { ...layout, current: { home: [{ id: "welcome", visible: true }, { id: "welcome", visible: false }], detail: [] } };
    expect(codes(file({ preferences: { ...file().preferences, layout: duplicate } }))).toEqual(["preferences.layout.current.home[1].id:duplicate"]);
    const spaced = { ...layout, presets: [{ id: "custom-1", name: " Mine", layout: { home: [], detail: [] } }, { id: "preset", name: "B", layout: { home: [] } }] };
    expect(codes(file({ preferences: { ...file().preferences, layout: spaced } }))).toEqual([
      "preferences.layout.presets[0].name:value",
      "preferences.layout.presets[1].id:value",
      "preferences.layout.presets[1].layout.detail:missing",
    ]);
    const withoutLayout: Record<string, unknown> = { ...file().preferences };
    delete withoutLayout.layout;
    expect(codes(file({ preferences: withoutLayout }))).toEqual(["preferences.layout:missing"]);
  });

  it("refuses version-level tracks and values outside the playback whitelists", () => {
    expect(codes(file({ trackDefaults: { audioTrack: "e:1", subtitleMode: "sometimes", audioLanguage: "x", glow: true } }))).toEqual([
      "trackDefaults.glow:unknown",
      "trackDefaults.audioTrack:value",
      "trackDefaults.audioLanguage:value",
      "trackDefaults.subtitleMode:value",
    ]);
    expect(codes(file({ versionDefaults: { maxHeight: 1000, maxBitrate: 1.5, preferSmaller: "yes" } }))).toEqual([
      "versionDefaults.maxBitrate:value",
      "versionDefaults.maxHeight:value",
      "versionDefaults.preferSmaller:type",
    ]);
    expect(parseUserSettings(JSON.stringify(file({ trackDefaults: null })))).toMatchObject({ ok: true, document: { trackDefaults: null } });
  });

  it("previews only what changes", () => {
    const parsed = parseUserSettings(JSON.stringify(file()));
    if (!parsed.ok) {
      throw new Error("invalid");
    }
    const rows = previewChanges(snapshot, parsed.document);
    expect(rows.map((row) => row.label)).toEqual([
      "userSettings.rows.locale",
      "userSettings.rows.theme",
      "userSettings.rows.density",
      "userSettings.rows.palette",
      "userSettings.rows.pageDensity",
      "userSettings.rows.posterRatio",
      "userSettings.rows.posterSize",
      "userSettings.rows.listDensity",
      "userSettings.rows.view",
      "userSettings.rows.layout",
      "userSettings.rows.trackDefaults",
      "userSettings.rows.versionDefaults",
    ]);
    expect(rows[9]).toEqual({ label: "userSettings.rows.layout", from: { kind: "unset" }, to: { kind: "layout", presets: 1 } });
    expect(rows[11]?.to).toEqual({ kind: "code", text: "dynamicRange=sdr, maxBitrate=20000000, maxHeight=1080" });
    expect(previewChanges(snapshot, buildUserSettings(snapshot, ""))).toEqual([]);
  });
});

describe("settings file on the settings page", () => {
  function routes(): RouteFetch {
    let preferences: UserPreferences = storedPreferences;
    return createRouteFetch()
      .on("GET", "/api/v1/users/me/preferences", () => data(preferences))
      .on("PUT", "/api/v1/users/me/preferences", ({ body }) => {
        preferences = body as UserPreferences;
        return data(preferences);
      })
      .on("PUT", "/api/v1/users/me/profile", ({ body }) => data({ ...regularUser, ...(body as object) }))
      .on("GET", "/api/v1/users/me/track-preferences", () => data({ preference: serverTrack }))
      .on("PUT", "/api/v1/users/me/track-preferences", ({ body }) => data({ preference: body }))
      .on("GET", "/api/v1/users/me/version-preferences", () => data({ preference: serverVersion }))
      .on("PUT", "/api/v1/users/me/version-preferences", ({ body }) => data({ preference: body }))
      .on("GET", "/api/v1/setup/status", () => data({ required: false }));
  }

  async function open(server: RouteFetch) {
    const mounted = await mountView("/settings", { fetch: server.fetch, user: regularUser, csrf: "c" });
    for (let i = 0; i < 3; i++) {
      await flushPromises();
      await vi.dynamicImportSettled();
    }
    await flushPromises();
    return mounted;
  }

  async function choose(wrapper: VueWrapper, content: string): Promise<void> {
    const label = wrapper.findAll("label").find((candidate) => candidate.text() === text.import)!;
    const input = wrapper.find<HTMLInputElement>(`[id="${label.attributes("for") ?? ""}"]`);
    const upload = new File([content], "settings.json", { type: "application/json" });
    Object.defineProperty(input.element, "files", { configurable: true, value: [upload] });
    await input.trigger("change");
    await flushPromises();
  }

  const writes = (server: RouteFetch) => server.requests.filter((request) => request.method !== "GET").map((request) => request.method + " " + request.path);

  it("exports the current settings as a versioned file", async () => {
    const captured = captureDownloads();
    try {
      const server = routes();
      const { wrapper } = await open(server);
      await button(wrapper, text.export).trigger("click");
      await flushPromises();
      expect(captured.downloads.map((download) => download.fileName)).toEqual(["jelee-user-settings.json"]);
      const exported = JSON.parse(await captured.downloads[0]!.blob.text()) as Record<string, unknown>;
      expect(exported).toMatchObject({
        format: "jelee.user-settings",
        version: 1,
        locale: "en-US",
        preferences: storedPreferences,
        trackDefaults: { audioLanguage: "ja", subtitleMode: "always", subtitleSdh: true },
        versionDefaults: { maxHeight: 1080 },
      });

      // The exported file imports again and changes nothing.
      await choose(wrapper, await captured.downloads[0]!.blob.text());
      expect(wrapper.text()).not.toContain(text.rejected);
      expect(wrapper.text()).toContain(text.preview.same);
      expect(writes(server)).toEqual([]);
    } finally {
      captured.restore();
    }
  });

  it("shows what is wrong with a file and changes nothing", async () => {
    const server = routes();
    const { wrapper } = await open(server);
    await choose(wrapper, JSON.stringify(file({ locale: "fr-FR" })));
    expect(wrapper.text()).toContain(text.rejected);
    expect(wrapper.text()).toContain("locale");
    expect(wrapper.text()).toContain(text.issues.value);
    expect(writes(server)).toEqual([]);
  });

  it("applies a file only after confirmation, part by part", async () => {
    const server = routes();
    const { wrapper, pinia } = await open(server);
    await choose(wrapper, JSON.stringify(file()));
    expect(wrapper.text()).toContain(text.preview.title);
    expect(wrapper.text()).toContain("ja-JP");
    expect(wrapper.text()).toContain("custom, 1 saved presets");
    expect(writes(server)).toEqual([]);

    await button(wrapper, text.apply).trigger("click");
    await flushPromises();
    expect(writes(server)).toEqual([
      "PUT /api/v1/users/me/preferences",
      "PUT /api/v1/users/me/profile",
      "PUT /api/v1/users/me/track-preferences",
      "PUT /api/v1/users/me/version-preferences",
    ]);
    expect(server.calls("PUT", "/api/v1/users/me/profile")[0]?.body).toEqual({ displayName: regularUser.displayName, hidden: false, locale: "ja-JP" });
    expect(server.calls("PUT", "/api/v1/users/me/version-preferences")[0]?.body).toEqual({ maxHeight: 1080, dynamicRange: "sdr", maxBitrate: 20_000_000 });
    expect(usePreferencesStore(pinia).theme).toBe("contrast");
    expect(document.documentElement.lang).toBe("ja-JP");
    expect(document.documentElement.dataset.posterSize).toBe("large");
    expect(toastKeys(wrapper)).toContain("userSettings.imported");
  });

  it("cancels without a request", async () => {
    const server = routes();
    const { wrapper } = await open(server);
    await choose(wrapper, JSON.stringify(file()));
    await button(wrapper, "Cancel").trigger("click");
    await flushPromises();
    expect(wrapper.text()).not.toContain(text.preview.title);
    expect(writes(server)).toEqual([]);
  });

  it("reports which parts were saved when a later one fails", async () => {
    const server = routes().on("PUT", "/api/v1/users/me/track-preferences", () => apiError(400, "invalid_request"));
    const { wrapper } = await open(server);
    // The language stays English, so only the preferences come before the failure.
    await choose(wrapper, JSON.stringify(file({ locale: "en-US" })));
    await button(wrapper, text.apply).trigger("click");
    await flushPromises();
    expect(wrapper.text()).toContain("Saving track defaults failed.");
    expect(wrapper.text()).toContain("Already saved: interface preferences.");
    expect(writes(server)).not.toContain("PUT /api/v1/users/me/version-preferences");
  });
});
