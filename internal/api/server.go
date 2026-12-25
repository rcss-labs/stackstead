// Package api is Stackstead's HTTP layer: JSON endpoints under /api and the
// embedded single-page app for everything else.
package api

import (
	"context"
	"io/fs"
	"log/slog"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/rcss-labs/stackstead/internal/actionlog"
	"github.com/rcss-labs/stackstead/internal/apitypes"
	"github.com/rcss-labs/stackstead/internal/auth"
	"github.com/rcss-labs/stackstead/internal/notify"
	"github.com/rcss-labs/stackstead/internal/peers"
	"github.com/rcss-labs/stackstead/internal/storage"
)

type Options struct {
	// Storage and Actions are registered independently; action history works
	// even when Docker is unavailable. Serve shares these with the host collector.
	Storage *storage.Service
	Actions *actionlog.Store
	Auth    *auth.Service
	Limiter *auth.LoginLimiter
	// TrustedProxies are the reverse proxies whose X-Forwarded-For is believed
	// when keying the login limiter. Empty means every client is identified
	// by its TCP peer address.
	TrustedProxies []netip.Prefix
	SetupToken     string // empty once an admin exists
	Static         fs.FS  // SPA build output; must contain index.html
	Logger         *slog.Logger

	// Stacks and Operations back the /api/stacks, /api/operations, /api/fs,
	// /api/status routes; they are not registered unless
	// both are set. FSRoots are the directories the file browser may enter,
	// Status feeds /api/status.
	Stacks     StacksAPI
	Operations OperationsAPI
	FSRoots    []string
	Status     StatusFunc
	// MetricsInterval and MetricsRetention are reported by /api/status.
	MetricsInterval, MetricsRetention time.Duration
	// Observe backs the logs, metrics, status-event and /metrics routes; nil
	// disables them (and /api/status reports events as disconnected).
	Observe ObserveAPI
	// SSEHeartbeat is the idle interval between ": ping" comments on
	// operation streams (default 15s) and SSEWriteTimeout bounds each write
	// to a stream (default 10s), since the HTTP server has no WriteTimeout.
	// Closing, when closed, ends open operation streams so graceful HTTP
	// shutdown does not wait for them.
	Closing <-chan struct{}

	// Version is reported by /api/status; empty means unknown. Now is the
	// clock for response metadata and API caches (default time.Now).
	Version string
	Now     func() time.Time

	SSEHeartbeat    time.Duration
	SSEWriteTimeout time.Duration

	// Host, Alerts and Summary back /api/host, /api/alerts and
	// /api/metrics/summary; each route exists only when its source is set.
	Host    HostAPI
	Alerts  AlertsAPI
	Summary SummaryAPI
	// DiskForecast backs /api/host/disk-forecast; the route exists only when set.
	DiskForecast DiskForecastAPI
	// History backs /api/stacks/{name}/health; the route exists only when
	// Stacks and History are both set.
	History HistoryAPI
	// Interfaces backs /api/host/interfaces independently of Docker sources.
	Interfaces InterfacesAPI
	// Restarts feeds the restarts24h column of /api/containers; nil reports
	// zeros.
	Restarts RestartsAPI
	// ContainerEngine backs the container details and action routes, which
	// are registered only when Stacks, Observe and ContainerEngine are set.
	ContainerEngine ContainerEngineAPI
	// NetworkEngine backs network routes when Stacks is also set.
	NetworkEngine NetworkEngineAPI
	// Updates backs /api/settings/update; the routes exist only when it is set.
	Updates UpdateAPI
	// ImageUpdates backs /api/updates, the stack update routes and the
	// `updates` event; nil disables them.
	ImageUpdates ImageUpdatesAPI
	// Peers enables the connected-servers protocol routes and peer-credential
	// authentication; nil keeps both off.
	Peers *peers.Service
	// Exec configures the container exec WebSocket route.
	Exec ExecOptions
	// Images backs the /api/images routes and the library badges on stacks;
	// nil disables both.
	Images ImagesAPI
	// Registries backs /api/settings/registries and /api/images/registries;
	// nil disables them.
	Registries RegistriesAPI
	// Backups backs the /api/backups routes; nil disables them.
	Backups BackupAPI
	// Notify backs the /api/notifications routes and the per-stack rules; nil
	// disables them.
	Notify *notify.Service
	// HostRestore and RestoreOps back the /api/setup/restore routes, which
	// exist only when both are set. Restart is called once a whole-host
	// restore has been staged; serve re-executes the server from it.
	HostRestore HostRestoreAPI
	RestoreOps  RestoreOperations
	Restart     func()
	// Arch reports this server's Docker architecture for /api/status; nil or
	// an error leaves it out.
	Arch func(context.Context) (string, error)
}

