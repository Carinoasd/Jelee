import type { ImageLanguage, ItemMetadataField, MetadataFieldEdit, MetadataFieldName, RefreshSource } from "./api";

// Pure form logic of the library metadata settings and the item metadata
// editor; the rules mirror the server's (docs/tmdb-image-preferences.md,
// docs/metadata-refresh-jobs.md, docs/item-metadata.md), which checks again.

export const imageLanguageIds = ["zh", "ja", "en", "null"] as const satisfies readonly ImageLanguage[];
export const refreshSourceIds = ["nfo", "tmdb"] as const satisfies readonly RefreshSource[];
/** Sources that ask a provider; at least one is required (nfo only reads local identifiers). */
export const remoteSources: readonly RefreshSource[] = ["tmdb"];

export interface OrderedChoice<T extends string> {
  readonly id: T;
  readonly visible: boolean;
}

/** The chosen entries in their order, then the others switched off, in the catalog order. */
export function orderedChoices<T extends string>(chosen: readonly T[], all: readonly T[]): OrderedChoice<T>[] {
  const picked = chosen.filter((id, index) => all.includes(id) && chosen.indexOf(id) === index);
  return [...picked.map((id) => ({ id, visible: true })), ...all.filter((id) => !picked.includes(id)).map((id) => ({ id, visible: false }))];
}

export function chosenIds<T extends string>(choices: readonly OrderedChoice<T>[]): T[] {
  return choices.filter((choice) => choice.visible).map((choice) => choice.id);
}

export function moveChoice<T>(list: readonly T[], from: number, to: number): T[] {
  const next = [...list];
  const [moved] = next.splice(from, 1);
  if (moved !== undefined) {
    next.splice(to, 0, moved);
  }
  return next;
}

export function toggleChoice<T extends string>(list: readonly OrderedChoice<T>[], id: string, visible: boolean): OrderedChoice<T>[] {
  return list.map((choice) => (choice.id === id ? { ...choice, visible } : choice));
}

/** Image languages: one to four, no repeats (the server answers 400 otherwise). */
export function imageLanguagesError(chosen: readonly ImageLanguage[]): "imageLanguagesEmpty" | null {
  return chosen.length === 0 ? "imageLanguagesEmpty" : null;
}

/** Refresh sources need at least one provider. */
export function sourcesError(chosen: readonly RefreshSource[]): "sourcesRemote" | null {
  return chosen.some((source) => remoteSources.includes(source)) ? null : "sourcesRemote";
}

/** Text fields in the order the editor shows them. */
export const metadataFieldNames = [
  "title",
  "originalTitle",
  "sortTitle",
  "tagline",
  "overview",
  "outline",
  "date",
  "mpaa",
  "certification",
] as const satisfies readonly MetadataFieldName[];

/** Fields edited in a multi-line box. */
export const longFields: ReadonlySet<MetadataFieldName> = new Set(["overview", "outline"]);

/** UTF-8 byte limits of the server; date is checked by shape instead. */
export function fieldByteLimit(field: MetadataFieldName): number {
  return longFields.has(field) ? 16_384 : 1_024;
}

export function utf8Bytes(value: string): number {
  return new TextEncoder().encode(value).length;
}

/** A real calendar day as YYYY-MM-DD, year 0001 or later. */
export function isRealDate(value: string): boolean {
  const match = /^(\d{4})-(\d{2})-(\d{2})$/.exec(value);
  if (match === null) {
    return false;
  }
  const [year, month, day] = [Number(match[1]), Number(match[2]), Number(match[3])];
  if (year === 0) {
    return false;
  }
  const date = new Date(Date.UTC(2000, month - 1, day));
  date.setUTCFullYear(year);
  return date.getUTCFullYear() === year && date.getUTCMonth() === month - 1 && date.getUTCDate() === day;
}

export type FieldProblem = "required" | "tooLong" | "date" | "invalid";

export function fieldProblem(field: MetadataFieldName, value: string): FieldProblem | null {
  if (value.includes("\u0000")) {
    return "invalid";
  }
  if (field === "title" && value.trim() === "") {
    return "required";
  }
  if (field === "date") {
    return value === "" || isRealDate(value) ? null : "date";
  }
  return utf8Bytes(value) > fieldByteLimit(field) ? "tooLong" : null;
}

export interface FieldForm {
  value: string;
  locked: boolean;
}

export type MetadataForm = Record<MetadataFieldName, FieldForm>;

/** The editor's starting values; fields the server did not send start empty and unlocked. */
export function metadataForm(fields: readonly ItemMetadataField[]): MetadataForm {
  const form = Object.fromEntries(metadataFieldNames.map((name) => [name, { value: "", locked: false }])) as MetadataForm;
  for (const field of fields) {
    form[field.field] = { value: field.value, locked: field.locked };
  }
  return form;
}

/** Only what changed: a new value, a new lock, or both. */
export function metadataEdits(fields: readonly ItemMetadataField[], form: MetadataForm): MetadataFieldEdit[] {
  const before = metadataForm(fields);
  const edits: MetadataFieldEdit[] = [];
  for (const name of metadataFieldNames) {
    const next = form[name];
    const edit: MetadataFieldEdit = { field: name };
    if (next.value !== before[name].value) {
      edit.value = next.value;
    }
    if (next.locked !== before[name].locked) {
      edit.locked = next.locked;
    }
    if (edit.value !== undefined || edit.locked !== undefined) {
      edits.push(edit);
    }
  }
  return edits;
}
