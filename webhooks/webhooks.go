// Package webhooks verifies the signatures of webhook requests sent by Vertesia.
//
// Every webhook Vertesia sends, event-subscription deliveries and workflow notifications
// (notify_endpoints) alike, carries a public-key signature (v1a): ECDSA P-256 with SHA-256 by
// the key of the region's token server (STS), whose public keys are published at
// https://sts.<region domain>/.well-known/jwks.json. A receiver needs no secret to check it. Use
// a Verifier with a JWKSProvider, which caches the key set and fetches it again when a request
// names a key it does not know.
//
// Event subscriptions with signing enabled additionally carry an HMAC-SHA256 signature (v1),
// keyed by the per-subscription signing secret. Check it with VerifyHMACSignature.
//
// Always pass the raw request body, exactly as received: a body that was parsed and
// serialized again does not verify.
package webhooks

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Headers of the public-key signature. Header names are case-insensitive.
const (
	// HeaderSignature carries "v1a=<base64url signature>".
	HeaderSignature = "X-Vertesia-Webhook-Signature"
	// HeaderKeyID carries the kid of the STS key that signed, as listed in the STS JWKS.
	HeaderKeyID = "X-Vertesia-Webhook-Key-Id"
	// HeaderTimestamp carries the Unix time in seconds when the request was signed.
	HeaderTimestamp = "X-Vertesia-Webhook-Timestamp"
	// HeaderDeliveryID is stable across the retries of one delivery: deduplicate on it.
	HeaderDeliveryID = "X-Vertesia-Delivery-Id"
	HeaderAccountID  = "X-Vertesia-Account-Id"
	HeaderProjectID  = "X-Vertesia-Project-Id"
)

// Headers of the HMAC signature of signed event subscriptions. The delivery id is HeaderDeliveryID.
const (
	// HeaderHMACSignature carries "v1=<hex HMAC-SHA256>".
	HeaderHMACSignature = "X-Vertesia-Signature"
	// HeaderHMACTimestamp carries the Unix time in seconds when the delivery started.
	HeaderHMACTimestamp = "X-Vertesia-Timestamp"
)

const (
	// KeySignatureVersion is the version tag of the public-key scheme.
	KeySignatureVersion = "v1a"
	// HMACSignatureVersion is the version tag of the HMAC scheme.
	HMACSignatureVersion = "v1"
	// DefaultTolerance is the accepted difference between a signature timestamp and the receiver clock.
	DefaultTolerance = 15 * time.Minute
)

// Reason tells why a request did not verify.
type Reason string

const (
	ReasonMissingHeader           Reason = "missing_header"
	ReasonUnsupportedVersion      Reason = "unsupported_version"
	ReasonInvalidTimestamp        Reason = "invalid_timestamp"
	ReasonTimestampOutOfTolerance Reason = "timestamp_out_of_tolerance"
	ReasonUnknownKey              Reason = "unknown_key"
	ReasonProjectMismatch         Reason = "project_mismatch"
	ReasonAccountMismatch         Reason = "account_mismatch"
	ReasonInvalidSignature        Reason = "invalid_signature"
)

// Result is the outcome of a verification. When Valid is false, only Reason is set. An HMAC
// verification sets DeliveryID and Timestamp only, since the HMAC scheme signs no account or project.
type Result struct {
	Valid      bool
	Reason     Reason
	DeliveryID string
	AccountID  string
	ProjectID  string
	KeyID      string
	// Timestamp is the signed Unix time in seconds.
	Timestamp int64
}

func invalid(reason Reason) Result {
	return Result{Reason: reason}
}

// KeyOptions are the checks of VerifyKeySignature besides the signature itself.
type KeyOptions struct {
	// ExpectedProjectID rejects a request signed for another project. Strongly recommended:
	// every Vertesia project's webhooks are signed by the same regional key.
	// An empty string skips the check: when you read the ID from configuration, refuse to start
	// without it.
	ExpectedProjectID string
	// ExpectedAccountID rejects a request signed for another account.
	ExpectedAccountID string
	// Tolerance defaults to DefaultTolerance.
	Tolerance time.Duration
	// Now defaults to the current time.
	Now time.Time
}

