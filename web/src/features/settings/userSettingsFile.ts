import { isLocale, type Locale } from "@/i18n/locales";
import { itemViews } from "@/features/items/labels";
import { densities, listDensities, posterRatios, posterSizes } from "@/theme/tokens";
import type { TrackPreference, UserPreferences, VersionPreference } from "./api";

// The user settings file (G33.3): the signed-in user's own settings that the
// server stores, as one versioned JSON document. It is the counterpart of the
// administrator's jelee.site-settings v1 file and is written and read by the
// web client alone, through the existing per-user APIs:
//   locale           PUT /users/me/profile (the language member)
//   preferences      PUT /users/me/preferences (theme, density, display, layout)
//   trackDefaults    PUT /users/me/track-preferences
//   versionDefaults  PUT /users/me/version-preferences
// Plugin choices are not part of it: the plugin list and plugin settings are
// site settings, and a user's own plugin overrides live only in the browser.
//
// Reading a file is strict, like the server: unknown members, wrong types and
// values outside the whitelists are reported with their path and nothing is
// applied. Optional sections (everything but preferences) may be left out.

export const userSettingsFormat = "jelee.user-settings";
export const userSettingsVersion = 1;
/** The preferences request body limit of the server; a settings file is far smaller. */
export const userSettingsMaxBytes = 64 * 1024;
const layoutMaxBytes = 16 * 1024;
const issueLimit = 20;

type Display = NonNullable<UserPreferences["display"]>;
type Layout = NonNullable<UserPreferences["layout"]>;
type PageLayout = Layout["current"];

export interface UserSettingsDocument {
  format: typeof userSettingsFormat;
  version: typeof userSettingsVersion;
  exportedAt?: string;
  locale?: Locale;
  preferences: UserPreferences;
  trackDefaults?: TrackPreference | null;
  versionDefaults?: VersionPreference;
}

/** Everything the file covers, as the server holds it now. */
export interface UserSettingsSnapshot {
  locale: Locale;
  preferences: UserPreferences;
  trackDefaults: TrackPreference | null;
  versionDefaults: VersionPreference;
}

/** The members that are set; the server answers unset members as null. */
function setMembers<T extends object>(value: T): T {
  return Object.fromEntries(Object.entries(value).filter(([, member]) => member !== null && member !== undefined)) as T;
}

export function buildUserSettings(current: UserSettingsSnapshot, exportedAt: string): UserSettingsDocument {
  return {
    format: userSettingsFormat,
    version: userSettingsVersion,
    exportedAt,
    locale: current.locale,
    preferences: current.preferences,
    trackDefaults: current.trackDefaults === null ? null : setMembers(current.trackDefaults),
    versionDefaults: setMembers(current.versionDefaults),
  };
}

export type IssueCode =
  | "notJson"
  | "tooLarge"
  | "notObject"
  | "format"
  | "newerVersion"
  | "version"
  | "unknown"
  | "missing"
  | "type"
  | "value"
  | "duplicate"
  | "tooMany"
  | "tooLong";

export interface Issue {
  readonly path: string;
  readonly code: IssueCode;
}

export type ParseResult = { readonly ok: true; readonly document: UserSettingsDocument } | { readonly ok: false; readonly issues: readonly Issue[] };

type Json = null | boolean | number | string | Json[] | { [key: string]: Json };
type JsonObject = { [key: string]: Json };

class Checker {
  readonly issues: Issue[] = [];

  add(path: string, code: IssueCode): void {
    if (this.issues.length < issueLimit) {
      this.issues.push({ path, code });
    }
  }

  object(value: Json | undefined, path: string): JsonObject | null {
    if (typeof value !== "object" || value === null || Array.isArray(value)) {
      this.add(path, value === undefined ? "missing" : "type");
      return null;
    }
    return value;
  }

  /** Reports members outside allowed; required ones must be present. */
  members(value: JsonObject, path: string, allowed: readonly string[], required: readonly string[] = []): void {
    for (const key of Object.keys(value)) {
      if (!allowed.includes(key)) {
        this.add(join(path, key), "unknown");
      }
    }
    for (const key of required) {
      if (!(key in value)) {
        this.add(join(path, key), "missing");
      }
    }
  }

  /** One of allowed, or null when nullable; undefined counts as null for optional members. */
  choice<T extends string | number>(value: Json | undefined, path: string, allowed: readonly T[], nullable: boolean): T | null {
    if (value === undefined || (value === null && nullable)) {
      return null;
    }
    if ((typeof value === "string" || typeof value === "number") && (allowed as readonly (string | number)[]).includes(value)) {
      return value as T;
    }
    this.add(path, typeof value === typeof allowed[0] ? "value" : "type");
    return null;
  }

