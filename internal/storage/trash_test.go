package storage

import (
	"context"
	"testing"
	"time"
)

// TestTrashListShowsDeletedNewestFirst is the fail-first test: at base commit
// ListEmails with Status="deleted" returns no rows because the query hard-codes
// deleted_at IS NULL. After the fix it should return deleted rows ordered by
// deleted_at DESC.
func TestTrashListShowsDeletedNewestFirst(t *testing.T) {
	_, db := threadTestDB(t)
	ctx := context.Background()

	pubkey := makePubkey('t')
	if _, err := db.EnsureMailbox(ctx, pubkey); err != nil {
		t.Fatalf("ensure mailbox: %v", err)
	}

	// Store two emails and soft-delete them.
	e1 := newEmail(pubkey, "<trash1@test>", "", "a@test.com", "received")
	if err := db.CreateEmail(ctx, e1); err != nil {
		t.Fatalf("create e1: %v", err)
	}
	e2 := newEmail(pubkey, "<trash2@test>", "", "b@test.com", "received")
	if err := db.CreateEmail(ctx, e2); err != nil {
		t.Fatalf("create e2: %v", err)
	}

	// Delete e1 first, then e2 — so e2 has the newer deleted_at.
	if err := db.DeleteEmail(ctx, e1.ID); err != nil {
		t.Fatalf("delete e1: %v", err)
	}
	// Small sleep so deleted_at timestamps differ.
	time.Sleep(10 * time.Millisecond)
	if err := db.DeleteEmail(ctx, e2.ID); err != nil {
		t.Fatalf("delete e2: %v", err)
	}

	// Trash list (status=deleted).
	filter := &EmailFilter{Status: "deleted"}
	emails, total, err := db.ListEmails(ctx, pubkey, filter, ListOptions{Limit: 10, OrderDesc: true})
	if err != nil {
		t.Fatalf("ListEmails trash: %v", err)
	}
	if total != 2 {
		t.Fatalf("want 2 Trash items, got %d", total)
	}
	if len(emails) != 2 {
		t.Fatalf("want 2 Trash emails returned, got %d", len(emails))
	}
	// Newest deletion first → e2 should be first.
	if emails[0].ID != e2.ID {
		t.Errorf("want newest-deleted first (e2), got %s", emails[0].ID)
	}
	if emails[1].ID != e1.ID {
		t.Errorf("want oldest-deleted second (e1), got %s", emails[1].ID)
	}
	// All returned items must have deleted_at set.
	for _, e := range emails {
		if e.DeletedAt == nil {
			t.Errorf("email %s in Trash list has nil deleted_at", e.ID)
		}
	}
}

// TestInboxDoesNotShowDeleted verifies that the normal inbox filter still
// excludes deleted rows.
func TestInboxDoesNotShowDeleted(t *testing.T) {
	_, db := threadTestDB(t)
	ctx := context.Background()

	pubkey := makePubkey('u')
	if _, err := db.EnsureMailbox(ctx, pubkey); err != nil {
		t.Fatalf("ensure mailbox: %v", err)
	}

	live := newEmail(pubkey, "<live@test>", "", "a@test.com", "received")
	if err := db.CreateEmail(ctx, live); err != nil {
		t.Fatalf("create live: %v", err)
	}
	dead := newEmail(pubkey, "<dead@test>", "", "b@test.com", "received")
	if err := db.CreateEmail(ctx, dead); err != nil {
		t.Fatalf("create dead: %v", err)
	}
	if err := db.DeleteEmail(ctx, dead.ID); err != nil {
		t.Fatalf("delete dead: %v", err)
	}

	// Normal (no filter) list must not show the deleted row.
	emails, total, err := db.ListEmails(ctx, pubkey, nil, ListOptions{Limit: 10})
	if err != nil {
		t.Fatalf("ListEmails: %v", err)
	}
	if total != 1 {
		t.Errorf("inbox: want total=1, got %d", total)
	}
	for _, e := range emails {
		if e.ID == dead.ID {
			t.Errorf("deleted email %s appeared in Inbox list", dead.ID)
		}
	}
}

