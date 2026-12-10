package vertesia

import (
	"encoding/json"
	"testing"

	"github.com/vertesia/vertesia-client-go/openapi"
)

// Deserializes the payloads a failed OAuth login returns into the branches of
// OAuthLoginNotFoundResponse, a oneOf with an `error` discriminator.
//
// Offline by design — no environment, no credentials. What it checks is a property of the
// generated code, so running it against a live server would only add flakiness. It belongs with
// the generated client rather than the schema tests because the failure it guards against is
// invisible from TypeScript: a schema that validates fine can still generate a client that cannot
// tell one variant from another.
//
// How the union picks a branch is a property of scripts/patch-unions, so those assertions live in
// testdata/oauth_login_union_test.go and run against a freshly patched copy of the generated package.

const (
	userNotFoundJSON = `{"error":"user_not_found","ensure_user_url":"https://auth.example/ensure"}`
	notFoundJSON     = `{"error":"not_found","message":"The authorization request no longer exists"}`
)

func TestDeserializesTheFirstBranchIntoItsOwnType(t *testing.T) {
	var response openapi.OAuthLoginNotFoundResponse
	if err := json.Unmarshal([]byte(userNotFoundJSON), &response); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}
	if response.OAuthLoginUserNotFoundResponse == nil {
		t.Fatalf("expected the user_not_found branch, got %#v", response.GetActualInstance())
	}
	if response.OAuthLoginRequestNotFoundResponse != nil {
		t.Fatalf("both branches matched; the discriminator did not select one")
	}
	if got := response.OAuthLoginUserNotFoundResponse.EnsureUserUrl; got != "https://auth.example/ensure" {
		t.Fatalf("ensure_user_url = %q", got)
	}
}

func TestDeserializesTheSecondBranchIntoItsOwnType(t *testing.T) {
	var response openapi.OAuthLoginNotFoundResponse
	if err := json.Unmarshal([]byte(notFoundJSON), &response); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}
	if response.OAuthLoginRequestNotFoundResponse == nil {
		t.Fatalf("expected the not_found branch, got %#v", response.GetActualInstance())
	}
	if got := response.OAuthLoginRequestNotFoundResponse.Message; got != "The authorization request no longer exists" {
		t.Fatalf("message = %q", got)
	}
}

func TestRoundTripsWithoutLosingTheBranch(t *testing.T) {
	var response openapi.OAuthLoginNotFoundResponse
	if err := json.Unmarshal([]byte(userNotFoundJSON), &response); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}
	serialized, err := json.Marshal(response)
	if err != nil {
		t.Fatalf("marshal failed: %v", err)
	}
	var again openapi.OAuthLoginNotFoundResponse
	if err := json.Unmarshal(serialized, &again); err != nil {
		t.Fatalf("re-unmarshal failed: %v (payload %s)", err, serialized)
	}
	if again.OAuthLoginUserNotFoundResponse == nil {
		t.Fatalf("branch lost on round trip: %s", serialized)
	}
}

func TestEnumsAreSharedNamedTypes(t *testing.T) {
	// The schemas give BillingMethod/AccountType/QuotaTier an `id` so they hoist into named
	// components. Inline enums would generate an anonymous type per property instead, and every
	// account field carrying a billing method would have an incompatible one.
	if got := string(openapi.BILLINGMETHOD_INVOICE); got != "invoice" {
		t.Fatalf("BILLINGMETHOD_INVOICE = %q", got)
	}
}
