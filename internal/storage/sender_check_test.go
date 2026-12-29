package storage

import (
	"testing"

	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/transport"
)

// ───────────────────────────────────────────────────────────────────────────
// Test 6: ComputeSenderCheck table test
// ───────────────────────────────────────────────────────────────────────────

func spfResult(r transport.SPFResult) *transport.SPFCheckResult {
	return &transport.SPFCheckResult{Result: r}
}

func dkimResult(valid bool, nSigs int) *transport.DKIMVerificationResult {
	if nSigs == 0 {
		return nil
	}
	sigs := make([]transport.DKIMSignatureResult, nSigs)
	for i := range sigs {
		sigs[i] = transport.DKIMSignatureResult{Valid: valid, Domain: "from.example.com"}
	}
	return &transport.DKIMVerificationResult{Valid: valid, Signatures: sigs}
}

// TestComputeSenderCheck tests all priority rules described in the design,
// including both directions of overlap (spf-pass+dkim-fail and
// dkim-pass+spf-fail both yield "domain").
func TestComputeSenderCheck(t *testing.T) {
	tests := []struct {
		name      string
		nostr     bool
		spf       *transport.SPFCheckResult
		dkim      *transport.DKIMVerificationResult
		wantCheck string
	}{
		// Priority 1: Nostr wins over everything.
		{
			name:      "nostr verified => nostr",
			nostr:     true,
			spf:       spfResult(transport.SPFFail),
			dkim:      dkimResult(false, 1),
			wantCheck: "nostr",
		},
		{
			name:      "nostr verified with no checks => nostr",
			nostr:     true,
			wantCheck: "nostr",
		},

		// Priority 2: at least one pass => "domain".
		{
			name:      "dkim pass + spf fail => domain",
			nostr:     false,
			spf:       spfResult(transport.SPFFail),
			dkim:      dkimResult(true, 1),
			wantCheck: "domain",
		},
		{
			name:      "spf pass + dkim fail => domain",
			nostr:     false,
			spf:       spfResult(transport.SPFPass),
			dkim:      dkimResult(false, 1),
			wantCheck: "domain",
		},
		{
			name:      "spf pass + no dkim => domain",
			nostr:     false,
			spf:       spfResult(transport.SPFPass),
			dkim:      nil,
			wantCheck: "domain",
		},
		{
			name:      "dkim pass + no spf => domain",
			nostr:     false,
			spf:       nil,
			dkim:      dkimResult(true, 1),
			wantCheck: "domain",
		},
		{
			name:      "spf pass + dkim pass => domain",
			nostr:     false,
			spf:       spfResult(transport.SPFPass),
			dkim:      dkimResult(true, 1),
			wantCheck: "domain",
		},

		// Priority 3: a check ran and failed, none passed => "failed".
		{
			name:      "spf fail + no dkim => failed",
			nostr:     false,
			spf:       spfResult(transport.SPFFail),
			dkim:      nil,
			wantCheck: "failed",
		},
		{
			name:      "dkim fail + no spf => failed",
			nostr:     false,
			spf:       nil,
			dkim:      dkimResult(false, 1),
			wantCheck: "failed",
		},
		{
			name:      "spf fail + dkim fail => failed",
			nostr:     false,
			spf:       spfResult(transport.SPFFail),
			dkim:      dkimResult(false, 1),
			wantCheck: "failed",
		},
		{
			name:      "spf softfail + dkim fail => failed",
			nostr:     false,
			spf:       spfResult(transport.SPFSoftFail),
			dkim:      dkimResult(false, 1),
			wantCheck: "failed",
		},

		// Priority 4: nothing ran or only neutral/none result => "none".
		{
			name:      "no checks at all => none",
			nostr:     false,
			spf:       nil,
			dkim:      nil,
			wantCheck: "none",
		},
		{
			name:      "spf none result + no dkim => none",
			nostr:     false,
			spf:       spfResult(transport.SPFNone),
			dkim:      nil,
			wantCheck: "none",
		},
		{
			name:      "spf neutral + no dkim => none",
			nostr:     false,
			spf:       spfResult(transport.SPFNeutral),
			dkim:      nil,
			wantCheck: "none",
		},
		{
			name:      "empty spf result + no dkim => none",
			nostr:     false,
			spf:       spfResult(""),
			dkim:      nil,
			wantCheck: "none",
		},
		{
			name:      "dkim result with no signatures + spf none => none",
			nostr:     false,
			spf:       spfResult(transport.SPFNone),
			dkim:      &transport.DKIMVerificationResult{Valid: false, Signatures: nil},
			wantCheck: "none",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := ComputeSenderCheck(tc.nostr, tc.spf, tc.dkim)
			if got != tc.wantCheck {
				t.Errorf("ComputeSenderCheck(nostr=%v, spf=%v, dkim=%v) = %q, want %q",
					tc.nostr, tc.spf, tc.dkim, got, tc.wantCheck)
			}
		})
	}
}
