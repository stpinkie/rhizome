package lease

import (
	"crypto/ed25519"
	"crypto/rand"
	"testing"
	"time"
)

func testKey(t *testing.T) (ed25519.PrivateKey, ed25519.PublicKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return priv, pub
}

func testRecord(t *testing.T, scope, holder string, epoch uint64) *LeaseRecord {
	t.Helper()
	now := time.Now().Unix()
	return &LeaseRecord{
		Scope:     scope,
		Holder:    holder,
		Epoch:     epoch,
		IssuedAt:  now,
		ExpiresAt: now + 10,
	}
}

func TestDeriveKeyDeterministicAndDomainSeparated(t *testing.T) {
	nodePub, nodePriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	priv1, pub1, err := DeriveKey(nodePriv)
	if err != nil {
		t.Fatal(err)
	}
	priv2, pub2, err := DeriveKey(nodePriv)
	if err != nil {
		t.Fatal(err)
	}
	if string(priv1) != string(priv2) || string(pub1) != string(pub2) {
		t.Fatal("lease key derivation not deterministic")
	}
	if string(pub1) == string(nodePub) {
		t.Fatal("lease pubkey must differ from identity pubkey")
	}

	// Different node index → different lease key.
	_, otherPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	_, otherPub, err := DeriveKey(otherPriv)
	if err != nil {
		t.Fatal(err)
	}
	if string(otherPub) == string(pub1) {
		t.Fatal("distinct node keys must yield distinct lease keys")
	}
}

func TestRecordSignVerify(t *testing.T) {
	priv, pub := testKey(t)
	r := testRecord(t, ScopeWorkspace, "peer-a", 1)
	r.SignRecord(priv)
	if !r.VerifyRecord(pub) {
		t.Fatal("valid record failed verification")
	}

	// Tamper: epoch bump invalidates signature.
	r2 := *r
	r2.Epoch = 2
	if r2.VerifyRecord(pub) {
		t.Fatal("tampered record verified")
	}

	// Wrong key fails.
	_, wrongPub := testKey(t)
	if r.VerifyRecord(wrongPub) {
		t.Fatal("record verified under wrong key")
	}
}

func TestRecordVerifyRejectsMalformed(t *testing.T) {
	priv, pub := testKey(t)
	for _, mutate := range []func(*LeaseRecord){
		func(r *LeaseRecord) { r.Scope = "" },
		func(r *LeaseRecord) { r.Holder = "" },
		func(r *LeaseRecord) { r.Epoch = 0 },
		func(r *LeaseRecord) { r.ExpiresAt = r.IssuedAt },
		func(r *LeaseRecord) { r.Signature = "zz" },
	} {
		r := testRecord(t, ScopeConfig, "peer-a", 1)
		r.SignRecord(priv)
		mutate(r)
		if r.VerifyRecord(pub) {
			t.Fatalf("malformed record verified: %+v", r)
		}
	}
}

func TestRecordNewer(t *testing.T) {
	a := testRecord(t, ScopeTasks, "peer-b", 2)
	b := testRecord(t, ScopeTasks, "peer-a", 2)
	c := testRecord(t, ScopeTasks, "peer-a", 1)
	d := testRecord(t, ScopeWorkspace, "peer-a", 9)

	if !a.Newer(c) {
		t.Fatal("higher epoch must win")
	}
	if a.Newer(b) {
		t.Fatal("equal epoch must tie-break on lower peer ID (peer-a < peer-b)")
	}
	if !b.Newer(a) {
		t.Fatal("peer-b must lose tie-break to peer-a at equal epoch")
	}
	if a.Newer(d) || d.Newer(a) {
		t.Fatal("records for different scopes are not comparable")
	}
}

func TestAcceptRecordOrdering(t *testing.T) {
	dir := t.TempDir()
	scope := ScopeWorkspace
	priv, _ := testKey(t)

	r1 := testRecord(t, scope, "peer-a", 1)
	r1.SignRecord(priv)
	got, err := AcceptRecord(dir, scope, r1)
	if err != nil || got.Epoch != 1 {
		t.Fatalf("genesis accept failed: %v", err)
	}

	// Stale epoch loses.
	r0 := testRecord(t, scope, "peer-b", 0)
	got, err = AcceptRecord(dir, scope, r0)
	if err != nil || got.Epoch != 1 {
		t.Fatalf("stale record should lose: %+v err=%v", got, err)
	}

	// Higher epoch wins.
	r2 := testRecord(t, scope, "peer-b", 2)
	r2.SignRecord(priv)
	got, err = AcceptRecord(dir, scope, r2)
	if err != nil || got.Epoch != 2 {
		t.Fatalf("epoch 2 should win: %+v err=%v", got, err)
	}

	// Renewal: same epoch+holder, later expiry accepted.
	r2b := *r2
	r2b.ExpiresAt += 100
	r2b.SignRecord(priv)
	got, err = AcceptRecord(dir, scope, &r2b)
	if err != nil || got.ExpiresAt != r2.ExpiresAt+100 {
		t.Fatalf("renewal should extend expiry: %+v err=%v", got, err)
	}

	// Same epoch+holder, same expiry as the PERSISTED (renewed) record,
	// different content → fork.
	r2c := r2b
	r2c.IssuedAt++
	r2c.SignRecord(priv)
	if _, err = AcceptRecord(dir, scope, &r2c); err == nil {
		t.Fatal("conflicting same-epoch record should be rejected")
	}
}
