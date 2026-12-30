package email

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/blossom"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/storage"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/testdb"
	"github.com/nbd-wtf/go-nostr"
	"go.uber.org/zap"
)

type purgeEnv struct {
	svc   *Service
	db    *storage.PostgreSQL
	user  string
	files map[string]bool
	onDel func(hash string)
}

func purgeSetup(t *testing.T) *purgeEnv {
	ctx := context.Background()
	db, err := storage.NewPostgres(testdb.Fresh(t), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	e := &purgeEnv{db: db, files: map[string]bool{}}
	e.user, _ = nostr.GetPublicKey(nostr.GeneratePrivateKey())
	if _, err := db.EnsureMailbox(ctx, e.user); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := strings.TrimPrefix(r.URL.Path, "/")
		delete(e.files, h)
		if e.onDel != nil {
			e.onDel(h)
		}
	}))
	t.Cleanup(ts.Close)
	auth, err := blossom.NewLocalAuthSigner(nostr.GeneratePrivateKey())
	if err != nil {
		t.Fatal(err)
	}
	e.svc = NewService(nil, nil, nil, db, zap.NewNop()).WithAttachmentSealing(nil, auth)
	e.svc.blossomServers = []blossom.Server{{URL: ts.URL}}
	return e
}

func hashOf(file string) string { return strings.Repeat(file, 64) }

func (e *purgeEnv) mail(t *testing.T, direction, file string, trash bool) string {
	ctx := context.Background()
	m := &storage.Email{MailboxPubkey: e.user, FromAddress: "a@x", ToAddress: "b@x", Subject: "s", Body: "b", Direction: direction}
	if err := e.db.CreateEmail(ctx, m); err != nil {
		t.Fatal(err)
	}
	if file != "" {
		h, key := hashOf(file), "wrapped"
		if err := e.db.CreateAttachment(ctx, &storage.Attachment{EmailID: m.ID, Filename: file, BlossomSHA256: &h, BlobKey: &key}); err != nil {
			t.Fatal(err)
		}
		e.files[h] = true
	}
	if trash {
		if err := e.db.DeleteEmail(ctx, m.ID); err != nil {
			t.Fatal(err)
		}
	}
	return m.ID
}

// Restored in another tab while Empty Trash runs.
func TestPurgeRestoreDuringPurge(t *testing.T) {
	e := purgeSetup(t)
	id := e.mail(t, "received", "a", true)
	restored := false
	e.onDel = func(string) {
		restored = e.svc.RestoreEmail(context.Background(), e.user, id) == nil
	}
	res, err := e.svc.DeleteForever(context.Background(), e.user, PurgeRequest{})
	live, _ := e.db.GetEmail(context.Background(), id)
	t.Logf("res %+v err %v restored %v live %v file left %v", res, err, restored, live != nil, len(e.files) > 0)
	if live != nil && len(e.files) == 0 {
		t.Error("message is live again and its file is gone")
	}
}

