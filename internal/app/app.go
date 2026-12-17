package app

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/koalastuff/koalabye/internal/api"
	"github.com/koalastuff/koalabye/internal/apitokens"
	"github.com/koalastuff/koalabye/internal/audit"
	"github.com/koalastuff/koalabye/internal/auth"
	"github.com/koalastuff/koalabye/internal/campaigns"
	"github.com/koalastuff/koalabye/internal/config"
	"github.com/koalastuff/koalabye/internal/dashboard"
	"github.com/koalastuff/koalabye/internal/db"
	"github.com/koalastuff/koalabye/internal/i18n"
	"github.com/koalastuff/koalabye/internal/instance"
	"github.com/koalastuff/koalabye/internal/organizations"
	"github.com/koalastuff/koalabye/internal/permissions"
	"github.com/koalastuff/koalabye/internal/registration"
	"github.com/koalastuff/koalabye/internal/setup"
)

type App struct {
	Config   config.Config
	Database *sql.DB
	Handler  http.Handler
	stop     context.CancelFunc
}

func New(ctx context.Context, cfg config.Config) (*App, error) {
	applyConfigDefaults(&cfg)
	database, err := db.Open(ctx, cfg.DatabasePath)
	if err != nil {
		return nil, err
	}
	if err := db.Migrate(database); err != nil {
		database.Close()
		return nil, err
	}

	queries := db.NewQuerier(database)
	catalog, err := i18n.Load()
	if err != nil {
		database.Close()
		return nil, fmt.Errorf("load translations: %w", err)
	}
	sessions := auth.NewSessionManager(queries, cfg.SecureCookies)
	csrf := auth.NewCSRF(cfg.Secret, cfg.SecureCookies)
	auditLogger := audit.New(queries)
	permissionService := permissions.New(queries)
	setupHandler := setup.New(cfg, queries, sessions, csrf, catalog)

	bootstrapRequest, err := http.NewRequestWithContext(ctx, http.MethodGet, cfg.BaseURL+"/setup", nil)
	if err != nil {
		database.Close()
		return nil, fmt.Errorf("create bootstrap request: %w", err)
	}
	if err := setupHandler.Bootstrap(bootstrapRequest); err != nil {
		database.Close()
		return nil, fmt.Errorf("bootstrap owner: %w", err)
	}

	authHandler := auth.NewHandler(cfg, queries, sessions, csrf, auditLogger)
	dashboardHandler := dashboard.New(cfg, queries, permissionService)
	instanceHandler := instance.New(cfg, queries, permissionService)
	organizationsHandler := organizations.New(cfg, queries, csrf, permissionService)
	campaignsHandler := campaigns.New(cfg, queries, permissionService)
	registrationHandler := registration.New(cfg, queries, sessions, csrf)
	apiAuth := api.NewAuthenticator(queries, cfg.TrustedProxies)
	apiHandler := api.NewHandler(cfg, queries)
	tokensHandler := apitokens.New(cfg, queries, csrf, auditLogger)
	handler := Routes(cfg, database, queries, sessions, csrf, catalog, setupHandler, authHandler, dashboardHandler, instanceHandler, organizationsHandler, campaignsHandler, registrationHandler, apiAuth, apiHandler, tokensHandler)

	return &App{Config: cfg, Database: database, Handler: handler}, nil
}

func applyConfigDefaults(cfg *config.Config) {
	if cfg.DefaultMaxOrganizationsPerUser == 0 {
		cfg.DefaultMaxOrganizationsPerUser = 1
	}
	if cfg.DefaultMaxCampaignsPerOrg == 0 {
		cfg.DefaultMaxCampaignsPerOrg = 3
	}
	if cfg.DefaultMaxMembersPerOrg == 0 {
		cfg.DefaultMaxMembersPerOrg = 5
	}
	if cfg.DefaultMaxActiveInvitesPerOrg == 0 {
		cfg.DefaultMaxActiveInvitesPerOrg = 10
	}
	if cfg.DefaultMaxMonthlyVisitsPerOrg == 0 {
		cfg.DefaultMaxMonthlyVisitsPerOrg = 10000
	}
	if cfg.DefaultMaxMonthlySubmissionsPerOrg == 0 {
		cfg.DefaultMaxMonthlySubmissionsPerOrg = 1000
	}
}

func (a *App) Server() *http.Server {
	return &http.Server{
		Addr:              a.Config.ListenAddr,
		Handler:           a.Handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
		ErrorLog:          slog.NewLogLogger(slog.Default().Handler(), slog.LevelError),
	}
}

// RunMaintenance starts the hourly background job that auto-closes read responses.
// It stops when Close is called.
func (a *App) RunMaintenance() {
	ctx, cancel := context.WithCancel(context.Background())
	a.stop = cancel
	queries := db.NewQuerier(a.Database)
	go func() {
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		for {
			if closed, err := queries.RunAutoClose(ctx, time.Now()); err != nil && ctx.Err() == nil {
				slog.Error("auto-close responses", "error", err)
			} else if closed > 0 {
				slog.Info("auto-closed responses", "count", closed)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

func (a *App) Close() error {
	if a.stop != nil {
		a.stop()
	}
	return a.Database.Close()
}
