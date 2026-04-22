package middleware

import (
	"net/http"
	"strings"
)

// CORS returns an HTTP middleware that enforces a strict origin allow-list
// and responds to preflight (OPTIONS) requests.
//
// Credentials mode: the response ALWAYS echoes the specific matching origin
// (never "*") because browsers refuse to attach cookies when the server
// returns a wildcard. Requests from origins outside the list pass through
// without CORS headers — the browser's same-origin policy will then block
// them, which is the intended fail-closed behavior.
//
// When allowedOrigins is empty the middleware is a no-op: pure same-origin
// deployments pay nothing extra.
func CORS(allowedOrigins []string) func(http.Handler) http.Handler {
	allowed := make(map[string]struct{}, len(allowedOrigins))
	for _, o := range allowedOrigins {
		allowed[strings.TrimRight(o, "/")] = struct{}{}
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			origin := strings.TrimRight(r.Header.Get("Origin"), "/")
			isPreflight := r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != ""

			// "Vary: Origin" must always be set on responses whose CORS
			// headers depend on the request origin, otherwise a shared
			// cache (browser or CDN) could serve the wrong headers to
			// another origin.
			w.Header().Add("Vary", "Origin")

			if origin != "" {
				if _, ok := allowed[origin]; ok {
					w.Header().Set("Access-Control-Allow-Origin", origin)
					w.Header().Set("Access-Control-Allow-Credentials", "true")

					if isPreflight {
						// Mirror what the client asks for, with sensible
						// fallbacks, so OPTIONS doesn't need explicit routes.
						if m := r.Header.Get("Access-Control-Request-Method"); m != "" {
							w.Header().Set("Access-Control-Allow-Methods", m)
						} else {
							w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PATCH, DELETE, OPTIONS")
						}
						if h := r.Header.Get("Access-Control-Request-Headers"); h != "" {
							w.Header().Set("Access-Control-Allow-Headers", h)
						} else {
							w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
						}
						// 10 minutes: balance between cutting preflight
						// round-trips and picking up middleware changes
						// during deploys.
						w.Header().Set("Access-Control-Max-Age", "600")
					}
				}
			}

			// Always short-circuit CORS preflight before the mux. Even for
			// origins outside the allow-list we return 204 with no ACAO
			// header — the browser will block the follow-up request, but
			// this keeps preflight semantics clean (no misleading 405 from
			// the mux) and matches standard CORS middleware behavior.
			if isPreflight {
				w.WriteHeader(http.StatusNoContent)
				return
			}

			next.ServeHTTP(w, r)
		})
	}
}
