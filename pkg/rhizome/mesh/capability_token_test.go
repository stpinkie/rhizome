// Rhizome - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 Rhizome contributors

package mesh

import (
	"crypto/ed25519"
	"crypto/rand"
	"testing"
	"time"

	icrypto "github.com/libp2p/go-libp2p/core/crypto"
	"github.com/libp2p/go-libp2p/core/peer"
)

func testTokenKey(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey, peer.ID) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	lpk, err := icrypto.UnmarshalEd25519PublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := peer.IDFromPublicKey(lpk)
	if err != nil {
		t.Fatal(err)
	}
	return pub, priv, pid
}

func TestInferenceToken_RoundTrip(t *testing.T) {
	pub, priv, pid := testTokenKey(t)
	tok, err := MintInferenceToken(priv, pid, "agent-b", "llama3-8b", 4096, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := tok.Verify(pub, time.Now()); err != nil {
		t.Fatalf("verify: %v", err)
	}
	if !tok.AuthorizeModel("llama3-8b") || tok.AuthorizeModel("other") {
		t.Fatal("model authorization wrong")
	}
	if tok.Nonce == "" || tok.MaxTokens != 4096 {
		t.Fatalf("token fields: %+v", tok)
	}
}

func TestInferenceToken_WildcardModel(t *testing.T) {
	_, priv, pid := testTokenKey(t)
	tok, err := MintInferenceToken(priv, pid, "agent-b", "", 0, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if !tok.AuthorizeModel("anything") {
		t.Fatal("wildcard token rejected a model")
	}
}

func TestInferenceToken_RejectsTampering(t *testing.T) {
	pub, priv, pid := testTokenKey(t)
	tok, err := MintInferenceToken(priv, pid, "agent-b", "m1", 0, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	tok.Model = "m2" // tamper after signing
	if err := tok.Verify(pub, time.Now()); err == nil {
		t.Fatal("tampered token verified")
	}
}

func TestInferenceToken_RejectsExpiryAndWrongKey(t *testing.T) {
	pub, priv, pid := testTokenKey(t)
	tok, err := MintInferenceToken(priv, pid, "agent-b", "m1", 0, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := tok.Verify(pub, time.Now().Add(11*time.Minute)); err == nil {
		t.Fatal("expired token verified")
	}
	otherPub, otherPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	_ = otherPub
	tok2, err := MintInferenceToken(otherPriv, pid, "a", "m", 0, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	// Signed by a different key → issuer signature check fails.
	if err := tok2.Verify(pub, time.Now()); err == nil {
		t.Fatal("token signed by wrong key verified")
	}
}
