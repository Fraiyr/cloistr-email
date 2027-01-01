package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gorilla/mux"
	"go.uber.org/zap"

	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/email"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/identity"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/storage"
)

// trashUser / trashUser2 are dedicated pubkeys for the trash API tests so they
// do not collide with the stranger-test keys.
const (
	trashUser  = "aa01aa01aa01aa01aa01aa01aa01aa01aa01aa01aa01aa01aa01aa01aa01aa01"
	trashUser2 = "bb02bb02bb02bb02bb02bb02bb02bb02bb02bb02bb02bb02bb02bb02bb02bb02"
)

// trashTestDB creates a fresh throwaway Postgres with migrations applied,
// creates two mailboxes, and returns the PostgreSQL handle.
func trashTestDB(t *testing.T) *storage.PostgreSQL {
	t.Helper()
	return strangerTestDB(t) // reuse the same helper (creates strangerTestUser and strangerTestUser2 mailboxes)
}

// trashTestDBCustom creates a DB with the specified pubkeys.
func trashTestDBCustom(t *testing.T, keys ...string) *storage.PostgreSQL {
	t.Helper()
	db := trashTestDB(t) // already has strangerTestUser + strangerTestUser2
	ctx := context.Background()
	for _, k := range keys {
		if k == strangerTestUser || k == strangerTestUser2 {
			continue
		}
		if _, err := db.EnsureMailbox(ctx, k); err != nil {
			t.Fatalf("ensure mailbox %s: %v", k, err)
		}
	}
	return db
}

// callRestore calls RestoreEmailV2 directly with the given caller and email id.
func callRestore(h *EmailHandler, caller, emailID string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/v2/email/"+emailID+"/restore", nil)
	req = req.WithContext(context.WithValue(req.Context(), contextKeyUserID, caller))
	req = mux.SetURLVars(req, map[string]string{"id": emailID})
	w := httptest.NewRecorder()
	h.RestoreEmailV2(w, req)
	return w
}

// callForever calls DeleteEmailForeverV2.
func callForever(h *EmailHandler, caller, emailID string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodDelete, "/api/v2/email/"+emailID+"/forever", nil)
	req = req.WithContext(context.WithValue(req.Context(), contextKeyUserID, caller))
	req = mux.SetURLVars(req, map[string]string{"id": emailID})
	w := httptest.NewRecorder()
	h.DeleteEmailForeverV2(w, req)
	return w
}

// callEmptyTrash calls EmptyTrashV2.
func callEmptyTrash(h *EmailHandler, caller string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodDelete, "/api/v2/email/trash", nil)
	req = req.WithContext(context.WithValue(req.Context(), contextKeyUserID, caller))
	w := httptest.NewRecorder()
	h.EmptyTrashV2(w, req)
	return w
}

// callDeleteEmail calls DeleteEmailV2.
func callDeleteEmail(h *EmailHandler, caller, emailID string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodDelete, "/api/v2/email/"+emailID, nil)
	req = req.WithContext(context.WithValue(req.Context(), contextKeyUserID, caller))
	req = mux.SetURLVars(req, map[string]string{"id": emailID})
	w := httptest.NewRecorder()
	h.DeleteEmailV2(w, req)
	return w
}

// callDeleteDraft calls DeleteDraftV2.
func callDeleteDraft(h *EmailHandler, caller, draftID string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodDelete, "/api/v2/email/drafts/"+draftID, nil)
	req = req.WithContext(context.WithValue(req.Context(), contextKeyUserID, caller))
	req = mux.SetURLVars(req, map[string]string{"id": draftID})
	w := httptest.NewRecorder()
	h.DeleteDraftV2(w, req)
	return w
}

// ───────────────────────────────────────────────────────────────────────────
// Test: Restore scope and folder preservation
// ───────────────────────────────────────────────────────────────────────────

