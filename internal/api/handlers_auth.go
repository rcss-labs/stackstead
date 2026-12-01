package api

import (
	"crypto/subtle"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"strings"

	"github.com/rcss-labs/stackstead/internal/apitypes"
	"github.com/rcss-labs/stackstead/internal/auth"
	"github.com/rcss-labs/stackstead/internal/peers"
)

type (
	setupRequest = apitypes.SetupRequest
	loginRequest = apitypes.LoginRequest
)

func (s *server) handleHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, apitypes.Health{OK: true, Peering: peers.Protocol})
}

func (s *server) handleSetupStatus(w http.ResponseWriter, r *http.Request) {
	has, err := s.opts.Auth.HasAdmin(r.Context())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"needsSetup": !has})
}

func (s *server) handleSetup(w http.ResponseWriter, r *http.Request) {
	var req setupRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if !s.setupAllowed(req.SetupToken) {
		writeError(w, http.StatusForbidden, setupTokenRequired)
		return
	}
	err := s.opts.Auth.CreateAdmin(r.Context(), req.Username, req.Password)
	switch {
	case errors.Is(err, auth.ErrAdminExists):
		writeError(w, http.StatusConflict, err.Error())
	case errors.Is(err, auth.ErrInvalidUsername), errors.Is(err, auth.ErrWeakPassword):
		writeError(w, http.StatusBadRequest, err.Error())
	case err != nil:
		s.internalError(w, r, err)
	default:
		s.removeRestoreUpload()
		w.WriteHeader(http.StatusNoContent)
	}
}

// setupAllowed reports whether the request carries the one-time setup token.
// There is no exemption for requests from this machine: a reverse proxy on the
// same host connects from loopback, and one that keeps its defaults (nginx
// sends the upstream address as Host and adds no forwarding header) is
// indistinguishable from a local browser, so every remote client behind it
// would count as local.
// setupTokenRequired is the 403 message of every setup route.
const setupTokenRequired = "the setup token from the service log is required"

func (s *server) setupAllowed(token string) bool {
	return s.opts.SetupToken != "" && subtle.ConstantTimeCompare([]byte(token), []byte(s.opts.SetupToken)) == 1
}

func remoteHost(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// clientIP identifies the caller for rate limiting. X-Forwarded-For is read
// only when the TCP peer is a configured trusted proxy, and then only the
// rightmost entry that is not itself a trusted proxy counts: entries further
// left are client-supplied and could be rotated freely. Any malformed entry
// falls back to the peer address, so forged input can never mint new buckets.
func (s *server) clientIP(r *http.Request) string {
	peer := remoteHost(r)
	peerAddr, err := netip.ParseAddr(peer)
	if err != nil || !s.isTrustedProxy(peerAddr) {
		return peer
	}
	var hops []string
	for _, line := range r.Header.Values("X-Forwarded-For") {
		hops = append(hops, strings.Split(line, ",")...)
	}
	for i := len(hops) - 1; i >= 0; i-- {
		hop, err := netip.ParseAddr(strings.TrimSpace(hops[i]))
		if err != nil {
			return peer
		}
		if !s.isTrustedProxy(hop) {
			return hop.Unmap().String()
		}
	}
	return peer
}

func (s *server) isTrustedProxy(addr netip.Addr) bool {
	addr = addr.Unmap()
	for _, prefix := range s.opts.TrustedProxies {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

func (s *server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req loginRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	ip := s.clientIP(r)
	if !s.opts.Limiter.Attempt(ip) {
		writeError(w, http.StatusTooManyRequests, "too many failed login attempts, try again later")
		return
	}
	token, err := s.opts.Auth.Login(r.Context(), req.Username, req.Password)
	if errors.Is(err, auth.ErrInvalidCredentials) {
		writeError(w, http.StatusUnauthorized, err.Error())
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	s.opts.Limiter.Reset(ip)
	s.setSessionCookie(w, r, token, auth.SessionTTL)
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) handleLogout(w http.ResponseWriter, r *http.Request) {
	token, _ := sessionToken(r) // present: requireSession checked it
	if err := s.opts.Auth.Logout(r.Context(), token); err != nil {
		s.internalError(w, r, err)
		return
	}
	s.clearSessionCookie(w, r)
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) handleMe(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"username": userFrom(r.Context()).Username})
}
