# Vertesia Go Client

Go client for the Vertesia API.

```sh
go get github.com/vertesia/vertesia-client-go
```

## Quick Start

```go
package main

import (
    "context"
    "fmt"

    vertesia "github.com/vertesia/vertesia-client-go"
)

func main() {
    client, err := vertesia.NewClient(vertesia.ClientOptions{
        APIKey: "sk-...",
    })
    if err != nil {
        panic(err)
    }

    account, _, err := client.AccountsAPI.GetCurrentAccount(context.Background()).Execute()
    if err != nil {
        panic(err)
    }
    fmt.Println(account.GetName())
}
```

`NewClient` is the recommended entry point. It configures the generated clients,
routes Studio and Store APIs, exchanges secret keys for short-lived tokens, and
sets the stable `x-api-version` header. Every request also sends a `User-Agent` naming the SDK,
its version and the runtime, for example `vertesia-client-go/1.7.0 go/1.26.0`.

## Authentication

Use an `sk-` secret key when you want the client to exchange credentials through
STS:

```go
client, err := vertesia.NewClient(vertesia.ClientOptions{
    APIKey: "sk-...",
})
```

Use `Token` when you already have a bearer token:

```go
client, err := vertesia.NewClient(vertesia.ClientOptions{
    Token: "eyJ...",
})
```

Set either `APIKey` or `Token`, not both.

## Endpoints

By default the client uses the unified global API:

```go
client, err := vertesia.NewClient(vertesia.ClientOptions{})
```

Use `Region` for a hosted regional API:

```go
client, err := vertesia.NewClient(vertesia.ClientOptions{
    Region: "us1",
    APIKey:  "sk-...",
})
```

Use `Preview` when you need the hosted preview API:

```go
client, err := vertesia.NewClient(vertesia.ClientOptions{
    Region:  "us1",
    Preview: true,
    APIKey:  "sk-...",
})
```

For public client usage, prefer the default global API or a hosted Vertesia region.
Studio and Store requests are routed through the same public API host.

`Site` is available as an advanced override when you need to provide the exact
Vertesia API host:

```go
client, err := vertesia.NewClient(vertesia.ClientOptions{
    Site:   "api.us1.vertesia.io",
    APIKey: "sk-...",
})
```

When using `APIKey` with custom split `ServerURL` and `StoreURL` endpoints, set
`TokenServerURL` unless STS can be inferred from a Vertesia `api*` host. Direct
`Token` authentication does not require STS.

The facade exposes both generated clients:

```go
client.Studio.ProjectsAPI
client.Store.ObjectsAPI
```

It also exposes convenience aliases such as `client.AccountsAPI` and
`client.ObjectsAPI` where routing is unambiguous.

## Raw Generated Client

The OpenAPI generated client remains available for advanced use:

```go
import "github.com/vertesia/vertesia-client-go/openapi"

cfg := openapi.NewConfiguration()
cfg.Servers = openapi.ServerConfigurations{{
    URL: "https://api.us1.vertesia.io/api/v1",
}}
cfg.AddDefaultHeader("x-api-version", "20260319")

raw := openapi.NewAPIClient(cfg)
ctx := context.WithValue(context.Background(), openapi.ContextAccessToken, "YOUR_TOKEN")
account, _, err := raw.AccountsAPI.GetCurrentAccount(ctx).Execute()
```

## Testing

Unit tests run without credentials:

```sh
go test ./...
```

SDK sync supplies shared API response fixtures. To run the fixture-backed checks locally,
set `VERTESIA_STUDIO_OPENAPI_FIXTURES` to the absolute path of the fixture directory.

Live integration tests are opt-in. They run only when `VERTESIA_LIVE_TESTS=1`
and `VERTESIA_API_KEY` is set to a non-placeholder `sk-` secret key. For
Vertesia developers running the client tests locally:

```sh
cp .env.example .env
# Edit .env and set VERTESIA_LIVE_TESTS=1 plus VERTESIA_API_KEY=sk-...
go test ./...
```

Without `VERTESIA_LIVE_TESTS=1`, live integration tests are skipped even when a
local `.env` file exists.

The live test project must contain an autonomous run and a programmatic run so
agent-run list and detail decoding are exercised. Missing fixtures fail those
checks. A missing supervised run is reported as an explicit skip; offline
fixtures always verify all three run types.