type server struct {
	opts Options

	// tokenCache is the /metrics token hash, loaded lazily (see tokenHash).
	tokenMu     sync.Mutex
	tokenCache  string
	tokenLoaded bool
	tokenLoadAt time.Time

	// summaryCache holds one entry per summary window (see summaryEntry).
	summaryMu    sync.Mutex
	summaryCache map[time.Duration]*summaryEntry

	// execSlots is the semaphore behind the exec session cap.
	execSlots chan struct{}

	// containerCache is the 2 s cache of /api/containers.
	containerCache flightCache[[]apitypes.ContainerRow]
	networkCache   flightCache[[]apitypes.Network]

	// notifyLimit paces the notification test and chat routes per session.
	notifyLimit sessionPacer

	// restore is the one whole-host restore this server may run.
	restore restoreState
}

func New(opts Options) http.Handler {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	s := &server{opts: opts, summaryCache: map[time.Duration]*summaryEntry{}}
	mux := http.NewServeMux()

	mux.HandleFunc("GET /api/setup/status", s.handleSetupStatus)
	mux.HandleFunc("POST /api/setup", s.handleSetup)
	mux.HandleFunc("POST /api/login", s.handleLogin)
	// Liveness probe for installers and load balancers: no session, and it
	// reveals nothing about versions, flags or Docker.
	mux.HandleFunc("GET /api/health", s.handleHealth)

	mux.Handle("POST /api/logout", s.requireSession(s.handleLogout))
	mux.Handle("GET /api/me", s.requireSession(s.handleMe))
	mux.Handle("POST /api/password", s.requireSession(s.handleChangePassword))

	if opts.Stacks != nil && opts.Operations != nil {
		s.registerStackRoutes(mux)
	}

	if opts.Observe != nil {
		s.registerObserveRoutes(mux)
	} else {
		// Without this /metrics would fall through to the SPA's index.html.
		mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, r *http.Request) {
			writeError(w, http.StatusNotFound, "not found")
		})
	}

	if opts.Stacks != nil && opts.NetworkEngine != nil {
		s.registerNetworkRoutes(mux)
	}
	if opts.Storage != nil {
		s.registerStorageRoutes(mux)
	}
	if opts.Actions != nil {
		mux.Handle("GET /api/actions", s.requireSession(s.handleActions))
	}
	s.registerDashboardRoutes(mux)
	if opts.Stacks != nil && opts.History != nil {
		mux.Handle("GET /api/stacks/{name}/health", s.requireSession(s.handleHealthHistory))
	}
	if opts.Updates != nil {
		s.registerUpdateRoutes(mux)
	}
	if opts.ImageUpdates != nil {
		s.registerImageUpdateRoutes(mux)
	}
	if opts.Peers != nil {
		s.registerPeerRoutes(mux)
		s.registerFleetRoutes(mux)
		s.registerForwardRoutes(mux)
	}
	if opts.Images != nil {
		s.registerImageRoutes(mux)
		if opts.Peers != nil {
			s.registerPeerImageRoutes(mux)
		}
	}
	if opts.Registries != nil {
		s.registerRegistryRoutes(mux)
	}
	if opts.Backups != nil {
		s.registerBackupRoutes(mux)
	}
	if opts.Notify != nil {
		s.registerNotificationRoutes(mux)
	}
	if opts.HostRestore != nil && opts.RestoreOps != nil {
		s.registerSetupRestoreRoutes(mux)
	}
	if opts.Stacks != nil && opts.Observe != nil {
		s.registerContainerRoutes(mux)
		if opts.ContainerEngine != nil {
			s.registerContainerActionRoutes(mux)
		}
	}

	// Unknown API paths get a JSON 404 (after auth, so they don't reveal which
	// routes exist) instead of falling through to the SPA's index.html.
	mux.Handle("/api/", s.requireSession(func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not found")
	}))
	mux.Handle("/", spaHandler(opts.Static))
	return nosniff(s.rejectCrossOrigin(s.denyPeerRoutes(mux)))
}

// nosniff stops browsers from second-guessing Content-Type on any response.
func nosniff(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		next.ServeHTTP(w, r)
	})
}

// rejectCrossOrigin is the one CSRF defence for every unsafe /api/ request, so
// a handler that skips decodeJSON (multipart, bodiless POSTs) is still covered
// and SameSite=Strict is not the only barrier against same-site pages.
// Browsers send Sec-Fetch-Site (or at least Origin) on unsafe requests; the
// check allows same-origin and, when only Origin is present, an Origin whose
// host equals Host. Requests with neither header (the CLI, curl) are not
// browser traffic and still need a credential. Peer-credential requests carry
// no cookie, so they are not forgeable by a browser either.
func (s *server) rejectCrossOrigin(next http.Handler) http.Handler {
	cop := http.NewCrossOriginProtection()
	cop.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeCodedError(w, http.StatusForbidden, "cross-origin request refused", codeBadOrigin)
	}))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") && !s.usesPeerCredential(r) {
			cop.Handler(next).ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}
