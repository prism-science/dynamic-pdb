package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
	chicors "github.com/go-chi/cors"

	"dynamic-pdb/backend/api"
	"dynamic-pdb/backend/internal/auth"
	"dynamic-pdb/backend/internal/config"
	"dynamic-pdb/backend/internal/db"
	"dynamic-pdb/backend/internal/httpapi"
	"dynamic-pdb/backend/internal/integrations/github"
	"dynamic-pdb/backend/internal/integrations/s3"
	"dynamic-pdb/backend/internal/jobs"
	"dynamic-pdb/backend/internal/services/analytics"
	"dynamic-pdb/backend/internal/services/cdn"
	"dynamic-pdb/lib/archive"
	"dynamic-pdb/lib/rcsb"
	"dynamic-pdb/lib/sifts"
)

// readRequestTimeout bounds GET and HEAD requests. It must stay shorter than the database
// statement_timeout (10 s in every config), so a slow read always ends on this deadline and
// is answered with a 504; httpapi.CheckReadRequestTimeout enforces that at startup.
const readRequestTimeout = 9 * time.Second

// serverWriteTimeout bounds writing each response. A selection save's statement timeout must end
// well before it (httpapi.CheckSelectionFreezeTimeout).
const serverWriteTimeout = 3 * time.Minute

// The archive lookup endpoint keeps recent RCSB responses so repeated lookups of the
// same entry do not hit RCSB again.
const (
	archiveCacheEntries = 256
	archiveCacheTTL     = 10 * time.Minute
)

func main() {
	os.Exit(run())
}