The `.env` file is for local development only and should not be committed.

## Generation

This repository is generated from the Vertesia OpenAPI specification. Generated
code is committed so Go consumers can use normal module versioning:

```sh
go get github.com/vertesia/vertesia-client-go@vX.Y.Z
```

The public OpenAPI contract for the committed client is tracked at
`spec/vertesia-openapi.json` and `spec/vertesia-openapi.yaml`. The JSON file is
the source used to generate the committed client source; the YAML file is
included for tools and readers that prefer YAML.

To regenerate locally, refresh the tracked spec files, then run
`scripts/regenerate.sh` (requires Docker). It runs the OpenAPI Generator release
pinned in `generator/Dockerfile` with `openapi-generator-config.yaml`, which reads
`spec/vertesia-openapi.json` and writes directly to `./openapi`, then runs
`scripts/patch-openapi-permissive-decode.sh` so generated response decoding stays
forward-compatible with a newer server, and the tests. Generated files should not
be moved manually.

Generated files under `openapi/` and `spec/` are owned by internal generation
automation. Do not edit or commit them manually. Pull requests that change either
directory are rejected by CI.

Hand-written client surface changes, such as `NewClient`, tests, examples, README,
workflows, and generator configuration, should go through normal pull request
review.

The generation automation should regenerate the client, run tests, and push the
generated diff directly to `main` using a dedicated bot or GitHub App. The sync
job should run `scripts/patch-openapi-permissive-decode.sh` after OpenAPI
Generator and before tests. It should stage only the expected generated files and
module metadata:

```sh
git add openapi spec go.mod go.sum
```

## Release

The Release workflow validates and tests an immutable source commit, creates its
annotated tag, and creates or resumes the GitHub Release. Use `release/X.Y` for
stable versions such as `v1.6.0`, or `main` for dev versions such as
`v1.6.0-dev.20261021.123456Z`. Dev releases are marked as prereleases.
`dry_run=true` (the default) tests without publishing. Optional `source_sha`
pins the exact tested commit; retries never replace a tag at another commit.
Live API tests run during upstream synchronization, before publication.

### Generated API version headers

Generated request validation uses the configured `x-api-version` default when no per-request version is set. Explicit request versions take precedence; a raw client with neither still rejects the missing version. Default headers are added only when the request does not already contain the header.
### Model option decoding

The generation patch dispatches `ModelOptions` using each schema branch's literal
`_option_id` (supporting both the older required-ID `oneOf` and optional-ID `anyOf`) and delegates recognized IDs to the generated subtype. Missing or unknown
IDs are preserved in `ModelOptions.Raw` as `json.RawMessage`; they can be inspected
through `GetActualInstance()` / `GetActualInstanceValue()` and serialized without
losing fields or guessing a provider. JSON `null` is preserved too. Malformed JSON,
non-object values other than `null`, non-string IDs, and invalid known-subtype field
types still produce errors. Reusing a destination clears its previous typed/raw value.
Known subtypes retain unknown top-level fields in `AdditionalProperties`, using
`json.RawMessage` values to preserve nested JSON and numeric precision. These fields
survive typed edits, extraction/rewrapping, and `ToMap()`/JSON serialization. Typed
fields take precedence, including when cleared; remove an extension by deleting its
map entry. Decoding a new payload resets both typed fields and extensions.
This response-decoding tolerance does not relax server request validation.
The patch runs with `go run` using only the Go standard library. It locates generated
declarations with `go/parser` and `go/ast`, applies targeted source edits, and formats
the output with `go/format`. Run
`go test ./...` to exercise the patch against every registered model option family
 without modifying generated files.

### Forward-compatible decoding

A newer server can add a property, an enum value, or a union variant without a breaking API
change, and a released client keeps decoding its responses:

- Unknown properties are ignored.
- An unknown enum value is kept as received (the enum types are strings), so a read-modify-write
  sends it back unchanged. `IsValid()` returns false for it.
