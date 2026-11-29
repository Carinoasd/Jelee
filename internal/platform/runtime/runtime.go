package runtime

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	goruntime "runtime"
	"sync"
	"time"

	"github.com/MoYuanCN/Jelee/internal/adapter/calendar"
	httpapi "github.com/MoYuanCN/Jelee/internal/adapter/http"
	imageadapter "github.com/MoYuanCN/Jelee/internal/adapter/images"
	"github.com/MoYuanCN/Jelee/internal/adapter/nfo"
	"github.com/MoYuanCN/Jelee/internal/adapter/postgres"
	"github.com/MoYuanCN/Jelee/internal/adapter/scan"
	"github.com/MoYuanCN/Jelee/internal/app"
	"github.com/MoYuanCN/Jelee/internal/domain"
	"github.com/MoYuanCN/Jelee/internal/platform/auditarchive"
	"github.com/MoYuanCN/Jelee/internal/platform/cache"
	"github.com/MoYuanCN/Jelee/internal/platform/config"
	"github.com/MoYuanCN/Jelee/internal/platform/consistency"
	"github.com/MoYuanCN/Jelee/internal/platform/devmode"
	jobworker "github.com/MoYuanCN/Jelee/internal/platform/jobs"
	"github.com/MoYuanCN/Jelee/internal/platform/logging"
	"github.com/MoYuanCN/Jelee/internal/platform/password"
	"github.com/MoYuanCN/Jelee/internal/platform/resources"
	"github.com/MoYuanCN/Jelee/internal/platform/setupenv"
	"github.com/MoYuanCN/Jelee/internal/platform/telemetry"
	"github.com/MoYuanCN/Jelee/internal/platform/tracing"
	"github.com/MoYuanCN/Jelee/internal/platform/tracing/otlpexport"
	"go.uber.org/fx"
)

func New(cfg config.Config, logger *slog.Logger) *fx.App {
	// G12.1 system.alert: coded warnings and errors from here on are
	// collected, and appended once the webhook deliverer runs.
	alerts := app.NewSystemAlerts(0, nil)
	logger = slog.New(newAlertHandler(logger.Handler(), alerts))
	sweepStartupTemporaries(context.Background(), cfg, logger)
	lifetime := newLifetime(logger)
	lifetime.alerts = alerts
	return newWithLifetime(cfg, logger, lifetime)
}

