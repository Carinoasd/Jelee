<script setup lang="ts">
import { nextTick, shallowRef, useId, useTemplateRef } from "vue";
import { useI18n } from "vue-i18n";
import { useApi } from "@/api";
import { saveBlob } from "@/api/download";
import { ApiError, networkError } from "@/api/errors";
import UiAlert from "@/components/ui/UiAlert.vue";
import UiButton from "@/components/ui/UiButton.vue";
import { errorMessageKey } from "@/features/errors/messages";
import { isLocale } from "@/i18n/locales";
import { useLocaleSync } from "@/i18n/useLocaleSync";
import { useAuthStore } from "@/stores/auth";
import { usePreferencesStore } from "@/stores/preferences";
import { useSettingsStore } from "@/stores/settings";
import { useToastStore } from "@/stores/toasts";
import { getPreferences, getUserTrackPreference, getVersionPreference, saveUserTrackPreference, saveVersionPreference } from "./api";
import {
  buildUserSettings,
  parseUserSettings,
  previewChanges,
  type Issue,
  type IssueCode,
  type PreviewRow,
  type PreviewValue,
  type UserSettingsDocument,
  type UserSettingsSnapshot,
} from "./userSettingsFile";

// Export and import of the user's own settings as a jelee.user-settings v1
// file (G33.3). Importing checks the whole file first (nothing is sent when
// any member is unknown or outside its whitelist), then shows what would
// change and applies it only after confirmation.
const { t, locale: uiLocale } = useI18n();
const { client } = useApi();
const auth = useAuthStore();
const preferences = usePreferencesStore();
const settings = useSettingsStore();
const toasts = useToastStore();
const { setLocale } = useLocaleSync();
const fileId = useId();

const exporting = shallowRef(false);
const applying = shallowRef(false);
const issues = shallowRef<readonly Issue[]>([]);
const pending = shallowRef<{ document: UserSettingsDocument; rows: PreviewRow[] } | null>(null);
/** After a partial import: the parts that were saved and the error of the next one. */
const partial = shallowRef<{ done: string[]; failed: string; error: string } | null>(null);
const result = useTemplateRef<HTMLElement>("result");

const issueKey: Readonly<Record<IssueCode, string>> = {
  notJson: "userSettings.issues.notJson",
  tooLarge: "userSettings.issues.tooLarge",
  notObject: "userSettings.issues.notObject",
  format: "userSettings.issues.format",
  newerVersion: "userSettings.issues.newerVersion",
  version: "userSettings.issues.version",
  unknown: "userSettings.issues.unknown",
  missing: "userSettings.issues.missing",
  type: "userSettings.issues.type",
  value: "userSettings.issues.value",
  duplicate: "userSettings.issues.duplicate",
  tooMany: "userSettings.issues.tooMany",
  tooLong: "userSettings.issues.tooLong",
};

function failure(error: unknown): ApiError {
  return error instanceof ApiError ? error : networkError(error);
}

async function snapshot(): Promise<UserSettingsSnapshot> {
  const [stored, trackDefaults, versionDefaults] = await Promise.all([getPreferences(client), getUserTrackPreference(client), getVersionPreference(client)]);
  const locale = auth.user?.locale;
  return { locale: isLocale(locale) ? locale : "zh-CN", preferences: stored, trackDefaults, versionDefaults };
}

async function exportFile(): Promise<void> {
  exporting.value = true;
  try {
    const document = buildUserSettings(await snapshot(), new Date().toISOString());
    saveBlob(new Blob([JSON.stringify(document, null, 2) + "\n"], { type: "application/json" }), "jelee-user-settings.json");
  } catch (error: unknown) {
    toasts.push(errorMessageKey(failure(error)), "danger");
  } finally {
    exporting.value = false;
  }
}

async function showResult(): Promise<void> {
  await nextTick();
  result.value?.focus();
}

async function chooseFile(event: Event): Promise<void> {
  const input = event.target as HTMLInputElement;
  const file = input.files?.[0];
  input.value = "";
  issues.value = [];
  pending.value = null;
  partial.value = null;
  if (file === undefined) {
    return;
  }
  const parsed = parseUserSettings(await file.text());
  if (!parsed.ok) {
    issues.value = parsed.issues;
    await showResult();
    return;
  }
  try {
    pending.value = { document: parsed.document, rows: previewChanges(await snapshot(), parsed.document) };
  } catch (error: unknown) {
    toasts.push(errorMessageKey(failure(error)), "danger");
    return;
  }
  await showResult();
}

function cancel(): void {
  pending.value = null;
}

/** Applies the checked file part by part; the server checks every part again. */
async function apply(): Promise<void> {
  const current = pending.value;
  const user = auth.user;
  if (current === null || user === null) {
    return;
  }
  const { document } = current;
  const steps: { label: string; run: () => Promise<void> }[] = [{ label: "userSettings.parts.preferences", run: () => preferences.replace(document.preferences) }];
  const locale = document.locale;
  if (locale !== undefined && locale !== user.locale) {
    steps.push({
      label: "userSettings.parts.locale",
      run: async () => {
        await settings.saveProfile({ displayName: user.displayName, hidden: user.hidden, locale });
        setLocale(locale);
      },
    });
  }
  if (document.trackDefaults !== undefined) {
    const track = document.trackDefaults ?? {};
    steps.push({ label: "userSettings.parts.trackDefaults", run: async () => { await saveUserTrackPreference(client, track); } });
  }
  if (document.versionDefaults !== undefined) {
    const version = document.versionDefaults;
    steps.push({ label: "userSettings.parts.versionDefaults", run: async () => { await saveVersionPreference(client, version); } });
  }
  applying.value = true;
  const done: string[] = [];
  try {
    for (const step of steps) {
      try {
        await step.run();
      } catch (error: unknown) {
        partial.value = { done, failed: step.label, error: errorMessageKey(failure(error)) };
        await showResult();
        return;
      }
      done.push(step.label);
    }
  } finally {
    applying.value = false;
    pending.value = null;
  }
  toasts.push("userSettings.imported", "success");
}