func TestRestoreEmailScopeAndFolder(t *testing.T) {
	db := trashTestDBCustom(t, trashUser, trashUser2)
	svc := email.NewService(nil, nil, nil, db, zap.NewNop())
	handler := NewEmailHandler(svc, zap.NewNop())

	// Insert an email into Archive folder for trashUser and delete it.
	e := insertTestEmail(t, db, trashUser, "<restore@test>", "", "alice@test.com", trashUser, "received", "")
	if err := db.MoveEmailToFolder(context.Background(), e.ID, "Archive"); err != nil {
		t.Fatalf("move to Archive: %v", err)
	}
	if err := db.DeleteEmail(context.Background(), e.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}

	// Restore by the owner → 200.
	w := callRestore(handler, trashUser, e.ID)
	if w.Code != http.StatusOK {
		t.Fatalf("restore by owner: code %d, body %s", w.Code, w.Body.String())
	}
	var resp map[string]string
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp["status"] != "restored" {
		t.Errorf("status = %q, want 'restored'", resp["status"])
	}

	// Verify folder preserved.
	got, err := db.GetEmail(context.Background(), e.ID)
	if err != nil || got == nil {
		t.Fatalf("GetEmail after restore: err=%v, got=%v", err, got)
	}
	if got.Folder != "Archive" {
		t.Errorf("folder after restore = %q, want 'Archive'", got.Folder)
	}
	if got.DeletedAt != nil {
		t.Errorf("deleted_at should be NULL after restore")
	}

	// Restore by a different user → 404.
	// First delete again.
	if err := db.DeleteEmail(context.Background(), e.ID); err != nil {
		t.Fatalf("re-delete: %v", err)
	}
	w = callRestore(handler, trashUser2, e.ID)
	if w.Code != http.StatusNotFound {
		t.Errorf("restore by other user: code %d, want 404", w.Code)
	}

	// Email unchanged (still in Trash).
	got, err = db.GetEmailIncludingDeleted(context.Background(), trashUser, e.ID)
	if err != nil || got == nil || got.DeletedAt == nil {
		t.Errorf("email should still be in Trash: got=%v err=%v", got, err)
	}
}

// ───────────────────────────────────────────────────────────────────────────
// Test: Delete forever only from Trash, mailbox-scoped
// ───────────────────────────────────────────────────────────────────────────

