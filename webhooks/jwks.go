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
	// fetchTimeout bounds a fetch that no caller waits for any more.
	fetchTimeout = 30 * time.Second
)

// JWKSProviderOptions configure a JWKSProvider. Every field is optional.
type JWKSProviderOptions struct {
	// HTTPClient fetches the key set. Defaults to a client with a 10-second timeout. Whatever the
	// client, the key set is only read over HTTPS, redirects included, or over plain HTTP to a
	// loopback address when the configured URL is one.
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

// trustedURL reports whether a key set may be read from u: over HTTPS, or, when the configured URL
// itself is plain HTTP to a loopback address (local tests), over plain HTTP to a loopback address.
func trustedURL(u *url.URL, allowLoopbackHTTP bool) bool {
	switch u.Scheme {
	case "https":
		return true
	case "http":
		return allowLoopbackHTTP && isLoopback(u.Hostname())
	}
	return false
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func httpFetcher(client *http.Client, jwksURL string) JWKSFetcher {
	initial, parseErr := url.Parse(jwksURL)
	allowLoopbackHTTP := parseErr == nil && initial.Scheme == "http"
	// Check every redirect hop before following it: a plain HTTP hop could choose the server whose
	// keys are trusted. The client is copied so that the caller's own is left as it is.
	checked := *client
	next := client.CheckRedirect
	checked.CheckRedirect = func(request *http.Request, via []*http.Request) error {
		if next != nil {
			if err := next(request, via); err != nil {
				return err
			}
		} else if len(via) >= 10 {
			return errors.New("webhooks: the JWKS redirected too many times")
		}
		// Checked after the caller's hook, which may rewrite the destination.
		if !trustedURL(request.URL, allowLoopbackHTTP) {
			return errors.New("webhooks: the JWKS redirected to a URL that does not use HTTPS")
		}
		return nil
	}
	return func(ctx context.Context) ([]byte, error) {
		// The errors leave the URL out: a custom one may carry credentials.
		if parseErr != nil {
			return nil, errors.New("webhooks: invalid JWKS URL")
		}
		if !trustedURL(initial, allowLoopbackHTTP) {
			return nil, errors.New("webhooks: the JWKS URL must use HTTPS")
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, jwksURL, nil)
		if err != nil {
			return nil, errors.New("webhooks: invalid JWKS URL")
		}
		request.Header.Set("Accept", "application/json")
		// A refresh is for a key the last key set did not have: never a cached copy.
		request.Header.Set("Cache-Control", "no-cache")
		response, err := checked.Do(request)
		if err != nil {
			var urlErr *url.Error
			if errors.As(err, &urlErr) {
				err = urlErr.Err
			}
			return nil, fmt.Errorf("webhooks: fetch JWKS: %w", err)
		}
		defer response.Body.Close()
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
	if jwks, ok := p.fresh(refresh); ok {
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
	release := true
	defer func() {
		if release {
			<-p.fetching
		}
	}()

	// Another caller may have fetched while this one waited.
	if jwks, ok := p.fresh(refresh); ok {
		return jwks, nil
	}
	p.mu.Lock()
	if !p.attemptedAt.IsZero() && p.now().Sub(p.attemptedAt) < p.minRefreshInterval {
		// No new attempt yet. A refresh reports the error of the last one, so that the receiver
		// answers with a 5xx and Vertesia retries.
		err := p.fetchErr
		p.mu.Unlock()
		if refresh && err != nil {
			return nil, err
		}
		return p.usable()
	}
	p.attemptedAt = p.now()
	p.mu.Unlock()

	// The fetch is shared: it runs to its end, within fetchTimeout, even when this caller gives up,
	// so that a caller that disconnects can neither waste the attempt nor bypass the rate limit.
	release = false
	done := make(chan fetchResult, 1)
	go func() {
		defer func() { <-p.fetching }()
		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), fetchTimeout)
		defer cancel()
		jwks, err := p.load(fetchCtx)
		p.mu.Lock()
		p.fetchErr = err
		if err == nil {
			p.jwks = jwks
			p.fetchedAt = p.now()
		}
		p.mu.Unlock()
		done <- fetchResult{jwks, err}
	}()
	select {
	case result := <-done:
		if result.err == nil || refresh {
			return result.jwks, result.err
		}
		if stale, err := p.usable(); err == nil {
			return stale, nil
		}
		return nil, result.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type fetchResult struct {
	jwks *JWKS
	err  error
}

func (p *JWKSProvider) acquire(ctx context.Context) error {
	select {
	case p.fetching <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// fresh returns the key set when it can be used without fetching: younger than the cache TTL, or,
// for a refresh, fetched successfully less than MinRefreshInterval ago (and younger than MaxStale).
func (p *JWKSProvider) fresh(refresh bool) (*JWKS, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.jwks == nil {
		return nil, false
	}
	age := p.now().Sub(p.fetchedAt)
	if refresh {
		return p.jwks, p.fetchErr == nil && age < p.minRefreshInterval && age < p.maxStale
	}
	return p.jwks, age < p.ttl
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
	// Reject what fails without a key first, so that such requests never make the key source fetch:
	// the headers, timestamp and tenant, then the shape of the signature, which VerifyKeySignature
	// decodes only once it has the key (the reasons follow the TypeScript order).
	if result := VerifyKeySignature(body, header, nil, opts); result.Reason != ReasonUnknownKey {
		return result, nil
	}
	signature, _ := splitSignature(headerValue(header, HeaderSignature), KeySignatureVersion)
	if !wellFormedSignature(signature) {
		return invalid(ReasonInvalidSignature), nil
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
