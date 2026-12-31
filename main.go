// apps-api is a thin HTTP facade in front of the GFONSECA Apps suite
// (paste.gfonseca.site, hook.gfonseca.site, security.gfonseca.site).
//
// Design: this service holds no product state. Every endpoint proxies the
// corresponding call to an internal container on prod_app_network and
// returns the upstream's JSON. The reasons to even have a facade:
//
//   - single rate limit perimeter per IP and per token
//   - single auth surface for the security scanner
//   - single place to document the API for the public
//   - base for the MCP server, which speaks only HTTP to this
//
// If an endpoint is proxying an SSE stream (hook captures, security scan),
// the facade keeps the connection open and copies chunks through.
package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/guizeira/apps-api/handlers"
	"github.com/guizeira/apps-api/ratelimit"
	"github.com/guizeira/apps-api/token"
)

const (
	addr            = ":8080"
	readTimeout     = 10 * time.Second
	writeTimeout    = 3 * time.Minute // SSE streams for up to 2 min upstream
	idleTimeout     = 30 * time.Second
	shutdownTimeout = 10 * time.Second
)

func main() {
	tokenDBPath := os.Getenv("APPS_API_TOKEN_DB")
	if tokenDBPath == "" {
		tokenDBPath = "/data/tokens.db"
	}
	store, err := token.OpenStore(tokenDBPath)
	if err != nil {
		log.Fatalf("open token store: %v", err)
	}
	defer store.Close()

	// Per-IP limiter for anonymous callers (paste + hook).
	// 60 req/hour is generous for human curl use, blocks scripted abuse.
	anonLimiter := ratelimit.New(60, time.Hour)

	// Per-token limiter for authenticated callers (security).
	// Default 1000 req/hour per token; adjustable by seeding store.
	tokenLimiter := ratelimit.New(1000, time.Hour)

	mux := http.NewServeMux()
	handlers.Register(mux, &handlers.Deps{
		AnonLimiter:  anonLimiter,
		TokenLimiter: tokenLimiter,
		Tokens:       store,
	})

	srv := &http.Server{
		Addr:         addr,
		Handler:      requestLogger(mux),
		ReadTimeout:  readTimeout,
		WriteTimeout: writeTimeout,
		IdleTimeout:  idleTimeout,
	}

	go func() {
		log.Printf("apps-api listening on %s", addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("http serve: %v", err)
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop
	log.Println("shutting down")
	ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		log.Printf("shutdown: %v", err)
	}
}

// requestLogger writes a one-line access log per request so the autodeploy
// health probe and traefik can be correlated with upstream failures.
func requestLogger(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		wrap := &statusRecorder{ResponseWriter: w, status: 200}
		next.ServeHTTP(wrap, r)
		log.Printf("%s %s -> %d (%s) ip=%s",
			r.Method, r.URL.Path, wrap.status,
			time.Since(start).Round(time.Millisecond),
			handlers.ClientIP(r),
		)
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

// Flush exposes the underlying http.Flusher so SSE proxies work through
// the logger middleware.
func (s *statusRecorder) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}
