package gateway

import (
	"context"
	"net/http"
)

// Only the WebView2 bridge and the local command pipe receive this wrapper.
// HTTP listeners (including the tunnel) must always use the original handler.
// A header, peer address or password cannot confer native window privileges.
type panelOrigin struct{}

func PanelHandler(admin http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		admin.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), panelOrigin{}, true)))
	})
}

func nativePanel(r *http.Request) bool { return r.Context().Value(panelOrigin{}) == true }

// Recovery is an explicitly requested loopback browser, never a native
// panel. It uses the regular password check and cannot open login windows.
type recoveryOrigin struct{}

func RecoveryHandler(admin http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		admin.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), recoveryOrigin{}, true)))
	})
}
func recoveryConsole(r *http.Request) bool { return r.Context().Value(recoveryOrigin{}) == true }

// Panel startup diagnostics are restricted to static stages, WebView2 codes
// and bundled resource names. No JS messages, page content or profile paths.
func (g *Gateway) PanelLog(level, message string) {
	g.logFrom("管理面板", level, message)
}
