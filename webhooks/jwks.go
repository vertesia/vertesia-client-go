package webhooks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

var errInvalidKey = errors.New("webhooks: invalid P-256 key")

// JWK is a key of the STS JWKS, as far as the verifier reads it. The JWKS also lists RSA keys,
// which sign tokens: they are skipped.
type JWK struct {
	Kty string `json:"kty"`
	Kid string `json:"kid"`
	Crv string `json:"crv,omitempty"`
	X   string `json:"x,omitempty"`
	Y   string `json:"y,omitempty"`
	Alg string `json:"alg,omitempty"`
	Use string `json:"use,omitempty"`
}

// JWKS is the key set the STS publishes at /.well-known/jwks.json.
type JWKS struct {
	Keys []JWK `json:"keys"`
}

// ParseJWKS parses a JSON Web Key Set.
func ParseJWKS(data []byte) (*JWKS, error) {
	var jwks JWKS
	if err := json.Unmarshal(data, &jwks); err != nil {
		return nil, fmt.Errorf("webhooks: invalid JWKS: %w", err)
	}
	if jwks.Keys == nil {
		return nil, errors.New("webhooks: invalid JWKS: no keys member")
	}
	return &jwks, nil
}

// find returns the P-256 EC key with the given kid.
func (s *JWKS) find(kid string) *JWK {
	if s == nil {
		return nil
	}
	for i := range s.Keys {
		key := &s.Keys[i]
		if key.Kid == kid && key.Kty == "EC" && key.Crv == "P-256" {
			return key
		}
	}
	return nil
}

// KeySource provides the key set a Verifier checks signatures with.
type KeySource interface {
	// Keys returns the current key set, cached or not.
	Keys(ctx context.Context) (*JWKS, error)
	// Refresh is called when a request names a key that Keys did not return. It returns the key
	// set again, fetched anew when the source can.
	Refresh(ctx context.Context) (*JWKS, error)
}

// StaticKeys is a KeySource that always returns the same key set, for tests.
type StaticKeys struct{ JWKS *JWKS }

func (s StaticKeys) Keys(context.Context) (*JWKS, error)    { return s.JWKS, nil }
func (s StaticKeys) Refresh(context.Context) (*JWKS, error) { return s.JWKS, nil }

// JWKSFetcher returns the JSON of a key set.
type JWKSFetcher func(ctx context.Context) ([]byte, error)

const (
	// DefaultJWKSCacheTTL is how long a JWKSProvider keeps a key set before fetching it again.
	DefaultJWKSCacheTTL = time.Hour
	// DefaultJWKSMinRefreshInterval is the least time between two fetch attempts of a JWKSProvider,
	// failed or not, so that requests naming unknown keys, or an unreachable STS, cannot make it
	// fetch the key set on every request.
	DefaultJWKSMinRefreshInterval = 30 * time.Second
	// DefaultJWKSMaxStale is how long after its last successful fetch a JWKSProvider keeps using a
	// key set while new fetches fail. Past it, a removed key would otherwise stay trusted.
	DefaultJWKSMaxStale = 24 * time.Hour
	maxJWKSBytes        = 1 << 20
)

// JWKSProviderOptions configure a JWKSProvider. Every field is optional.
type JWKSProviderOptions struct {
	// HTTPClient fetches the key set. Defaults to a client with a 10-second timeout. Whatever the
	// client, the key set is only read over HTTPS, or plain HTTP to a loopback address.
	HTTPClient *http.Client
	// Fetch replaces the HTTP fetch, for tests or a custom transport.
	Fetch JWKSFetcher
	// CacheTTL defaults to DefaultJWKSCacheTTL.
	CacheTTL time.Duration
	// MinRefreshInterval defaults to DefaultJWKSMinRefreshInterval.
	MinRefreshInterval time.Duration
	// MaxStale defaults to DefaultJWKSMaxStale; it is never less than CacheTTL.
	MaxStale time.Duration
	// Now defaults to time.Now.
	Now func() time.Time
}

// JWKSProvider is a KeySource that fetches the STS JWKS and caches it. It fetches the key set
// again when the cache expires, and when a request names an unknown key (the STS rotates its
// keys), at most once per MinRefreshInterval, failed attempts included. When a scheduled fetch
// fails, it keeps serving the key set it has for up to MaxStale after its last successful fetch.
// Reading a cached key set never waits for a fetch in progress. It is safe for concurrent use.
//
// The key sets it returns are shared: do not modify them.
type JWKSProvider struct {
	fetch              JWKSFetcher
	ttl                time.Duration
	minRefreshInterval time.Duration
	maxStale           time.Duration
	now                func() time.Time

	// fetching holds a token while a fetch runs, so that fetches are serialized and waiting for
	// one honors the context.
	fetching chan struct{}

	mu          sync.Mutex
	jwks        *JWKS
	fetchedAt   time.Time // last successful fetch
	attemptedAt time.Time // last fetch attempt, failed or not
	fetchErr    error     // error of the last attempt, nil when it succeeded
}

