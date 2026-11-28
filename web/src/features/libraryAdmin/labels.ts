import type { ApiError } from "@/api/errors";
import { errorMessageKey } from "@/features/errors/messages";
import type { Locale } from "@/i18n/locales";
import type { AutoApply, ImageLanguage, MetadataFieldName, MetadataFieldSourceName, RefreshSource } from "./api";
import type { FieldProblem } from "./forms";

// Catalog keys of the lazy namespace "libraryAdmin".

export const localeKey: Readonly<Record<Locale, string>> = {
  "zh-CN": "common.localeNames.zhCN",
  "zh-TW": "common.localeNames.zhTW",
  "ja-JP": "common.localeNames.jaJP",
  "en-US": "common.localeNames.enUS",
};

export const imageLanguageKey: Readonly<Record<ImageLanguage, string>> = {
  zh: "libraryAdmin.imageLanguages.zh",
  ja: "libraryAdmin.imageLanguages.ja",
  en: "libraryAdmin.imageLanguages.en",
  null: "libraryAdmin.imageLanguages.untagged",
};

export const sourceKey: Readonly<Record<RefreshSource, string>> = {
  nfo: "libraryAdmin.sources.nfo",
  tmdb: "libraryAdmin.sources.tmdb",
};

export const autoApplyKey: Readonly<Record<AutoApply, string>> = {
  high: "libraryAdmin.sources.applyHigh",
  medium: "libraryAdmin.sources.applyMedium",
  never: "libraryAdmin.sources.applyNever",
};

export const fieldKey: Readonly<Record<MetadataFieldName, string>> = {
  title: "libraryAdmin.fields.title",
  originalTitle: "libraryAdmin.fields.originalTitle",
  sortTitle: "libraryAdmin.fields.sortTitle",
  tagline: "libraryAdmin.fields.tagline",
  overview: "libraryAdmin.fields.overview",
  outline: "libraryAdmin.fields.outline",
  date: "libraryAdmin.fields.date",
  mpaa: "libraryAdmin.fields.mpaa",
  certification: "libraryAdmin.fields.certification",
};

export const fieldSourceKey: Readonly<Record<MetadataFieldSourceName, string>> = {
  existing: "libraryAdmin.fieldSources.existing",
  manual: "libraryAdmin.fieldSources.manual",
  tmdb: "libraryAdmin.fieldSources.tmdb",
  nfo: "libraryAdmin.fieldSources.nfo",
};

export const problemKey: Readonly<Record<FieldProblem, string>> = {
  required: "libraryAdmin.errors.required",
  tooLong: "libraryAdmin.errors.tooLong",
  date: "libraryAdmin.errors.date",
  invalid: "libraryAdmin.errors.invalid",
};

/** Codes these routes add to the shared ones. */
export function libraryErrorKey(error: ApiError): string {
  switch (error.code) {
    case "metadata_unavailable":
      return "libraryAdmin.errors.unavailable";
    case "conflict":
      return "libraryAdmin.conflict";
    default:
      return errorMessageKey(error);
  }
}
