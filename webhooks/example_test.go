package webhooks_test

import (
	"io"
	"log"
	"net/http"

	"github.com/vertesia/vertesia-client-go/webhooks"
)

func ExampleVerifier() {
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
		if err != nil {
			// The key set could not be fetched: answer with a 5xx so that Vertesia retries.
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		if !result.Valid {
			http.Error(w, "invalid signature: "+string(result.Reason), http.StatusUnauthorized)
			return
		}
		log.Printf("delivery %s from project %s", result.DeliveryID, result.ProjectID)
		w.WriteHeader(http.StatusNoContent)
	})
}

func ExampleVerifyHMACSignature() {
	handler := func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 10<<20))
		if err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		result := webhooks.VerifyHMACSignature("whsec_...", body, r.Header, webhooks.HMACOptions{})
		if !result.Valid {
			http.Error(w, "invalid signature", http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
	_ = handler
}
