package email

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"testing"
	"time"

	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/encryption"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/storage"
	"go.uber.org/zap"
)

// slowSigner answers every decrypt after a delay, or never within it.
type slowSigner struct {
	*localNIP44Signer
	delay time.Duration
}

func (s slowSigner) CanDecrypt() bool { return true }
func (s slowSigner) Decrypt(ctx context.Context, _, _ string) (string, error) {
	select {
	case <-time.After(s.delay):
		return "opened", nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

type slowStore struct{ s slowSigner }

func (r slowStore) GetSigner(context.Context, string) (encryption.Signer, error) { return r.s, nil }
func (slowStore) SetSignerType(context.Context, string, encryption.SignerType) error {
	return nil
}

func openLongThread(t *testing.T, messages int, delay time.Duration) (took time.Duration, opened, sealed int) {
	t.Helper()
	f := newInboundFixture(t)
	pk, addr := f.user(t)
	if _, err := f.db.EnsureMailbox(context.Background(), pk); err != nil {
		t.Fatal(err)
	}
	server, id := "server", ""
	for i := range messages {
		msgID, parent := fmt.Sprintf("<%d.%s>", i, addr), fmt.Sprintf("<%d.%s>", i-1, addr)
		e := &storage.Email{MailboxPubkey: pk, MessageID: &msgID, FromAddress: addr, ToAddress: "b@x.test", Body: "CT",
			Direction: "sent", IsEncrypted: true, EncryptionMode: &server, SenderNpub: &pk}
		if i > 0 {
			e.InReplyTo = &parent
		}
		if err := f.db.CreateEmail(context.Background(), e); err != nil {
			t.Fatal(err)
		}
		id = *e.ThreadID
	}
	enc := encryption.NewEncryptionService(slowStore{slowSigner{&localNIP44Signer{pubkey: pk}, delay}}, zap.NewNop())
	svc := NewService(nil, nil, enc, f.db, zap.NewNop())
	start := time.Now()
	got, err := svc.GetThreadMessages(context.Background(), pk, id, true)
	took = time.Since(start)
	if err != nil || len(got) != messages {
		t.Fatalf("%d messages, %v", len(got), err)
	}
	for _, m := range got {
		if m.Body == "opened" {
			opened++
		} else if m.RequiresClientDecryption && m.EncryptedBody == "CT" {
			sealed++
		}
	}
	return took, opened, sealed
}

func TestLongThreadIsDecryptedInParallel(t *testing.T) {
	took, opened, _ := openLongThread(t, 30, 100*time.Millisecond)
	if opened != 30 || took > 2*time.Second { // one at a time takes 3s
		t.Errorf("opened %d of 30 in %s", opened, took)
	}
}

// A signer that never answers must not hold the conversation back.
func TestSilentSignerLeavesThreadEncrypted(t *testing.T) {
	defer func(d time.Duration) { threadDecryptBudget = d }(threadDecryptBudget)
	threadDecryptBudget = 200 * time.Millisecond
	took, opened, sealed := openLongThread(t, 20, time.Hour)
	if opened != 0 || sealed != 20 || took > 2*time.Second {
		t.Errorf("after %s: opened %d, left encrypted %d, want 0 and 20", took, opened, sealed)
	}
}

func TestMeasureThreadDecrypt(t *testing.T) {
	if os.Getenv("MEASURE") == "" {
		t.Skip("set MEASURE to print timings")
	}
	for _, n := range []int{10, 50, 100} {
		for _, ms := range []string{"100", "300", "1000"} {
			d, _ := strconv.Atoi(ms)
			took, opened, sealed := openLongThread(t, n, time.Duration(d)*time.Millisecond)
			t.Logf("%3d messages, signer %4sms: %5.1fs, opened %d, left encrypted %d", n, ms, took.Seconds(), opened, sealed)
		}
	}
	took, opened, sealed := openLongThread(t, 20, time.Hour)
	t.Logf(" 20 messages, signer silent: %5.1fs, opened %d, left encrypted %d", took.Seconds(), opened, sealed)
}
