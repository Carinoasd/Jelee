<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted } from "vue";
import { useI18n } from "vue-i18n";
import { ApiError, networkError } from "@/api/errors";
import RequestStatus from "@/components/ui/RequestStatus.vue";
import UiAlert from "@/components/ui/UiAlert.vue";
import UiBadge from "@/components/ui/UiBadge.vue";
import UiButton from "@/components/ui/UiButton.vue";
import UiConfirmButton from "@/components/ui/UiConfirmButton.vue";
import UiSelectField from "@/components/ui/UiSelectField.vue";
import UiSkeleton from "@/components/ui/UiSkeleton.vue";
import { formatDateTime, formatNumber } from "@/i18n/format";
import { useJobsStore } from "@/stores/jobs";
import { useLibrariesStore } from "@/stores/libraries";
import { useToastStore } from "@/stores/toasts";
import { canCancel, canRetry, jobKinds, jobStates, type Job, type JobKind, type JobState } from "./api";
import JobSchedulesPanel from "./JobSchedulesPanel.vue";
import { etaMessage, jobErrorKey, kindKey, stateKey, stateTone } from "./labels";
import { createPoller } from "./polling";

// Administrator jobs page (G13.1, G13.3). The list refreshes on its own,
// within bounds (features/jobs/polling.ts): fast while work is queued or
// running, slowly otherwise, never while the page is hidden, and not past a
// fixed number of rounds without the viewer asking for more.
const { t, locale } = useI18n();
const store = useJobsStore();
const libraries = useLibrariesStore();
const toasts = useToastStore();

const poller = createPoller({
  tick: async () => {
    await store.refresh();
    return store.hasActive ? "active" : "idle";
  },
});

onMounted(async () => {
  void libraries.ensureAll();
  await store.load();
  // A page left while the first load was pending was disposed already;
  // start() then does nothing.
  poller.start(store.hasActive ? "active" : "idle");
});
onBeforeUnmount(() => {
  poller.dispose();
});

const stateOptions = computed(() => [{ value: "", label: t("jobs.filters.all") }, ...jobStates.map((value) => ({ value, label: t(stateKey[value]) }))]);
const kindOptions = computed(() => [{ value: "", label: t("jobs.filters.all") }, ...jobKinds.map((value) => ({ value, label: t(kindKey[value]) }))]);
const libraryOptions = computed(() => [
  { value: "", label: t("jobs.filters.all") },
  ...libraries.libraries.map((library) => ({ value: library.id, label: library.name })),
]);

const stateFilter = computed({
  get: () => store.state,
  set: (value: string) => {
    void store.setState((jobStates as readonly string[]).includes(value) ? (value as JobState) : "");
  },
});
const kindFilter = computed({
  get: () => store.kind,
  set: (value: string) => {
    store.kind = (jobKinds as readonly string[]).includes(value) ? (value as JobKind) : "";
  },
});
const libraryFilter = computed({
  get: () => store.library,
  set: (value: string) => {
    store.library = value;
  },
});

function libraryName(id: string): string {
  return libraries.find(id)?.name ?? t("jobs.unknownLibrary");
}

const refreshText = computed(() => {
  switch (poller.status.value) {
    case "running":
      return t("jobs.refresh.running", { seconds: Math.round(poller.interval.value / 1000) });
    case "paused":
      return t("jobs.refresh.paused");
    case "limit":
      return t("jobs.refresh.limit");
    case "failed":
      return t("jobs.refresh.failed");
    case "off":
      return t("jobs.refresh.off");
  }
});
const canResume = computed(() => poller.status.value === "limit" || poller.status.value === "failed");

function failed(error: unknown): void {
  toasts.push(jobErrorKey(error instanceof ApiError ? error : networkError(error)), "danger");
}

/**
 * A manual refresh is the poller's next round, so it sends one request and
 * starts a new automatic series; a failure shows in the alert above the
 * table and backs off like any other round.
 */
function refreshNow(): void {
  poller.resume();
}

