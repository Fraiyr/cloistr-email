package storage

import (
	"context"
	"errors"
	"strings"
	"testing"

	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/identity"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/testdb"
	"go.uber.org/zap"
)

// Nobody sends as an address that is not theirs at that moment. Mail keeps no
// copy of who owns what: it reads cloistr-me's own table for every message, so
// what cloistr-me changes counts for the next one.
//
// Needs a Postgres; see internal/testdb.
func TestSenderMustOwnTheAddressNow(t *testing.T) {
	ctx := context.Background()
	db, err := NewPostgres(testdb.Fresh(t), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.DB().Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	// The table and its rules as cloistr-me has them.
	exec(`CREATE TABLE public.addresses (
		id SERIAL PRIMARY KEY, username VARCHAR(50) NOT NULL, domain VARCHAR(255) NOT NULL DEFAULT 'cloistr.xyz',
		pubkey CHAR(64) NOT NULL, active BOOLEAN NOT NULL DEFAULT TRUE, verified BOOLEAN NOT NULL DEFAULT TRUE,
		created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(), updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
		expires_at TIMESTAMPTZ, grace_period_ends TIMESTAMPTZ, ban_reason TEXT, display_name VARCHAR(255),
		is_primary BOOLEAN NOT NULL DEFAULT FALSE, nip05_active BOOLEAN NOT NULL DEFAULT FALSE,
		CONSTRAINT addresses_unique_username UNIQUE (username, domain),
		CONSTRAINT username_lowercase CHECK (username = LOWER(username)))`)
	ann, ben, nobody := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
	add := func(name, domain, owner string, primary bool) {
		exec(`INSERT INTO addresses (username, domain, pubkey, is_primary) VALUES ($1, $2, $3, $4)`, name, domain, owner, primary)
	}
	add("ann", "cloistr.xyz", ann, true)
	add("ann-alias", "cloistr.xyz", ann, false)
	add("shop", "other.example", ann, false)
	add("ben", "cloistr.xyz", ben, true)
	add("shop", "cloistr.xyz", ben, false)

	svc := identity.NewService(NewAddressStoreAdapter(db, identity.Domain, zap.NewNop()), nil, zap.NewNop())
	may := func(who, from, want string) {
		t.Helper()
		got, err := svc.ResolveFromAddress(ctx, who, from)
		if err != nil || got.Email != want {
			t.Errorf("from %q: %v, %v; want %s", from, got, err, want)
		}
	}
	mayNot := func(who, from string, want error) {
		t.Helper()
		if got, err := svc.ResolveFromAddress(ctx, who, from); !errors.Is(err, want) {
			t.Errorf("from %q: %v, %v; want %v", from, got, err, want)
		}
	}

	may(ann, "", "ann@cloistr.xyz")
	may(ann, "ann-alias@cloistr.xyz", "ann-alias@cloistr.xyz")
	may(ann, "ANN@cloistr.xyz", "ann@cloistr.xyz")
	may(ann, "shop@other.example", "shop@other.example")

	for _, notHers := range []string{
		"ben@cloistr.xyz", "BEN@cloistr.xyz", "ben@cloistr.xyz ", "shop@cloistr.xyz", // the same name at another domain is another address
		"unknown@cloistr.xyz", "ann@elsewhere.example",
		"ann@cloistr.xyz, ben@cloistr.xyz", "ann@cloistr.xyz\r\nFrom: ben@cloistr.xyz", "Ann <ben@cloistr.xyz>",
	} {
		mayNot(ann, notHers, identity.ErrFromAddressMismatch)
	}
	mayNot(nobody, "", identity.ErrNoUnifiedAddress)
	mayNot(nobody, "ben@cloistr.xyz", identity.ErrNoUnifiedAddress)

	// Taken away or given up: refused from the next message on.
	exec(`UPDATE addresses SET active = false, ban_reason = 'x' WHERE username = 'ann-alias'`)
	mayNot(ann, "ann-alias@cloistr.xyz", identity.ErrFromAddressMismatch)
	// Passed on: the new owner may, the old one may not.
	exec(`UPDATE addresses SET pubkey = $1, is_primary = false WHERE username = 'ann'`, ben)
	mayNot(ann, "ann@cloistr.xyz", identity.ErrFromAddressMismatch)
	may(ben, "ann@cloistr.xyz", "ann@cloistr.xyz")
	may(ann, "", "shop@other.example")
	// Not verified, and the last one gone.
	exec(`UPDATE addresses SET verified = false WHERE domain = 'other.example'`)
	mayNot(ann, "shop@other.example", identity.ErrAddressNotVerified)
	exec(`UPDATE addresses SET active = false WHERE pubkey = $1`, ann)
	mayNot(ann, "", identity.ErrNoUnifiedAddress)
}
