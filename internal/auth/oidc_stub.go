package auth

import "net/http"

// OIDC is parsed and exposed in /auth/me and /config but not active in phase 2.
const OIDCPhase = 7

// OIDCNotConfiguredDetails is the details payload for the reserved OIDC routes.
func OIDCNotConfiguredDetails() map[string]any {
	return map[string]any{"code": "oidc_not_configured"}
}

// WriteOIDCUnsupported writes a 501 envelope for the reserved OIDC routes.
func WriteOIDCUnsupported(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusNotImplemented)
	_, _ = w.Write([]byte(`{"error":{"code":"unsupported","message":"oidc is not configured","status":501,"details":{"code":"oidc_not_configured"}}}`))
}
