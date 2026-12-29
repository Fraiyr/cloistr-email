package main

import (
	"net/http"
	"strings"
	"testing"
)

// ───────────────────────────────────────────────────────────────────────────
// Test 5: hostile thread_id in URL
// ───────────────────────────────────────────────────────────────────────────

// TestHostileThreadIDReturns404NotFiveHundred exercises the real gorilla/mux
// router (via buildRouter and the same auth setup as auth_routes_test.go) with
// thread_id values that contain slashes, percent signs, quotes, spaces and a
// 2000-character string.
//
// Requirements:
//   - No response may be 500 (a panic or missing nil-check is a bug).
//   - The hostile id must not be echoed back in the response body.
//   - Both GET (GetThreadV2) and DELETE (DeleteThreadV2) are exercised, as
//     those are the entry points most likely to log or echo the id.
func TestHostileThreadIDReturns404NotFiveHundred(t *testing.T) {
	router, _ := newAuthRouter(t, "")
	token := signIn(t, router)

	// veryLong is 2000 characters of hex-looking text, definitely not a UUID.
	veryLong := strings.Repeat("deadbeef", 250) // 8 chars * 250 = 2000

	tests := []struct {
		name string
		// rawPath is what the HTTP client sends; the test must not pre-decode it.
		rawPath string
	}{
		// Slash encoded as %2F in the thread_id segment.
		// net/http decodes %2F to '/' before gorilla/mux sees the path, so the
		// extra segment means no route matches and gorilla/mux returns 404 itself.
		{name: "slash", rawPath: "/api/v2/email/thread/abc%2Fdef"},
		// Percent character (itself encoded as %25): decoded to '%' by net/http,
		// handler sees '%' which is not a valid UUID character → 404.
		{name: "percent", rawPath: "/api/v2/email/thread/abc%25def"},
		// Double-quote encoded as %22: handler sees '"' → 404.
		{name: "doublequote", rawPath: "/api/v2/email/thread/%22bad%22"},
		// Space encoded as %20: handler sees ' ' → 404.
		{name: "space", rawPath: "/api/v2/email/thread/bad%20id"},
		// 2000-character plain string: router matches, isValidUUID rejects → 404.
		{name: "2000chars", rawPath: "/api/v2/email/thread/" + veryLong},
	}

	for _, tc := range tests {
		for _, method := range []string{http.MethodGet, http.MethodDelete} {
			t.Run(tc.name+"/"+method, func(t *testing.T) {
				w := call(router, method, tc.rawPath, token, nil)

				// A 500 would indicate the handler panicked or hit an unexpected path.
				if w.Code == http.StatusInternalServerError {
					t.Errorf("%s %s: got 500, want 404 or 405", method, tc.rawPath)
					return
				}
				// 404 or 405 are both acceptable (405 if the encoded path matches a
				// different method's route).  200 or anything besides 400–405 is not.
				if w.Code < 400 || w.Code > 405 {
					t.Errorf("%s %s: got %d, want 4xx", method, tc.rawPath, w.Code)
				}

				// The hostile id must not be echoed back in the response body.
				// Extract the raw thread_id portion from the path.
				parts := strings.SplitN(tc.rawPath, "/thread/", 2)
				if len(parts) == 2 {
					hostileID := parts[1]
					// Also check the action suffix (e.g. "/read") is stripped for
					// further-nested paths — not applicable here, but guard anyway.
					body := w.Body.String()
					// A UUID 404 response body is {"code":"...","message":"..."}
					// and must not contain the raw hostile path segment.
					if strings.Contains(body, hostileID) {
						t.Errorf("%s %s: response body echoes the hostile id: %s", method, tc.rawPath, body)
					}
				}
			})
		}
	}
}

// TestHostileThreadIDForPatchActions exercises the PATCH sub-routes
// (.../read, .../unread, .../archive) which share PatchThreadActionV2.
func TestHostileThreadIDForPatchActions(t *testing.T) {
	router, _ := newAuthRouter(t, "")
	token := signIn(t, router)

	veryLong := strings.Repeat("cafebabe", 250)

	for _, action := range []string{"read", "unread", "archive"} {
		for _, id := range []string{
			"not-a-uuid",
			"abc%2Fdef",    // slash
			"%22quoted%22", // quotes
			veryLong,
		} {
			path := "/api/v2/email/thread/" + id + "/" + action
			w := call(router, http.MethodPatch, path, token, nil)
			if w.Code == http.StatusInternalServerError {
				t.Errorf("PATCH %s: got 500", path)
			}
			// Not echoed.
			if strings.Contains(w.Body.String(), id) && id != "not-a-uuid" {
				t.Errorf("PATCH %s: body echoes hostile id", path)
			}
		}
	}
}
