package transport

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/smtp"
	"net/textproto"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"

	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/encryption"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/logsafe"
)

// hostRule says what a connection to another mail server must be.
type hostRule struct {
	// ours: the server is our own, and may have an address inside our network.
	ours       bool
	verified   bool // the domain asks for a verified certificate
	noFallback bool // never send without encryption after encrypting failed

	roots *x509.CertPool // nil: the system's
}

// startTLS encrypts the connection if the server offers it. The result is a
// label of metrics.OutboundTLSTotal.
func startTLS(client *smtp.Client, host string, rule hostRule) (result string, err error) {
	if ok, _ := client.Extension("STARTTLS"); !ok {
		if rule.verified {
			return "refused", fmt.Errorf("%w: %s offers no encryption", errTLSPolicy, host)
		}
		return "not_offered", nil
	}
	var unverified error
	config := &tls.Config{
		ServerName: host,
		// The certificate is checked in VerifyConnection, where a failure ends
		// the connection only if the domain asks for that.
		InsecureSkipVerify: true, //nolint:gosec // see above
		VerifyConnection: func(state tls.ConnectionState) error {
			unverified = verifyCertificate(state, host, rule.roots)
			if rule.verified {
				return unverified
			}
			return nil
		},
	}
	if !rule.verified {
		// Old servers have nothing newer, and the alternative is plain text.
		config.MinVersion = tls.VersionTLS10
	}
	if err := client.StartTLS(config); err != nil {
		if rule.verified {
			return "refused", fmt.Errorf("%w: %w", errTLSPolicy, logsafe.Opaque(err))
		}
		return "refused", fmt.Errorf("%w: %w", errTLS, logsafe.Opaque(err))
	}
	if unverified != nil {
		return "unverified", nil
	}
	return "verified", nil
}

func verifyCertificate(state tls.ConnectionState, host string, roots *x509.CertPool) error {
	if len(state.PeerCertificates) == 0 {
		return errors.New("no certificate")
	}
	opts := x509.VerifyOptions{DNSName: host, Roots: roots, Intermediates: x509.NewCertPool()}
	for _, c := range state.PeerCertificates[1:] {
		opts.Intermediates.AddCert(c)
	}
	_, err := state.PeerCertificates[0].Verify(opts)
	return err
}

// stsPolicy is a domain's MTA-STS policy (RFC 8461) in mode "enforce": mail
// goes only to these servers, over a verified encrypted connection. Nil means
// that the domain asks for nothing.
type stsPolicy struct{ mx []string }