func newWithLifetime(cfg config.Config, logger *slog.Logger, lifetime *lifetime) *fx.App {
	if err := cfg.Resources.Validate(); err != nil {
		return build(lifetime, fx.NopLogger, fx.Error(err))
	}
	// The SQL tracer serves the developer mode SQL log of a capable
	// instance and the slow query log (G46.3); with both off no tracer is
	// attached and queries pay nothing.
	if slow := cfg.Logging.SlowQueryThreshold(); cfg.Dev.Capable() || slow > 0 {
		lifetime.queryLog = postgres.NewQueryLog(logger)
		lifetime.queryLog.SetSlowThreshold(slow)
	}
	budget, err := resources.New(resources.Limits{CPU: cfg.Resources.CPULimit(), IO: cfg.Resources.IO, Total: cfg.Resources.Total, Queue: cfg.Resources.Queue})
	if err != nil {
		return build(lifetime, fx.NopLogger, fx.Error(err))
	}
	// G46.6: one process tracer writes span records through the log router
	// and, when configured, hands the same spans to the OTLP exporter.
	if lifetime.traceExport, err = newTraceExporter(cfg.Tracing, logger); err != nil {
		return build(lifetime, fx.NopLogger, fx.Error(err))
	}
	tracer, err := tracing.New(tracing.Options{SampleRate: cfg.Logging.TraceSampleRate, Logger: logger, Exporter: spanExporter(lifetime.traceExport)})
	if err != nil {
		return build(lifetime, fx.NopLogger, fx.Error(err))
	}
	tracing.SetDefault(tracer)
	// G41.7: optional load adaptive limits, off unless configured.
	if a := cfg.Resources.Adaptive; a.Enabled {
		controller, err := resources.NewAdaptive(budget, resources.AdaptiveOptions{Source: resources.NewSystemSource(),
			Interval: time.Duration(a.IntervalSeconds) * time.Second, Dwell: time.Duration(a.DwellSeconds) * time.Second, Cooldown: time.Duration(a.CooldownSeconds) * time.Second,
			MinPercent: a.MinPercent, StepPercent: a.StepPercent,
			Load: resources.Thresholds{High: a.LoadHigh, Low: a.LoadLow}, Throttle: resources.Thresholds{High: a.ThrottleHigh, Low: a.ThrottleLow},
			MemoryPressure: resources.Thresholds{High: a.MemoryPressureHigh, Low: a.MemoryPressureLow}, MemoryUsage: resources.Thresholds{High: a.MemoryUsageHigh, Low: a.MemoryUsageLow},
			Logger: logger})
		if err != nil {
			return build(lifetime, fx.NopLogger, fx.Error(err))
		}
		lifetime.adaptive = controller
	}
	metadataService, err := prepareGovernedMetadata(cfg.TMDBAPIKey, lifetime, budget, cfg.TMDB)
	if err != nil {
		return build(lifetime, fx.NopLogger, fx.Error(err))
	}
	return build(lifetime, fx.NopLogger, fx.Supply(cfg, logger, budget), fx.Provide(
		func(store *postgres.Store) (*app.Metadata, error) {
			return bindMetadata(metadataService, store)
		},
		func(c config.Config) (*postgres.Store, error) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			store, err := postgres.OpenWithQueryLog(ctx, c.DatabaseURL, c.MaxConnections, lifetime.queryLog)
			if err != nil {
				return nil, err
			}
			lifetime.closeStore = store.Pool.Close
			// G46.2, G46.9: stored level overrides and log retention apply
			// before the instance serves; a failed read keeps the
			// configured levels and is retried by the refresh loop.
			if lifetime.logs != nil {
				lifetime.logSync = newLogSettingsSync(store, lifetime.logs, logger)
				lifetime.logSync.refresh(ctx)
			}
			// G46.9: expired audit rows leave through purge_audit_logs on
			// the configured interval; zero switches the purge off.
			if interval := c.Audit.PurgeInterval(); interval > 0 {
				options := app.AuditJanitorOptions{Interval: interval, Batch: c.Audit.Batch(), MaxBatches: c.Audit.MaxBatches(), Logger: logger}
				// G36.3: with an archive directory, expired rows are written
				// there and synced before the purge deletes them.
				if c.Audit.ArchiveDir != "" {
					archive, err := auditarchive.Open(auditarchive.Options{
						Dir: c.Audit.ArchiveDir, RetentionDays: c.Audit.ArchiveRetentionDays,
						SecurityRetentionDays: c.Audit.ArchiveSecurityRetentionDays, MaxBytes: int64(c.Audit.ArchiveMaxMB) << 20,
					})
					if err != nil {
						store.Pool.Close()
						return nil, err
					}
					lifetime.closeAuditArchive = archive.Close
					options.Archive = archive
				}
				janitor, err := app.NewAuditJanitor(store, options)
				if err != nil {
					store.Pool.Close()
					if lifetime.closeAuditArchive != nil {
						_ = lifetime.closeAuditArchive()
					}
					return nil, err
				}
				lifetime.audit = janitor
			}
			return store, nil
		},
		func(c config.Config, store *postgres.Store, l *slog.Logger) (*app.Catalog, error) {
			catalog, err := app.NewCatalog(store).WithPlayback(store)
			if err != nil {
				return nil, err
			}
			if catalog, err = catalog.WithBrowse(store); err != nil {
				return nil, err
			}
			if catalog, err = catalog.WithDetails(store); err != nil {
				return nil, err
			}
			if catalog, err = catalog.WithVersions(store); err != nil {
				return nil, err
			}
			if catalog, err = catalog.WithFavorites(store); err != nil {
				return nil, err
			}
			if catalog, err = catalog.WithCollections(store); err != nil || !c.EnableCatalog {
				return catalog, err
			}
			if err = c.Playback.Validate(); err != nil {
				return nil, err
			}
			if err = c.Stats.Validate(); err != nil {
				return nil, err
			}
			location, err := c.Stats.Location()
			if err != nil {
				return nil, err
			}
			stats, err := app.NewWatchStats(store, app.WatchStatsOptions{Location: location, SundayWeeks: c.Stats.SundayWeeks(), Interval: c.Stats.AggregateInterval(),
				ExportMaxRows: c.Stats.ExportRows(), Retention: c.Stats.Retention(), Rules: c.Stats.Rules(), Logger: l})
			if err != nil {
				return nil, err
			}
			p := c.Playback
			progress, err := app.NewProgress(store, store, app.ProgressOptions{FlushInterval: p.FlushInterval(), SessionTimeout: p.SessionTimeout(),
				ReportInterval: p.ReportInterval(), SampleInterval: p.SampleInterval(), Retention: p.Retention(), MaxBatch: p.Batch(), MaxSessions: p.Sessions(),
				Rules: c.Stats.Rules(), Logger: l, OnEnded: stats.Wake})
			if err != nil {
				return nil, err
			}
			lifetime.progress = progress
			if err = lifetime.registerBackground(store, budget, progress.Task(), stats.Task()); err != nil {
				return nil, err
			}
			if catalog, err = catalog.WithProgress(progress); err != nil {
				return nil, err
			}
			return catalog.WithWatchStats(stats)
		},
		func(c config.Config, store *postgres.Store, budget *resources.Budget, l *slog.Logger) (*imageadapter.Processor, error) {
			if !c.EnableImages {
				return nil, nil
			}
			if err := c.Validate(); err != nil {
				return nil, err
			}
			p := c.Images
			options := imageadapter.Options{
				Budget:   budget,
				TempRoot: p.TempRoot, MaxConcurrent: p.MaxConcurrent,
				MaxImageBytes: p.MaxImageBytes, MaxSourceBytes: p.MaxSourceBytes,
				MaxOutputBytes: p.MaxOutputBytes, MaxOutputDimension: p.MaxOutputDimension,
				CacheBytes: p.CacheBytes, CacheEntries: p.CacheEntries,
				Timeout:  time.Duration(p.TimeoutSeconds) * time.Second,
				CacheTTL: time.Duration(p.CacheTTLSeconds) * time.Second, DefaultQuality: p.DefaultQuality,
				OutputFormats: p.OutputFormats, Crop: p.Crop,
			}
			pictures, err := openImageStore(lifetime.ctx, p, store, l)
			if err != nil {
				return nil, err
			}
			if pictures != nil {
				options.Store, options.Index = pictures, store
			}
			processor, err := imageadapter.New(lifetime.ctx, options)
			if err != nil {
				if pictures != nil {
					_ = pictures.Close(context.Background())
				}
				return nil, err
			}
			// With a store, the reference-driven reclamation of its originals
			// runs on the background lane, which joins it before the store
			// and the pool close.
			if err := lifetime.registerImageOriginalSweep(store, budget, processor); err != nil {
				_ = processor.Shutdown(context.Background())
				if pictures != nil {
					_ = pictures.Close(context.Background())
				}
				return nil, err
			}
			// The store closes after the processor: held responses and the
			// eviction pass may still use it until Shutdown returns.
			lifetime.closeImages = func(ctx context.Context) error {
				if err := processor.Shutdown(ctx); err != nil {
					return err
				}
				if pictures != nil {
					return pictures.Close(ctx)
				}
				return nil
			}
			lifetime.imageStats = processor.Stats
			return processor, nil
		},
		func(c config.Config, store *postgres.Store, processor *imageadapter.Processor) (*app.Images, error) {
			if !c.EnableImages {
				return nil, nil
			}
			images, err := app.NewImages(store, processor)
			if err != nil {
				return nil, err
			}
			if images, err = images.WithAssets(store, processor); err != nil {
				return nil, err
			}
			// Uploads need the persistent store; without it the processor
			// refuses them with image_unavailable.
			if images, err = images.WithManagement(store, processor, processor); err != nil {
				return nil, err
			}
			return images.WithSummaries(store)
		},
		func(c config.Config, store *postgres.Store, budget *resources.Budget, processor *imageadapter.Processor) (*telemetry.Metrics, error) {
			if !c.EnableMetrics {
				return nil, nil
			}
			// A nil processor means images are disabled; avoid a typed-nil source.
			var pictures telemetry.ImageStatsSource
			if processor != nil {
				pictures = processor
			}
			metrics, err := telemetry.NewWithImages(store, store, budget, pictures)
			if err != nil {
				return nil, err
			}
			if err := metrics.RegisterCaches(cache.Default()); err != nil {
				return nil, errors.Join(err, metrics.Shutdown(context.Background()))
			}
			// G46.6: spans the OTLP exporter delivered, dropped or failed.
			if lifetime.traceExport != nil {
				if err := metrics.RegisterTraceExport(lifetime.traceExport, otlpexport.DropReasons); err != nil {
					return nil, errors.Join(err, metrics.Shutdown(context.Background()))
				}
			}
			if err := registerOpsMetrics(c, store, metrics); err != nil {
				return nil, errors.Join(err, metrics.Shutdown(context.Background()))
			}
			// G41.8: background job runs, waits and durations.
			lane, err := lifetime.backgroundJobs(store, budget)
			if err != nil {
				return nil, errors.Join(err, metrics.Shutdown(context.Background()))
			}
			if err := metrics.RegisterBackgroundJobs(lane); err != nil {
				return nil, errors.Join(err, metrics.Shutdown(context.Background()))
			}
			// G46.8: records the log queues dropped or the sinks refused.
			if lifetime.logs != nil {
				if err := metrics.RegisterLogging(logCounterSource{lifetime.logs}); err != nil {
					return nil, errors.Join(err, metrics.Shutdown(context.Background()))
				}
			}
			// G36.3: archive rows, failures and files its retention removed.
			if lifetime.audit != nil && lifetime.audit.Archiving() {
				if err := metrics.RegisterAuditArchive(lifetime.audit); err != nil {
					return nil, errors.Join(err, metrics.Shutdown(context.Background()))
				}
			}
			lifetime.closeTelemetry = metrics.Shutdown
			return metrics, nil
		},
		func(c config.Config, store *postgres.Store, budget *resources.Budget, processor *imageadapter.Processor, l *slog.Logger, dev *devmode.Controller) (*app.Jobs, error) {
			if !c.EnableJobs {
				return nil, nil
			}
			if err := c.Validate(); err != nil {
				return nil, err
			}
			startup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			ignoring, err := newFamilyIgnoreService(startup, c.EnableFamilyIgnore, prepareProductionFamilyIgnore)
			if err != nil {
				return nil, err
			}
			lifetime.ignoreService = ignoring
			lifetime.closeIgnore = ignoring.Close
			probing, err := newProbeService(startup, c.EnableProbe, store, prepareProductionProbe)
			if err != nil {
				return nil, err
			}
			lifetime.closeProbe = probing.Close
			probing.logger = l
			warnProbeUnavailable(l, probing.Capability())
			reader, err := nfo.NewSummaryReader(domain.NFODefaultSourceBytes)
			if err != nil {
				return nil, err
			}
			validation, err := newNFOService(startup, store, reader)
			if err != nil {
				return nil, err
			}
			validation.logger = l
			service, err := app.NewJobsWithScanStages(store, c.Jobs.Policy(), store, app.ScanServices{
				CancellationNotifier:  lifetime,
				FamilyIgnoreAvailable: ignoring.Available,
				IgnoreAvailable:       func() bool { return goruntime.GOOS == "linux" || goruntime.GOOS == "windows" },
				Probes:                store, ProbeIdentity: probing.identity, ProbeCapability: probing.Capability,
				NFOAdmin: store, NFOQueries: store, Images: store, NFOIdentity: validation.identity, NFOAvailable: validation.Available,
			})
			if err != nil {
				return nil, err
			}
			if c.EnableNFOWrite {
				// G39.7: only a runner that claims nfo_write jobs may admit them.
				if service, err = app.NewJobsWithNFOWrite(service, store); err != nil {
					return nil, err
				}
				// G39.14: an export runs through nfo_write children, so it is
				// admitted only where those are.
				if service, err = app.NewJobsWithNFOExport(service, store); err != nil {
					return nil, err
				}
			}
			// G39.14: the same runner that claims nfo_apply jobs admits them.
			if service, err = app.NewJobsWithNFOApply(service, store); err != nil {
				return nil, err
			}
			// G40.9, G40.7: refresh jobs fetch remote rows where remote
			// fetching and the image store are configured and read local and
			// NFO rows wherever the image module runs; they are admitted
			// where either is possible. Every runner claims them, so a job
			// queued under another configuration fails instead of waiting.
			refresher, err := prepareImageRefresh(c, processor, dev)
			if err != nil {
				return nil, err
			}
			describer, err := prepareImageFileDescriber(processor)
			if err != nil {
				return nil, err
			}
			if service, err = app.NewJobsWithImageRefresh(service, store, refresher != nil || describer != nil); err != nil {
				return nil, err
			}
			// G13.6, G14.4: metadata refreshes are admitted only with a
			// configured provider; every runner claims them, so a job queued
			// under another configuration fails instead of blocking its
			// library.
			refreshMetadata, err := bindMetadata(metadataService, store)
			if err != nil {
				return nil, err
			}
			if service, err = app.NewJobsWithMetadataRefresh(service, store, refreshMetadata); err != nil {
				return nil, err
			}
			// G13.6, G14.7: maintenance jobs. A cache cleanup is admitted
			// only with a usable extraction cache; every runner claims all
			// three kinds.
			subtitleSweeper := prepareSubtitleCacheSweeper(c)
			if service, err = app.NewJobsWithMaintenance(service, store, subtitleSweeper != nil, c.Jobs.BackupReminderDays); err != nil {
				return nil, err
			}
			service, err = app.NewJobsWithInventoryImport(service, store, scan.New())
			if err != nil {
				return nil, err
			}
			service, err = app.NewJobsWithSchedules(service, store, calendar.Calendar{})
			if err != nil {
				return nil, err
			}
			service, err = app.NewJobsWithWatch(service, store)
			if err != nil {
				return nil, err
			}
			if interval := c.Jobs.ConsistencyInterval(); interval > 0 {
				if service, err = app.NewJobsWithConsistencySchedule(service, store, interval); err != nil {
					return nil, err
				}
			}
			if days := c.Jobs.BackupReminderDays; days > 0 {
				if service, err = app.NewJobsWithBackupReminderSchedule(service, store, days); err != nil {
					return nil, err
				}
			}
			p := c.Jobs
			opts := jobworker.Options{Budget: budget, Workers: p.Workers, PollInterval: time.Duration(p.PollMilliseconds) * time.Millisecond, LeaseDuration: time.Duration(p.LeaseSeconds) * time.Second, DBOperationTimeout: time.Duration(p.DatabaseTimeoutSeconds) * time.Second, MaxJobRuntime: time.Duration(p.MaxRuntimeSeconds) * time.Second, ScanConcurrency: p.ScanConcurrency}
			window, err := domain.ParseDailyWindow(p.WindowStart, p.WindowEnd, p.WindowTimezone)
			if err != nil {
				return nil, err
			}
			if window != nil {
				opts.Window = window
			}
			opts.CatalogImport = &jobworker.CatalogImportOptions{Repository: store, Verifier: scan.New()}
			opts.CatalogSync = &jobworker.CatalogSyncOptions{Repository: store, Sidecars: store, Inspector: scan.SidecarInspector{}, Layouts: store, LayoutInspector: scan.LayoutInspector{}, Images: store,
				SidecarProbes: sidecarProbeOptions(probing, store)}
			covers, closeCovers := prepareEmbeddedCovers(startup, c.EnableEmbeddedCovers, probing, processor.OriginalStore(), store, l, prepareProductionCoverExtractor)
			if closeCovers != nil {
				closeProbe := lifetime.closeProbe
				lifetime.closeProbe = func() error { return errors.Join(closeCovers(), closeProbe()) }
			}
			if covers != nil {
				covers.Describer = processor
			}
			opts.CatalogSync.EmbeddedCovers = covers
			chapters, closeChapters := prepareChapterImages(startup, c.EnableChapterImages, probing, processor.OriginalStore(), store, l, prepareProductionChapterExtractor)
			if closeChapters != nil {
				closeProbe := lifetime.closeProbe
				lifetime.closeProbe = func() error { return errors.Join(closeChapters(), closeProbe()) }
			}
			opts.CatalogSync.ChapterImages = chapters
			if goruntime.GOOS == "linux" || goruntime.GOOS == "windows" {
				ignoreScanner := scan.NewIgnoreScanner()
				opts.Ignore = &jobworker.IgnoreOptions{Repository: store, Scanner: ignoreScanner, Observer: ignoreScanner}
			}
			if ignoring.Available() {
				opts.FamilyIgnore = &jobworker.FamilyIgnoreOptions{Repository: store, Scanner: scan.NewFamilyIgnoreScanner(ignoring), Available: ignoring.Available}
			}
			if validation.Available() {
				opts.NFO = &jobworker.NFOOptions{Repository: store, Reader: validation, MaxConcurrent: 2, Available: validation.Available, OnRuntimeUnavailable: validation.Disable}
			}
			if c.EnableNFOWrite {
				writer, err := nfo.NewWriterWithBudget(budget)
				if err != nil {
					return nil, err
				}
				opts.NFOWrite = &jobworker.NFOWriteOptions{Repository: store, Committer: writer}
			}
			checker, err := consistency.NewChecker(c, store)
			if err != nil {
				return nil, err
			}
			opts.Consistency = &jobworker.ConsistencyOptions{Checker: checker, Repository: store, Template: consistency.Template(c)}
			applyMetadata, err := bindMetadata(nil, store)
			if err != nil {
				return nil, err
			}
			applyWorker, err := app.NewNFOApplyWorker(applyMetadata, store, time.Duration(p.DatabaseTimeoutSeconds)*time.Second)
			if err != nil {
				return nil, err
			}
			opts.NFOApply = &jobworker.NFOApplyOptions{Worker: applyWorker, Repository: store}
			refreshWorker, err := app.NewImageRefreshWorker(refresher, store, time.Duration(p.DatabaseTimeoutSeconds)*time.Second)
			if err != nil {
				return nil, err
			}
			if describer != nil {
				refreshWorker = refreshWorker.WithFileReader(describer)
			}
			opts.ImageRefresh = &jobworker.ImageRefreshOptions{Worker: refreshWorker, Repository: store}
			metadataWorker, err := app.NewMetadataRefreshWorker(refreshMetadata, store, time.Duration(p.DatabaseTimeoutSeconds)*time.Second)
			if err != nil {
				return nil, err
			}
			opts.MetadataRefresh = &jobworker.MetadataRefreshOptions{Worker: metadataWorker, Repository: store}
			if opts.Kinds, err = maintenanceKinds(store, subtitleSweeper, time.Duration(p.DatabaseTimeoutSeconds)*time.Second); err != nil {
				return nil, err
			}
			if c.EnableNFOWrite {
				// G39.14: the export prepares like an administrator would and
				// lets the nfo_write runner above write the files.
				exportMetadata, err := bindMetadata(nil, store)
				if err != nil {
					return nil, err
				}
				preparer, err := nfo.NewWritePreparer(budget)
				if err != nil {
					return nil, err
				}
				preparations, err := app.NewNFOWritePreparations(store, preparer)
				if err != nil {
					return nil, err
				}
				exportWorker, err := app.NewNFOExportWorker(exportMetadata, preparations, store, time.Duration(p.DatabaseTimeoutSeconds)*time.Second)
				if err != nil {
					return nil, err
				}
				opts.NFOExport = &jobworker.NFOExportOptions{Worker: exportWorker, Repository: store}
			}
			if probing.Available() {
				opts.Probe = &jobworker.ProbeOptions{Repository: store, Prober: probing, LeaseDuration: domain.DefaultProbeCachePolicy().LeaseDuration, MaxConcurrent: 2, Available: probing.Available, OnRuntimeUnavailable: probing.Disable}
			}
			runner, err := jobworker.New(store, scan.New(), opts, l)
			if err != nil {
				return nil, err
			}
			if err = lifetime.registerHistoryTrim(store, budget, p.HistoryLimit); err != nil {
				return nil, err
			}
			watchOptions := scan.DefaultWatchOptions()
			watchOptions.Budget = budget
			observer, err := scan.NewDirectoryWatcher(watchOptions)
			if err != nil {
				return nil, err
			}
			watchRunner, err := jobworker.NewWatchRunnerWithWindow(store, observer, service, l, opts.Window)
			if err != nil {
				return nil, err
			}
			lifetime.worker = &watchGroup{worker: &scheduledWorker{worker: &probeWorker{worker: runner, probe: probing, nfo: validation}, dispatch: service, logger: l}, watch: watchRunner}
			return service, nil
		},
		func(c config.Config, store *postgres.Store, l *slog.Logger) (*devmode.Controller, error) {
			return newDevController(c, store, l, lifetime)
		},
		// The controller comes first so the webhook client can follow
		// relax_ssrf_strict.
		func(c config.Config, store *postgres.Store, budget *resources.Budget, l *slog.Logger, _ *devmode.Controller) (*app.Webhooks, error) {
			return newWebhooks(c, store, budget, l, lifetime)
		},
		func(c config.Config, store *postgres.Store, catalog *app.Catalog, jobs *app.Jobs, metadata *app.Metadata, metrics *telemetry.Metrics, pictures *app.Images, webhooks *app.Webhooks, budget *resources.Budget, l *slog.Logger, dev *devmode.Controller, processor *imageadapter.Processor) (http.Handler, error) {
			var options []httpapi.Option
			if c.EnableJobs && c.EnableAccounts && jobs != nil {
				// G50.4: administrators run the repair actions through the
				// server, which owns the image variant store and the NFO
				// reader identity scans are pinned to.
				repairer, err := consistency.NewRepairer(c, store)
				if err != nil {
					return nil, err
				}
				var variants app.RepairVariantStore
				if originals := processor.OriginalStore(); originals != nil {
					variants = originals
				}
				options = append(options, httpapi.WithRepair(repairer.WithServer(jobs, variants), consistency.RepairTemplate(c)))
				// G39.7: administrators prepare NFO edits through the server
				// with the shared work budget. Without a budget the route
				// answers as an unavailable NFO service.
				if budget != nil {
					preparer, err := nfo.NewWritePreparer(budget)
					if err != nil {
						return nil, err
					}
					preparations, err := app.NewNFOWritePreparations(store, preparer)
					if err != nil {
						return nil, err
					}
					options = append(options, httpapi.WithNFOWritePreparations(preparations))
				}
			}
			// G46.2, G46.9: administrators adjust levels and retention at
			// runtime through the log router of this process.
			if c.EnableAccounts && lifetime.logs != nil {
				options = append(options, httpapi.WithLogging(store, lifetime.logs))
			}
			// G50.5: the assembled handler is checked before the listener
			// opens; /readyz reports the outcome with the dependencies.
			checks := &selfCheckState{}
			options = append(options, httpapi.WithReadiness(readinessStates(c, store, jobs, processor, dev, checks)))
			// G08.7: rate limit refusals and processing timeouts are counted
			// in memory and exported with the other metrics.
			guards := httpapi.NewRequestGuardStats()
			options = append(options, httpapi.WithRequestGuardStats(guards))
			if metrics != nil {
				if err := metrics.RegisterRequestGuards(guards); err != nil {
					return nil, err
				}
			}
			verified := func(handler http.Handler, err error) (http.Handler, error) {
				if err != nil {
					return nil, err
				}
				report, err := runSelfCheck(handler, selfCheckEnvironment{config: c, dev: dev}, l)
				checks.report = report
				if err != nil {
					return nil, err
				}
				return handler, nil
			}
			if c.Matroska.EnableExtraction {
				// A nil budget must stay a nil interface for OCR's admission.
				var work app.WorkBudget
				if budget != nil {
					work = budget
				}
				extraction := newMatroskaService(c, store, work, l)
				lifetime.closeMatroska = extraction.Close
				if err := lifetime.registerOCR(store, budget, extraction.ocr); err != nil {
					return nil, err
				}
				options = append(options, httpapi.WithExtracted(extraction))
				// UTF-8 copies of external text subtitles (G15.4) share the
				// cache root but not the mkvtoolnix runtime.
				options = append(options, httpapi.WithUTF8Subtitles(newUTF8Service(c, store, l)))
				// Subtitle OCR counters (G15.6), when OCR runs.
				if stats, ok := extraction.ocr.(telemetry.SubtitleOCRStats); ok && metrics != nil {
					if err := metrics.RegisterSubtitleOCR(stats); err != nil {
						return nil, err
					}
				}
			}
			if !c.EnableAccounts {
				return verified(httpapi.NewWithResources(c, store, catalog, store, l, nil, nil, nil, nil, nil, budget, options...))
			}
			if err := c.Accounts.Validate(); err != nil {
				return nil, err
			}
			p := c.Accounts
			hasher, err := password.New(password.Config{MemoryKiB: uint32(p.PasswordMemoryKiB), Iterations: uint32(p.PasswordIterations), Parallelism: uint8(p.PasswordParallelism), MaxConcurrent: p.PasswordConcurrency})
			if err != nil {
				return nil, err
			}
			accounts, err := app.NewAccounts(store, hasher, app.AccountOptions{SessionTTL: time.Duration(p.SessionHours) * time.Hour, MaxSessions: p.MaxSessions, LockAfter: p.LockAfter, LockFor: time.Duration(p.LockSeconds) * time.Second, Box: twoFactorBox(c, l)})
			if err != nil {
				return nil, err
			}
			var metricsHandler http.Handler
			if metrics != nil {
				metricsHandler = metrics.Handler()
			}
			if webhooks != nil {
				options = append(options, httpapi.WithWebhooks(webhooks))
			}
			// Client control (G47) gates every authenticated and login request
			// with the rules in storage; its background writer is closed with
			// the pool after HTTP has drained.
			clientService, err := app.NewClientControl(store, httpapi.ValidateClientRule)
			if err != nil {
				return nil, err
			}
			startup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			clients, err := httpapi.NewClientControl(startup, store, clientService, l, httpapi.ClientControlOptions{})
			cancel()
			if err != nil {
				return nil, err
			}
			lifetime.closeClientControl = clients.Close
			if metrics != nil {
				if err := metrics.RegisterClientControl(clients); err != nil {
					return nil, err
				}
			}
			options = append(options, httpapi.WithClientControl(clients))
			// G18: the wizard and its gate. An incomplete setup issues the
			// one-time setup token now; a complete one never reopens.
			setup, err := setupenv.NewPostgresSetup(c, store, hasher)
			if err != nil {
				return nil, err
			}
			startup, cancel = context.WithTimeout(context.Background(), 10*time.Second)
			token, err := prepareSetup(startup, c, setup, l)
			cancel()
			if err != nil {
				return nil, err
			}
			options = append(options, httpapi.WithSetup(setup, token), httpapi.WithDevMode(dev))
			return verified(httpapi.NewWithResources(c, store, catalog, store, l, accounts, jobs, metadata, metricsHandler, pictures, budget, options...))
		},
	), fx.Invoke(func(lc fx.Lifecycle, cfg config.Config, handler http.Handler, shutdown fx.Shutdowner) {
		lifetime.server = &http.Server{Addr: cfg.Listen, Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 << 10}
		lifetime.requestShutdown = func() error { return shutdown.Shutdown(fx.ExitCode(1)) }
		lc.Append(fx.Hook{OnStart: lifetime.start, OnStop: lifetime.stop})
	}))
}