  boolean(value: Json | undefined, path: string): boolean | null {
    if (value === undefined || value === null) {
      return null;
    }
    if (typeof value !== "boolean") {
      this.add(path, "type");
      return null;
    }
    return value;
  }
}

function join(path: string, key: string | number): string {
  return typeof key === "number" ? `${path}[${String(key)}]` : path === "" ? key : `${path}.${key}`;
}

const layoutEntryId = /^[A-Za-z][A-Za-z0-9_.-]{0,63}$/;
const presetId = /^custom-[0-9]{1,6}$/;
// Control characters (C0, DEL, C1) are refused in preset names, as on the server.
// eslint-disable-next-line no-control-regex
const controlCharacters = /[\u0000-\u001f\u007f-\u009f]/;
const languageTag = /^[A-Za-z0-9-]{2,35}$/;
const maxHeights = [480, 576, 720, 1080, 1440, 2160, 4320] as const;

function checkDisplay(check: Checker, raw: Json | undefined, path: string): Display | null {
  // A missing member was already reported by members().
  if (raw === null || raw === undefined) {
    return null;
  }
  const value = check.object(raw, path);
  if (value === null) {
    return null;
  }
  check.members(value, path, ["palette", "density", "posterRatio", "posterSize", "listDensity", "view"]);
  const display: Display = {
    palette: check.choice(value.palette, join(path, "palette"), ["sepia", "contrast"] as const, true),
    density: check.choice(value.density, join(path, "density"), densities, true),
    posterRatio: check.choice(value.posterRatio, join(path, "posterRatio"), Object.keys(posterRatios) as (keyof typeof posterRatios)[], true),
    posterSize: check.choice(value.posterSize, join(path, "posterSize"), Object.keys(posterSizes) as (keyof typeof posterSizes)[], true),
    listDensity: check.choice(value.listDensity, join(path, "listDensity"), Object.keys(listDensities) as (keyof typeof listDensities)[], true),
    view: check.choice(value.view, join(path, "view"), itemViews, true),
  };
  return Object.values(display).every((member) => member === null) ? null : display;
}

function checkArea(check: Checker, raw: Json | undefined, path: string): PageLayout["home"] {
  if (!Array.isArray(raw)) {
    // A missing member was already reported by members().
    if (raw !== undefined) {
      check.add(path, "type");
    }
    return [];
  }
  if (raw.length > 32) {
    check.add(path, "tooMany");
  }
  const seen = new Set<string>();
  const entries: PageLayout["home"] = [];
  raw.forEach((entry, index) => {
    const entryPath = join(path, index);
    const value = check.object(entry, entryPath);
    if (value === null) {
      return;
    }
    check.members(value, entryPath, ["id", "visible"], ["id", "visible"]);
    const id = value.id;
    if (typeof id !== "string" || !layoutEntryId.test(id)) {
      check.add(join(entryPath, "id"), typeof id === "string" ? "value" : "type");
      return;
    }
    if (seen.has(id)) {
      check.add(join(entryPath, "id"), "duplicate");
    }
    seen.add(id);
    if (typeof value.visible !== "boolean") {
      check.add(join(entryPath, "visible"), "type");
      return;
    }
    entries.push({ id, visible: value.visible });
  });
  return entries;
}

function checkPageLayout(check: Checker, raw: Json | undefined, path: string): PageLayout {
  const value = check.object(raw, path);
  if (value === null) {
    return { home: [], detail: [] };
  }
  check.members(value, path, ["home", "detail"], ["home", "detail"]);
  return { home: checkArea(check, value.home, join(path, "home")), detail: checkArea(check, value.detail, join(path, "detail")) };
}

function checkLayout(check: Checker, raw: Json | undefined, path: string): Layout | null {
  if (raw === null || raw === undefined) {
    return null;
  }
  const value = check.object(raw, path);
  if (value === null) {
    return null;
  }
  check.members(value, path, ["current", "presets"], ["current", "presets"]);
  const current = checkPageLayout(check, value.current, join(path, "current"));
  const presets: Layout["presets"] = [];
  const presetsPath = join(path, "presets");
  if (!Array.isArray(value.presets)) {
    if (value.presets !== undefined) {
      check.add(presetsPath, "type");
    }
  } else {
    if (value.presets.length > 10) {
      check.add(presetsPath, "tooMany");
    }
    const seen = new Set<string>();
    value.presets.forEach((entry, index) => {
      const entryPath = join(presetsPath, index);
      const preset = check.object(entry, entryPath);
      if (preset === null) {
        return;
      }
      check.members(preset, entryPath, ["id", "name", "layout"], ["id", "name", "layout"]);
      const { id, name } = preset;
      if (typeof id !== "string" || !presetId.test(id)) {
        check.add(join(entryPath, "id"), typeof id === "string" ? "value" : "type");
      } else if (seen.has(id)) {
        check.add(join(entryPath, "id"), "duplicate");
      } else {
        seen.add(id);
      }
      if (typeof name !== "string") {
        check.add(join(entryPath, "name"), "type");
      } else if (name.length === 0 || Array.from(name).length > 40 || name.trim() !== name || controlCharacters.test(name)) {
        check.add(join(entryPath, "name"), "value");
      }
      const layout = checkPageLayout(check, preset.layout, join(entryPath, "layout"));
      if (typeof id === "string" && typeof name === "string") {
        presets.push({ id, name, layout });
      }
    });
  }
  const layout = { current, presets };
  if (new TextEncoder().encode(JSON.stringify(layout)).length > layoutMaxBytes) {
    check.add(path, "tooLong");
  }
  return layout;
}

