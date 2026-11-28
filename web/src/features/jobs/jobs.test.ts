import { flushPromises, type VueWrapper } from "@vue/test-utils";
import { afterEach, describe, expect, it, vi } from "vitest";
import en from "@/i18n/en-US/jobs.json";
import { button, toastKeys } from "@/test/adminViews";
import { mountView, unmountAll } from "@/test/mountView";
import { useJobsStore } from "@/stores/jobs";
import { adminUser, apiError, createRouteFetch, data, expectNoPlaybackMarkup, type RouteFetch } from "@/test/routeFetch";
import type { Job, JobSchedule } from "./api";
import { etaMessage, etaParts, timingMessage } from "./labels";
import { createPoller, type PollOutcome, type VisibilitySource } from "./polling";

const text = en.jobs;
const libraryId = "00000000-0000-4000-8000-00000000c001";
const otherLibrary = "00000000-0000-4000-8000-00000000c002";

function job(n: number, overrides: Partial<Job> = {}): Job {
  return {
    id: `00000000-0000-4000-8000-0000000d${String(n).padStart(4, "0")}`,
    libraryId,
    kind: "inventory_scan",
    state: "succeeded",
    priority: "manual",
    attempts: 1,
    cancelRequested: false,
    files: 10,
    directories: 2,
    skipped: 0,
    bytes: 100,
    missing: 0,
    reviewRequired: false,
    createdAt: "2026-11-01T00:00:00Z",
    progress: { done: 10, total: 10, totalKnownAt: "2026-11-01T00:00:00Z", percent: 100, etaSeconds: null, etaBasis: "finished" },
    ...overrides,
  };
}

const running = job(1, {
  kind: "metadata_refresh",
  state: "running",
  progress: { done: 40, total: 100, totalKnownAt: "2026-11-01T00:00:00Z", percent: 40, etaSeconds: 3_725, etaBasis: "throughput" },
});
const failed = job(2, { state: "failed", errorCode: "scan_root_unavailable", libraryId: otherLibrary });
const done = job(3);

const schedule: JobSchedule = {
  id: "00000000-0000-4000-8000-00000000e001",
  kind: "inventory_scan",
  libraryId,
  revision: 3,
  enabled: true,
  timing: { mode: "interval", intervalSeconds: 7_200, cron: "", timezone: "UTC" },
  window: { start: "01:00", end: "05:00" },
  params: { nfo: true },
  nextDue: "2026-11-02T01:00:00Z",
  lastError: "admission_unavailable",
  createdAt: "2026-10-01T00:00:00Z",
  updatedAt: "2026-10-01T00:00:00Z",
};

function routes(jobs: Job[] = [running, failed, done]): RouteFetch {
  return createRouteFetch()
    .on("GET", "/api/v1/system", () => data({ name: "Jelee", devMode: false }))
    .on("GET", "/api/v1/libraries", () =>
      data({
        libraries: [
          { id: libraryId, name: "Movies", roots: 1 },
          { id: otherLibrary, name: "Shows", roots: 1 },
        ],
        pagination: { limit: 50, nextCursor: "" },
      }),
    )
    .on("GET", "/api/v1/jobs", ({ url }) => {
      const state = url.searchParams.get("state");
      return data({ jobs: jobs.filter((entry) => state === null || entry.state === state), pagination: { limit: 50, nextCursor: "" } });
    })
    .on("GET", "/api/v1/schedules", () => data({ schedules: [schedule] }));
}

function rows(wrapper: VueWrapper): string[] {
  return wrapper.findAll("tr[data-job]").map((row) => row.attributes("data-job") ?? "");
}

function select(wrapper: VueWrapper, label: string) {
  const element = wrapper.findAll("label").find((candidate) => candidate.text() === label);
  return wrapper.find<HTMLSelectElement>(`[id="${element?.attributes("for") ?? ""}"]`);
}

