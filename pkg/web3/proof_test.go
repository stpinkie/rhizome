// Rhizome - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 Rhizome contributors

package web3

import (
	"bytes"
	"encoding/hex"
	"testing"
)

// testRLPString encodes an RLP string item.
func testRLPString(b []byte) []byte {
	if len(b) == 1 && b[0] < 0x80 {
		return b
	}
	if len(b) <= 55 {
		out := make([]byte, 0, 1+len(b))
		out = append(out, 0x80+byte(len(b)))
		return append(out, b...)
	}
	lb := []byte{byte(len(b) >> 8), byte(len(b))}
	out := make([]byte, 0, 1+len(lb)+len(b))
	out = append(out, 0xb7+byte(len(lb)))
	out = append(out, lb...)
	return append(out, b...)
}

// testRLPList encodes a list of already-encoded items.
func testRLPList(items ...[]byte) []byte {
	payload := bytes.Join(items, nil)
	if len(payload) <= 55 {
		out := make([]byte, 0, 1+len(payload))
		out = append(out, 0xc0+byte(len(payload)))
		return append(out, payload...)
	}
	lb := []byte{byte(len(payload) >> 8), byte(len(payload))}
	out := make([]byte, 0, 1+len(lb)+len(payload))
	out = append(out, 0xf7+byte(len(lb)))
	out = append(out, lb...)
	return append(out, payload...)
}

// encodeCompactPath builds hex-prefix compact bytes for a nibble path.
func encodeCompactPath(path []byte, isLeaf bool) []byte {
	// nibbles: [flags][pad?][path...]
	var nib []byte
	if isLeaf {
		if len(path)%2 == 0 {
			nib = append(nib, 2, 0)
		} else {
			nib = append(nib, 3)
		}
	} else {
		if len(path)%2 == 0 {
			nib = append(nib, 0, 0)
		} else {
			nib = append(nib, 1)
		}
	}
	nib = append(nib, path...)
	if len(nib)%2 == 1 {
		nib = append(nib, 0)
	}
	out := make([]byte, len(nib)/2)
	for i := range out {
		out[i] = nib[i*2]<<4 | nib[i*2+1]
	}
	return out
}

func TestVerifyStateProof_SingleLeaf(t *testing.T) {
	addr := "0x" + "11223344556677889900aabbccddeeff00112233"
	path, err := AccountPathNibbles(addr)
	if err != nil {
		t.Fatal(err)
	}
	value := []byte{0xde, 0xad, 0xbe, 0xef}
	compact := encodeCompactPath(path, true)
	leafRLP := testRLPList(testRLPString(compact), testRLPString(value))
	rootHash := nodeRef(leafRLP)

	got, err := VerifyStateProof(rootHash, path,
		[]string{"0x" + hex.EncodeToString(leafRLP)})
	if err != nil {
		t.Fatalf("VerifyStateProof: %v", err)
	}
	if !bytes.Equal(got, value) {
		t.Fatalf("value = %x, want %x", got, value)
	}
}

func TestVerifyStateProof_RejectsWrongRoot(t *testing.T) {
	path, err := AccountPathNibbles("0x" + "abcdef0123456789abcdef0123456789abcdef01")
	if err != nil {
		t.Fatal(err)
	}
	// Build a leaf for a *different* path so root won't match anyway.
	other, _ := AccountPathNibbles("0x" + "0000000000000000000000000000000000000001")
	leafRLP := testRLPList(
		testRLPString(encodeCompactPath(other, true)), testRLPString([]byte{1}))
	_, err = VerifyStateProof(make([]byte, 32), path,
		[]string{"0x" + hex.EncodeToString(leafRLP)})
	if err == nil {
		t.Fatal("expected error for non-matching root")
	}
}

func TestVerifyStateProof_RejectsBadPath(t *testing.T) {
	path, err := AccountPathNibbles("0x" + "11223344556677889900aabbccddeeff00112233")
	if err != nil {
		t.Fatal(err)
	}
	bad := make([]byte, len(path))
	copy(bad, path)
	bad[10] ^= 0xff // diverge mid-path
	compact := encodeCompactPath(path, true)
	leafRLP := testRLPList(testRLPString(compact), testRLPString([]byte{9}))
	_, err = VerifyStateProof(nodeRef(leafRLP), bad,
		[]string{"0x" + hex.EncodeToString(leafRLP)})
	if err == nil {
		t.Fatal("expected prefix mismatch error")
	}
}