func (p *stsPolicy) allows(host string) bool {
	if p == nil {
		return true
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	for _, pattern := range p.mx {
		if pattern == host {
			return true
		}
		// "*." stands for exactly one label.
		if suffix, ok := strings.CutPrefix(pattern, "*"); ok && strings.HasPrefix(suffix, ".") {
			if label, ok := strings.CutSuffix(host, suffix); ok && label != "" && !strings.Contains(label, ".") {
				return true
			}
		}
	}
	return false
}

const (
	stsTimeout    = 10 * time.Second
	stsNoneFor    = 5 * time.Minute // how long "no policy" is believed
	stsMaxAge     = 31557600 * time.Second
	stsMaxBytes   = 64 << 10
	stsMaxDomains = 10000
)

type stsEntry struct {
	id     string
	policy *stsPolicy
	found  bool // the domain has a policy, of any mode
	until  time.Time
	asked  time.Time
}

// stsCache fetches policies and remembers them for as long as they say. That is
// what protects against somebody who hides a policy the domain still has. It is
// in memory, so a new server learns them again.
type stsCache struct {
	logger *zap.Logger
	mu     sync.Mutex
	known  map[string]stsEntry

	// Replaced in tests.
	txt   func(ctx context.Context, name string) ([]string, error)
	fetch func(ctx context.Context, domain string) (io.ReadCloser, error)
	now   func() time.Time
}

func newSTSCache(logger *zap.Logger) *stsCache {
	client := encryption.NewPublicHTTPClient()
	return &stsCache{
		logger: logger,
		known:  map[string]stsEntry{},
		txt:    net.DefaultResolver.LookupTXT,
		now:    time.Now,
		fetch: func(ctx context.Context, domain string) (io.ReadCloser, error) {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://mta-sts."+domain+"/.well-known/mta-sts.txt", nil)
			if err != nil {
				return nil, err
			}
			resp, err := client.Do(req)
			if err != nil {
				return nil, err
			}
			if resp.StatusCode != http.StatusOK {
				_ = resp.Body.Close()
				return nil, fmt.Errorf("status %d", resp.StatusCode)
			}
			return resp.Body, nil
		},
	}
}

// policyFor returns the policy mail to domain must follow, or nil. A policy that
// cannot be fetched is no policy, unless an earlier one is still valid.
func (c *stsCache) policyFor(ctx context.Context, domain string) *stsPolicy {
	domain = strings.ToLower(strings.TrimSuffix(domain, "."))
	if encryption.CheckPublicDomain(domain) != nil {
		return nil
	}
	now := c.now()
	c.mu.Lock()
	old, ok := c.known[domain]
	c.mu.Unlock()
	if ok && now.Sub(old.asked) < stsNoneFor {
		return old.policy
	}
	valid := ok && old.found && now.Before(old.until)

	ctx, cancel := context.WithTimeout(ctx, stsTimeout)
	defer cancel()
	id, err := c.policyID(ctx, domain)
	next := stsEntry{asked: now}
	switch {
	case valid && (err != nil || id == "" || id == old.id):
		next = old
		next.asked = now
	case err == nil && id != "":
		policy, maxAge, err := c.download(ctx, domain)
		if err != nil {
			c.logger.Debug("A mail encryption policy could not be fetched", zap.String("domain", domain), zap.Error(err))
			if valid {
				next = old
				next.asked = now
			}
			break
		}
		next = stsEntry{id: id, policy: policy, found: true, until: now.Add(maxAge), asked: now}
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.known) >= stsMaxDomains {
		for d, e := range c.known {
			if !e.found || now.After(e.until) {
				delete(c.known, d)
			}
		}
	}
	if len(c.known) < stsMaxDomains {
		c.known[domain] = next
	}
	return next.policy
}

// policyID is the id in the domain's _mta-sts record, "" if it has none.
func (c *stsCache) policyID(ctx context.Context, domain string) (string, error) {
	records, err := c.txt(ctx, "_mta-sts."+domain)
	var dns *net.DNSError
	if errors.As(err, &dns) && dns.IsNotFound {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	id, found := "", 0
	for _, r := range records {
		fields := strings.Split(r, ";")
		if strings.TrimSpace(fields[0]) != "v=STSv1" {
			continue
		}
		found++
		for _, f := range fields[1:] {
			if v, ok := strings.CutPrefix(strings.TrimSpace(f), "id="); ok {
				id = strings.TrimSpace(v)
			}
		}
	}
	if found != 1 {
		return "", nil
	}
	return id, nil
}

func (c *stsCache) download(ctx context.Context, domain string) (*stsPolicy, time.Duration, error) {
	body, err := c.fetch(ctx, domain)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = body.Close() }()
	return parseSTSPolicy(io.LimitReader(body, stsMaxBytes))
}

// parseSTSPolicy returns nil for a policy that is not enforced.
func parseSTSPolicy(r io.Reader) (*stsPolicy, time.Duration, error) {
	first := map[string]string{}
	var mx []string
	lines := bufio.NewScanner(r)
	for lines.Scan() {
		key, value, ok := strings.Cut(lines.Text(), ":")
		if !ok {
			continue
		}
		key, value = strings.TrimSpace(key), textproto.TrimString(value)
		if key == "mx" {
			mx = append(mx, strings.ToLower(strings.TrimSuffix(value, ".")))
		} else if _, seen := first[key]; !seen {
			first[key] = value
		}
	}
	if err := lines.Err(); err != nil {
		return nil, 0, err
	}
	seconds, err := strconv.ParseInt(first["max_age"], 10, 64)
	if first["version"] != "STSv1" || err != nil || seconds < 0 {
		return nil, 0, errors.New("not a valid policy")
	}
	maxAge := stsMaxAge
	if seconds < int64(stsMaxAge/time.Second) {
		maxAge = time.Duration(seconds) * time.Second
	}
	switch first["mode"] {
	case "enforce":
		if len(mx) == 0 {
			return nil, 0, errors.New("a policy without servers")
		}
		return &stsPolicy{mx: mx}, maxAge, nil
	case "testing", "none":
		return nil, maxAge, nil
	default:
		return nil, 0, errors.New("a policy of unknown mode")
	}
}