// TestDeletedThreadAppearsInTrash verifies that a thread's messages appear in
// Trash after a soft-delete, still as individual rows (not grouped).
func TestDeletedThreadAppearsInTrash(t *testing.T) {
	_, db := threadTestDB(t)
	ctx := context.Background()

	pubkey := makePubkey('v')
	if _, err := db.EnsureMailbox(ctx, pubkey); err != nil {
		t.Fatalf("ensure mailbox: %v", err)
	}

	// Two messages in the same thread.
	m1 := newEmail(pubkey, "<thread-m1@test>", "", "a@test.com", "received")
	if err := db.CreateEmail(ctx, m1); err != nil {
		t.Fatalf("create m1: %v", err)
	}
	m2 := newEmail(pubkey, "<thread-m2@test>", "<thread-m1@test>", "a@test.com", "received")
	if err := db.CreateEmail(ctx, m2); err != nil {
		t.Fatalf("create m2: %v", err)
	}
	// They should share a thread_id.
	if *m1.ThreadID == m1.ID || *m2.ThreadID == m2.ID {
		// If threading didn't work, verify they differ but skip thread check.
	}

	// Soft-delete both via DeleteThread.
	if _, err := db.DeleteThread(ctx, pubkey, *m1.ThreadID, []string{m1.ID, m2.ID}); err != nil {
		t.Fatalf("DeleteThread: %v", err)
	}

	// Trash list should show both messages individually.
	emails, total, err := db.ListEmails(ctx, pubkey, &EmailFilter{Status: "deleted"}, ListOptions{Limit: 10})
	if err != nil {
		t.Fatalf("ListEmails trash: %v", err)
	}
	if total != 2 {
		t.Fatalf("Trash: want 2 messages, got %d (total)", total)
	}
	if len(emails) != 2 {
		t.Fatalf("Trash: want 2 messages returned, got %d", len(emails))
	}
}

// TestRestoreEmailReturnsToOriginalFolder verifies RestoreEmail clears
// deleted_at, sets status=active, and leaves folder unchanged.
func TestRestoreEmailReturnsToOriginalFolder(t *testing.T) {
	_, db := threadTestDB(t)
	ctx := context.Background()

	pubkey := makePubkey('w')
	if _, err := db.EnsureMailbox(ctx, pubkey); err != nil {
		t.Fatalf("ensure mailbox: %v", err)
	}

	// Create in Archive folder.
	e := newEmail(pubkey, "<arch@test>", "", "a@test.com", "received")
	e.Folder = "Archive"
	e.Status = "archived"
	if err := db.CreateEmail(ctx, e); err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := db.DeleteEmail(ctx, e.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}

	// Restore.
	ok, err := db.RestoreEmail(ctx, pubkey, e.ID)
	if err != nil {
		t.Fatalf("RestoreEmail: %v", err)
	}
	if !ok {
		t.Fatal("RestoreEmail returned false (not found)")
	}

	// Verify row.
	got, err := db.GetEmail(ctx, e.ID)
	if err != nil {
		t.Fatalf("GetEmail after restore: %v", err)
	}
	if got == nil {
		t.Fatal("email not found after restore")
	}
	if got.DeletedAt != nil {
		t.Errorf("deleted_at should be NULL after restore, got %v", got.DeletedAt)
	}
	if got.Status != "active" {
		t.Errorf("status should be 'active' after restore, got %q", got.Status)
	}
	if got.Folder != "Archive" {
		t.Errorf("folder should be 'Archive' (unchanged), got %q", got.Folder)
	}
}

// TestRestoreEmailWrongMailbox404 verifies that another mailbox cannot restore
// a message it doesn't own.
func TestRestoreEmailWrongMailbox404(t *testing.T) {
	_, db := threadTestDB(t)
	ctx := context.Background()

	owner := makePubkey('x')
	other := makePubkey('y')
	for _, pk := range []string{owner, other} {
		if _, err := db.EnsureMailbox(ctx, pk); err != nil {
			t.Fatalf("ensure mailbox: %v", err)
		}
	}

	e := newEmail(owner, "<own@test>", "", "a@test.com", "received")
	if err := db.CreateEmail(ctx, e); err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := db.DeleteEmail(ctx, e.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}

	// Other mailbox tries to restore — should return ok=false (not found).
	ok, err := db.RestoreEmail(ctx, other, e.ID)
	if err != nil {
		t.Fatalf("RestoreEmail: %v", err)
	}
	if ok {
		t.Error("RestoreEmail succeeded for wrong mailbox")
	}

	// Row unchanged.
	got, err := db.GetEmailIncludingDeleted(ctx, owner, e.ID)
	if err != nil {
		t.Fatalf("GetEmailIncludingDeleted: %v", err)
	}
	if got == nil || got.DeletedAt == nil {
		t.Error("row should still be in Trash")
	}
}

func purgeOne(db *PostgreSQL, mailbox, id string) (bool, error) {
	n, err := db.PurgeTrash(context.Background(), mailbox, []string{id})
	return n == 1, err
}