// SigningInput returns the exact bytes the public-key scheme signs:
// v1a.<timestamp>.<delivery id>.<account id>.<project id>.<lower-case hex SHA-256 of the body>.
func SigningInput(timestamp int64, deliveryID, accountID, projectID string, body []byte) []byte {
	digest := sha256.Sum256(body)
	return []byte(strings.Join([]string{
		KeySignatureVersion,
		strconv.FormatInt(timestamp, 10),
		deliveryID,
		accountID,
		projectID,
		hex.EncodeToString(digest[:]),
	}, "."))
}

// VerifyKeySignature verifies the public-key signature of a webhook request against a key set.
// body must be the raw request body. A Verifier also refetches the key set on an unknown key.
func VerifyKeySignature(body []byte, header http.Header, jwks *JWKS, opts KeyOptions) Result {
	signatureHeader := headerValue(header, HeaderSignature)
	keyID := headerValue(header, HeaderKeyID)
	timestampHeader := headerValue(header, HeaderTimestamp)
	deliveryID := headerValue(header, HeaderDeliveryID)
	accountID := headerValue(header, HeaderAccountID)
	projectID := headerValue(header, HeaderProjectID)
	if signatureHeader == "" || keyID == "" || timestampHeader == "" || deliveryID == "" || accountID == "" ||
		projectID == "" {
		return invalid(ReasonMissingHeader)
	}

	signature, ok := splitSignature(signatureHeader, KeySignatureVersion)
	if !ok {
		return invalid(ReasonUnsupportedVersion)
	}
	timestamp, reason := checkTimestamp(timestampHeader, opts.Now, opts.Tolerance)
	if reason != "" {
		return invalid(reason)
	}
	if opts.ExpectedProjectID != "" && opts.ExpectedProjectID != projectID {
		return invalid(ReasonProjectMismatch)
	}
	if opts.ExpectedAccountID != "" && opts.ExpectedAccountID != accountID {
		return invalid(ReasonAccountMismatch)
	}

	jwk := jwks.find(keyID)
	if jwk == nil {
		return invalid(ReasonUnknownKey)
	}
	publicKey, err := jwk.publicKey()
	if err != nil {
		return invalid(ReasonInvalidSignature)
	}
	raw, err := decodeBase64URL(signature)
	// ES256 signatures are the 64-byte r || s form of JWS, never ASN.1 DER.
	if err != nil || len(raw) != 64 {
		return invalid(ReasonInvalidSignature)
	}
	digest := sha256.Sum256(SigningInput(timestamp, deliveryID, accountID, projectID, body))
	r := new(big.Int).SetBytes(raw[:32])
	s := new(big.Int).SetBytes(raw[32:])
	if !ecdsa.Verify(publicKey, digest[:], r, s) {
		return invalid(ReasonInvalidSignature)
	}
	return Result{
		Valid:      true,
		DeliveryID: deliveryID,
		AccountID:  accountID,
		ProjectID:  projectID,
		KeyID:      keyID,
		Timestamp:  timestamp,
	}
}

// HMACOptions are the checks of VerifyHMACSignature besides the signature itself.
type HMACOptions struct {
	// Tolerance defaults to DefaultTolerance.
	Tolerance time.Duration
	// Now defaults to the current time.
	Now time.Time
}

