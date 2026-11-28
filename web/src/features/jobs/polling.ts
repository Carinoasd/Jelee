import { readonly, shallowRef, type Ref } from "vue";

/**
 * Bounded automatic refresh (G13.3). A page that watches running work must
 * not load the server forever: the poller
 * - refreshes every activeMs while the last answer had active work and every
 *   idleMs otherwise;
 * - pauses while the page is hidden (no request at all) and refreshes once
 *   when it becomes visible again;
 * - stops after maxRounds automatic refreshes in a row ("limit"), so an
 *   unattended tab goes quiet; resume() starts a new series;
 * - backs off after a failed refresh (activeMs doubled per failure, at
 *   most maxBackoffMs) and gives up after maxFailures failures in a row
 *   ("failed"): with the defaults 10 s, then 20 s, and the third failure
 *   stops.
 * At most one refresh is in flight; the timer is armed only after it ends.
 */
export type PollerStatus = "running" | "paused" | "limit" | "failed" | "off";

/** What a refresh found: active work polls at the fast rate. */
export type PollOutcome = "active" | "idle";

export interface VisibilitySource {
  readonly visibilityState: DocumentVisibilityState;
  addEventListener(type: "visibilitychange", listener: () => void): void;
  removeEventListener(type: "visibilitychange", listener: () => void): void;
}

export interface PollerOptions {
  /** One refresh; rejects when it failed. */
  readonly tick: () => Promise<PollOutcome>;
  readonly activeMs?: number;
  readonly idleMs?: number;
  readonly maxRounds?: number;
  readonly maxFailures?: number;
  readonly maxBackoffMs?: number;
  readonly visibility?: VisibilitySource;
}

export interface Poller {
  readonly status: Readonly<Ref<PollerStatus>>;
  /** Milliseconds until the next automatic refresh while running. */
  readonly interval: Readonly<Ref<number>>;
  /** Starts automatic refresh; outcome is what the page shows now. */
  start(outcome: PollOutcome): void;
  /** Starts a new series after "limit" or "failed" (or "off"), refreshing at once. */
  resume(): void;
  /** Stops for good and removes the visibility listener; later start() and resume() do nothing. */
  dispose(): void;
}

export const pollDefaults = { activeMs: 5_000, idleMs: 30_000, maxRounds: 120, maxFailures: 3, maxBackoffMs: 60_000 } as const;

export function createPoller(options: PollerOptions): Poller {
  const activeMs = options.activeMs ?? pollDefaults.activeMs;
  const idleMs = options.idleMs ?? pollDefaults.idleMs;
  const maxRounds = options.maxRounds ?? pollDefaults.maxRounds;
  const maxFailures = options.maxFailures ?? pollDefaults.maxFailures;
  const maxBackoffMs = options.maxBackoffMs ?? pollDefaults.maxBackoffMs;
  const visibility = options.visibility ?? (typeof document === "undefined" ? undefined : document);

  const status = shallowRef<PollerStatus>("off");
  const interval = shallowRef(activeMs);
  let timer: ReturnType<typeof setTimeout> | undefined;
  let rounds = 0;
  let failures = 0;
  let inFlight = false;
  let listening = false;
  // Once disposed the poller stays off: a start() that comes late (after an
  // awaited first load, when the page has already gone) does nothing.
  let disposed = false;

  const currentStatus = (): PollerStatus => status.value;
  const hidden = () => visibility?.visibilityState === "hidden";

  function clear(): void {
    if (timer !== undefined) {
      clearTimeout(timer);
      timer = undefined;
    }
  }

  function arm(ms: number): void {
    clear();
    interval.value = ms;
    timer = setTimeout(() => {
      timer = undefined;
      void round();
    }, ms);
  }

  async function round(): Promise<void> {
    if (status.value !== "running" || inFlight) {
      return;
    }
    if (hidden()) {
      status.value = "paused";
      return;
    }
    if (rounds >= maxRounds) {
      status.value = "limit";
      return;
    }
    rounds++;
    inFlight = true;
    let next: number;
    try {
      next = (await options.tick()) === "active" ? activeMs : idleMs;
      failures = 0;
    } catch {
      failures++;
      next = Math.min(activeMs * 2 ** failures, maxBackoffMs);
    } finally {
      inFlight = false;
    }
    // dispose() or the page going hidden may have happened during the refresh.
    if (currentStatus() !== "running") {
      return;
    }
    if (failures >= maxFailures) {
      status.value = "failed";
      return;
    }
    arm(next);
  }

  function onVisibility(): void {
    if (disposed) {
      return;
    }
    if (hidden()) {
      clear();
      if (status.value === "running") {
        status.value = "paused";
      }
    } else if (status.value === "paused") {
      // The viewer is back: a fresh series, starting with a refresh now.
      status.value = "running";
      rounds = 0;
      void round();
    }
  }

  function listen(): void {
    if (!listening && visibility !== undefined) {
      visibility.addEventListener("visibilitychange", onVisibility);
      listening = true;
    }
  }

  return {
    status: readonly(status),
    interval: readonly(interval),
    start(outcome) {
      if (disposed) {
        return;
      }
      listen();
      rounds = 0;
      failures = 0;
      status.value = hidden() ? "paused" : "running";
      if (status.value === "running") {
        arm(outcome === "active" ? activeMs : idleMs);
      }
    },
    resume() {
      if (disposed) {
        return;
      }
      listen();
      clear();
      rounds = 0;
      failures = 0;
      status.value = hidden() ? "paused" : "running";
      void round();
    },
    dispose() {
      disposed = true;
      clear();
      status.value = "off";
      if (listening && visibility !== undefined) {
        visibility.removeEventListener("visibilitychange", onVisibility);
        listening = false;
      }
    },
  };
}