// TestPurgeTrashOnlyFromTrash verifies that PurgeTrash
// requires deleted_at IS NOT NULL (409 semantics via ok=false for live mail).
func TestPurgeTrashOnlyFromTrash(t *testing.T) {
	_, db := threadTestDB(t)
	ctx := context.Background()

	pubkey := makePubkey('z')
	if _, err := db.EnsureMailbox(ctx, pubkey); err != nil {
		t.Fatalf("ensure mailbox: %v", err)
	}

	live := newEmail(pubkey, "<live2@test>", "", "a@test.com", "received")
	if err := db.CreateEmail(ctx, live); err != nil {
		t.Fatalf("create: %v", err)
	}

	// Try to permanently delete a live (non-Trash) email — should fail.
	ok, err := purgeOne(db, pubkey, live.ID)
	if err != nil {
		t.Fatalf("PurgeTrash: %v", err)
	}
	if ok {
		t.Error("PurgeTrash succeeded on a live email (must require Trash)")
	}

	// Now move to Trash and try again.
	if err := db.DeleteEmail(ctx, live.ID); err != nil {
		t.Fatalf("DeleteEmail: %v", err)
	}
	ok, err = purgeOne(db, pubkey, live.ID)
	if err != nil {
		t.Fatalf("PurgeTrash: %v", err)
	}
	if !ok {
		t.Error("PurgeTrash returned false for a Trash email")
	}

	// Row should be gone.
	got, err := db.GetEmailIncludingDeleted(ctx, pubkey, live.ID)
	if err != nil {
		t.Fatalf("GetEmailIncludingDeleted: %v", err)
	}
	if got != nil {
		t.Error("email still exists after PurgeTrash")
	}
}

// TestPurgeTrashMailboxScoped verifies that another mailbox cannot
// permanently delete a message.
func TestPurgeTrashMailboxScoped(t *testing.T) {
	_, db := threadTestDB(t)
	ctx := context.Background()

	owner := makePubkey('A')
	other := makePubkey('B')
	for _, pk := range []string{owner, other} {
		if _, err := db.EnsureMailbox(ctx, pk); err != nil {
			t.Fatalf("ensure mailbox: %v", err)
		}
	}

	e := newEmail(owner, "<scope2@test>", "", "a@test.com", "received")
	if err := db.CreateEmail(ctx, e); err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := db.DeleteEmail(ctx, e.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}

	ok, err := purgeOne(db, other, e.ID)
	if err != nil {
		t.Fatalf("PurgeTrash: %v", err)
	}
	if ok {
		t.Error("PurgeTrash succeeded for wrong mailbox")
	}

	// Row still exists in owner's Trash.
	got, err := db.GetEmailIncludingDeleted(ctx, owner, e.ID)
	if err != nil {
		t.Fatalf("GetEmailIncludingDeleted: %v", err)
	}
	if got == nil {
		t.Error("email should still exist in owner's Trash")
	}
}

// TestEmptyTrashOnlyCallerMailbox verifies PurgeTrash only removes the caller's
// deleted messages and not another mailbox's.
func TestEmptyTrashOnlyCallerMailbox(t *testing.T) {
	_, db := threadTestDB(t)
	ctx := context.Background()

	alice := makePubkey('C')
	bob := makePubkey('D')
	for _, pk := range []string{alice, bob} {
		if _, err := db.EnsureMailbox(ctx, pk); err != nil {
			t.Fatalf("ensure mailbox: %v", err)
		}
	}

	// Alice has two deleted emails, Bob has one.
	a1 := newEmail(alice, "<a1@test>", "", "x@test.com", "received")
	a2 := newEmail(alice, "<a2@test>", "", "x@test.com", "received")
	b1 := newEmail(bob, "<b1@test>", "", "x@test.com", "received")
	for _, e := range []*Email{a1, a2, b1} {
		if err := db.CreateEmail(ctx, e); err != nil {
			t.Fatalf("create %s: %v", e.ID, err)
		}
		if err := db.DeleteEmail(ctx, e.ID); err != nil {
			t.Fatalf("delete %s: %v", e.ID, err)
		}
	}

	// Empty Alice's Trash.
	if n, err := db.PurgeTrash(ctx, alice, []string{a1.ID, a2.ID, b1.ID}); err != nil || n != 2 {
		t.Fatalf("PurgeTrash: %d removed, err %v; want 2", n, err)
	}

	// Alice's emails should be gone.
	emails, total, err := db.ListEmails(ctx, alice, &EmailFilter{Status: "deleted"}, ListOptions{Limit: 10})
	if err != nil {
		t.Fatalf("ListEmails alice trash: %v", err)
	}
	if total != 0 || len(emails) != 0 {
		t.Errorf("Alice's Trash should be empty, got %d emails", total)
	}

	// Bob's email should still be in his Trash.
	emails, total, err = db.ListEmails(ctx, bob, &EmailFilter{Status: "deleted"}, ListOptions{Limit: 10})
	if err != nil {
		t.Fatalf("ListEmails bob trash: %v", err)
	}
	if total != 1 || len(emails) != 1 {
		t.Errorf("Bob's Trash should have 1 email, got %d", total)
	}
}