- An unknown union variant is kept in the union's `Raw` field as `json.RawMessage`.
  `GetActualInstance()` returns it, and `MarshalJSON` writes it back unchanged. A union with a
  published discriminator dispatches on it: a known value decodes into its typed branch, an
  unknown value goes to `Raw`, and a missing value is an error.
  A union without a discriminator whose branches each declare a distinct literal for one property
  (`McpConnectionParameter`'s `type`) dispatches on it the same way when the property is present.
  Other unions keep the generated decoder and use `Raw` only when it cannot pick one branch.
- A value outside a pattern of the spec is kept. The spec's patterns describe what the server
  accepts today, and a newer server can widen them, so the generated models carry no
  `validate:"regexp=..."` tags: a list of completion results decodes even when one of them holds a
  value this client's copy of the pattern rejects. Types and required properties are still
  checked. A required property cannot be `null` when the spec does not allow it and its Go type
  would decode `null` as another value: `"mime_type": null` fails instead of decoding as `""`.
  Properties the spec lets be `null`, such as a tool call's `tool_input`, and lists, maps and
  pointers, which keep `null` as `nil`, accept it. The client does not check requests against the
  patterns either; the server validates what it receives and answers 400 with the reason.

`scripts/patch-unions` applies the union rule after generation, and
`scripts/patch-openapi-permissive-decode.sh` drops the regexp tags and runs
`scripts/patch-required-null`; the tests in `testdata/` run
against a freshly patched copy of the generated package.

### Required nullable properties

A required property that is nullable and is a list, a map or a free-form value is always written,
and a nil value is sent as `null`: `UpdateAppInstallationToolAllowlistPayload{}` encodes as
`{"tool_allowlist":null}`, which removes the installation's tool allowlist. OpenAPI Generator guards
these properties with a nil check, so nil dropped a property the server requires.
`scripts/patch-required-nullable-write` removes that guard for required properties only; a nil
optional property is still omitted.

## OIDC federation for provisioned users

Use a separate client for each user/project/resource/scope combination. The user must already be
SCIM-provisioned and the organization must configure an OIDC federation trust policy. This does not
log in or provision users.

```go
policy := vertesia.FederationOptions{
    ConnectionID: "connection-id",
    ProjectID: "project-id",
    Resource: "https://api.us1.vertesia.io",
    SubjectTokenProvider: getFreshIdPToken, // func(context.Context) (string, error)
    // Scope: "content:read", // omit to use current delegable permissions
}
options := vertesia.ClientOptions{Region: "us1", Federation: &policy}
client, err := vertesia.NewClient(options)
// Use client.ProjectsAPI, client.ObjectsAPI, etc. as usual.

// Or exchange a fixed assertion once and manage its lifetime yourself:
issued, err := vertesia.ExchangeFederationToken(ctx, options, policy, idpAssertion)
// issued.AccessToken, issued.ExpiresIn, issued.Scope
```

The facade lazily exchanges on the first authenticated request, caches the token across Studio and
Store clients, and requests a fresh IdP assertion after 90% of its lifetime. Concurrent requests
serialize renewal. There is no refresh token or background worker, and no automatic replay of API
writes on a 401. Provider/exchange errors fail the request rather than sending an expired token.
The callback must obtain a currently valid assertion on each renewal; do not hardcode a long-lived token.
Federation is mutually exclusive with `APIKey` and `Token`.

`SubjectTokenType` defaults to `urn:ietf:params:oauth:token-type:jwt`; override for ID/access tokens.
The default token endpoint is the resolved STS URL plus `/oauth/token`. Use `TokenEndpoint` for a
complete tenant endpoint, or set `TokenServerURL` explicitly for custom split service URLs. Token
endpoints require HTTPS, except loopback HTTP for local development; redirects are rejected.

Middleware authentication is optional. Set `ClientID` and `ClientSecret` for `client_secret_post`,
or also set `ClientSecretBasic: true` for `client_secret_basic`. Alternatively set `ClientID` and
`ClientAssertionProvider` for `private_key_jwt` (never both secrets and signed assertions). The latter
must generate a fresh short-lived assertion with a unique `jti` on every exchange; its single-string
`aud` is the Vertesia authorization-server issuer from discovery, including the tenant when applicable.

Exchange results report conservative remaining `expires_in` seconds after subtracting the STS
round trip (rounded up). Time spent obtaining IdP/client assertions does not consume the delegated
token's lifetime. Already-expired results are rejected in both one-shot and automatic modes.
Implicit STS routing is limited to recognized Vertesia STS domains; custom `api*` hostnames require
an explicit STS URL or complete token endpoint, even when their names resemble hosted endpoints.

An API 401 invalidates only the bearer token that request used. The SDK does not replay the request;
the next call attempts a fresh exchange. Concurrent late 401s do not evict a different newer token.
Failed automatic exchanges are cached for one second to avoid repeatedly calling the IdP/STS during
an outage. Finite lifetimes up to one day are accepted, including fractional seconds; returned
remaining seconds are rounded down. The server's current five-minute cap is not a client limit.

Use `errors.As(err, &federationError)` with `*vertesia.FederationError` to read `StatusCode` and
`OAuthCode`. Known OAuth codes are allowlisted; descriptions and unknown codes remain redacted.
`errors.Is`/`errors.Unwrap` can inspect the original callback/transport cause without including it in
normal error messages. Waiting for another renewal honors the caller's context cancellation.

## Verify webhooks from Vertesia

Every webhook Vertesia sends, event-subscription deliveries and workflow notifications
(`notify_endpoints`) alike, is signed with the key of the region's token server (STS). The
`webhooks` package verifies that signature with the public keys the STS publishes; it needs no
secret and uses only the standard library.

Requests sent before your region signs webhooks carry no signature headers and fail with
`missing_header`: check that your deliveries carry `X-Vertesia-Webhook-Signature` before you turn
the check on.

```go
import "github.com/vertesia/vertesia-client-go/webhooks"

verifier := &webhooks.Verifier{
    Keys:              webhooks.NewSTSJWKSProvider("https://sts.us1.vertesia.io", nil),
    ExpectedProjectID: "your-project-id",
}

http.HandleFunc("/vertesia/webhook", func(w http.ResponseWriter, r *http.Request) {
    body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 10<<20))
    if err != nil {
        http.Error(w, "bad request", http.StatusBadRequest)
        return
    }
    result, err := verifier.Verify(r.Context(), body, r.Header)
    if err != nil { // the key set could not be fetched: let Vertesia retry
        http.Error(w, "unavailable", http.StatusServiceUnavailable)
        return
    }
    if !result.Valid { // result.Reason: missing_header, project_mismatch, invalid_signature...
        http.Error(w, "invalid signature", http.StatusUnauthorized)
        return
    }
    // result.DeliveryID is stable across retries: deduplicate on it.
    // Parse body only now.
})
```

- Pass the raw body bytes. JSON that was parsed and serialized again does not verify.
- Set `ExpectedProjectID` (and `ExpectedAccountID` if you like): every Vertesia project's webhooks are
  signed by the same regional key, so a valid signature alone only proves the request came from Vertesia.
- Timestamps more than 15 minutes from your clock are rejected; set `Tolerance` to change that.
- `NewSTSJWKSProvider` caches the key set for an hour and fetches it again when a request names a key
  it does not know (the STS rotates its keys), at most once every 30 seconds, failed attempts included. While the STS cannot be reached it keeps using
  the last key set for up to 24 hours. It reads the key set over HTTPS only (or plain HTTP to a
  loopback address). Use the STS of your
  region, such as `https://sts.us1.vertesia.io`. Pass `JWKSProviderOptions.Fetch`, or use
  `webhooks.StaticKeys`, to supply the key set yourself in tests.

The signature is ES256 (the 64-byte `r || s` form, base64url) over
`v1a.<X-Vertesia-Webhook-Timestamp>.<X-Vertesia-Delivery-Id>.<X-Vertesia-Account-Id>.<X-Vertesia-Project-Id>.<hex SHA-256 of the body>`,
by the JWKS key named by `X-Vertesia-Webhook-Key-Id`. `webhooks.VerifyKeySignature` checks one request
against a key set you already hold.

### HMAC signature of signed event subscriptions

An event subscription with signing enabled also carries `X-Vertesia-Signature: v1=<hex>`, the
HMAC-SHA256 of `<X-Vertesia-Timestamp>.<X-Vertesia-Delivery-Id>.<raw body>` keyed by the subscription
signing secret, exactly as Vertesia showed it (`whsec_` prefix included):

```go
result := webhooks.VerifyHMACSignature(secret, body, r.Header, webhooks.HMACOptions{})
```

The tests in `webhooks/` check both schemes against the test vectors shared by the Vertesia SDKs
(`webhooks/testdata/webhook-signature-vectors.json`, generated in `vertesia/composableai`).