class FakeVisibility implements VisibilitySource {
  visibilityState: DocumentVisibilityState = "visible";
  readonly listeners = new Set<() => void>();
  addEventListener(_type: "visibilitychange", listener: () => void): void {
    this.listeners.add(listener);
  }
  removeEventListener(_type: "visibilitychange", listener: () => void): void {
    this.listeners.delete(listener);
  }
  set(state: DocumentVisibilityState): void {
    this.visibilityState = state;
    for (const listener of this.listeners) {
      listener();
    }
  }
}

afterEach(() => {
  unmountAll();
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe("bounded poller", () => {
  function setup(outcomes: (PollOutcome | Error)[], options: { maxRounds?: number } = {}) {
    vi.useFakeTimers();
    const visibility = new FakeVisibility();
    let calls = 0;
    const tick = vi.fn(() => {
      const outcome = outcomes[Math.min(calls, outcomes.length - 1)] ?? "idle";
      calls++;
      return outcome instanceof Error ? Promise.reject(outcome) : Promise.resolve(outcome);
    });
    const poller = createPoller({ tick, activeMs: 1_000, idleMs: 10_000, maxRounds: options.maxRounds ?? 100, maxFailures: 3, maxBackoffMs: 8_000, visibility });
    return { poller, tick, visibility };
  }

  it("polls fast while work is active and slowly once it is idle", async () => {
    const { poller, tick } = setup(["active", "idle"]);
    poller.start("active");
    expect(poller.status.value).toBe("running");
    await vi.advanceTimersByTimeAsync(999);
    expect(tick).toHaveBeenCalledTimes(0);
    await vi.advanceTimersByTimeAsync(1);
    expect(tick).toHaveBeenCalledTimes(1);
    await vi.advanceTimersByTimeAsync(1_000);
    expect(tick).toHaveBeenCalledTimes(2);
    expect(poller.interval.value).toBe(10_000);
    await vi.advanceTimersByTimeAsync(9_999);
    expect(tick).toHaveBeenCalledTimes(2);
    await vi.advanceTimersByTimeAsync(1);
    expect(tick).toHaveBeenCalledTimes(3);
    poller.dispose();
  });

  it("sends nothing while the page is hidden and refreshes once it is visible again", async () => {
    const { poller, tick, visibility } = setup(["active"]);
    poller.start("active");
    visibility.set("hidden");
    expect(poller.status.value).toBe("paused");
    await vi.advanceTimersByTimeAsync(60_000);
    expect(tick).not.toHaveBeenCalled();
    visibility.set("visible");
    expect(poller.status.value).toBe("running");
    await vi.advanceTimersByTimeAsync(0);
    expect(tick).toHaveBeenCalledTimes(1);
    await vi.advanceTimersByTimeAsync(1_000);
    expect(tick).toHaveBeenCalledTimes(2);
    poller.dispose();
    expect(visibility.listeners.size).toBe(0);
  });

  it("starts paused in a hidden page", () => {
    const { poller, visibility } = setup(["active"]);
    visibility.visibilityState = "hidden";
    poller.start("active");
    expect(poller.status.value).toBe("paused");
    poller.dispose();
  });

  it("stops after the round limit until resumed", async () => {
    const { poller, tick } = setup(["active"], { maxRounds: 3 });
    poller.start("active");
    await vi.advanceTimersByTimeAsync(10_000);
    expect(tick).toHaveBeenCalledTimes(3);
    expect(poller.status.value).toBe("limit");
    await vi.advanceTimersByTimeAsync(60_000);
    expect(tick).toHaveBeenCalledTimes(3);
    poller.resume();
    await vi.advanceTimersByTimeAsync(0);
    expect(tick).toHaveBeenCalledTimes(4);
    expect(poller.status.value).toBe("running");
    poller.dispose();
  });

  it("backs off after failures and gives up after three in a row", async () => {
    const failure = new Error("down");
    const { poller, tick } = setup([failure]);
    poller.start("active");
    await vi.advanceTimersByTimeAsync(1_000);
    expect(tick).toHaveBeenCalledTimes(1);
    expect(poller.interval.value).toBe(2_000);
    await vi.advanceTimersByTimeAsync(2_000);
    expect(tick).toHaveBeenCalledTimes(2);
    expect(poller.interval.value).toBe(4_000);
    await vi.advanceTimersByTimeAsync(4_000);
    expect(tick).toHaveBeenCalledTimes(3);
    expect(poller.status.value).toBe("failed");
    await vi.advanceTimersByTimeAsync(60_000);
    expect(tick).toHaveBeenCalledTimes(3);
    poller.dispose();
  });

  it("ignores start and resume after dispose", async () => {
    const { poller, tick, visibility } = setup(["active"]);
    poller.dispose();
    poller.start("active");
    poller.resume();
    expect(poller.status.value).toBe("off");
    expect(visibility.listeners.size).toBe(0);
    await vi.advanceTimersByTimeAsync(60_000);
    expect(tick).not.toHaveBeenCalled();
  });

  it("does nothing after dispose, even when a refresh was in flight", async () => {
    vi.useFakeTimers();
    let release: (value: PollOutcome) => void = () => undefined;
    const tick = vi.fn(() => new Promise<PollOutcome>((resolve) => (release = resolve)));
    const poller = createPoller({ tick, activeMs: 1_000, visibility: new FakeVisibility() });
    poller.start("active");
    await vi.advanceTimersByTimeAsync(1_000);
    poller.dispose();
    release("active");
    await vi.advanceTimersByTimeAsync(60_000);
    expect(tick).toHaveBeenCalledTimes(1);
    expect(poller.status.value).toBe("off");
  });
});

describe("job labels", () => {
  it("shows the two largest units of an ETA, or why there is none", () => {
    expect(etaParts(90_061)).toEqual({ days: 1, hours: 1, minutes: 1, seconds: 1 });
    expect(etaMessage(running.progress!)).toEqual({ key: "jobs.eta.hours", params: { hours: 1, minutes: 2 } });
    expect(etaMessage({ ...running.progress!, etaSeconds: 42 })).toEqual({ key: "jobs.eta.seconds", params: { seconds: 42 } });
    expect(etaMessage({ ...running.progress!, etaSeconds: null, etaBasis: "stalled" })).toEqual({ key: "jobs.eta.stalled", params: {} });
  });

  it("reads schedule timings", () => {
    expect(timingMessage(schedule)).toEqual({ key: "jobs.schedules.timing.hours", params: { hours: 2 } });
    expect(timingMessage({ ...schedule, timing: { ...schedule.timing, intervalSeconds: 900 } })).toEqual({ key: "jobs.schedules.timing.minutes", params: { minutes: 15 } });
    expect(timingMessage({ ...schedule, timing: { mode: "cron", intervalSeconds: 0, cron: "0 3 * * *", timezone: "Asia/Taipei" } }).params).toEqual({
      cron: "0 3 * * *",
      zone: "Asia/Taipei",
    });
  });
});

describe("jobs page", () => {
  it("lists jobs with kind, state, library, progress, ETA and error code", async () => {
    const server = routes();
    const { wrapper } = await mountView("/admin/jobs", { fetch: server.fetch, user: adminUser, csrf: "c" });
    expect(wrapper.find("h1").text()).toBe(text.title);
    expect(rows(wrapper)).toEqual([running.id, failed.id, done.id]);
    const first = wrapper.find(`tr[data-job="${running.id}"]`);
    expect(first.text()).toContain(text.kinds.metadata_refresh);
    expect(first.text()).toContain(text.states.running);
    expect(first.text()).toContain("Movies");
    expect(first.text()).toContain("40 of 100");
    expect(first.find("progress").attributes("value")).toBe("40");
    expect(first.find("[data-testid=eta]").text()).toBe("About 1 h 2 min left");
    const second = wrapper.find(`tr[data-job="${failed.id}"]`);
    expect(second.text()).toContain("Shows");
    expect(second.find("code").text()).toBe("scan_root_unavailable");
    // Cancel only where work is queued or running, retry only after failure or cancellation.
    expect(first.text()).toContain(text.actions.cancel);
    expect(first.text()).not.toContain(text.actions.retry);
    expect(second.text()).toContain(text.actions.retry);
    expect(wrapper.find(`tr[data-job="${done.id}"]`).findAll("button")).toHaveLength(0);
    expect(wrapper.text()).toContain(text.schedules.title);
    expect(wrapper.text()).toContain("Every 2 h");
    expect(wrapper.text()).toContain(text.schedules.errors.admission_unavailable);
    expect(wrapper.text()).toContain(text.background.title);
    expectNoPlaybackMarkup(wrapper.html());
  });

  it("filters by state on the server and by kind and library on the page", async () => {
    const server = routes();
    const { wrapper } = await mountView("/admin/jobs", { fetch: server.fetch, user: adminUser, csrf: "c" });
    await select(wrapper, text.filters.state).setValue("failed");
    await flushPromises();
    expect(server.calls("GET", "/api/v1/jobs").at(-1)?.url.searchParams.get("state")).toBe("failed");
    expect(rows(wrapper)).toEqual([failed.id]);
    await select(wrapper, text.filters.state).setValue("");
    await flushPromises();
    await select(wrapper, text.filters.kind).setValue("metadata_refresh");
    expect(rows(wrapper)).toEqual([running.id]);
    await select(wrapper, text.filters.kind).setValue("");
    await select(wrapper, text.filters.library).setValue(otherLibrary);
    expect(rows(wrapper)).toEqual([failed.id]);
    await select(wrapper, text.filters.kind).setValue("metadata_refresh");
    expect(wrapper.text()).toContain(text.empty);
  });

  it("pages forward and back by cursor", async () => {
    const server = routes().on("GET", "/api/v1/jobs", ({ url }) => {
      const cursor = url.searchParams.get("cursor");
      return cursor === null
        ? data({ jobs: [done], pagination: { limit: 50, nextCursor: done.id } })
        : data({ jobs: [failed], pagination: { limit: 50, nextCursor: "" } });
    });
    const { wrapper } = await mountView("/admin/jobs", { fetch: server.fetch, user: adminUser, csrf: "c" });
    expect(button(wrapper, text.previous).attributes("disabled")).toBeDefined();
    await button(wrapper, text.next).trigger("click");
    await flushPromises();
    expect(server.calls("GET", "/api/v1/jobs").at(-1)?.url.searchParams.get("cursor")).toBe(done.id);
    expect(rows(wrapper)).toEqual([failed.id]);
    expect(button(wrapper, text.next).attributes("disabled")).toBeDefined();
    await button(wrapper, text.previous).trigger("click");
    await flushPromises();
    expect(server.calls("GET", "/api/v1/jobs").at(-1)?.url.searchParams.has("cursor")).toBe(false);
    expect(rows(wrapper)).toEqual([done.id]);
  });

  it("cancels only after confirmation and retries with an idempotency key", async () => {
    const server = routes()
      .on("POST", "/api/v1/jobs/:id/cancel", () => data({ ...running, cancelRequested: true }))
      .on("POST", "/api/v1/jobs/:id/retry", () => data(job(9, { state: "queued" }), 202));
    const { wrapper } = await mountView("/admin/jobs", { fetch: server.fetch, user: adminUser, csrf: "c" });
    const first = () => wrapper.find(`tr[data-job="${running.id}"]`);
    await first().findAll("button").find((candidate) => candidate.text() === text.actions.cancel)!.trigger("click");
    expect(server.calls("POST", `/api/v1/jobs/${running.id}/cancel`)).toHaveLength(0);
    await first().findAll("button").find((candidate) => candidate.text() === text.actions.cancelConfirm)!.trigger("click");
    await flushPromises();
    expect(server.calls("POST", `/api/v1/jobs/${running.id}/cancel`)[0]?.body).toEqual({});
    expect(first().text()).toContain(text.cancelRequested);
    expect(toastKeys(wrapper)).toContain("jobs.actions.cancelled");

    await wrapper.find(`tr[data-job="${failed.id}"]`).findAll("button").find((candidate) => candidate.text() === text.actions.retry)!.trigger("click");
    await flushPromises();
    const retry = server.calls("POST", `/api/v1/jobs/${failed.id}/retry`)[0];
    expect(retry?.body).toEqual({});
    expect(retry?.headers.get("Idempotency-Key")).toMatch(/^[!-~]{1,128}$/);
    expect(toastKeys(wrapper)).toContain("jobs.actions.retried");
  });

  it("shows a localized message when the library is busy", async () => {
    const server = routes().on("POST", "/api/v1/jobs/:id/retry", () => apiError(409, "job_busy"));
    const { wrapper } = await mountView("/admin/jobs", { fetch: server.fetch, user: adminUser, csrf: "c" });
    await wrapper.find(`tr[data-job="${failed.id}"]`).findAll("button").find((candidate) => candidate.text() === text.actions.retry)!.trigger("click");
    await flushPromises();
    expect(toastKeys(wrapper)).toContain("jobs.errors.busy");
  });

  it("runs a schedule now and turns it off with its revision", async () => {
    const server = routes()
      .on("POST", "/api/v1/schedules/:id/run", () => data(job(8, { state: "queued" }), 202))
      .on("PUT", "/api/v1/schedules/:id", ({ body }) => data({ ...schedule, revision: 4, enabled: (body as { enabled: boolean }).enabled }));
    const { wrapper } = await mountView("/admin/jobs", { fetch: server.fetch, user: adminUser, csrf: "c" });
    await button(wrapper, text.schedules.runNow).trigger("click");
    await flushPromises();
    expect(server.calls("POST", `/api/v1/schedules/${schedule.id}/run`)[0]?.headers.get("Idempotency-Key")).not.toBeNull();
    await button(wrapper, text.schedules.disable).trigger("click");
    await flushPromises();
    expect(server.calls("PUT", `/api/v1/schedules/${schedule.id}`)[0]?.body).toEqual({
      kind: "inventory_scan",
      libraryId,
      expectedRevision: 3,
      enabled: false,
      timing: schedule.timing,
      window: schedule.window,
      params: schedule.params,
    });
    expect(button(wrapper, text.schedules.enable).exists()).toBe(true);
  });

  it("refreshes on its own while work runs, and stops while the page is hidden", async () => {
    vi.useFakeTimers();
    const server = routes();
    const { wrapper } = await mountView("/admin/jobs", { fetch: server.fetch, user: adminUser, csrf: "c" });
    const before = server.calls("GET", "/api/v1/jobs").length;
    expect(wrapper.find("[data-testid=refresh-status]").text()).toBe("Refreshing every 5 s");
    await vi.advanceTimersByTimeAsync(5_000);
    await flushPromises();
    expect(server.calls("GET", "/api/v1/jobs")).toHaveLength(before + 1);

    let state: DocumentVisibilityState = "hidden";
    vi.spyOn(document, "visibilityState", "get").mockImplementation(() => state);
    document.dispatchEvent(new Event("visibilitychange"));
    await flushPromises();
    expect(wrapper.find("[data-testid=refresh-status]").text()).toBe(text.refresh.paused);
    await vi.advanceTimersByTimeAsync(120_000);
    expect(server.calls("GET", "/api/v1/jobs")).toHaveLength(before + 1);

    state = "visible";
    document.dispatchEvent(new Event("visibilitychange"));
    await vi.advanceTimersByTimeAsync(0);
    await flushPromises();
    expect(server.calls("GET", "/api/v1/jobs")).toHaveLength(before + 2);

    // Leaving the page ends the refresh for good.
    unmountAll();
    await vi.advanceTimersByTimeAsync(120_000);
    expect(server.calls("GET", "/api/v1/jobs")).toHaveLength(before + 2);
  });

  it("stays quiet when the page is left before the first load answers", async () => {
    vi.useFakeTimers();
    let release: () => void = () => undefined;
    const server = routes();
    server.on("GET", "/api/v1/jobs", () => new Promise<Response>((resolve) => (release = () => { resolve(data({ jobs: [running], pagination: { limit: 50, nextCursor: "" } })); })));
    const listen = vi.spyOn(document, "addEventListener");
    const mounting = mountView("/admin/jobs", { fetch: server.fetch, user: adminUser, csrf: "c" });
    await vi.advanceTimersByTimeAsync(0);
    await mounting;
    unmountAll();
    release();
    await flushPromises();
    await vi.advanceTimersByTimeAsync(600_000);
    expect(server.calls("GET", "/api/v1/jobs")).toHaveLength(1);
    expect(listen.mock.calls.filter(([type]) => type === "visibilitychange")).toHaveLength(0);
  });

  it("sends one request for a manual refresh", async () => {
    const server = routes();
    const { wrapper } = await mountView("/admin/jobs", { fetch: server.fetch, user: adminUser, csrf: "c" });
    const before = server.calls("GET", "/api/v1/jobs").length;
    await button(wrapper, text.refresh.now).trigger("click");
    await flushPromises();
    expect(server.calls("GET", "/api/v1/jobs")).toHaveLength(before + 1);
  });

  describe("late answers", () => {
    /** GET /jobs answers held until the test releases them, keyed by their state filter. */
    function held() {
      const pending: { state: string; release: () => void }[] = [];
      const server = routes();
      let hold = false;
      server.on("GET", "/api/v1/jobs", ({ url }) => {
        const state = url.searchParams.get("state") ?? "";
        const list = [running, failed, done].filter((entry) => state === "" || entry.state === state);
        const answer = () => data({ jobs: list, pagination: { limit: 50, nextCursor: "" } });
        if (!hold) {
          return answer();
        }
        // A held answer for the unfiltered list differs from the first load, so a stale one would show.
        const late = () => (state === "" ? data({ jobs: [done], pagination: { limit: 50, nextCursor: "" } }) : answer());
        return new Promise<Response>((resolve) => pending.push({ state, release: () => { resolve(late()); } }));
      });
      return { server, pending, holdNext: () => (hold = true) };
    }

    async function settle(): Promise<void> {
      for (let i = 0; i < 3; i++) {
        await flushPromises();
      }
    }

    it("drops an old refresh that answers after the new filter's page", async () => {
      const { server, pending, holdNext } = held();
      const { wrapper, pinia } = await mountView("/admin/jobs", { fetch: server.fetch, user: adminUser, csrf: "c" });
      holdNext();
      const refreshing = useJobsStore(pinia).refresh().catch(() => undefined);
      await settle();
      await select(wrapper, text.filters.state).setValue("failed");
      await settle();
      pending.find((entry) => entry.state === "failed")!.release();
      await settle();
      expect(rows(wrapper)).toEqual([failed.id]);
      pending.find((entry) => entry.state === "")!.release();
      await refreshing;
      await settle();
      expect(rows(wrapper)).toEqual([failed.id]);
    });

    it("keeps the new filter's page when the old refresh answers first", async () => {
      const { server, pending, holdNext } = held();
      const { wrapper, pinia } = await mountView("/admin/jobs", { fetch: server.fetch, user: adminUser, csrf: "c" });
      holdNext();
      const refreshing = useJobsStore(pinia).refresh().catch(() => undefined);
      await settle();
      await select(wrapper, text.filters.state).setValue("failed");
      await settle();
      pending.find((entry) => entry.state === "")!.release();
      await refreshing;
      await settle();
      // The old answer ([done] only) is not applied while the new page is still loading.
      expect(useJobsStore(pinia).page).toMatchObject({ jobs: [running, failed, done] });
      pending.find((entry) => entry.state === "failed")!.release();
      await settle();
      expect(rows(wrapper)).toEqual([failed.id]);
    });
  });

  it("polls slowly when nothing is active", async () => {
    const server = routes([done]);
    const { wrapper } = await mountView("/admin/jobs", { fetch: server.fetch, user: adminUser, csrf: "c" });
    expect(wrapper.find("[data-testid=refresh-status]").text()).toBe("Refreshing every 30 s");
  });
});