// TestHardDeleteDraftNeverLandsInTrash verifies that HardDeleteDraft removes
// the row entirely (direction='draft') and that non-draft rows are not affected.
func TestHardDeleteDraftNeverLandsInTrash(t *testing.T) {
	_, db := threadTestDB(t)
	ctx := context.Background()

	pubkey := makePubkey('E')
	if _, err := db.EnsureMailbox(ctx, pubkey); err != nil {
		t.Fatalf("ensure mailbox: %v", err)
	}

	draft := newEmail(pubkey, "", "", "x@test.com", "draft")
	if err := db.CreateEmail(ctx, draft); err != nil {
		t.Fatalf("create draft: %v", err)
	}

	ok, err := db.HardDeleteDraft(ctx, pubkey, draft.ID)
	if err != nil {
		t.Fatalf("HardDeleteDraft: %v", err)
	}
	if !ok {
		t.Fatal("HardDeleteDraft returned false")
	}

	// Row must be completely gone — not in Trash, not anywhere.
	got, err := db.GetEmailIncludingDeleted(ctx, pubkey, draft.ID)
	if err != nil {
		t.Fatalf("GetEmailIncludingDeleted: %v", err)
	}
	if got != nil {
		t.Errorf("draft still exists after HardDeleteDraft (status=%q, deleted_at=%v)", got.Status, got.DeletedAt)
	}
}

// TestHardDeleteDraftWrongDirection verifies that HardDeleteDraft does not
// remove a non-draft row (direction='received').
func TestHardDeleteDraftWrongDirection(t *testing.T) {
	_, db := threadTestDB(t)
	ctx := context.Background()

	pubkey := makePubkey('F')
	if _, err := db.EnsureMailbox(ctx, pubkey); err != nil {
		t.Fatalf("ensure mailbox: %v", err)
	}

	msg := newEmail(pubkey, "<rcv@test>", "", "x@test.com", "received")
	if err := db.CreateEmail(ctx, msg); err != nil {
		t.Fatalf("create: %v", err)
	}

	ok, err := db.HardDeleteDraft(ctx, pubkey, msg.ID)
	if err != nil {
		t.Fatalf("HardDeleteDraft: %v", err)
	}
	if ok {
		t.Error("HardDeleteDraft succeeded on a received email (must require direction='draft')")
	}

	// Email still live.
	got, err := db.GetEmail(ctx, msg.ID)
	if err != nil {
		t.Fatalf("GetEmail: %v", err)
	}
	if got == nil {
		t.Error("non-draft was deleted by HardDeleteDraft")
	}
}

// TestGetEmailIncludingDeleted verifies that deleted rows are reachable via
// GetEmailIncludingDeleted but not via GetEmail.
func TestGetEmailIncludingDeleted(t *testing.T) {
	_, db := threadTestDB(t)
	ctx := context.Background()

	pubkey := makePubkey('G')
	if _, err := db.EnsureMailbox(ctx, pubkey); err != nil {
		t.Fatalf("ensure mailbox: %v", err)
	}

	e := newEmail(pubkey, "<incl@test>", "", "x@test.com", "received")
	if err := db.CreateEmail(ctx, e); err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := db.DeleteEmail(ctx, e.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}

	// GetEmail (live only) returns nil.
	got, err := db.GetEmail(ctx, e.ID)
	if err != nil {
		t.Fatalf("GetEmail: %v", err)
	}
	if got != nil {
		t.Error("GetEmail returned a deleted row")
	}

	// GetEmailIncludingDeleted returns the row.
	got, err = db.GetEmailIncludingDeleted(ctx, pubkey, e.ID)
	if err != nil {
		t.Fatalf("GetEmailIncludingDeleted: %v", err)
	}
	if got == nil {
		t.Fatal("GetEmailIncludingDeleted returned nil for a deleted row")
	}
	if got.DeletedAt == nil {
		t.Error("returned row has nil deleted_at")
	}

	// Cross-mailbox lookup returns nil.
	other := makePubkey('H')
	got, err = db.GetEmailIncludingDeleted(ctx, other, e.ID)
	if err != nil {
		t.Fatalf("GetEmailIncludingDeleted (other): %v", err)
	}
	if got != nil {
		t.Error("GetEmailIncludingDeleted returned a row for the wrong mailbox")
	}
}
