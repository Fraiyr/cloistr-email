package testdb

import "testing"

// recorder notes whether the helper skipped or failed the test.
type recorder struct {
	testing.TB
	skipped, failed bool
}

func (r *recorder) Helper()               {}
func (r *recorder) Skipf(string, ...any)  { r.skipped = true }
func (r *recorder) Fatalf(string, ...any) { r.failed = true }

func TestNoDatabaseFailsInCIAndSkipsElsewhere(t *testing.T) {
	const unreachable = "postgres://postgres@127.0.0.1:1/none?sslmode=disable&connect_timeout=1"
	for _, adminURL := range []string{"", unreachable} {
		for _, ci := range []string{"true", ""} {
			t.Setenv("TEST_PG_ADMIN_URL", adminURL)
			t.Setenv("CI", ci)
			r := &recorder{TB: t}
			Fresh(r)
			if r.failed != (ci == "true") || r.skipped == r.failed {
				t.Errorf("url %q, CI=%q: failed=%v skipped=%v", adminURL, ci, r.failed, r.skipped)
			}
		}
	}
}
