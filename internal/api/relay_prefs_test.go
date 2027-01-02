package api

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"git.aegis-hq.xyz/coldforge/cloistr-common/relayprefs"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/config"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/relays"
	"go.uber.org/zap"
)

// Only 64 hex characters are a key.
func TestRelayPrefsTakesOnlyAKey(t *testing.T) {
	var asked []string
	discovery := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.RequestURI())
		http.NotFound(w, r)
	}))
	defer discovery.Close()
	h := NewHandler(nil, nil, nil, &config.Config{}, zap.NewNop(),
		WithRelayClient(relays.NewClientWithConfig(relayprefs.Config{InternalDiscovery: discovery.URL}, zap.NewNop())))

	get := func(pubkey string) int {
		w := httptest.NewRecorder()
		h.GetRelayPrefs(w, httptest.NewRequest(http.MethodGet, "/api/v1/relays/prefs?pubkey="+url.QueryEscape(pubkey), nil))
		return w.Code
	}
	pad := func(s string) string { return s + strings.Repeat("a", 64-len(s)) }
	for _, bad := range []string{pad("g"), pad("a b"), pad("a/b"), pad("a?b"), pad("%2f"), strings.Repeat("a", 63), strings.Repeat("a", 65)} {
		if code := get(bad); code != http.StatusBadRequest {
			t.Errorf("%q: status %d, want 400", bad, code)
		}
	}
	if len(asked) != 0 {
		t.Errorf("discovery was asked for %q", asked)
	}
	// Discovery knows nobody, and there is no relay to ask: no preferences.
	get(strings.Repeat("aB", 32))
	if len(asked) == 0 || !strings.Contains(asked[0], strings.Repeat("ab", 32)) {
		t.Errorf("a real key did not reach discovery: %q", asked)
	}
}
