// Rhizome - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 Rhizome contributors

package mesh

import (
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/stpinkie/rhizome/pkg/rhizome/identity"
)

// Per-inference capability tokens (A3 inference mesh, ALIGNMENT §A3):
// a serving node's lease-holder (or the node itself for single-node
// fleets) mints a short-lived, signed grant authorizing one inference
// call — or a bounded batch — against a specific model. The token rides
// inside the delegation/inference request; the serving side verifies
// issuer signature, expiry, and scope before touching the model.
//
// Tokens are *capabilities*, not billing: they authorize, they do not
// meter. Usage accounting stays on the existing want_usage/usage wire
// fields (Track 94); the parked economy's charge fields are unrelated.

// InferenceScope is the action a capability token grants.
const InferenceScope = "inference"

// maxTokenTTL bounds token lifetime — a leaked token is worthless after
// this window even if the nonce is never seen.
const maxTokenTTL = 10 * time.Minute

// InferenceToken is the signed grant. Signature covers the canonical
// JSON of every field except Signature itself.
type InferenceToken struct {
	Version   int    `json:"v"`             // wire version, currently 1
	Issuer    string `json:"issuer"`        // peer.ID of the granting node
	Subject   string `json:"subject"`       // requesting agent id / peer
	Scope     string `json:"scope"`         // "inference"
	Model     string `json:"model"`         // required model id ("" = any advertised)
	MaxTokens int    `json:"max_tokens"`    // 0 = unbounded within TTL
	IssuedAt  int64  `json:"iat"`           // unix seconds
	ExpiresAt int64  `json:"exp"`           // unix seconds
	Nonce     string `json:"nonce"`         // unique per mint
	Signature []byte `json:"sig,omitempty"` // ed25519 over canonical payload
}

// MintInferenceToken signs a new token. ttl is clamped to maxTokenTTL;
// maxTokens <= 0 means unbounded.
func MintInferenceToken(
	priv ed25519.PrivateKey, issuer peer.ID,
	subject, model string, maxTokens int, ttl time.Duration,
) (*InferenceToken, error) {
	if len(priv) != ed25519.PrivateKeySize {
		return nil, fmt.Errorf("bad private key size")
	}
	if issuer == "" {
		return nil, fmt.Errorf("issuer peer id required")
	}
	if ttl <= 0 || ttl > maxTokenTTL {
		ttl = maxTokenTTL
	}
	now := time.Now()
	t := &InferenceToken{
		Version:   1,
		Issuer:    issuer.String(),
		Subject:   subject,
		Scope:     InferenceScope,
		Model:     model,
		MaxTokens: maxTokens,
		IssuedAt:  now.Unix(),
		ExpiresAt: now.Add(ttl).Unix(),
		Nonce:     newTaskNonce(),
	}
	payload, err := t.canonical()
	if err != nil {
		return nil, err
	}
	t.Signature = identity.Sign(priv, payload)
	return t, nil
}

// canonical returns the signed payload: the token JSON with Signature
// cleared, so mint and verify hash identical bytes.
func (t *InferenceToken) canonical() ([]byte, error) {
	cp := *t
	cp.Signature = nil
	return json.Marshal(cp)
}

// Verify checks structural validity, expiry, and the issuer's signature.
// pub must be the issuer peer's public key (resolved by the caller from
// the peerstore). It does NOT check replay — callers feed Nonce through
// the mesh replayGuard like any other signed request.
func (t *InferenceToken) Verify(pub ed25519.PublicKey, now time.Time) error {
	if t == nil {
		return fmt.Errorf("nil token")
	}
	if t.Version != 1 {
		return fmt.Errorf("unsupported token version %d", t.Version)
	}
	if t.Scope != InferenceScope {
		return fmt.Errorf("token scope %q is not %q", t.Scope, InferenceScope)
	}
	if t.Issuer == "" || t.Nonce == "" {
		return fmt.Errorf("token missing issuer or nonce")
	}
	if t.ExpiresAt <= now.Unix() {
		return fmt.Errorf("token expired at %d", t.ExpiresAt)
	}
	if t.IssuedAt > now.Unix()+60 {
		return fmt.Errorf("token issued in the future")
	}
	if len(t.Signature) == 0 {
		return fmt.Errorf("missing signature")
	}
	payload, err := t.canonical()
	if err != nil {
		return err
	}
	if !identity.Verify(pub, payload, t.Signature) {
		return fmt.Errorf("invalid token signature")
	}
	return nil
}

// AuthorizeModel reports whether the token covers a request for model.
// An empty token model is a wildcard; a set model must match exactly —
// mesh model ids are exact strings, not prefixes.
func (t *InferenceToken) AuthorizeModel(model string) bool {
	if t == nil {
		return false
	}
	return t.Model == "" || t.Model == model
}