type serviceWorker interface {
	Start(context.Context) error
	Stop(context.Context) error
}

// One Fx hook owns all resources. Separate hooks would allow an HTTP drain
// deadline to make Fx skip worker cancellation and pool cleanup entirely.
type lifetime struct {
	prepareTMDB     func(context.Context) error
	closeTMDB       func()
	ignoreService   *familyIgnoreService
	ctx             context.Context
	cancel          context.CancelFunc
	worker          serviceWorker
	server          *http.Server
	logger          *slog.Logger
	listen          func(context.Context, string, string) (net.Listener, error)
	requestShutdown func() error
	closeStore      func()
	closeProbe      func() error
	// closeMatroska removes the extraction runners' private scratch root.
	closeMatroska  func() error
	closeIgnore    func() error
	closeTelemetry func(context.Context) error
	closeImages    func(context.Context) error
	// closeClientControl writes buffered client control hits and activity.
	closeClientControl func(context.Context) error
	// progress buffers playback reports; its flush job runs on the
	// background lane and it is flushed once more after HTTP has drained
	// (G23.2).
	progress *app.Progress
	// background is the job executor's lane for the recurring background
	// jobs of domain.BackgroundJobKinds (G41.1).
	background *jobworker.Background
	// audit purges expired audit rows (G46.9); auditDone joins it.
	audit     *app.AuditJanitor
	auditDone chan struct{}
	// closeAuditArchive releases the archive directory handle (G36.3).
	closeAuditArchive func() error
	// closeWebhookClient closes the idle connections of the webhook clients
	// once the delivery job has joined (G12.3).
	closeWebhookClient func()
	// alerts collects system.alert; producers appends them and sweeps
	// session expiry while webhooks run (G12.1).
	alerts        *app.SystemAlerts
	producers     *app.WebhookProducers
	producersDone chan struct{}
	// dev is the developer mode controller (G45); devDone joins its
	// refresh loop, queryLog is the SQL log of a capable instance and
	// levels the log router verbose logging raises.
	dev      *devmode.Controller
	devDone  chan struct{}
	queryLog *postgres.QueryLog
	levels   logLevels
	devLogs  devLogs
	// tmdb is the TMDB adapter, when a key is configured, for the developer
	// mode debug_mock_external toggle.
	tmdb interface{ UseDevMock(enabled func() bool) }
	// logs is the process log router; logSync applies the stored level
	// overrides and log retention to it (G46.2, G46.9).
	logs        *logging.Router
	logSync     *logSettingsSync
	logSyncDone chan struct{}
	closeOnce   sync.Once
	stopOnce    sync.Once
	exited      chan struct{}
	stopped     chan struct{}
	stopErr     error
	// Observe the same processor used by HTTP without replacing its dependencies.
	imageStats func() imageadapter.Stats
	// adaptive lowers the resource budget under system pressure (G41.7);
	// adaptiveDone joins its loop.
	adaptive     *resources.Adaptive
	adaptiveDone chan struct{}
	// traceExport sends sampled spans to an OTLP collector (G46.6); it is
	// flushed after everything that ends spans has stopped.
	traceExport *otlpexport.Exporter
}

