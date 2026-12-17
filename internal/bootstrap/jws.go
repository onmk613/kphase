package bootstrap

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"fmt"

	"github.com/onmk613/kphase/internal/jsonx"
)

// jwsHeader is the protected header used by Kubernetes bootstrap-token
// detached JWS signatures. Field order is part of the signed bytes.
type jwsHeader struct {
	Alg string `json:"alg"`
	Kid string `json:"kid"`
}

// computeDetachedSignature produces the detached compact JWS used by
// kube-public/cluster-info. It is format-compatible with
// k8s.io/cluster-bootstrap/token/jws (HS256, raw URL base64, header..signature).
//
// The upstream helper is not used because it depends on
// gopkg.in/go-jose/go-jose.v2, which is EOL and affected by CVE-2026-116587.
// This implementation uses only crypto/hmac and is covered by a golden
// compatibility test against the upstream output.
func computeDetachedSignature(content, tokenID, tokenSecret string) (string, error) {
	header, err := jsonx.Marshal(jwsHeader{Alg: "HS256", Kid: tokenID})
	if err != nil {
		return "", fmt.Errorf("marshal JWS header: %w", err)
	}
	protected := base64.RawURLEncoding.EncodeToString(header)
	payload := base64.RawURLEncoding.EncodeToString([]byte(content))
	mac := hmac.New(sha256.New, []byte(tokenSecret))
	mac.Write([]byte(protected + "." + payload))
	signature := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return protected + ".." + signature, nil
}

func detachedTokenIsValid(signature, content, tokenID, tokenSecret string) bool {
	want, err := computeDetachedSignature(content, tokenID, tokenSecret)
	if err != nil {
		return false
	}
	return hmac.Equal([]byte(signature), []byte(want))
}