async function cancel(job: Job): Promise<void> {
  try {
    await store.cancel(job.id);
    toasts.push("jobs.actions.cancelled", "success");
  } catch (error: unknown) {
    failed(error);
  }
}

async function retry(job: Job): Promise<void> {
  try {
    await store.retry(job.id);
    toasts.push("jobs.actions.retried", "success");
  } catch (error: unknown) {
    failed(error);
  }
}

function progressText(job: Job): string {
  const progress = job.progress;
  if (progress === undefined) {
    return t("jobs.progress.counts", { files: formatNumber(job.files, locale.value), skipped: formatNumber(job.skipped, locale.value) });
  }
  if (progress.total === null) {
    return t("jobs.progress.doneOnly", { done: formatNumber(progress.done, locale.value) });
  }
  return t("jobs.progress.doneOfTotal", { done: formatNumber(progress.done, locale.value), total: formatNumber(progress.total, locale.value) });
}

function etaText(job: Job): string {
  if (job.progress === undefined) {
    return "";
  }
  const message = etaMessage(job.progress);
  return t(message.key, message.params);
}
</script>

<template>
  <section class="jl-jobs" aria-labelledby="jobs-title">
    <h1 id="jobs-title" tabindex="-1">{{ t("jobs.title") }}</h1>
    <p class="jl-jobs__muted">{{ t("jobs.intro") }}</p>

    <div class="jl-jobs__bar">
      <UiSelectField v-model="stateFilter" :label="t('jobs.filters.state')" :options="stateOptions" />
      <UiSelectField v-model="kindFilter" :label="t('jobs.filters.kind')" :options="kindOptions" :hint="t('jobs.filters.pageOnly')" />
      <UiSelectField v-model="libraryFilter" :label="t('jobs.filters.library')" :options="libraryOptions" :hint="t('jobs.filters.pageOnly')" />
    </div>
    <div class="jl-jobs__bar">
      <p class="jl-jobs__muted" role="status" data-testid="refresh-status">{{ refreshText }}</p>
      <UiButton variant="secondary" @click="refreshNow">{{ canResume ? t("jobs.refresh.resume") : t("jobs.refresh.now") }}</UiButton>
    </div>
    <UiAlert v-if="store.refreshError" tone="danger">{{ t(jobErrorKey(store.refreshError)) }}</UiAlert>

    <RequestStatus :state="store.request" @retry="store.load">
      <template #loading>
        <UiSkeleton v-for="n in 3" :key="n" shape="block" />
      </template>
      <template #default>
        <p v-if="store.jobs.length === 0" class="jl-jobs__muted">{{ t("jobs.empty") }}</p>
        <div v-else class="jl-jobs__table-wrap">
          <table class="jl-jobs__table">
            <caption class="jl-visually-hidden">{{ t("jobs.title") }}</caption>
            <thead>
              <tr>
                <th scope="col">{{ t("jobs.columns.kind") }}</th>
                <th scope="col">{{ t("jobs.columns.state") }}</th>
                <th scope="col">{{ t("jobs.columns.library") }}</th>
                <th scope="col">{{ t("jobs.columns.progress") }}</th>
                <th scope="col">{{ t("jobs.columns.error") }}</th>
                <th scope="col">{{ t("jobs.columns.created") }}</th>
                <th scope="col">{{ t("common.actions") }}</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="job in store.jobs" :key="job.id" :data-job="job.id">
                <th :id="`job-${job.id}`" scope="row">
                  {{ t(kindKey[job.kind]) }}
                  <br />
                  <span class="jl-jobs__muted">{{ job.priority === "background" ? t("jobs.priority.background") : t("jobs.priority.manual") }}</span>
                </th>
                <td>
                  <UiBadge :tone="stateTone[job.state]">{{ t(stateKey[job.state]) }}</UiBadge>
                  <span v-if="job.cancelRequested && job.state === 'running'" class="jl-jobs__muted"> {{ t("jobs.cancelRequested") }}</span>
                  <span v-if="job.reviewRequired" class="jl-jobs__muted"> {{ t("jobs.reviewRequired") }}</span>
                </td>
                <td>{{ libraryName(job.libraryId) }}</td>
                <td>
                  <span>{{ progressText(job) }}</span>
                  <template v-if="job.progress?.percent !== null && job.progress?.percent !== undefined">
                    <progress class="jl-jobs__bar-meter" max="100" :value="job.progress.percent" :aria-label="t('jobs.progress.percentLabel')">
                      {{ job.progress.percent }}
                    </progress>
                    <span>{{ t("jobs.progress.percent", { percent: job.progress.percent }) }}</span>
                  </template>
                  <br />
                  <span class="jl-jobs__muted" data-testid="eta">{{ etaText(job) }}</span>
                </td>
                <td>
                  <code v-if="job.errorCode">{{ job.errorCode }}</code>
                  <span v-else class="jl-jobs__muted">{{ t("jobs.noError") }}</span>
                </td>
                <td>{{ formatDateTime(job.createdAt, locale) }}</td>
                <td>
                  <div class="jl-jobs__actions">
                    <UiConfirmButton
                      v-if="canCancel(job)"
                      variant="secondary"
                      :label="t('jobs.actions.cancel')"
                      :confirm-label="t('jobs.actions.cancelConfirm')"
                      :prompt="t('jobs.actions.cancelPrompt')"
                      :busy="store.pending.has(job.id)"
                      :describedby="`job-${job.id}`"
                      @confirm="cancel(job)"
                    />
                    <UiButton v-if="canRetry(job)" variant="secondary" :busy="store.pending.has(job.id)" :aria-describedby="`job-${job.id}`" @click="retry(job)">
                      {{ t("jobs.actions.retry") }}
                    </UiButton>
                  </div>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
        <nav class="jl-jobs__bar" :aria-label="t('jobs.pager')">
          <UiButton variant="secondary" :disabled="store.history.length === 0" @click="store.previousPage">{{ t("jobs.previous") }}</UiButton>
          <UiButton variant="secondary" :disabled="store.nextCursor === ''" @click="store.nextPage">{{ t("jobs.next") }}</UiButton>
        </nav>
      </template>
    </RequestStatus>

    <JobSchedulesPanel />

    <section class="jl-jobs__card" aria-labelledby="jobs-background">
      <h2 id="jobs-background">{{ t("jobs.background.title") }}</h2>
      <p class="jl-jobs__muted">{{ t("jobs.background.body") }}</p>
    </section>
  </section>
