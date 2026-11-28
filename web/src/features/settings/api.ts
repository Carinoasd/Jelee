import type { ApiClient } from "@/api/client";
import { call, callNoContent } from "@/api/call";
import type { components } from "@/api/schema";
import type { User } from "@/features/auth/api";

export type Profile = components["schemas"]["Profile"];

/** New passwords must hold 12 to 1024 bytes of UTF-8 (server rule). */
export const passwordMinBytes = 12;
export const passwordMaxBytes = 1024;

export function utf8Length(value: string): number {
  return new TextEncoder().encode(value).length;
}

/** Replaces the caller's profile; omitted optional fields reset, so send all. */
export async function updateProfile(client: ApiClient, profile: Profile): Promise<User> {
  const body = await call(client.PUT("/api/v1/users/me/profile", { body: profile }));
  return body.data;
}

/**
 * Verifies the current password and replaces it. On success the server
 * revokes every session of the account, this one included.
 */
export async function changePassword(client: ApiClient, oldPassword: string, newPassword: string): Promise<void> {
  await callNoContent(client.PUT("/api/v1/users/me/password", { body: { oldPassword, newPassword } }));
}

export type UserPreferences = components["schemas"]["UserPreferences"];

/** The caller's stored interface preferences; defaults until first saved. */
export async function getPreferences(client: ApiClient): Promise<UserPreferences> {
  const body = await call(client.GET("/api/v1/users/me/preferences", {}));
  return body.data;
}

/** Replaces the caller's interface preferences; every field is required. */
export async function savePreferences(client: ApiClient, preferences: UserPreferences): Promise<UserPreferences> {
  const body = await call(client.PUT("/api/v1/users/me/preferences", { body: preferences }));
  return body.data;
}

export type TrackPreference = components["schemas"]["TrackPreference"];
export type VersionPreference = components["schemas"]["VersionPreference"];

/** The caller's default track preference; null while none is stored. */
export async function getUserTrackPreference(client: ApiClient): Promise<TrackPreference | null> {
  return (await call(client.GET("/api/v1/users/me/track-preferences", {}))).data.preference ?? null;
}

/** Replaces the default track preference; an empty object removes it. */
export async function saveUserTrackPreference(client: ApiClient, preference: TrackPreference): Promise<TrackPreference | null> {
  return (await call(client.PUT("/api/v1/users/me/track-preferences", { body: preference }))).data.preference ?? null;
}

/** The caller's default version preference (G20.2). */
export async function getVersionPreference(client: ApiClient): Promise<VersionPreference> {
  return (await call(client.GET("/api/v1/users/me/version-preferences", {}))).data.preference;
}

export async function saveVersionPreference(client: ApiClient, preference: VersionPreference): Promise<VersionPreference> {
  return (await call(client.PUT("/api/v1/users/me/version-preferences", { body: preference }))).data.preference;
}