func TestDeleteForeverOnlyFromTrash(t *testing.T) {
	db := trashTestDBCustom(t, trashUser, trashUser2)
	svc := email.NewService(nil, nil, nil, db, zap.NewNop())
	handler := NewEmailHandler(svc, zap.NewNop())

	// Live email: delete-forever must return 409.
	live := insertTestEmail(t, db, trashUser, "<live-forever@test>", "", "a@test.com", trashUser, "received", "")
	w := callForever(handler, trashUser, live.ID)
	if w.Code != http.StatusConflict {
		t.Errorf("delete-forever on live email: code %d, want 409", w.Code)
	}

	// Now move to Trash, then delete-forever.
	if err := db.DeleteEmail(context.Background(), live.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	w = callForever(handler, trashUser, live.ID)
	if w.Code != http.StatusOK {
		t.Fatalf("delete-forever from Trash: code %d, body %s", w.Code, w.Body.String())
	}

	// Row must be gone.
	got, err := db.GetEmailIncludingDeleted(context.Background(), trashUser, live.ID)
	if err != nil {
		t.Fatalf("GetEmailIncludingDeleted: %v", err)
	}
	if got != nil {
		t.Error("email still exists after delete-forever")
	}
}

func TestDeleteForeverMailboxScoped(t *testing.T) {
	db := trashTestDBCustom(t, trashUser, trashUser2)
	svc := email.NewService(nil, nil, nil, db, zap.NewNop())
	handler := NewEmailHandler(svc, zap.NewNop())

	e := insertTestEmail(t, db, trashUser, "<scope-forever@test>", "", "a@test.com", trashUser, "received", "")
	if err := db.DeleteEmail(context.Background(), e.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}

	// Other user tries delete-forever → 409 (not in their Trash).
	w := callForever(handler, trashUser2, e.ID)
	if w.Code != http.StatusConflict {
		t.Errorf("delete-forever by other user: code %d, want 409", w.Code)
	}

	// Row still exists.
	got, err := db.GetEmailIncludingDeleted(context.Background(), trashUser, e.ID)
	if err != nil || got == nil {
		t.Errorf("email should still exist: got=%v err=%v", got, err)
	}
}

// ───────────────────────────────────────────────────────────────────────────
// Test: Empty Trash only empties the caller's Trash
// ───────────────────────────────────────────────────────────────────────────

func TestEmptyTrashOnlyCallerTrash(t *testing.T) {
	db := trashTestDBCustom(t, trashUser, trashUser2)
	svc := email.NewService(nil, nil, nil, db, zap.NewNop())
	handler := NewEmailHandler(svc, zap.NewNop())

	ctx := context.Background()

	// trashUser has two deleted emails.
	e1 := insertTestEmail(t, db, trashUser, "<et1@test>", "", "a@test.com", trashUser, "received", "")
	e2 := insertTestEmail(t, db, trashUser, "<et2@test>", "", "a@test.com", trashUser, "received", "")
	// trashUser2 has one deleted email.
	e3 := insertTestEmail(t, db, trashUser2, "<et3@test>", "", "a@test.com", trashUser2, "received", "")

	for _, e := range []*storage.Email{e1, e2, e3} {
		if err := db.DeleteEmail(ctx, e.ID); err != nil {
			t.Fatalf("delete %s: %v", e.ID, err)
		}
	}

	w := callEmptyTrash(handler, trashUser)
	if w.Code != http.StatusOK {
		t.Fatalf("empty trash: code %d, body %s", w.Code, w.Body.String())
	}

	// trashUser's emails gone.
	for _, id := range []string{e1.ID, e2.ID} {
		got, err := db.GetEmailIncludingDeleted(ctx, trashUser, id)
		if err != nil {
			t.Fatalf("GetEmailIncludingDeleted: %v", err)
		}
		if got != nil {
			t.Errorf("email %s should be gone after EmptyTrash", id)
		}
	}

	// trashUser2's email intact.
	got, err := db.GetEmailIncludingDeleted(ctx, trashUser2, e3.ID)
	if err != nil {
		t.Fatalf("GetEmailIncludingDeleted (other): %v", err)
	}
	if got == nil {
		t.Error("other user's Trash email was removed by EmptyTrash")
	}
}

// ───────────────────────────────────────────────────────────────────────────
// Test: Draft hard-delete via DeleteEmailV2 (never lands in Trash)
// ───────────────────────────────────────────────────────────────────────────

func TestDeleteEmailV2OnDraftHardDeletes(t *testing.T) {
	db := trashTestDBCustom(t, trashUser)
	svc := email.NewService(nil, nil, nil, db, zap.NewNop())
	handler := NewEmailHandler(svc, zap.NewNop())

	ctx := context.Background()
	draft := insertTestEmail(t, db, trashUser, "", "", "me@test.com", trashUser, "draft", "")

	// DELETE /api/v2/email/{id} on a draft must 200 and hard-delete.
	w := callDeleteEmail(handler, trashUser, draft.ID)
	if w.Code != http.StatusOK {
		t.Fatalf("delete draft via /email/{id}: code %d, body %s", w.Code, w.Body.String())
	}

	// Row must not appear in Trash.
	emails, _, err := db.ListEmails(ctx, trashUser, &storage.EmailFilter{Status: "deleted"}, storage.ListOptions{Limit: 10})
	if err != nil {
		t.Fatalf("ListEmails trash: %v", err)
	}
	for _, e := range emails {
		if e.ID == draft.ID {
			t.Error("draft appeared in Trash after DELETE /email/{id}")
		}
	}

	// Row must be completely gone.
	got, err := db.GetEmailIncludingDeleted(ctx, trashUser, draft.ID)
	if err != nil {
		t.Fatalf("GetEmailIncludingDeleted: %v", err)
	}
	if got != nil {
		t.Errorf("draft still exists after DELETE /email/{id}: status=%q, deleted_at=%v", got.Status, got.DeletedAt)
	}
}

// ───────────────────────────────────────────────────────────────────────────
// Test: Draft hard-delete via DeleteDraftV2
// ───────────────────────────────────────────────────────────────────────────

func TestDeleteDraftV2HardDeletes(t *testing.T) {
	db := trashTestDBCustom(t, trashUser, trashUser2)
	svc := email.NewService(nil, nil, nil, db, zap.NewNop())
	handler := NewEmailHandler(svc, zap.NewNop())

	ctx := context.Background()
	draft := insertTestEmail(t, db, trashUser, "", "", "me@test.com", trashUser, "draft", "")

	// Another user's DELETE → 404.
	w := callDeleteDraft(handler, trashUser2, draft.ID)
	if w.Code != http.StatusNotFound {
		t.Errorf("other user delete draft: code %d, want 404", w.Code)
	}

	// Owner's DELETE → 200 and hard-delete.
	w = callDeleteDraft(handler, trashUser, draft.ID)
	if w.Code != http.StatusOK {
		t.Fatalf("delete draft: code %d, body %s", w.Code, w.Body.String())
	}

	// Row must not appear in Trash.
	emails, _, err := db.ListEmails(ctx, trashUser, &storage.EmailFilter{Status: "deleted"}, storage.ListOptions{Limit: 10})
	if err != nil {
		t.Fatalf("ListEmails trash: %v", err)
	}
	for _, e := range emails {
		if e.ID == draft.ID {
			t.Error("draft appeared in Trash after DeleteDraftV2")
		}
	}

	// Row gone.
	got, err := db.GetEmailIncludingDeleted(ctx, trashUser, draft.ID)
	if err != nil {
		t.Fatalf("GetEmailIncludingDeleted: %v", err)
	}
	if got != nil {
		t.Error("draft still exists after DeleteDraftV2")
	}
}

// TestDeleteDraftV2RefusesNonDraft verifies that DELETE /drafts/{id} on a
// non-draft email (received/sent) returns 404.
func TestDeleteDraftV2RefusesNonDraft(t *testing.T) {
	db := trashTestDBCustom(t, trashUser)
	svc := email.NewService(nil, nil, nil, db, zap.NewNop())
	handler := NewEmailHandler(svc, zap.NewNop())

	msg := insertTestEmail(t, db, trashUser, "<rcvd2@test>", "", "a@test.com", trashUser, "received", "")

	w := callDeleteDraft(handler, trashUser, msg.ID)
	if w.Code != http.StatusNotFound {
		t.Errorf("delete non-draft via /drafts/{id}: code %d, want 404", w.Code)
	}

	// Email still live.
	got, err := db.GetEmail(context.Background(), msg.ID)
	if err != nil || got == nil {
		t.Errorf("email should still exist: got=%v err=%v", got, err)
	}
}

// A page that hears "not found" drops the message, so trouble with the database
// must not sound like it.
func TestGetEmailTellsMissingFromBroken(t *testing.T) {
	db := trashTestDBCustom(t, trashUser, trashUser2)
	ids := identity.NewService(oneAddress{a: &identity.UnifiedAddress{Npub: trashUser, LocalPart: "me", Email: "me@cloistr.xyz", Verified: true}}, nil, zap.NewNop())
	svc := email.NewService(ids, nil, nil, db, zap.NewNop())
	h := NewEmailHandler(svc, zap.NewNop())
	theirs := insertTestEmail(t, db, trashUser2, "<theirs@get.test>", "", "a@x", "b@x", "received", "")
	get := func(id string) int {
		req := httptest.NewRequest(http.MethodGet, "/api/v2/email/"+id, nil)
		req = req.WithContext(context.WithValue(req.Context(), contextKeyUserID, trashUser))
		w := httptest.NewRecorder()
		h.GetEmailV2(w, mux.SetURLVars(req, map[string]string{"id": id}))
		return w.Code
	}
	const missing = "00000000-0000-4000-8000-000000000001"
	for what, id := range map[string]string{"missing": missing, "somebody else's": theirs.ID, "not an id": "nonsense"} {
		if code := get(id); code != http.StatusNotFound {
			t.Errorf("%s: %d, want 404", what, code)
		}
	}
	_ = db.Close()
	if code := get(missing); code != http.StatusInternalServerError {
		t.Errorf("database gone: %d, want 500", code)
	}
}