function checkPreferences(check: Checker, raw: Json | undefined): UserPreferences | null {
  const path = "preferences";
  const value = check.object(raw, path);
  if (value === null) {
    return null;
  }
  check.members(value, path, ["theme", "density", "layout", "display"], ["theme", "density", "layout", "display"]);
  const theme = check.choice(value.theme, join(path, "theme"), ["system", "light", "dark"] as const, false);
  const density = check.choice(value.density, join(path, "density"), densities, false);
  const display = checkDisplay(check, value.display, join(path, "display"));
  const layout = checkLayout(check, value.layout, join(path, "layout"));
  return { theme: theme ?? "system", density: density ?? "comfortable", display, layout };
}

function checkTrack(check: Checker, raw: Json | undefined): TrackPreference | null {
  const path = "trackDefaults";
  if (raw === null) {
    return null;
  }
  const value = check.object(raw, path);
  if (value === null) {
    return null;
  }
  // The server answers every member, null when unset (domain.TrackPreference
  // has no omitempty), so audioTrack and subtitleTrack appear as null in an
  // export. They name a track of one version, so only null is accepted here.
  check.members(value, path, ["audioLanguage", "audioCommentary", "audioTrack", "subtitleMode", "subtitleLanguage", "subtitleSdh", "subtitleTrack"]);
  for (const key of ["audioTrack", "subtitleTrack"] as const) {
    if (value[key] !== undefined && value[key] !== null) {
      check.add(join(path, key), "value");
    }
  }
  const preference: TrackPreference = {};
  for (const key of ["audioLanguage", "subtitleLanguage"] as const) {
    const member = value[key];
    if (member === undefined || member === null) {
      continue;
    }
    if (typeof member !== "string") {
      check.add(join(path, key), "type");
    } else if (!languageTag.test(member)) {
      check.add(join(path, key), "value");
    } else {
      preference[key] = member;
    }
  }
  const mode = check.choice(value.subtitleMode, join(path, "subtitleMode"), ["auto", "always", "forced", "off"] as const, true);
  if (mode !== null) {
    preference.subtitleMode = mode;
  }
  for (const key of ["audioCommentary", "subtitleSdh"] as const) {
    const flag = check.boolean(value[key], join(path, key));
    if (flag !== null) {
      preference[key] = flag;
    }
  }
  return preference;
}

function checkVersion(check: Checker, raw: Json | undefined): VersionPreference {
  const path = "versionDefaults";
  const value = check.object(raw, path);
  if (value === null) {
    return {};
  }
  check.members(value, path, ["dynamicRange", "maxBitrate", "maxHeight", "preferSmaller"]);
  const preference: VersionPreference = {};
  const range = check.choice(value.dynamicRange, join(path, "dynamicRange"), ["sdr", "hdr"] as const, true);
  if (range !== null) {
    preference.dynamicRange = range;
  }
  const bitrate = value.maxBitrate;
  if (bitrate !== undefined && bitrate !== null) {
    if (typeof bitrate !== "number") {
      check.add(join(path, "maxBitrate"), "type");
    } else if (!Number.isInteger(bitrate) || bitrate < 1 || bitrate > 1_000_000_000_000) {
      check.add(join(path, "maxBitrate"), "value");
    } else {
      preference.maxBitrate = bitrate;
    }
  }
  const height = check.choice(value.maxHeight, join(path, "maxHeight"), maxHeights, true);
  if (height !== null) {
    preference.maxHeight = height;
  }
  const smaller = check.boolean(value.preferSmaller, join(path, "preferSmaller"));
  if (smaller !== null) {
    preference.preferSmaller = smaller;
  }
  return preference;
}