// NewJWKSProvider returns a provider of the key set at jwksURL, such as
// https://sts.us1.vertesia.io/.well-known/jwks.json.
func NewJWKSProvider(jwksURL string, opts *JWKSProviderOptions) *JWKSProvider {
	if opts == nil {
		opts = &JWKSProviderOptions{}
	}
	provider := &JWKSProvider{
		fetch:              opts.Fetch,
		ttl:                opts.CacheTTL,
		minRefreshInterval: opts.MinRefreshInterval,
		maxStale:           opts.MaxStale,
		now:                opts.Now,
		fetching:           make(chan struct{}, 1),
	}
	if provider.fetch == nil {
		client := opts.HTTPClient
		if client == nil {
			client = &http.Client{Timeout: 10 * time.Second}
		}
		provider.fetch = httpFetcher(client, jwksURL)
	}
	if provider.ttl <= 0 {
		provider.ttl = DefaultJWKSCacheTTL
	}
	if provider.minRefreshInterval <= 0 {
		provider.minRefreshInterval = DefaultJWKSMinRefreshInterval
	}
	if provider.maxStale <= 0 {
		provider.maxStale = DefaultJWKSMaxStale
	}
	provider.maxStale = max(provider.maxStale, provider.ttl)
	if provider.now == nil {
		provider.now = time.Now
	}
	return provider
}

// NewSTSJWKSProvider returns a provider of the key set of an STS, such as https://sts.us1.vertesia.io.
func NewSTSJWKSProvider(stsURL string, opts *JWKSProviderOptions) *JWKSProvider {
	return NewJWKSProvider(strings.TrimRight(stsURL, "/")+"/.well-known/jwks.json", opts)
}

// trustedURL reports whether a key set may be read from u: over HTTPS, or plain HTTP to a
// loopback address for local tests.
func trustedURL(u *url.URL) bool {
	switch u.Scheme {
	case "https":
		return true
	case "http":
		host := u.Hostname()
		if host == "localhost" {
			return true
		}
		ip := net.ParseIP(host)
		return ip != nil && ip.IsLoopback()
	}
	return false
}

func httpFetcher(client *http.Client, jwksURL string) JWKSFetcher {
	return func(ctx context.Context) ([]byte, error) {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, jwksURL, nil)
		if err != nil {
			return nil, fmt.Errorf("webhooks: JWKS request: %w", err)
		}
		if !trustedURL(request.URL) {
			return nil, fmt.Errorf("webhooks: the JWKS URL must use HTTPS: %s", jwksURL)
		}
		request.Header.Set("Accept", "application/json")
		response, err := client.Do(request)
		if err != nil {
			return nil, fmt.Errorf("webhooks: fetch JWKS: %w", err)
		}
		defer response.Body.Close()
		// A redirect must not downgrade the key set to an unauthenticated connection.
		if !trustedURL(response.Request.URL) {
			return nil, fmt.Errorf("webhooks: the JWKS was redirected to %s", response.Request.URL.Redacted())
		}
		if response.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("webhooks: fetch JWKS: HTTP %d", response.StatusCode)
		}
		data, err := io.ReadAll(io.LimitReader(response.Body, maxJWKSBytes+1))
		if err != nil {
			return nil, fmt.Errorf("webhooks: read JWKS: %w", err)
		}
		if len(data) > maxJWKSBytes {
			return nil, errors.New("webhooks: the JWKS is too large")
		}
		return data, nil
	}
}

// Keys returns the cached key set, fetching it when there is none or it expired.
func (p *JWKSProvider) Keys(ctx context.Context) (*JWKS, error) {
	return p.get(ctx, false)
}

// Refresh fetches the key set again, unless the last attempt is more recent than
// MinRefreshInterval. It returns an error when that attempt failed.
func (p *JWKSProvider) Refresh(ctx context.Context) (*JWKS, error) {
	return p.get(ctx, true)
}