// VerifyHMACSignature verifies the HMAC signature of a delivery of a signed event subscription:
// X-Vertesia-Signature is "v1=" and the hex HMAC-SHA256, keyed by the subscription signing secret
// exactly as Vertesia showed it (whsec_ prefix included), of
// "<X-Vertesia-Timestamp>.<X-Vertesia-Delivery-Id>.<raw body>". An empty secret never verifies.
func VerifyHMACSignature(secret string, body []byte, header http.Header, opts HMACOptions) Result {
	signatureHeader := headerValue(header, HeaderHMACSignature)
	timestampHeader := headerValue(header, HeaderHMACTimestamp)
	deliveryID := headerValue(header, HeaderDeliveryID)
	if signatureHeader == "" || timestampHeader == "" || deliveryID == "" {
		return invalid(ReasonMissingHeader)
	}
	signature, ok := splitSignature(signatureHeader, HMACSignatureVersion)
	if !ok {
		return invalid(ReasonUnsupportedVersion)
	}
	timestamp, reason := checkTimestamp(timestampHeader, opts.Now, opts.Tolerance)
	if reason != "" {
		return invalid(reason)
	}
	// No secret means a misconfigured receiver: never verify with an empty key. A delivery id never
	// holds a dot, and one would make the boundary between it and the body ambiguous.
	if secret == "" || strings.Contains(deliveryID, ".") {
		return invalid(ReasonInvalidSignature)
	}
	provided, err := hex.DecodeString(signature)
	if err != nil {
		return invalid(ReasonInvalidSignature)
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestampHeader + "." + deliveryID + "."))
	mac.Write(body)
	if !hmac.Equal(provided, mac.Sum(nil)) {
		return invalid(ReasonInvalidSignature)
	}
	return Result{Valid: true, DeliveryID: deliveryID, Timestamp: timestamp}
}

// headerValue reads a header case-insensitively, also from a map whose keys are not canonical.
func headerValue(header http.Header, name string) string {
	if values, ok := header[http.CanonicalHeaderKey(name)]; ok {
		if len(values) > 0 {
			return values[0]
		}
		return ""
	}
	for key, values := range header {
		if strings.EqualFold(key, name) && len(values) > 0 {
			return values[0]
		}
	}
	return ""
}

// splitSignature parses "<version>=<signature>".
func splitSignature(value, version string) (string, bool) {
	tag, signature, found := strings.Cut(value, "=")
	if !found || strings.TrimSpace(tag) != version {
		return "", false
	}
	signature = strings.TrimSpace(signature)
	return signature, signature != ""
}

func checkTimestamp(value string, now time.Time, tolerance time.Duration) (int64, Reason) {
	if len(value) == 0 || len(value) > 12 {
		return 0, ReasonInvalidTimestamp
	}
	for i := 0; i < len(value); i++ {
		if value[i] < '0' || value[i] > '9' {
			return 0, ReasonInvalidTimestamp
		}
	}
	timestamp, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return 0, ReasonInvalidTimestamp
	}
	if now.IsZero() {
		now = time.Now()
	}
	// Zero means the default; a negative tolerance (a configuration error) accepts nothing. Checked
	// before the conversion to seconds, which would truncate -500ms to 0.
	if tolerance < 0 {
		return 0, ReasonTimestampOutOfTolerance
	}
	if tolerance == 0 {
		tolerance = DefaultTolerance
	}
	difference := now.Unix() - timestamp
	if difference < 0 {
		difference = -difference
	}
	if difference > int64(tolerance/time.Second) {
		return 0, ReasonTimestampOutOfTolerance
	}
	return timestamp, ""
}

// wellFormedSignature reports whether signature is the base64url of 64 bytes, the r || s form of
// ES256.
func wellFormedSignature(signature string) bool {
	raw, err := decodeBase64URL(signature)
	return err == nil && len(raw) == 64
}

// decodeBase64URL decodes base64url, with or without padding.
func decodeBase64URL(value string) ([]byte, error) {
	return base64.RawURLEncoding.DecodeString(strings.TrimRight(value, "="))
}

// p256Coordinate decodes a JWK coordinate of a P-256 key.
func p256Coordinate(value string) ([]byte, error) {
	decoded, err := decodeBase64URL(value)
	if err != nil {
		return nil, err
	}
	if len(decoded) > 32 {
		return nil, errInvalidKey
	}
	return append(make([]byte, 32-len(decoded)), decoded...), nil
}

func (k *JWK) publicKey() (*ecdsa.PublicKey, error) {
	x, err := p256Coordinate(k.X)
	if err != nil {
		return nil, err
	}
	y, err := p256Coordinate(k.Y)
	if err != nil {
		return nil, err
	}
	// ParseUncompressedPublicKey rejects a point that is not on the curve.
	return ecdsa.ParseUncompressedPublicKey(elliptic.P256(), bytes.Join([][]byte{{4}, x, y}, nil))
}