// The tab is closed while Empty Trash runs.
func TestPurgeTabClosedDuringPurge(t *testing.T) {
	e := purgeSetup(t)
	names := []string{"a", "b", "c"}
	ids := map[string]string{}
	for _, n := range names {
		ids[n] = e.mail(t, "received", n, true)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	n := 0
	e.onDel = func(string) {
		if n++; n == 3 {
			cancel()
		}
	}
	res, err := e.svc.DeleteForever(ctx, e.user, PurgeRequest{})
	var broken []string
	for _, name := range names {
		m, _ := e.db.GetEmailIncludingDeleted(context.Background(), e.user, ids[name])
		if m != nil && !e.files[hashOf(name)] {
			broken = append(broken, name)
		}
	}
	slices.Sort(broken)
	t.Logf("res %+v err %v; still in Trash without their file: %v", res, err, broken)
	if len(broken) > 1 {
		t.Error("more than the one message in progress lost its file but can still be restored")
	}
}

// Two rows naming one stored file (a client that sends the same ciphertext twice).
func TestPurgeSharedFile(t *testing.T) {
	e := purgeSetup(t)
	keep := e.mail(t, "sent", "a", false)
	e.mail(t, "sent", "a", true)
	if _, err := e.svc.DeleteForever(context.Background(), e.user, PurgeRequest{}); err != nil {
		t.Fatal(err)
	}
	if m, _ := e.db.GetEmail(context.Background(), keep); m != nil && len(e.files) == 0 {
		t.Error("the live message lost its file")
	}
}

// Drafts deleted by the previous version after every send, and by the bulk bar now.
func TestPurgeDraftsInTrash(t *testing.T) {
	e := purgeSetup(t)
	ctx := context.Background()
	inTrash := func() int {
		_, total, err := e.db.ListEmails(ctx, e.user, &storage.EmailFilter{Status: "deleted"}, storage.ListOptions{Limit: 25, OrderDesc: true})
		if err != nil {
			t.Fatal(err)
		}
		return total
	}
	e.mail(t, "draft", "", true)
	if n := inTrash(); n != 0 {
		t.Errorf("an old, already sent draft shows in Trash: %d", n)
	}
	before := inTrash()
	id := e.mail(t, "draft", "", false)
	if err := e.svc.BulkAction(ctx, e.user, &BulkActionRequest{IDs: []string{id}, Action: "delete"}); err != nil {
		t.Fatal(err)
	}
	if n := inTrash(); n != before {
		t.Errorf("a draft deleted from the bulk bar lands in Trash: %d, before %d", n, before)
	}
}

// Emptying goes past messages whose files cannot be deleted, and spares mail
// deleted after it began.
func TestPurgeReachesOlderMailAndSparesLater(t *testing.T) {
	e := purgeSetup(t)
	ctx := context.Background()
	older := e.mail(t, "received", "", true)
	e.mail(t, "received", "a", true)
	e.svc.serviceAuth = nil // nobody can delete the newer one's file
	first, err := e.svc.DeleteForever(ctx, e.user, PurgeRequest{})
	if err != nil || first.Deleted != 1 || len(first.Kept) != 1 {
		t.Fatalf("first: %+v, %v", first, err)
	}
	if m, _ := e.db.GetEmailIncludingDeleted(ctx, e.user, older); m != nil {
		t.Error("the older message was not reached")
	}
	later := e.mail(t, "received", "", true)
	second, err := e.svc.DeleteForever(ctx, e.user, PurgeRequest{Before: first.Before, Skip: first.Kept})
	if err != nil || second.Deleted != 0 || second.Remaining != 0 {
		t.Fatalf("second: %+v, %v", second, err)
	}
	if m, _ := e.db.GetEmailIncludingDeleted(ctx, e.user, later); m == nil {
		t.Error("mail deleted after emptying began was removed")
	}
}

// Start-up removes drafts that are deleted, and nothing else.
func TestRemoveDeletedDrafts(t *testing.T) {
	e := purgeSetup(t)
	ctx := context.Background()
	keep := map[string]string{
		"a draft being written":       e.mail(t, "draft", "", false),
		"received mail in Trash":      e.mail(t, "received", "", true),
		"a deleted draft with a file": e.mail(t, "draft", "a", true),
		"received mail outside Trash": e.mail(t, "received", "", false),
	}
	gone := e.mail(t, "draft", "", true)
	if n, err := e.db.RemoveDeletedDrafts(ctx); err != nil || n != 1 {
		t.Fatalf("removed %d, %v; want 1", n, err)
	}
	for what, id := range keep {
		if m, _ := e.db.GetEmailIncludingDeleted(ctx, e.user, id); m == nil {
			t.Errorf("%s was removed", what)
		}
	}
	if m, _ := e.db.GetEmailIncludingDeleted(ctx, e.user, gone); m != nil {
		t.Error("the deleted draft is still there")
	}
}
