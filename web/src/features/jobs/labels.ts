import type { ApiError } from "@/api/errors";
import { errorMessageKey } from "@/features/errors/messages";
import type { EtaBasis, JobKind, JobProgress, JobSchedule, JobState, ScheduleError } from "./api";

// Catalog keys of the jobs page (lazy namespace "jobs").

export const kindKey: Readonly<Record<JobKind, string>> = {
  inventory_scan: "jobs.kinds.inventory_scan",
  catalog_import: "jobs.kinds.catalog_import",
  catalog_sync: "jobs.kinds.catalog_sync",
  consistency_check: "jobs.kinds.consistency_check",
  nfo_apply: "jobs.kinds.nfo_apply",
  nfo_export: "jobs.kinds.nfo_export",
  image_refresh: "jobs.kinds.image_refresh",
  metadata_refresh: "jobs.kinds.metadata_refresh",
  subtitle_cache_cleanup: "jobs.kinds.subtitle_cache_cleanup",
  backup_reminder: "jobs.kinds.backup_reminder",
  external_metadata_removal: "jobs.kinds.external_metadata_removal",
};

export const stateKey: Readonly<Record<JobState, string>> = {
  queued: "jobs.states.queued",
  running: "jobs.states.running",
  succeeded: "jobs.states.succeeded",
  failed: "jobs.states.failed",
  cancelled: "jobs.states.cancelled",
};

export const stateTone: Readonly<Record<JobState, "neutral" | "accent" | "danger">> = {
  queued: "neutral",
  running: "accent",
  succeeded: "neutral",
  failed: "danger",
  cancelled: "neutral",
};

/** Why the server gives or withholds an ETA. */
export const etaBasisKey: Readonly<Record<EtaBasis, string>> = {
  throughput: "jobs.eta.throughput",
  total_unknown: "jobs.eta.total_unknown",
  insufficient_samples: "jobs.eta.insufficient_samples",
  not_started: "jobs.eta.not_started",
  paused: "jobs.eta.paused",
  cancelling: "jobs.eta.cancelling",
  stalled: "jobs.eta.stalled",
  total_reached: "jobs.eta.total_reached",
  too_slow: "jobs.eta.too_slow",
  finished: "jobs.eta.finished",
};

export const scheduleErrorKey: Readonly<Record<ScheduleError, string>> = {
  admission_unavailable: "jobs.schedules.errors.admission_unavailable",
  kind_unavailable: "jobs.schedules.errors.kind_unavailable",
  owner_unavailable: "jobs.schedules.errors.owner_unavailable",
};

/** Splits seconds into whole days, hours, minutes and seconds for an ETA. */
export function etaParts(seconds: number): { days: number; hours: number; minutes: number; seconds: number } {
  const safe = Number.isFinite(seconds) && seconds > 0 ? Math.round(seconds) : 0;
  return {
    days: Math.floor(safe / 86_400),
    hours: Math.floor((safe % 86_400) / 3_600),
    minutes: Math.floor((safe % 3_600) / 60),
    seconds: safe % 60,
  };
}

/**
 * The ETA as a catalog key and its parameters: the two largest units, so a
 * long job reads "2 d 3 h" and a short one "4 min 10 s".
 */
export function etaMessage(progress: JobProgress): { key: string; params: Record<string, number> } {
  if (progress.etaBasis !== "throughput" || progress.etaSeconds === null) {
    return { key: etaBasisKey[progress.etaBasis], params: {} };
  }
  const parts = etaParts(progress.etaSeconds);
  if (parts.days > 0) {
    return { key: "jobs.eta.days", params: { days: parts.days, hours: parts.hours } };
  }
  if (parts.hours > 0) {
    return { key: "jobs.eta.hours", params: { hours: parts.hours, minutes: parts.minutes } };
  }
  if (parts.minutes > 0) {
    return { key: "jobs.eta.minutes", params: { minutes: parts.minutes, seconds: parts.seconds } };
  }
  return { key: "jobs.eta.seconds", params: { seconds: parts.seconds } };
}

/** How a schedule's timing reads; the cron text itself is shown as code. */
export function timingMessage(schedule: JobSchedule): { key: string; params: Record<string, string | number> } {
  const timing = schedule.timing;
  switch (timing.mode) {
    case "interval": {
      const minutes = Math.round(timing.intervalSeconds / 60);
      return minutes >= 60 && minutes % 60 === 0
        ? { key: "jobs.schedules.timing.hours", params: { hours: minutes / 60 } }
        : { key: "jobs.schedules.timing.minutes", params: { minutes } };
    }
    case "cron":
      return { key: "jobs.schedules.timing.cron", params: { cron: timing.cron, zone: timing.timezone } };
    case "once":
      return { key: "jobs.schedules.timing.once", params: {} };
  }
}

/** Error codes the jobs routes add to the shared ones. */
export function jobErrorKey(error: ApiError): string {
  switch (error.code) {
    case "job_busy":
      return "jobs.errors.busy";
    case "job_queue_full":
      return "jobs.errors.queueFull";
    case "probe_disabled":
    case "probe_runtime_unavailable":
    case "scan_unavailable":
    case "nfo_reader_unavailable":
    case "ignore_unavailable":
    case "metadata_unavailable":
    case "image_unavailable":
    case "subtitle_cache_unavailable":
      return "jobs.errors.unavailable";
    case "schedule_kind_not_allowed":
      return "jobs.errors.kindNotAllowed";
    default:
      return errorMessageKey(error);
  }
}
