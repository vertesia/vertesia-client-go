package webhooks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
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
	// DefaultJWKSMinRefreshInterval is the least time between two fetches of a JWKSProvider, so
	// that requests naming unknown keys cannot make it fetch the key set on every request.
	DefaultJWKSMinRefreshInterval = 30 * time.Second
	maxJWKSBytes                  = 1 << 20
)

// JWKSProviderOptions configure a JWKSProvider. Every field is optional.
type JWKSProviderOptions struct {
	// HTTPClient fetches the key set. Defaults to a client with a 10-second timeout.
	HTTPClient *http.Client
	// Fetch replaces the HTTP fetch, for tests or a custom transport.
	Fetch JWKSFetcher
	// CacheTTL defaults to DefaultJWKSCacheTTL.
	CacheTTL time.Duration
	// MinRefreshInterval defaults to DefaultJWKSMinRefreshInterval.
	MinRefreshInterval time.Duration
	// Now defaults to time.Now.
	Now func() time.Time
}

// JWKSProvider is a KeySource that fetches the STS JWKS and caches it. It fetches the key set
// again when the cache expires, and when a request names an unknown key (the STS rotates its
// keys), at most once per MinRefreshInterval. When a scheduled fetch fails, it keeps serving the
// key set it has. It is safe for concurrent use.
type JWKSProvider struct {
	fetch              JWKSFetcher
	ttl                time.Duration
	minRefreshInterval time.Duration
	now                func() time.Time

	mu        sync.Mutex
	jwks      *JWKS
	fetchedAt time.Time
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
		now:                opts.Now,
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
	if provider.now == nil {
		provider.now = time.Now
	}
	return provider
}

// NewSTSJWKSProvider returns a provider of the key set of an STS, such as https://sts.us1.vertesia.io.
func NewSTSJWKSProvider(stsURL string, opts *JWKSProviderOptions) *JWKSProvider {
	return NewJWKSProvider(strings.TrimRight(stsURL, "/")+"/.well-known/jwks.json", opts)
}

func httpFetcher(client *http.Client, jwksURL string) JWKSFetcher {
	return func(ctx context.Context) ([]byte, error) {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, jwksURL, nil)
		if err != nil {
			return nil, fmt.Errorf("webhooks: JWKS request: %w", err)
		}
		request.Header.Set("Accept", "application/json")
		response, err := client.Do(request)
		if err != nil {
			return nil, fmt.Errorf("webhooks: fetch JWKS: %w", err)
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("webhooks: fetch JWKS: HTTP %d", response.StatusCode)
		}
		data, err := io.ReadAll(io.LimitReader(response.Body, maxJWKSBytes))
		if err != nil {
			return nil, fmt.Errorf("webhooks: read JWKS: %w", err)
		}
		return data, nil
	}
}

// Keys returns the cached key set, fetching it when there is none or it expired.
func (p *JWKSProvider) Keys(ctx context.Context) (*JWKS, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.jwks != nil && p.now().Sub(p.fetchedAt) < p.ttl {
		return p.jwks, nil
	}
	jwks, err := p.load(ctx)
	if err != nil {
		if p.jwks != nil {
			return p.jwks, nil
		}
		return nil, err
	}
	return jwks, nil
}

// Refresh fetches the key set again, unless the last fetch is more recent than MinRefreshInterval.
func (p *JWKSProvider) Refresh(ctx context.Context) (*JWKS, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.jwks != nil && p.now().Sub(p.fetchedAt) < p.minRefreshInterval {
		return p.jwks, nil
	}
	return p.load(ctx)
}

func (p *JWKSProvider) load(ctx context.Context) (*JWKS, error) {
	data, err := p.fetch(ctx)
	if err != nil {
		return nil, err
	}
	jwks, err := ParseJWKS(data)
	if err != nil {
		return nil, err
	}
	p.jwks = jwks
	p.fetchedAt = p.now()
	return jwks, nil
}

// Verifier verifies the public-key signature of webhook requests with the keys of a KeySource.
type Verifier struct {
	// Keys is usually a JWKSProvider.
	Keys KeySource
	// ExpectedProjectID rejects a request signed for another project. Strongly recommended:
	// every Vertesia project's webhooks are signed by the same regional key.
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