</template>

<style scoped>
.jl-jobs {
  display: grid;
  gap: var(--jl-space-4);
  min-width: 0;
}

.jl-jobs h1 {
  margin: 0;
}

.jl-jobs__muted {
  margin: 0;
  color: var(--jl-color-text-muted);
  font-size: var(--jl-font-size-sm);
}

.jl-jobs__bar {
  display: flex;
  flex-wrap: wrap;
  align-items: end;
  gap: var(--jl-space-3);
}

.jl-jobs__table-wrap {
  overflow-x: auto;
}

.jl-jobs__table {
  width: 100%;
  border-collapse: collapse;
  font-size: var(--jl-font-size-sm);
}

.jl-jobs__table th,
.jl-jobs__table td {
  padding: var(--jl-space-2) var(--jl-space-3);
  border-bottom: 1px solid var(--jl-color-border);
  text-align: start;
  vertical-align: top;
}

.jl-jobs__bar-meter {
  display: block;
  width: 100%;
  min-width: 96px;
}

.jl-jobs__actions {
  display: flex;
  flex-wrap: wrap;
  gap: var(--jl-space-2);
}

.jl-jobs__card {
  display: grid;
  gap: var(--jl-space-3);
  padding: var(--jl-space-6);
  border: 1px solid var(--jl-color-border);
  border-radius: var(--jl-radius-md);
  background: var(--jl-color-surface);
}

.jl-jobs__card h2 {
  margin: 0;
  font-size: var(--jl-font-size-lg);
}
</style>
