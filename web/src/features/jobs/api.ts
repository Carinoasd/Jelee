import type { ApiClient } from "@/api/client";
import { call } from "@/api/call";
import type { components } from "@/api/schema";

// Persistent jobs and their schedules (G13.1, G13.3). Every route is
// administrator-only; the server checks the session and role again.

export type Job = components["schemas"]["Job"];
export type JobPage = components["schemas"]["JobPage"];
export type JobKind = Job["kind"];
export type JobState = Job["state"];
export type JobProgress = components["schemas"]["JobProgress"];
export type EtaBasis = JobProgress["etaBasis"];
export type JobSchedule = components["schemas"]["JobSchedule"];
export type JobScheduleInput = components["schemas"]["JobScheduleInput"];
export type ScheduleKind = JobSchedule["kind"];
export type ScheduleError = NonNullable<JobSchedule["lastError"]>;

export const jobPageSize = 50;

export const jobStates = ["queued", "running", "succeeded", "failed", "cancelled"] as const satisfies readonly JobState[];
export const jobKinds = [
  "inventory_scan",
  "catalog_import",
  "catalog_sync",
  "consistency_check",
  "nfo_apply",
  "nfo_export",
  "image_refresh",
  "metadata_refresh",
  "subtitle_cache_cleanup",
  "backup_reminder",
  "external_metadata_removal",
] as const satisfies readonly JobKind[];
export const etaBases = [
  "throughput",
  "total_unknown",
  "insufficient_samples",
  "not_started",
  "paused",
  "cancelling",
  "stalled",
  "total_reached",
  "too_slow",
  "finished",
] as const satisfies readonly EtaBasis[];
export const scheduleErrors = ["admission_unavailable", "kind_unavailable", "owner_unavailable"] as const satisfies readonly ScheduleError[];

/** One page of the retained jobs; the server filters by state only. */
export async function listJobs(client: ApiClient, options: { cursor?: string; state?: JobState }): Promise<JobPage> {
  const query: { limit: number; cursor?: string; state?: JobState } = { limit: jobPageSize };
  if (options.cursor !== undefined && options.cursor !== "") {
    query.cursor = options.cursor;
  }
  if (options.state !== undefined) {
    query.state = options.state;
  }
  return (await call(client.GET("/api/v1/jobs", { params: { query } }))).data;
}

/** Cancels a queued job at once; a running one finishes its current step first. */
export async function cancelJob(client: ApiClient, id: string): Promise<Job> {
  return (await call(client.POST("/api/v1/jobs/{id}/cancel", { params: { path: { id } }, body: {} }))).data;
}

/** Starts a new run of a failed or cancelled job; the key makes a resent request a replay. */
export async function retryJob(client: ApiClient, id: string, idempotencyKey: string): Promise<Job> {
  return (
    await call(client.POST("/api/v1/jobs/{id}/retry", { params: { path: { id }, header: { "Idempotency-Key": idempotencyKey } }, body: {} }))
  ).data;
}

export async function listSchedules(client: ApiClient): Promise<JobSchedule[]> {
  return (await call(client.GET("/api/v1/schedules", {}))).data.schedules;
}

/** Replaces a schedule; 409 conflict when revision is no longer current. */
export async function saveSchedule(client: ApiClient, id: string, body: JobScheduleInput): Promise<JobSchedule> {
  return (await call(client.PUT("/api/v1/schedules/{id}", { params: { path: { id } }, body }))).data;
}

/** Queues one occurrence now, as the signed-in administrator. */
export async function runSchedule(client: ApiClient, id: string, idempotencyKey: string): Promise<Job> {
  return (
    await call(client.POST("/api/v1/schedules/{id}/run", { params: { path: { id }, header: { "Idempotency-Key": idempotencyKey } }, body: {} }))
  ).data;
}

/** The replacement body of a schedule that only flips enabled. */
export function toggledSchedule(schedule: JobSchedule, enabled: boolean): JobScheduleInput {
  const input: JobScheduleInput = {
    kind: schedule.kind,
    expectedRevision: schedule.revision,
    enabled,
    timing: schedule.timing,
    window: schedule.window,
    params: schedule.params,
  };
  if (schedule.libraryId !== undefined) {
    input.libraryId = schedule.libraryId;
  }
  return input;
}

/** Whether a job still occupies the queue (the page keeps refreshing quickly while one does). */
export function isActive(job: Job): boolean {
  return job.state === "queued" || job.state === "running";
}

export function canCancel(job: Job): boolean {
  return isActive(job) && !job.cancelRequested;
}

export function canRetry(job: Job): boolean {
  return job.state === "failed" || job.state === "cancelled";
}
