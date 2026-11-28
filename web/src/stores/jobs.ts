import { defineStore } from "pinia";
import { computed, shallowRef } from "vue";
import { useApi } from "@/api";
import { ApiError, networkError } from "@/api/errors";
import { useRequest } from "@/api/requestState";
import {
  cancelJob,
  isActive,
  listJobs,
  listSchedules,
  retryJob,
  runSchedule,
  saveSchedule,
  toggledSchedule,
  type Job,
  type JobKind,
  type JobPage,
  type JobSchedule,
  type JobState,
} from "@/features/jobs/api";
import { resetOnUserChange } from "./userScoped";

/**
 * The administrator's jobs page (G13.1, G13.3): one page of retained jobs,
 * the schedules, and the actions on them. The server filters by state and
 * pages by cursor; kind and library narrow the page on screen (the list API
 * has no such filters). refresh() re-reads the current page and the
 * schedules without resetting the view, for the bounded poller.
 */
export const useJobsStore = defineStore("jobs", () => {
  const { client } = useApi();
  const state = shallowRef<JobState | "">("");
  const kind = shallowRef<JobKind | "">("");
  const library = shallowRef("");
  /** Cursors of the pages before the current one; the first page has none. */
  const history = shallowRef<readonly string[]>([]);
  const cursor = shallowRef("");
  const page = shallowRef<JobPage | null>(null);
  const schedules = shallowRef<readonly JobSchedule[]>([]);
  const schedulesError = shallowRef<ApiError | null>(null);
  /** The last refresh failed; the table keeps its previous rows. */
  const refreshError = shallowRef<ApiError | null>(null);
  const pending = shallowRef<ReadonlySet<string>>(new Set());

  // Loads (filter or page changes) and refreshes overlap: each request takes
  // a sequence number and the query it was sent for. An answer is applied
  // only while it still belongs to the query on screen and nothing newer has
  // been applied, so a late answer never overwrites a newer page.
  let issued = 0;
  let applied = 0;
  const queryKey = () => state.value + "|" + cursor.value;

  /** Reads the current page; null when a newer request or another query overtook this one. */
  async function fetchPage(): Promise<JobPage | null> {
    const sequence = ++issued;
    const key = queryKey();
    let loaded: JobPage;
    try {
      loaded = await listJobs(client, { cursor: cursor.value, state: state.value === "" ? undefined : state.value });
    } catch (error: unknown) {
      if (sequence < applied || key !== queryKey()) {
        return null;
      }
      throw error;
    }
    if (sequence < applied || key !== queryKey()) {
      return null;
    }
    applied = sequence;
    page.value = loaded;
    refreshError.value = null;
    return loaded;
  }

  const request = useRequest(async () => (await fetchPage()) ?? page.value);

  const jobs = computed<readonly Job[]>(() =>
    (page.value?.jobs ?? []).filter((job) => (kind.value === "" || job.kind === kind.value) && (library.value === "" || job.libraryId === library.value)),
  );
  const hasActive = computed(() => (page.value?.jobs ?? []).some(isActive));
  const nextCursor = computed(() => page.value?.pagination.nextCursor ?? "");

  let schedulesIssued = 0;
  let schedulesApplied = 0;

  async function loadSchedules(): Promise<void> {
    const sequence = ++schedulesIssued;
    try {
      const loaded = await listSchedules(client);
      if (sequence > schedulesApplied) {
        schedulesApplied = sequence;
        schedules.value = loaded;
        schedulesError.value = null;
      }
    } catch (error: unknown) {
      if (sequence > schedulesApplied) {
        schedulesError.value = error instanceof ApiError ? error : networkError(error);
      }
    }
  }

  /** Loads the current page and the schedules, showing the loading state. */
  async function load(): Promise<void> {
    await Promise.all([request.run(), loadSchedules()]);
  }

  /** Re-reads the current page in place; rejects when the jobs could not be read. */
  async function refresh(): Promise<void> {
    try {
      await fetchPage();
    } catch (error: unknown) {
      refreshError.value = error instanceof ApiError ? error : networkError(error);
      throw refreshError.value;
    } finally {
      await loadSchedules();
    }
  }

  async function setState(next: JobState | ""): Promise<void> {
    state.value = next;
    history.value = [];
    cursor.value = "";
    await request.run();
  }

  async function nextPage(): Promise<void> {
    if (nextCursor.value === "") {
      return;
    }
    history.value = [...history.value, cursor.value];
    cursor.value = nextCursor.value;
    await request.run();
  }

  async function previousPage(): Promise<void> {
    if (history.value.length === 0) {
      return;
    }
    cursor.value = history.value.at(-1) ?? "";
    history.value = history.value.slice(0, -1);
    await request.run();
  }

  function replace(job: Job): void {
    if (page.value !== null) {
      page.value = { ...page.value, jobs: page.value.jobs.map((entry) => (entry.id === job.id ? job : entry)) };
    }
  }

  async function guarded<T>(id: string, action: () => Promise<T>): Promise<T> {
    pending.value = new Set([...pending.value, id]);
    try {
      return await action();
    } finally {
      const next = new Set(pending.value);
      next.delete(id);
      pending.value = next;
    }
  }

  async function cancel(id: string): Promise<Job> {
    return guarded(id, async () => {
      const job = await cancelJob(client, id);
      replace(job);
      return job;
    });
  }

  /** Retries with one key per attempt; the new job appears with the next refresh of its page. */
  async function retry(id: string): Promise<Job> {
    return guarded(id, async () => {
      const job = await retryJob(client, id, crypto.randomUUID());
      await refresh().catch(() => undefined);
      return job;
    });
  }

  async function runNow(schedule: JobSchedule): Promise<Job> {
    return guarded(schedule.id, async () => {
      const job = await runSchedule(client, schedule.id, crypto.randomUUID());
      await refresh().catch(() => undefined);
      return job;
    });
  }

  async function setEnabled(schedule: JobSchedule, enabled: boolean): Promise<void> {
    await guarded(schedule.id, async () => {
      try {
        const saved = await saveSchedule(client, schedule.id, toggledSchedule(schedule, enabled));
        schedules.value = schedules.value.map((entry) => (entry.id === saved.id ? saved : entry));
      } catch (error: unknown) {
        // A stale revision: show the stored schedule before the next try.
        await loadSchedules();
        throw error;
      }
    });
  }

  function reset(): void {
    state.value = "";
    kind.value = "";
    library.value = "";
    history.value = [];
    cursor.value = "";
    page.value = null;
    // Answers still on their way belong to the previous user.
    applied = ++issued;
    schedulesApplied = ++schedulesIssued;
    schedules.value = [];
    schedulesError.value = null;
    refreshError.value = null;
    request.reset();
  }

  resetOnUserChange(reset);

  return {
    state,
    kind,
    library,
    history,
    page,
    jobs,
    schedules,
    schedulesError,
    refreshError,
    pending,
    hasActive,
    nextCursor,
    request: request.state,
    load,
    refresh,
    setState,
    nextPage,
    previousPage,
    cancel,
    retry,
    runNow,
    setEnabled,
    reset,
  };
});
