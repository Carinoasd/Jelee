import type { ApiClient } from "@/api/client";
import { call } from "@/api/call";
import type { components } from "@/api/schema";

// Library metadata settings and manual item metadata (G14.1, G14.5, G14.6).
// Every route is administrator-only; the server checks again.

export type MetadataPreferences = components["schemas"]["MetadataPreferences"];
export type MetadataLanguage = MetadataPreferences["language"];
export type ImageLanguage = MetadataPreferences["imageLanguages"][number];
export type RefreshSettings = components["schemas"]["MetadataRefreshSettings"];
export type RefreshSettingsInput = components["schemas"]["MetadataRefreshSettingsInput"];
export type RefreshSource = RefreshSettings["sources"][number];
export type AutoApply = RefreshSettings["autoApply"];
export type ItemMetadataField = components["schemas"]["ItemMetadataField"];
/** The members of an item's metadata the editor uses (facts stay with the API). */
export interface ItemMetadata {
  itemId: string;
  libraryId: string;
  revision: number;
  fields: ItemMetadataField[];
}

export type MetadataFieldName = ItemMetadataField["field"];
export type MetadataFieldSourceName = ItemMetadataField["source"];

export interface MetadataFieldEdit {
  field: MetadataFieldName;
  value?: string;
  locked?: boolean;
}

/** The library's TMDB request language and ordered image languages, with their revision. */
export async function getMetadataPreferences(client: ApiClient, libraryId: string): Promise<MetadataPreferences> {
  return (await call(client.GET("/api/v1/libraries/{id}/metadata-preferences", { params: { path: { id: libraryId } } }))).data;
}

/** Replaces both preferences; 409 conflict when expectedRevision is no longer current. */
export async function saveMetadataPreferences(
  client: ApiClient,
  libraryId: string,
  body: { language: MetadataLanguage; imageLanguages: ImageLanguage[]; expectedRevision: number },
): Promise<MetadataPreferences> {
  return (await call(client.PUT("/api/v1/libraries/{id}/metadata-preferences", { params: { path: { id: libraryId } }, body }))).data;
}

/** Automatic metadata refresh: on or off, the apply threshold and the ordered sources. */
export async function getRefreshSettings(client: ApiClient, libraryId: string): Promise<RefreshSettings> {
  return (await call(client.GET("/api/v1/libraries/{id}/metadata/refresh/settings", { params: { path: { id: libraryId } } }))).data;
}

export async function saveRefreshSettings(client: ApiClient, libraryId: string, body: RefreshSettingsInput): Promise<RefreshSettings> {
  return (await call(client.PUT("/api/v1/libraries/{id}/metadata/refresh/settings", { params: { path: { id: libraryId } }, body }))).data;
}

// The generated ItemMetadata type does not compile cleanly against itself
// (the facts union), so only the text members are carried.
function textMetadata(data: { itemId: string; libraryId: string; revision: number; fields: ItemMetadataField[] }): ItemMetadata {
  return { itemId: data.itemId, libraryId: data.libraryId, revision: data.revision, fields: data.fields };
}

/** Stored text fields of an item with their source and lock. */
export async function getItemMetadata(client: ApiClient, itemId: string): Promise<ItemMetadata> {
  return textMetadata((await call(client.GET("/api/v1/items/{id}/metadata", { params: { path: { id: itemId } } }))).data);
}

/** A manual edit of some fields; omitted value or locked keeps it. 409 when the revision is stale. */
export async function saveItemMetadata(client: ApiClient, itemId: string, expectedRevision: number, fields: MetadataFieldEdit[]): Promise<ItemMetadata> {
  return textMetadata((await call(client.PUT("/api/v1/items/{id}/metadata", { params: { path: { id: itemId } }, body: { expectedRevision, fields } }))).data);
}