func run() int {
	logger := slog.New(httpapi.NewRequestIDLogHandler(slog.NewTextHandler(os.Stderr, nil)))
	slog.SetDefault(logger)

	env := os.Getenv("DYNAMIC_PDB_ENV")
	if env == "" {
		env = "local"
	}
	slog.Info("loading config")

	cfg, err := config.ReadFromFile(env)
	if err != nil {
		slog.Error("read config failed", "err", err)
		return 1
	}
	if err := httpapi.CheckReadRequestTimeout(readRequestTimeout, cfg.DB.StatementTimeout); err != nil {
		slog.Error("check read request timeout failed", "err", err)
		return 1
	}
	if err := httpapi.CheckSelectionFreezeTimeout(cfg.Selections.FreezeTimeout, serverWriteTimeout); err != nil {
		slog.Error("check selection freeze timeout failed", "err", err)
		return 1
	}

	database, err := db.NewDB(cfg.DB)
	if err != nil {
		slog.Error("connect db failed", "err", err)
		return 1
	}
	defer func() {
		if err := database.Close(); err != nil {
			slog.Error("close db failed", "err", err)
		}
	}()

	jwt := auth.NewJWT(cfg.Auth.JWT.Secret, cfg.Auth.JWT.Issuer, cfg.Auth.JWT.TTL)
	githubClient := github.NewClient(
		github.WithOAuthClientID(cfg.Auth.GitHub.ClientID),
		github.WithOAuthClientSecret(cfg.Auth.GitHub.ClientSecret),
	)
	fileUploadBucket, err := s3.NewBucket(context.Background(), cfg.CDN.S3)
	if err != nil {
		slog.Error("file upload bucket init failed", "err", err)
		return 1
	}
	fileCDN, err := cdn.NewService(fileUploadBucket, cfg.CDN)
	if err != nil {
		slog.Error("file CDN init failed", "err", err)
		return 1
	}
	fileStorage, err := cdn.NewObjectLocator(cfg.CDN)
	if err != nil {
		slog.Error("file storage locator init failed", "err", err)
		return 1
	}
	cc0Depositors, err := cfg.Downloads.CC0DepositorIDs()
	if err != nil {
		slog.Error("downloads config invalid", "err", err)
		return 1
	}
	slog.Info("schema validation configured", "mode", cfg.Validation.Mode, "request_keys", cfg.Validation.RequestKeys)
	srv := httpapi.NewServer(
		githubClient, fileCDN, cfg.Auth, jwt, database, analytics.New(cfg.Analytics), cfg.Server.PublicBaseURL,
		cfg.Validation,
	).WithArchiveLookup(archive.NewLookup(
		rcsb.NewClient(rcsb.WithCacheEntries(archiveCacheEntries), rcsb.WithCacheTTL(archiveCacheTTL)),
		sifts.NewClient(),
	)).WithEntryDeletion(cfg.Entries.DeleteEnabled).WithSelfApproval(cfg.Revisions.SelfApprovalEnabled).
		WithUploadExtraction(cfg.ArtifactExtraction.UploadsEnabled).
		WithRelatedDatasetRelation(cfg.Entries.RelatedDatasetRelationEnabled).
		WithResidueDataSources(cfg.ResidueData.SourcesEnabled)
	slog.Info("entry deletion configured", "enabled", cfg.Entries.DeleteEnabled)
	slog.Info("residue data sources configured", "enabled", cfg.ResidueData.SourcesEnabled)
	slog.Info("related dataset relation configured", "enabled", cfg.Entries.RelatedDatasetRelationEnabled)
	slog.Info("upload extraction configured", "enabled", cfg.ArtifactExtraction.UploadsEnabled)
	slog.Info("self-approval configured", "enabled", cfg.Revisions.SelfApprovalEnabled)

	trustedProxies, err := cfg.Server.RateLimit.TrustedProxyPrefixes()
	if err != nil {
		slog.Error("parse trusted proxies failed", "err", err)
		return 1
	}
	srv = srv.WithModelSearch(httpapi.ModelSearchPolicy{
		FiltersEnabled:                  cfg.ModelSearch.FiltersEnabled,
		ChainFiltersEnabled:             cfg.ModelSearch.ChainFiltersEnabled,
		ResidueFiltersEnabled:           cfg.ModelSearch.ResidueFiltersEnabled,
		RelatedDatasetFiltersEnabled:    cfg.ModelSearch.RelatedDatasetFiltersEnabled,
		MetadataFiltersEnabled:          cfg.ModelSearch.MetadataFiltersEnabled,
		ArchiveAnnotationFiltersEnabled: cfg.ModelSearch.ArchiveAnnotationFiltersEnabled,
		CountCap:                        cfg.ModelSearch.CountCap,
		Requests:                        cfg.ModelSearch.RateLimit.Requests,
		InternalRequests:                cfg.ModelSearch.RateLimit.InternalRequests,
		Window:                          cfg.ModelSearch.RateLimit.Window,
		TrustedProxies:                  trustedProxies,
	})
	slog.Info("model search configured", "filters_enabled", cfg.ModelSearch.FiltersEnabled,
		"chain_filters_enabled", cfg.ModelSearch.ChainFiltersEnabled,
		"residue_filters_enabled", cfg.ModelSearch.ResidueFiltersEnabled,
		"related_dataset_filters_enabled", cfg.ModelSearch.RelatedDatasetFiltersEnabled,
		"metadata_filters_enabled", cfg.ModelSearch.MetadataFiltersEnabled,
		"archive_annotation_filters_enabled", cfg.ModelSearch.ArchiveAnnotationFiltersEnabled, "count_cap", cfg.ModelSearch.CountCap)
	srv = srv.WithSelections(httpapi.SelectionsPolicy{
		Enabled:          cfg.Selections.Enabled,
		MaxModels:        cfg.Selections.MaxModels,
		MaxStoredModels:  cfg.Selections.MaxStoredModels,
		FreezeTimeout:    cfg.Selections.FreezeTimeout,
		MaxInFlight:      cfg.Selections.MaxInFlight,
		Requests:         cfg.Selections.RateLimit.Requests,
		InternalRequests: cfg.Selections.RateLimit.InternalRequests,
		Window:           cfg.Selections.RateLimit.Window,
		TrustedProxies:   trustedProxies,
		FileStorage:      fileStorage,
		CC0Depositors:    cc0Depositors,
	})
	slog.Info("selections configured", "enabled", cfg.Selections.Enabled,
		"max_models", cfg.Selections.MaxModels, "max_stored_models", cfg.Selections.MaxStoredModels,
		"freeze_timeout", cfg.Selections.FreezeTimeout)
	srv = srv.WithDownloads(httpapi.DownloadsPolicy{
		Enabled:                   cfg.Downloads.Enabled,
		MaxArchiveBytes:           cfg.Downloads.MaxArchiveBytes,
		MaxUnfinished:             cfg.Downloads.MaxUnfinished,
		MaxUnfinishedPerSelection: cfg.Downloads.MaxUnfinishedPerSelection,
		Requests:                  cfg.Downloads.RateLimit.Requests,
		InternalRequests:          cfg.Downloads.RateLimit.InternalRequests,
		Window:                    cfg.Downloads.RateLimit.Window,
		TrustedProxies:            trustedProxies,
	})
	slog.Info("downloads configured", "enabled", cfg.Downloads.Enabled,
		"max_archive_bytes", cfg.Downloads.MaxArchiveBytes, "max_unfinished", cfg.Downloads.MaxUnfinished)

	apiVersion, schemaVersion, err := api.Versions()
	if err != nil {
		slog.Error("read versions from the embedded spec", "err", err)
		return 1
	}
	slog.Info("versions", "api", apiVersion, "schema", schemaVersion)
	router := chi.NewRouter()
	router.Use(httpapi.RequestLifecycleMiddlewares(logger, readRequestTimeout)...)
	router.Use(httpapi.VersionHeadersMiddleware(apiVersion, schemaVersion))
	router.Use(corsMiddleware(env))
	router.Use(httpapi.GlobalRateLimitMiddleware(httpapi.RateLimitPolicy{
		Requests:         cfg.Server.RateLimit.Requests,
		InternalRequests: cfg.Server.RateLimit.InternalRequests,
		Window:           cfg.Server.RateLimit.Window,
		TrustedProxies:   trustedProxies,
	}))
	router.Use(httpapi.MediaTypeMiddleware())
	router.Use(httpapi.RequestBodyLimitMiddleware(httpapi.MaxRequestBodyBytes))
	httpapi.HandlerWithOptions(srv, httpapi.ChiServerOptions{
		BaseRouter:       router,
		ErrorHandlerFunc: httpapi.RouteErrorHandler,
		Middlewares: []httpapi.MiddlewareFunc{
			httpapi.AuthMiddleware(jwt, database),
		},
	})

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	slog.Info(
		"data sync configured",
		"coordinate_revisions", cfg.DataSync.CoordinateRevisions,
		"fill_missing_residue_data", cfg.DataSync.FillMissingResidueData,
	)
	// TODO: Replace the disabled backend cache with a bounded RCSB cache that expires entries by TTL.
	dataSyncJob, err := jobs.NewDataSyncJob(
		database,
		rcsb.NewClient(rcsb.WithCacheEntries(0)),
		sifts.NewClient(),
		logger,
		cfg.Validation.Mode,
		cfg.DataSync,
	)
	if err != nil {
		slog.Error("data sync job init failed", "err", err)
		return 1
	}

	addr := strings.TrimSpace(cfg.Server.Addr)
	if addr == "" {
		addr = ":8080"
	}
	httpServer := &http.Server{
		Addr:              addr,
		Handler:           router,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       3 * time.Minute,
		WriteTimeout:      serverWriteTimeout,
		IdleTimeout:       120 * time.Second,
	}

	slog.Info("server listening", "addr", httpServer.Addr)
	if err := serve(ctx, httpServer, dataSyncJob); err != nil {
		slog.Error("server exited with error", "err", err)
		return 1
	}
	return 0
}