func (p *JWKSProvider) get(ctx context.Context, refresh bool) (*JWKS, error) {
	if jwks, ok := p.cached(refresh); ok {
		return jwks, nil
	}
	if !refresh {
		// While another caller fetches, serve the expired key set rather than wait.
		select {
		case p.fetching <- struct{}{}:
		default:
			if jwks, err := p.usable(); err == nil {
				return jwks, nil
			}
			if err := p.acquire(ctx); err != nil {
				return nil, err
			}
		}
	} else if err := p.acquire(ctx); err != nil {
		return nil, err
	}
	defer func() { <-p.fetching }()

	// Another caller may have fetched while this one waited.
	if jwks, ok := p.cached(refresh); ok {
		return jwks, nil
	}
	p.mu.Lock()
	recent := !p.attemptedAt.IsZero() && p.now().Sub(p.attemptedAt) < p.minRefreshInterval
	if recent {
		jwks, err := p.jwks, p.fetchErr
		p.mu.Unlock()
		if refresh {
			if err != nil {
				return nil, err
			}
			return jwks, nil
		}
		return p.usable()
	}
	p.attemptedAt = p.now()
	p.mu.Unlock()

	jwks, err := p.load(ctx)
	p.mu.Lock()
	p.fetchErr = err
	if err == nil {
		p.jwks = jwks
		p.fetchedAt = p.now()
	}
	p.mu.Unlock()
	if err == nil || refresh {
		return jwks, err
	}
	if stale, staleErr := p.usable(); staleErr == nil {
		return stale, nil
	}
	return nil, err
}

func (p *JWKSProvider) acquire(ctx context.Context) error {
	select {
	case p.fetching <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// cached returns the key set when it can be used without fetching: younger than the cache TTL,
// or, for a refresh, than the minimum refresh interval.
func (p *JWKSProvider) cached(refresh bool) (*JWKS, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.jwks == nil {
		return nil, false
	}
	limit := p.ttl
	if refresh {
		limit = p.minRefreshInterval
	}
	return p.jwks, p.now().Sub(p.fetchedAt) < limit
}

// usable returns the key set while it is younger than MaxStale, else the error of the last fetch.
func (p *JWKSProvider) usable() (*JWKS, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.jwks != nil && p.now().Sub(p.fetchedAt) < p.maxStale {
		return p.jwks, nil
	}
	if p.fetchErr != nil {
		return nil, p.fetchErr
	}
	return nil, errors.New("webhooks: no JWKS available")
}

func (p *JWKSProvider) load(ctx context.Context) (*JWKS, error) {
	data, err := p.fetch(ctx)
	if err != nil {
		return nil, err
	}
	return ParseJWKS(data)
}

// Verifier verifies the public-key signature of webhook requests with the keys of a KeySource.
type Verifier struct {
	// Keys is usually a JWKSProvider.
	Keys KeySource
	// ExpectedProjectID rejects a request signed for another project. Strongly recommended:
	// every Vertesia project's webhooks are signed by the same regional key.
	// An empty string skips the check: when you read the ID from configuration, refuse to start
	// without it.
	ExpectedProjectID string
	// ExpectedAccountID rejects a request signed for another account.
	ExpectedAccountID string
	// Tolerance defaults to DefaultTolerance.
	Tolerance time.Duration
	// Now defaults to time.Now.
	Now func() time.Time
}

// Verify verifies a request with its raw body. When the request names a key the key set does not
// have, it refreshes the key set once and verifies again. The error is set only when the key set
// cannot be obtained: answer with a 5xx status then, so that Vertesia retries the delivery.
func (v *Verifier) Verify(ctx context.Context, body []byte, header http.Header) (Result, error) {
	if v.Keys == nil {
		return Result{}, errors.New("webhooks: Verifier.Keys is not set")
	}
	opts := KeyOptions{
		ExpectedProjectID: v.ExpectedProjectID,
		ExpectedAccountID: v.ExpectedAccountID,
		Tolerance:         v.Tolerance,
	}
	if v.Now != nil {
		opts.Now = v.Now()
	}
	// Reject what fails without a key first, so that such requests never make the key source fetch.
	if result := VerifyKeySignature(body, header, nil, opts); result.Reason != ReasonUnknownKey {
		return result, nil
	}
	jwks, err := v.Keys.Keys(ctx)
	if err != nil {
		return Result{}, err
	}
	result := VerifyKeySignature(body, header, jwks, opts)
	if result.Reason != ReasonUnknownKey {
		return result, nil
	}
	jwks, err = v.Keys.Refresh(ctx)
	if err != nil {
		return Result{}, err
	}
	return VerifyKeySignature(body, header, jwks, opts), nil
}