/** Reads and checks a settings file; any issue rejects the whole file. */
export function parseUserSettings(text: string): ParseResult {
  if (new TextEncoder().encode(text).length > userSettingsMaxBytes) {
    return { ok: false, issues: [{ path: "", code: "tooLarge" }] };
  }
  let raw: Json;
  try {
    raw = JSON.parse(text) as Json;
  } catch {
    return { ok: false, issues: [{ path: "", code: "notJson" }] };
  }
  const check = new Checker();
  if (typeof raw !== "object" || raw === null || Array.isArray(raw)) {
    return { ok: false, issues: [{ path: "", code: "notObject" }] };
  }
  if (raw.format !== userSettingsFormat) {
    // Another kind of file (a site settings file, a backup): stop here.
    return { ok: false, issues: [{ path: "format", code: "format" }] };
  }
  if (raw.version !== userSettingsVersion) {
    const newer = typeof raw.version === "number" && Number.isInteger(raw.version) && raw.version > userSettingsVersion;
    return { ok: false, issues: [{ path: "version", code: newer ? "newerVersion" : "version" }] };
  }
  check.members(raw, "", ["format", "version", "exportedAt", "locale", "preferences", "trackDefaults", "versionDefaults"], ["preferences"]);
  if (raw.exportedAt !== undefined && typeof raw.exportedAt !== "string") {
    check.add("exportedAt", "type");
  }
  let locale: Locale | undefined;
  if (raw.locale !== undefined) {
    if (typeof raw.locale === "string" && isLocale(raw.locale)) {
      locale = raw.locale;
    } else {
      check.add("locale", typeof raw.locale === "string" ? "value" : "type");
    }
  }
  const preferences = checkPreferences(check, raw.preferences);
  const trackDefaults = "trackDefaults" in raw ? checkTrack(check, raw.trackDefaults) : undefined;
  const versionDefaults = "versionDefaults" in raw ? checkVersion(check, raw.versionDefaults) : undefined;
  if (check.issues.length > 0 || preferences === null) {
    return { ok: false, issues: check.issues };
  }
  const document: UserSettingsDocument = { format: userSettingsFormat, version: userSettingsVersion, preferences };
  if (locale !== undefined) {
    document.locale = locale;
  }
  if (trackDefaults !== undefined) {
    document.trackDefaults = trackDefaults;
  }
  if (versionDefaults !== undefined) {
    document.versionDefaults = versionDefaults;
  }
  return { ok: true, document };
}

/** A value in the import preview: a setting code, nothing set, or a layout summary. */
export type PreviewValue = { readonly kind: "code"; readonly text: string } | { readonly kind: "unset" } | { readonly kind: "layout"; readonly presets: number };

export interface PreviewRow {
  /** Catalog key of the setting's name. */
  readonly label: string;
  readonly from: PreviewValue;
  readonly to: PreviewValue;
}

const code = (value: string | number | boolean | null | undefined): PreviewValue =>
  value === null || value === undefined ? { kind: "unset" } : { kind: "code", text: String(value) };

/** "key=value" pairs of the members that are set, in a stable order. */
function members(value: Readonly<Record<string, unknown>> | null | undefined): PreviewValue {
  const set = Object.entries(value ?? {})
    .filter(([, member]) => member !== null && member !== undefined)
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([key, member]) => `${key}=${String(member)}`);
  return set.length === 0 ? { kind: "unset" } : { kind: "code", text: set.join(", ") };
}

const layoutValue = (layout: Layout | null): PreviewValue => (layout === null ? { kind: "unset" } : { kind: "layout", presets: layout.presets.length });

const displayRows = {
  palette: "userSettings.rows.palette",
  density: "userSettings.rows.pageDensity",
  posterRatio: "userSettings.rows.posterRatio",
  posterSize: "userSettings.rows.posterSize",
  listDensity: "userSettings.rows.listDensity",
  view: "userSettings.rows.view",
} as const;

/** The settings the file would change, in the order of the settings page. */
export function previewChanges(current: UserSettingsSnapshot, document: UserSettingsDocument): PreviewRow[] {
  const rows: PreviewRow[] = [];
  const push = (label: string, from: PreviewValue, to: PreviewValue, changed = JSON.stringify(from) !== JSON.stringify(to)) => {
    if (changed) {
      rows.push({ label, from, to });
    }
  };
  if (document.locale !== undefined) {
    push("userSettings.rows.locale", code(current.locale), code(document.locale));
  }
  const before = current.preferences;
  const after = document.preferences;
  push("userSettings.rows.theme", code(before.theme), code(after.theme));
  push("userSettings.rows.density", code(before.density), code(after.density));
  for (const [key, label] of Object.entries(displayRows) as [keyof typeof displayRows, string][]) {
    push(label, code(before.display?.[key]), code(after.display?.[key]));
  }
  push("userSettings.rows.layout", layoutValue(before.layout), layoutValue(after.layout), JSON.stringify(before.layout) !== JSON.stringify(after.layout));
  if (document.trackDefaults !== undefined) {
    push("userSettings.rows.trackDefaults", members(current.trackDefaults), members(document.trackDefaults));
  }
  if (document.versionDefaults !== undefined) {
    push("userSettings.rows.versionDefaults", members(current.versionDefaults), members(document.versionDefaults));
  }
  return rows;
}
