package openapi

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// APIClient is comparable, as it was with 7.22, so an application can key a map by it.
var _ = map[APIClient]struct{}{}

// A client built without an http.Client applies the redirect policy the application set on
// http.DefaultClient, as it did when it used http.DefaultClient itself.
func TestRedirectPolicyOfTheDefaultClientIsKept(t *testing.T) {
	var targetHits atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/redirect", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/target", http.StatusFound)
	})
	mux.HandleFunc("/target", func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	previous := http.DefaultClient.CheckRedirect
	defer func() { http.DefaultClient.CheckRedirect = previous }()

	get := func() *http.Response {
		t.Helper()
		client := NewAPIClient(NewConfiguration())
		request, err := http.NewRequest(http.MethodGet, server.URL+"/redirect", nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := client.callAPI(request)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		return response
	}

	var vetoed atomic.Int32
	http.DefaultClient.CheckRedirect = func(*http.Request, []*http.Request) error {
		vetoed.Add(1)
		return http.ErrUseLastResponse
	}
	if response := get(); response.StatusCode != http.StatusFound || vetoed.Load() != 1 || targetHits.Load() != 0 {
		t.Fatalf("status %d after %d vetoes and %d requests to the target", response.StatusCode, vetoed.Load(),
			targetHits.Load())
	}

	// An application policy that lets the redirect through still reaches the target.
	http.DefaultClient.CheckRedirect = func(*http.Request, []*http.Request) error { return nil }
	if response := get(); response.StatusCode != http.StatusNoContent || targetHits.Load() != 1 {
		t.Fatalf("status %d after %d requests to the target", response.StatusCode, targetHits.Load())
	}
}