func newLifetime(logger *slog.Logger) *lifetime {
	ctx, cancel := context.WithCancel(context.Background())
	return &lifetime{ctx: ctx, cancel: cancel, logger: logger, listen: (&net.ListenConfig{}).Listen, exited: make(chan struct{}), stopped: make(chan struct{})}
}

func build(l *lifetime, options ...fx.Option) *fx.App {
	a := fx.New(options...)
	if a.Err() != nil {
		// Fx does not start or stop lifecycle hooks when graph construction fails.
		l.cancel()
		l.closePool()
		l.flushTraces()
	}
	return a
}

func (l *lifetime) closePool() {
	l.closeOnce.Do(func() {
		if l.closeTMDB != nil {
			l.closeTMDB()
		}
		if l.closeAuditArchive != nil {
			_ = l.closeAuditArchive()
		}
		if l.closeIgnore != nil {
			if err := l.closeIgnore(); err != nil {
				l.stopErr = errors.Join(l.stopErr, errors.New("ignore helper temporary cleanup failed"))
				l.logger.Error("ignore helper temporary cleanup failed", "component", "ignore", "code", "ignore_unavailable")
			}
		}
		if l.closeMatroska != nil {
			if err := l.closeMatroska(); err != nil {
				l.stopErr = errors.Join(l.stopErr, errors.New("matroska temporary cleanup failed"))
				l.logger.Error("matroska temporary cleanup failed", "component", "matroska", "code", "matroska_runtime_unavailable")
			}
		}
		if l.closeProbe != nil {
			if err := l.closeProbe(); err != nil {
				l.stopErr = errors.Join(l.stopErr, errors.New("probe temporary cleanup failed"))
				l.logger.Error("probe temporary cleanup failed", "component", "probe", "code", "probe_runtime_unavailable")
			}
		}
		// Metrics scrapes may prefetch shared database snapshots. Stop admitted
		// scrapes before releasing the pool, including Fx startup failures.
		if l.closeTelemetry != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			err := l.closeTelemetry(ctx)
			cancel()
			if err != nil {
				// Like worker cleanup, collection ownership outlives a caller's
				// deadline. Keep the pool until its last snapshot has joined.
				l.logger.Warn("waiting for metrics cleanup", "component", "metrics")
				if err := l.closeTelemetry(context.Background()); err != nil {
					l.stopErr = errors.Join(l.stopErr, errors.New("metrics shutdown failed"))
					l.logger.Error("metrics shutdown failed; pool retained", "component", "metrics")
					return
				}
			}
		}
		// Image requests recheck catalog access after decoding. Keep the pool
		// alive until cancelled decoding and held response bodies have joined.
		if l.closeImages != nil {
			if err := l.closeImages(context.Background()); err != nil {
				l.stopErr = errors.Join(l.stopErr, errors.New("image shutdown failed"))
				return
			}
		}
		if l.closeClientControl != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			if err := l.closeClientControl(ctx); err != nil {
				l.logger.Warn("client control records not written at shutdown", "component", "client_control")
			}
			cancel()
		}
		if l.closeStore != nil {
			l.closeStore()
		}
	})
}

