package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

// Tabs of one browser share the token. A page that still shows somebody else
// must not have its request carried out for the account signed in now.
func TestRequestForAnotherAccountIsRefused(t *testing.T) {
	router, _ := newAuthRouter(t, "")
	token := signIn(t, router)
	var info struct {
		User struct{ Pubkey string }
	}
	require.NoError(t, json.Unmarshal(call(router, "GET", "/api/v1/auth/token-info", token, nil).Body.Bytes(), &info))
	require.Len(t, info.User.Pubkey, 64)

	cookie := false
	send := func(account string) *httptest.ResponseRecorder {
		// An invalid thread id: answered 404 without a database once let through.
		req := httptest.NewRequest("GET", "/api/v2/email/thread/none", bytes.NewReader(nil))
		if cookie {
			req.AddCookie(&http.Cookie{Name: "auth_token", Value: token})
		} else {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if account != "" {
			req.Header.Set("X-Mail-Account", account)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}
	require.Equal(t, http.StatusNotFound, send(info.User.Pubkey).Code)
	require.Equal(t, http.StatusNotFound, send("").Code, "older pages send no account")
	w := send("ab" + info.User.Pubkey[2:])
	if info.User.Pubkey[:2] == "ab" {
		w = send("cd" + info.User.Pubkey[2:])
	}
	require.Equal(t, http.StatusConflict, w.Code)
	cookie = true // no token on the page: the cookie all Cloistr apps share
	require.Equal(t, http.StatusNotFound, send(info.User.Pubkey).Code)
	require.Equal(t, http.StatusConflict, send("ef"+info.User.Pubkey[2:]).Code)
	require.Contains(t, w.Body.String(), "ACCOUNT_CHANGED")
}
