package openapi

import (
	"encoding/json"
	"testing"
)

// OAuthLoginNotFoundResponse publishes `error` as its discriminator, and the patched decoder
// dispatches on it rather than on which branch's required properties happen to be present, so a
// contradictory payload is rejected instead of being read as the wrong branch.
func TestOAuthLoginNotFoundDispatchesOnError(t *testing.T) {
	var response OAuthLoginNotFoundResponse

	// Says not_found, carries only the user_not_found branch's required property: rejected.
	if err := json.Unmarshal([]byte(`{"error":"not_found","ensure_user_url":"https://x"}`), &response); err == nil {
		t.Fatalf("accepted a contradictory discriminator: %#v", response.GetActualInstance())
	}
	// Neither branch's required property is present: rejected.
	if err := json.Unmarshal([]byte(`{"error":"user_not_found"}`), &response); err == nil {
		t.Fatalf("accepted an incomplete user_not_found branch: %#v", response.GetActualInstance())
	}
	// The discriminator decides; a property of the other branch is an ignored unknown property.
	if err := json.Unmarshal([]byte(`{"error":"user_not_found","ensure_user_url":"https://x","message":"nope"}`), &response); err != nil {
		t.Fatal(err)
	}
	assertSingleBranch(t, response, "OAuthLoginUserNotFoundResponse")
	// An error code added by a newer server is kept as sent.
	future := `{"error":"user_suspended","until":"2027-01-01"}`
	if err := json.Unmarshal([]byte(future), &response); err != nil {
		t.Fatal(err)
	}
	assertSingleBranch(t, response, "Raw")
	if string(response.Raw) != future {
		t.Fatalf("Raw = %s", response.Raw)
	}
}