func (l *lifetime) start(ctx context.Context) error {
	if l.prepareTMDB != nil {
		if err := l.prepareTMDB(ctx); err != nil {
			l.cancel()
			l.closePool() //nolint:contextcheck // the pool is closed even when the start context failed
			return err
		}
	}
	listener, err := l.listen(ctx, "tcp", l.server.Addr)
	if err != nil {
		l.cancel()
		l.closePool() //nolint:contextcheck // the pool is closed even when the start context failed
		return errors.New("cannot bind Jelee listener")
	}
	started := false
	defer func() { //nolint:contextcheck // a failed start must release workers and the pool regardless of the start context
		if !started {
			// A failing OnStart hook is not included in Fx's rollback hooks.
			l.cancel()
			_ = listener.Close()
			if l.worker != nil {
				_ = l.worker.Stop(context.Background())
			}
			l.closePool()
		}
	}()
	if err := ctx.Err(); err != nil {
		return err
	}
	if l.worker != nil {
		if err := l.worker.Start(l.ctx); err != nil { //nolint:contextcheck // workers live for the process lifetime, not for the OnStart hook
			return errors.New("cannot start inventory workers")
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if l.background != nil {
		if err := l.background.Start(l.ctx); err != nil { //nolint:contextcheck // background jobs live for the process lifetime, not for the OnStart hook
			return errors.New("cannot start background jobs")
		}
	}
	if l.audit != nil {
		l.auditDone = make(chan struct{})
		go func() {
			defer close(l.auditDone)
			l.audit.Run(l.ctx)
		}()
	}
	if l.logSync != nil {
		l.logSyncDone = make(chan struct{})
		go func() {
			defer close(l.logSyncDone)
			l.logSync.Run(l.ctx)
		}()
	}
	if l.dev != nil {
		l.devDone = make(chan struct{})
		go func() {
			defer close(l.devDone)
			l.dev.Run(l.ctx)
		}()
	}
	if l.adaptive != nil {
		l.adaptiveDone = make(chan struct{})
		go func() {
			defer close(l.adaptiveDone)
			l.adaptive.Run(l.ctx)
		}()
	}
	if l.producers != nil {
		l.producersDone = make(chan struct{})
		go func() {
			defer close(l.producersDone)
			l.producers.Run(l.ctx)
		}()
	}
	go func() {
		defer close(l.exited)
		if err := l.server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			l.cancel()
			l.logger.Error("HTTP listener failed", "component", "http")
			if l.requestShutdown != nil && l.requestShutdown() != nil {
				l.logger.Error("shutdown request failed", "component", "http")
			}
		}
	}()
	started = true
	l.logger.Info("Jelee started", "component", "http")
	return nil
}

func (l *lifetime) stop(ctx context.Context) error {
	// Cancellation happens before waiting for either HTTP clients or workers.
	l.cancel()
	l.stopOnce.Do(func() { go l.shutdown(ctx) })
	select {
	case <-l.stopped:
		return l.stopErr
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (l *lifetime) shutdown(ctx context.Context) {
	defer close(l.stopped)
	// Runs before stopped closes, after workers and deliveries ended.
	defer l.flushTraces() //nolint:contextcheck // the final span flush has its own bound and runs after the stop deadline by design
	workerDone := make(chan error, 1)
	go func() { //nolint:gosec,contextcheck // G118: worker shutdown must join every goroutine even after the stop deadline
		if l.worker == nil {
			workerDone <- nil
			return
		}
		// Stop's caller may time out, but pool ownership remains here until all
		// scanner, heartbeat and checkpoint cleanup goroutines have joined.
		workerDone <- l.worker.Stop(context.Background())
	}()
	if err := l.server.Shutdown(ctx); err != nil {
		l.stopErr = errors.New("HTTP drain deadline exceeded")
		if err := l.server.Close(); err != nil {
			l.stopErr = errors.New("cannot close HTTP listener")
		}
	}
	<-l.exited
	l.flushProgress() //nolint:contextcheck // final progress flush runs after the stop deadline by design
	l.joinBackground()
	if l.auditDone != nil {
		<-l.auditDone
	}
	l.joinWebhooks()
	if l.devDone != nil {
		<-l.devDone
	}
	if l.logSyncDone != nil {
		<-l.logSyncDone
	}
	if l.adaptiveDone != nil {
		<-l.adaptiveDone
	}
	if err := <-workerDone; err != nil {
		l.stopErr = errors.Join(l.stopErr, errors.New("inventory workers did not stop"))
		return // Do not close a store that workers may still be using.
	}
	l.closePool() //nolint:contextcheck // shutdown closes the pool after the stop deadline by design
}

// joinWebhooks waits for the event producers and closes the webhook
// clients; the delivery job joined with the background lane before.
func (l *lifetime) joinWebhooks() {
	if l.producersDone != nil {
		<-l.producersDone
	}
	if l.closeWebhookClient != nil {
		l.closeWebhookClient()
	}
}

// flushProgress writes the reports buffered since the last flush once no
// request can add more. Sessions stay active in storage: clients that keep
// reporting rejoin them after a restart, the others time out.
func (l *lifetime) flushProgress() {
	if l.progress == nil {
		return
	}
	l.joinProgressFlush()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := l.progress.Flush(ctx); err != nil {
		l.stopErr = errors.Join(l.stopErr, errors.New("playback progress flush failed"))
		l.logger.Error("playback progress flush failed at shutdown", "component", "playback")
	}
}

func (l *lifetime) NotifyJobCancellation(id string) {
	if notifier, ok := l.worker.(app.JobCancellationNotifier); ok {
		notifier.NotifyJobCancellation(id)
	}
}

// imageStoreRoots lists the library roots known at startup, for the image
// store's overlap check; *postgres.Store implements it.
type imageStoreRoots interface {
	ListLibraryRootPaths(ctx context.Context, limit int) ([]string, error)
}

// openImageStore opens the persistent original/variant store only when a
// root is configured. Library roots known at startup are checked for overlap
// here; roots added later are checked on every request that reads them.
// Originals above the soft limit and damaged originals are only reported:
// the store never deletes an original.
func openImageStore(lifetime context.Context, c config.ImagesConfig, catalog imageStoreRoots, logger *slog.Logger) (*imageadapter.Store, error) {
	if c.StoreRoot == "" {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(lifetime, 30*time.Second)
	defer cancel()
	roots, err := catalog.ListLibraryRootPaths(ctx, 1024)
	if err != nil {
		return nil, errors.New("cannot list library roots for the image store")
	}
	store, err := imageadapter.OpenStore(ctx, imageadapter.StoreOptions{Root: c.StoreRoot, MediaRoots: roots,
		OriginalBytes: c.StoreOriginalBytes, VariantBytes: c.StoreVariantBytes, MaxEntries: c.StoreEntries})
	if err != nil {
		return nil, errors.New("cannot open image store")
	}
	warnImageStoreOriginals(store, logger)
	return store, nil
}

// warnImageStoreOriginals reports, with numbers only and never a path or a
// digest, originals above the configured soft limit and damaged originals
// that startup found and kept.
func warnImageStoreOriginals(store *imageadapter.Store, logger *slog.Logger) {
	if logger == nil {
		return
	}
	usage, _, limit, damaged := store.OriginalUsage()
	if usage > limit {
		logger.Warn("image store originals exceed the configured soft limit; nothing was removed",
			"component", "images", "code", "image_store_originals_over_limit", "bytes", usage, "total", limit)
	}
	if damaged > 0 {
		logger.Warn("image store holds damaged originals; they were kept",
			"component", "images", "code", "image_store_originals_damaged", "count", damaged)
	}
}

// logCounterSource adapts the log router to the telemetry interfaces,
// including the per-destination forwarder counters.
type logCounterSource struct{ *logging.Router }

func (s logCounterSource) ForwardStats() []telemetry.LogForwardStat {
	stats := s.Router.ForwardStats()
	out := make([]telemetry.LogForwardStat, len(stats))
	for i, st := range stats {
		out[i] = telemetry.LogForwardStat{Destination: st.Destination, Dropped: st.Dropped, Failures: st.Failures, Sent: st.Sent}
	}
	return out
}