function listOf(keys: readonly string[]): string {
  return new Intl.ListFormat(uiLocale.value, { type: "conjunction" }).format(keys.map((key) => t(key)));
}

function show(value: PreviewValue): string {
  switch (value.kind) {
    case "unset":
      return t("userSettings.preview.unset");
    case "layout":
      return t("userSettings.preview.layout", { count: value.presets });
    case "code":
      return value.text;
  }
}
</script>

<template>
  <section class="jl-settings__card jl-userfile" aria-labelledby="settings-file">
    <h2 id="settings-file">{{ t("userSettings.title") }}</h2>
    <p class="jl-userfile__muted">{{ t("userSettings.intro") }}</p>
    <div class="jl-userfile__actions">
      <UiButton variant="secondary" :busy="exporting" @click="exportFile">{{ t("userSettings.export") }}</UiButton>
      <label class="jl-userfile__file" :for="fileId">
        {{ t("userSettings.import") }}
        <input :id="fileId" type="file" accept="application/json,.json" :disabled="applying" @change="chooseFile" />
      </label>
    </div>

    <div ref="result" tabindex="-1" class="jl-userfile__result">
      <UiAlert v-if="issues.length > 0" tone="danger">
        <p class="jl-userfile__strong">{{ t("userSettings.rejected") }}</p>
        <ul class="jl-userfile__issues">
          <li v-for="(issue, index) in issues" :key="index">
            <code v-if="issue.path !== ''">{{ issue.path }}</code>
            {{ t(issueKey[issue.code]) }}
          </li>
        </ul>
      </UiAlert>

      <UiAlert v-if="partial" tone="danger">
        <p class="jl-userfile__strong">{{ t("userSettings.partial", { part: t(partial.failed) }) }}</p>
        <p>{{ t(partial.error) }}</p>
        <p v-if="partial.done.length > 0">{{ t("userSettings.partialDone", { parts: listOf(partial.done) }) }}</p>
      </UiAlert>

      <section v-if="pending" class="jl-userfile__preview" aria-labelledby="settings-file-preview">
        <h3 id="settings-file-preview">{{ t("userSettings.preview.title") }}</h3>
        <p v-if="pending.rows.length === 0" class="jl-userfile__muted">{{ t("userSettings.preview.same") }}</p>
        <div v-else class="jl-userfile__wrap">
          <table class="jl-userfile__table">
            <thead>
              <tr>
                <th scope="col">{{ t("userSettings.preview.setting") }}</th>
                <th scope="col">{{ t("userSettings.preview.from") }}</th>
                <th scope="col">{{ t("userSettings.preview.to") }}</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="row in pending.rows" :key="row.label">
                <th scope="row">{{ t(row.label) }}</th>
                <td><code>{{ show(row.from) }}</code></td>
                <td><code>{{ show(row.to) }}</code></td>
              </tr>
            </tbody>
          </table>
        </div>
        <div class="jl-userfile__actions">
          <UiButton :busy="applying" :disabled="pending.rows.length === 0" @click="apply">{{ t("userSettings.apply") }}</UiButton>
          <UiButton variant="ghost" :disabled="applying" @click="cancel">{{ t("common.cancel") }}</UiButton>
        </div>
      </section>
    </div>
  </section>
</template>

<style scoped>
.jl-userfile h3 {
  margin: 0;
  font-size: var(--jl-font-size-md);
}

.jl-userfile__muted {
  margin: 0;
  color: var(--jl-color-text-muted);
  font-size: var(--jl-font-size-sm);
}

.jl-userfile__strong {
  font-weight: 600;
}

.jl-userfile__actions {
  display: flex;
  flex-wrap: wrap;
  align-items: end;
  gap: var(--jl-space-3);
}

.jl-userfile__file {
  display: inline-grid;
  gap: var(--jl-space-1);
  font-weight: 600;
}

.jl-userfile__file input {
  min-height: var(--jl-touch-target);
}

.jl-userfile__result {
  display: grid;
  gap: var(--jl-space-3);
}

.jl-userfile__issues {
  margin: 0;
  padding-inline-start: var(--jl-space-6);
}

.jl-userfile__preview {
  display: grid;
  gap: var(--jl-space-3);
}

.jl-userfile__wrap {
  overflow-x: auto;
}

.jl-userfile__table {
  width: 100%;
  border-collapse: collapse;
  font-size: var(--jl-font-size-sm);
}

.jl-userfile__table th,
.jl-userfile__table td {
  padding: var(--jl-space-2) var(--jl-space-3);
  border-bottom: 1px solid var(--jl-color-border);
  text-align: start;
  vertical-align: top;
}
</style>
