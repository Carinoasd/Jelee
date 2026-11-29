<script setup lang="ts">
import { useI18n } from "vue-i18n";
import { ApiError, networkError } from "@/api/errors";
import UiBadge from "@/components/ui/UiBadge.vue";
import UiButton from "@/components/ui/UiButton.vue";
import UiErrorState from "@/components/ui/UiErrorState.vue";
import { formatDateTime } from "@/i18n/format";
import { useJobsStore } from "@/stores/jobs";
import { useLibrariesStore } from "@/stores/libraries";
import { useToastStore } from "@/stores/toasts";
import type { JobSchedule } from "./api";
import { jobErrorKey, kindKey, scheduleErrorKey, timingMessage } from "./labels";

// Persisted schedules (job_schedules, G13.1): when each runs next, how the
// last occurrence went, run now, and switch on or off. Creating and editing
// schedules stays with the API and CLI (docs/job-schedules.md).
const { t, locale } = useI18n();
const store = useJobsStore();
const libraries = useLibrariesStore();
const toasts = useToastStore();

function failed(error: unknown): void {
  toasts.push(jobErrorKey(error instanceof ApiError ? error : networkError(error)), "danger");
}

function target(schedule: JobSchedule): string {
  if (schedule.libraryId === undefined) {
    return t("jobs.schedules.serverWide");
  }
  return libraries.find(schedule.libraryId)?.name ?? t("jobs.unknownLibrary");
}

function timing(schedule: JobSchedule): string {
  const message = timingMessage(schedule);
  if (schedule.timing.mode === "once") {
    return t(message.key, { at: formatDateTime(schedule.timing.runAt, locale.value) });
  }
  return t(message.key, message.params);
}

async function runNow(schedule: JobSchedule): Promise<void> {
  try {
    await store.runNow(schedule);
    toasts.push("jobs.schedules.queued", "success");
  } catch (error: unknown) {
    failed(error);
  }
}

async function toggle(schedule: JobSchedule): Promise<void> {
  try {
    await store.setEnabled(schedule, !schedule.enabled);
    toasts.push(schedule.enabled ? "jobs.schedules.disabled" : "jobs.schedules.enabled", "success");
  } catch (error: unknown) {
    failed(error);
  }
}
</script>

<template>
  <section class="jl-schedules" aria-labelledby="schedules-title">
    <h2 id="schedules-title">{{ t("jobs.schedules.title") }}</h2>
    <p class="jl-schedules__muted">{{ t("jobs.schedules.intro") }}</p>
    <UiErrorState v-if="store.schedulesError" :error="store.schedulesError" @retry="store.refresh().catch(() => undefined)" />
    <p v-else-if="store.schedules.length === 0" class="jl-schedules__muted">{{ t("jobs.schedules.empty") }}</p>
    <div v-else class="jl-schedules__wrap">
      <table class="jl-schedules__table">
        <caption class="jl-visually-hidden">{{ t("jobs.schedules.title") }}</caption>
        <thead>
          <tr>
            <th scope="col">{{ t("jobs.columns.kind") }}</th>
            <th scope="col">{{ t("jobs.columns.library") }}</th>
            <th scope="col">{{ t("jobs.schedules.columns.timing") }}</th>
            <th scope="col">{{ t("jobs.schedules.columns.next") }}</th>
            <th scope="col">{{ t("jobs.schedules.columns.last") }}</th>
            <th scope="col">{{ t("common.actions") }}</th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="schedule in store.schedules" :key="schedule.id">
            <th :id="`schedule-${schedule.id}`" scope="row">
              {{ t(kindKey[schedule.kind]) }}
              <br />
              <UiBadge :tone="schedule.enabled ? 'accent' : 'neutral'">{{ schedule.enabled ? t("jobs.schedules.on") : t("jobs.schedules.off") }}</UiBadge>
            </th>
            <td>{{ target(schedule) }}</td>
            <td>
              {{ timing(schedule) }}
              <template v-if="schedule.window.start !== ''">
                <br />
                <span class="jl-schedules__muted">{{ t("jobs.schedules.window", { start: schedule.window.start, end: schedule.window.end }) }}</span>
              </template>
            </td>
            <td>
              <span v-if="schedule.enabled && schedule.nextDue">{{ formatDateTime(schedule.nextDue, locale) }}</span>
              <span v-else class="jl-schedules__muted">{{ t("jobs.schedules.notDue") }}</span>
              <template v-if="schedule.retryAfter">
                <br />
                <span class="jl-schedules__muted">{{ t("jobs.schedules.retryAfter", { at: formatDateTime(schedule.retryAfter, locale) }) }}</span>
              </template>
            </td>
            <td>
              <span v-if="schedule.lastRunAt">{{ formatDateTime(schedule.lastRunAt, locale) }}</span>
              <span v-else class="jl-schedules__muted">{{ t("jobs.schedules.never") }}</span>
              <template v-if="schedule.lastError">
                <br />
                <span class="jl-schedules__error">{{ t(scheduleErrorKey[schedule.lastError]) }}</span>
              </template>
            </td>
            <td>
              <div class="jl-schedules__actions">
                <UiButton variant="secondary" :busy="store.pending.has(schedule.id)" :aria-describedby="`schedule-${schedule.id}`" @click="runNow(schedule)">
                  {{ t("jobs.schedules.runNow") }}
                </UiButton>
                <UiButton variant="ghost" :busy="store.pending.has(schedule.id)" :aria-describedby="`schedule-${schedule.id}`" @click="toggle(schedule)">
                  {{ schedule.enabled ? t("jobs.schedules.disable") : t("jobs.schedules.enable") }}
                </UiButton>
              </div>
            </td>
          </tr>
        </tbody>
      </table>
    </div>
  </section>
</template>

<style scoped>
.jl-schedules {
  display: grid;
  gap: var(--jl-space-3);
  min-width: 0;
}

.jl-schedules h2 {
  margin: 0;
  font-size: var(--jl-font-size-lg);
}

.jl-schedules__muted {
  margin: 0;
  color: var(--jl-color-text-muted);
  font-size: var(--jl-font-size-sm);
}

.jl-schedules__error {
  color: var(--jl-color-danger);
  font-size: var(--jl-font-size-sm);
}

.jl-schedules__wrap {
  overflow-x: auto;
}

.jl-schedules__table {
  width: 100%;
  border-collapse: collapse;
  font-size: var(--jl-font-size-sm);
}

.jl-schedules__table th,
.jl-schedules__table td {
  padding: var(--jl-space-2) var(--jl-space-3);
  border-bottom: 1px solid var(--jl-color-border);
  text-align: start;
  vertical-align: top;
}

.jl-schedules__actions {
  display: flex;
  flex-wrap: wrap;
  gap: var(--jl-space-2);
}
</style>
