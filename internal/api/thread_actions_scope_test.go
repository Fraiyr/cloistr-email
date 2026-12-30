package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gorilla/mux"
	"go.uber.org/zap"

	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/email"
)

// TestThreadActionsOnAnotherMailboxAre404: PATCH read/unread/archive and
// DELETE on a thread that is not the caller's answer 404 and change nothing.
// They used to answer 200 for a silent no-op, which looked like success.
func TestThreadActionsOnAnotherMailboxAre404(t *testing.T) {
	db := strangerTestDB(t)
	svc := email.NewService(nil, nil, nil, db, zap.NewNop())
	handler := NewEmailHandler(svc, zap.NewNop())

	owner, other := strangerTestUser, strangerTestUser2
	e := insertTestEmail(t, db, owner, "<scope@thread.test>", "", "alice@test.com", owner, "received", "")
	threadID := *e.ThreadID

	body := `{"ids":["` + e.ID + `"]}`
	call := func(method, action, caller string) int {
		path := "/api/v2/email/thread/" + threadID
		if action != "" {
			path += "/" + action
		}
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req = req.WithContext(context.WithValue(req.Context(), contextKeyUserID, caller))
		req = mux.SetURLVars(req, map[string]string{"thread_id": threadID})
		w := httptest.NewRecorder()
		if method == http.MethodDelete {
			handler.DeleteThreadV2(w, req)
		} else {
			handler.PatchThreadActionV2(w, req)
		}
		if strings.Contains(w.Body.String(), threadID) {
			t.Errorf("%s %s: response echoes the thread id", method, action)
		}
		return w.Code
	}

	for _, action := range []string{"read", "unread", "archive"} {
		if code := call(http.MethodPatch, action, other); code != http.StatusNotFound {
			t.Errorf("PATCH %s by another mailbox: code %d, want 404", action, code)
		}
	}
	if code := call(http.MethodDelete, "", other); code != http.StatusNotFound {
		t.Errorf("DELETE by another mailbox: code %d, want 404", code)
	}

	got, err := db.GetEmail(context.Background(), e.ID)
	if err != nil {
		t.Fatalf("GetEmail: %v", err)
	}
	if got.ReadAt != nil || got.Folder != "INBOX" || got.DeletedAt != nil {
		t.Errorf("another mailbox changed the message: read_at=%v folder=%q deleted_at=%v", got.ReadAt, got.Folder, got.DeletedAt)
	}

	// The owner's own actions still work, and after DELETE the thread is gone.
	if code := call(http.MethodPatch, "read", owner); code != http.StatusOK {
		t.Errorf("owner PATCH read: code %d, want 200", code)
	}
	named := body
	for _, body = range []string{"", "{}", `{"ids":[]}`, `{"ids":["x"]}`} {
		if code := call(http.MethodDelete, "", owner); code != http.StatusBadRequest {
			t.Errorf("DELETE with body %q: code %d, want 400", body, code)
		}
	}
	body = named
	if code := call(http.MethodDelete, "", owner); code != http.StatusOK {
		t.Errorf("owner DELETE: code %d, want 200", code)
	}
	if code := call(http.MethodDelete, "", owner); code != http.StatusNotFound {
		t.Errorf("second DELETE: code %d, want 404", code)
	}
}
