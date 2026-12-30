package email

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/blossom"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/storage"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/testdb"
	"github.com/nbd-wtf/go-nostr"
	"go.uber.org/zap"
)

// ownedBlobs is a Blossom that deletes as cloistr-blossom does: for the owner
// only, and only the blob the LAST x tag names.
type ownedBlobs struct {
	owner  map[string]string
	broken bool
}

func (b *ownedBlobs) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	hash := strings.TrimPrefix(r.URL.Path, "/")
	raw, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(r.Header.Get("Authorization"), "Nostr "))
	var ev nostr.Event
	_ = json.Unmarshal(raw, &ev)
	verb, x := "", ""
	for _, t := range ev.Tags {
		switch t[0] {
		case "t":
			verb = t[1]
		case "x":
			x = t[1]
		}
	}
	ok, _ := ev.CheckSignature()
	switch {
	case b.broken:
		w.WriteHeader(http.StatusServiceUnavailable)
	case b.owner[hash] == "":
		w.WriteHeader(http.StatusNotFound)
	case r.Method != http.MethodDelete || !ok || verb != "delete" || x != hash || ev.PubKey != b.owner[hash]:
		w.WriteHeader(http.StatusBadRequest)
	default:
		delete(b.owner, hash)
	}
}

func deleteAuth(t *testing.T, sk, verb, hash string, valid time.Duration) *nostr.Event {
	t.Helper()
	ev := &nostr.Event{Kind: 24242, CreatedAt: nostr.Now(), Tags: nostr.Tags{
		{"t", verb}, {"x", hash}, {"expiration", strconv.FormatInt(time.Now().Add(valid).Unix(), 10)},
	}}
	if err := ev.Sign(sk); err != nil {
		t.Fatal(err)
	}
	return ev
}

func TestDeleteForeverTakesTheStoredFilesToo(t *testing.T) {
	ctx := context.Background()
	db, err := storage.NewPostgres(testdb.Fresh(t), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	userKey, serviceKey := nostr.GeneratePrivateKey(), nostr.GeneratePrivateKey()
	user, _ := nostr.GetPublicKey(userKey)
	service, _ := nostr.GetPublicKey(serviceKey)
	if _, err := db.EnsureMailbox(ctx, user); err != nil {
		t.Fatal(err)
	}
	blobs := &ownedBlobs{owner: map[string]string{}}
	ts := httptest.NewServer(blobs)
	t.Cleanup(ts.Close)
	auth, err := blossom.NewLocalAuthSigner(serviceKey)
	if err != nil {
		t.Fatal(err)
	}
	svc := NewService(nil, nil, nil, db, zap.NewNop()).WithAttachmentSealing(nil, auth)
	svc.blossomServers = []blossom.Server{{URL: ts.URL}}

	hash := func(c string) string { return strings.Repeat(c, 64) }
	// message stores one with the named files; upper case marks a sealed one.
	message := func(trashed bool, files ...string) string {
		e := &storage.Email{MailboxPubkey: user, FromAddress: "a@x", ToAddress: "b@x", Subject: "s", Body: "b", Direction: "received"}
		if err := db.CreateEmail(ctx, e); err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			h, owner := hash(strings.ToLower(f)), user
			att := &storage.Attachment{EmailID: e.ID, Filename: f, BlossomSHA256: &h}
			if f != strings.ToLower(f) {
				key := "wrapped"
				att.BlobKey, owner = &key, service
			}
			if err := db.CreateAttachment(ctx, att); err != nil {
				t.Fatal(err)
			}
			blobs.owner[h] = owner
		}
		if trashed {
			if err := db.DeleteEmail(ctx, e.ID); err != nil {
				t.Fatal(err)
			}
		}
		return e.ID
	}
	exists := func(id string) bool {
		e, err := db.GetEmailIncludingDeleted(ctx, user, id)
		if err != nil {
			t.Fatal(err)
		}
		return e != nil
	}

	live := message(false, "a")
	if _, err := svc.DeleteForever(ctx, user, PurgeRequest{EmailID: live}); err != ErrNotInTrash {
		t.Fatalf("a message outside Trash: err %v, want ErrNotInTrash", err)
	}

	// Two files of the user's own and one of the service's.
	m := message(true, "b", "c", "D")
	res, err := svc.DeleteForever(ctx, user, PurgeRequest{EmailID: m})
	if err != nil || !slices.Equal(res.NeedAuth, []string{hash("b"), hash("c")}) || res.Deleted != 0 {
		t.Fatalf("without signatures: %+v, %v", res, err)
	}
	if !exists(m) || len(blobs.owner) != 4 {
		t.Fatal("something was deleted before the user signed")
	}
	good := []*nostr.Event{deleteAuth(t, userKey, "delete", hash("b"), time.Minute), deleteAuth(t, userKey, "delete", hash("c"), time.Minute)}
	for name, bad := range map[string]*nostr.Event{
		"for uploading":     deleteAuth(t, userKey, "upload", hash("c"), time.Minute),
		"by somebody else":  deleteAuth(t, nostr.GeneratePrivateKey(), "delete", hash("c"), time.Minute),
		"expired":           deleteAuth(t, userKey, "delete", hash("c"), -time.Minute),
		"missing (null)":    nil,
		"for another file ": deleteAuth(t, userKey, "delete", hash("e"), time.Minute),
	} {
		if res, err := svc.DeleteForever(ctx, user, PurgeRequest{EmailID: m, Auths: []*nostr.Event{good[0], bad}}); err != nil || !slices.Equal(res.NeedAuth, []string{hash("c")}) {
			t.Errorf("a signature %s: %+v, %v", name, res, err)
		}
	}

	blobs.broken = true
	if res, err := svc.DeleteForever(ctx, user, PurgeRequest{EmailID: m, Auths: good}); err != nil || len(res.Kept) != 1 || res.Deleted != 0 || !exists(m) {
		t.Fatalf("file server down: %+v, %v; the message must stay", res, err)
	}
	blobs.broken = false
	if res, err := svc.DeleteForever(ctx, user, PurgeRequest{EmailID: m, Auths: good}); err != nil || res.Deleted != 1 || exists(m) {
		t.Fatalf("with signatures: %+v, %v", res, err)
	}
	if len(blobs.owner) != 1 || blobs.owner[hash("a")] == "" {
		t.Errorf("files left: %v, want only the live message's", blobs.owner)
	}

	// Emptying Trash works in batches and spares everything else.
	for range purgeBatch + 3 {
		message(true)
	}
	message(true, "F")
	res, err = svc.DeleteForever(ctx, user, PurgeRequest{})
	if err != nil || res.Deleted != purgeBatch || res.Remaining != 4 {
		t.Fatalf("first batch: %+v, %v", res, err)
	}
	res, err = svc.DeleteForever(ctx, user, PurgeRequest{})
	if err != nil || res.Deleted != 4 || res.Remaining != 0 {
		t.Fatalf("second batch: %+v, %v", res, err)
	}
	if !exists(live) || blobs.owner[hash("f")] != "" {
		t.Error("emptying Trash took live mail, or left a file behind")
	}
}