func serve(ctx context.Context, httpServer *http.Server, dataSyncJob *jobs.DataSyncJob) error {
	serviceCtx, stopServices := context.WithCancel(ctx)
	dataSyncDone := make(chan struct{})
	go func() {
		defer close(dataSyncDone)
		dataSyncJob.Run(serviceCtx)
	}()
	defer func() {
		stopServices()
		<-dataSyncDone
	}()

	serverErrors := make(chan error, 1)
	go func() {
		serverErrors <- httpServer.ListenAndServe()
	}()

	select {
	case err := <-serverErrors:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := httpServer.Shutdown(shutdownCtx); err != nil {
			return err
		}
		return nil
	}
}

func corsMiddleware(env string) func(http.Handler) http.Handler {
	allowedOrigins := []string{
		"https://dynamicpdb.com",
		"https://unrevealable-fleshily-brigitte.ngrok-free.dev",
	}
	if env == "local" {
		allowedOrigins = append(
			allowedOrigins,
			"http://localhost:3000",
			"http://127.0.0.1:3000",
			"https://*.ngrok-free.dev",
			"https://*.ngrok-free.app",
			"https://*.ngrok.io",
			"https://*.ngrok.app",
		)
	}
	return chicors.Handler(chicors.Options{
		AllowedOrigins: allowedOrigins,
		AllowedMethods: []string{
			http.MethodGet,
			http.MethodHead,
			http.MethodPost,
			http.MethodPut,
			http.MethodDelete,
			http.MethodPatch,
			http.MethodOptions,
		},
		AllowedHeaders: []string{
			"Authorization",
			"Content-Type",
			"Accept",
		},
		// A page on another origin may read which API and schema versions a response follows.
		ExposedHeaders: httpapi.VersionHeaders,
		MaxAge:         300,
	})
}
