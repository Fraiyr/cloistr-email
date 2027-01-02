package auth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/nbd-wtf/go-nostr"
	"github.com/nbd-wtf/go-nostr/nip44"
	"go.uber.org/zap"
)

// signerRelay is a relay with the person's signer behind it.
type signerRelay struct {
	atRequest string // "ok+answer", "answer, no ok, hang up", "hang up", "refuse", "silent ok+answer"
	atREQ     string // "hang up"
}

func (s signerRelay) start(t *testing.T) (*NIP46Handler, string) {
	t.Helper()
	signerKey, clientKey := nostr.GeneratePrivateKey(), nostr.GeneratePrivateKey()
	signerPub, _ := nostr.GetPublicKey(signerKey)
	clientPub, _ := nostr.GetPublicKey(clientKey)
	shared, err := nip44.GenerateConversationKey(clientPub, signerKey)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = c.CloseNow() }()
		say := func(v ...any) {
			b, _ := json.Marshal(v)
			_ = c.Write(r.Context(), websocket.MessageText, b)
		}
		subID := ""
		for {
			_, raw, err := c.Read(r.Context())
			if err != nil {
				return
			}
			var msg []json.RawMessage
			_ = json.Unmarshal(raw, &msg)
			switch string(msg[0]) {
			case `"REQ"`:
				if s.atREQ == "hang up" {
					return
				}
				_ = json.Unmarshal(msg[1], &subID)
				say("EOSE", subID)
			case `"EVENT"`:
				var ev nostr.Event
				_ = json.Unmarshal(msg[1], &ev)
				if s.atRequest == "refuse" {
					say("OK", ev.ID, false, "blocked: not here")
					continue
				}
				if s.atRequest == "hang up" {
					return
				}
				plain, err := nip44.Decrypt(ev.Content, shared)
				if err != nil {
					t.Errorf("the signer cannot read the request: %v", err)
					return
				}
				var req NIP46Request
				_ = json.Unmarshal([]byte(plain), &req)
				result := req.Method + ":" + strings.Join(req.Params, "|")
				if req.Method == "sign_event" {
					var signed nostr.Event
					_ = json.Unmarshal([]byte(req.Params[0]), &signed)
					_ = signed.Sign(signerKey)
					b, _ := json.Marshal(signed)
					result = string(b)
				}
				answer, _ := json.Marshal(NIP46Response{ID: req.ID, Result: result})
				sealed, _ := nip44.Encrypt(string(answer), shared)
				reply := nostr.Event{Kind: 24133, CreatedAt: nostr.Now(), Tags: nostr.Tags{{"p", clientPub}}, Content: sealed}
				_ = reply.Sign(signerKey)
				if s.atRequest == "ok+answer" {
					say("OK", ev.ID, true, "")
				}
				say("EVENT", subID, reply)
				if s.atRequest == "answer, no ok, hang up" {
					// go-nostr hands an event over in a goroutine of its own, and
					// drops it if the connection ends in the same instant.
					time.Sleep(200 * time.Millisecond)
					return
				}
			}
		}
	}))
	t.Cleanup(server.Close)
	h := &NIP46Handler{logger: zap.NewNop(), connections: map[string]*BunkerConnection{signerPub: {
		BunkerPubkey: signerPub, UserPubkey: signerPub, RelayURL: "ws" + strings.TrimPrefix(server.URL, "http"),
		ClientPrivateKey: clientKey, Connected: true,
	}}}
	return h, signerPub
}

func TestRemoteSignerAnswers(t *testing.T) {
	peer := strings.Repeat("ab", 32)
	for _, how := range []string{"ok+answer", "silent ok+answer", "answer, no ok, hang up"} {
		t.Run(how, func(t *testing.T) {
			// Each round has new keys.
			for range 8 {
				h, user := signerRelay{atRequest: how}.start(t)
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				if got, err := h.EncryptContent(ctx, user, peer, "hello"); err != nil || got != "nip44_encrypt:"+peer+"|hello" {
					t.Errorf("encrypt: %q, %v", got, err)
				}
				if got, err := h.DecryptContent(ctx, user, peer, "sealed"); err != nil || got != "nip44_decrypt:"+peer+"|sealed" {
					t.Errorf("decrypt: %q, %v", got, err)
				}
				ev := nostr.Event{Kind: 24242, CreatedAt: nostr.Now(), Tags: nostr.Tags{{"t", "upload"}}, Content: "c"}
				if err := h.SignEvent(ctx, user, &ev); err != nil {
					t.Errorf("sign: %v", err)
				} else if ok, err := ev.CheckSignature(); !ok || err != nil || ev.PubKey != user {
					t.Errorf("signed event does not verify: %v", err)
				}
				cancel()
			}
		})
	}
}

// A relay that goes away or refuses while an answer is awaited is an error, at
// once, and never stops the service.
func TestRemoteSignerRelayGoesAway(t *testing.T) {
	for name, tc := range map[string]struct {
		relay signerRelay
		want  error
	}{
		"with the request":      {signerRelay{atRequest: "hang up"}, errSignerRelayLost},
		"with the subscription": {signerRelay{atREQ: "hang up"}, nil},
		"refuses the request":   {signerRelay{atRequest: "refuse"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			h, user := tc.relay.start(t)
			began := time.Now()
			_, encErr := h.EncryptContent(context.Background(), user, user, "x")
			_, decErr := h.DecryptContent(context.Background(), user, user, "x")
			signErr := h.SignEvent(context.Background(), user, &nostr.Event{Kind: 1})
			for what, err := range map[string]error{"encrypt": encErr, "decrypt": decErr, "sign": signErr} {
				if err == nil || tc.want != nil && !errors.Is(err, tc.want) {
					t.Errorf("%s: err = %v, want %v", what, err, tc.want)
				}
			}
			if took := time.Since(began); took > 5*time.Second {
				t.Errorf("took %v", took)
			}
		})
	}
}

func TestRemoteSignerTimeIsOver(t *testing.T) {
	h, user := signerRelay{atRequest: "ignore"}.start(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := h.EncryptContent(ctx, user, user, "x"); err == nil {
		t.Error("no error after the time was over")
	}
}
