package main

import (
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/sha256"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The message of RFC 8291's appendix A, from its keys and salt.
func TestEncryptPushMatchesTheRFC(t *testing.T) {
	dec := func(s string) []byte {
		b, err := b64.DecodeString(s)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	eph, err := ecdh.P256().NewPrivateKey(dec("yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := encryptPush([]byte("When I grow up, I want to be a watermelon"),
		dec("BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4"),
		dec("BTBZMqHH6r4Tts7J_aSIgg"), eph, dec("DGv6ra1nlYgDCS1FRnbzlw"))
	if err != nil {
		t.Fatal(err)
	}
	const want = "DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_yl95bQpu6cVPTpK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN"
	if b64.EncodeToString(got) != want {
		t.Errorf("got\n%s\nwant\n%s", b64.EncodeToString(got), want)
	}
}

// A notice is posted to each subscribed browser's endpoint, encrypted and
// signed with the server's key; the key and the browsers survive a restart,
// and a browser whose push service says it is gone is forgotten.
func TestPushPostsToSubscribersAndForgetsGoneOnes(t *testing.T) {
	var got []*http.Request
	var bodies [][]byte
	status := http.StatusCreated
	svc := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got, bodies = append(got, r), append(bodies, b)
		w.WriteHeader(status)
	}))
	defer svc.Close()
	path := filepath.Join(t.TempDir(), "sub", "web-push.json")
	p, err := loadPusher(path, "mailto:someone@example.invalid")
	if err != nil {
		t.Fatal(err)
	}
	p.client = svc.Client()
	browser, _ := ecdh.P256().GenerateKey(strings.NewReader(strings.Repeat("seed", 40)))
	var sub subscription
	sub.Endpoint = svc.URL + "/push/abc"
	sub.Keys.P256dh = b64.EncodeToString(browser.PublicKey().Bytes())
	sub.Keys.Auth = b64.EncodeToString([]byte("0123456789abcdef"))
	if err := p.subscribe(sub); err != nil {
		t.Fatal(err)
	}
	bad := sub
	bad.Endpoint = "http://plain.example/push"
	if err := p.subscribe(bad); err == nil {
		t.Error("an endpoint that is not https was taken")
	}

	// A restart reads the same key and browser.
	p2, err := loadPusher(path, "mailto:someone@example.invalid")
	if err != nil {
		t.Fatal(err)
	}
	p2.client = svc.Client()
	if p2.publicKey() != p.publicKey() || len(p2.subs) != 1 {
		t.Fatalf("after a restart: key %v, %d browsers", p2.publicKey() == p.publicKey(), len(p2.subs))
	}
	res := p2.send([]byte(`{"title":"hi"}`), "")
	if len(res) != 1 || res[0].Status != http.StatusCreated || len(got) != 1 {
		t.Fatalf("send: %+v, %d requests", res, len(got))
	}
	r := got[0]
	if r.URL.Path != "/push/abc" || r.Header.Get("Content-Encoding") != "aes128gcm" || r.Header.Get("TTL") == "" {
		t.Errorf("request: %s %v", r.URL.Path, r.Header)
	}
	// The body is a record for the browser's key: salt, size, key, text.
	if b := bodies[0]; len(b) < 86+len(`{"title":"hi"}`)+17 || b[20] != 65 {
		t.Errorf("body of %d bytes does not look like an aes128gcm record", len(b))
	}
	// The token is signed by the key the browser subscribed with.
	auth := r.Header.Get("Authorization")
	tok, k, ok := strings.Cut(strings.TrimPrefix(auth, "vapid t="), ", k=")
	if !ok || k != p.publicKey() {
		t.Fatalf("Authorization = %q", auth)
	}
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		t.Fatalf("token has %d parts", len(parts))
	}
	sig, _ := b64.DecodeString(parts[2])
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if len(sig) != 64 || !ecdsa.Verify(&p.key.PublicKey, sum[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		t.Error("the token's signature does not verify")
	}
	var claims struct {
		Aud, Sub string
		Exp      int64
	}
	raw, _ := b64.DecodeString(parts[1])
	if err := json.Unmarshal(raw, &claims); err != nil || claims.Aud != svc.URL || claims.Sub != "mailto:someone@example.invalid" ||
		claims.Exp < time.Now().Unix() || claims.Exp > time.Now().Add(24*time.Hour).Unix() {
		t.Errorf("claims = %s (%v)", raw, err)
	}

	status = http.StatusGone
	p2.send([]byte(`{}`), "")
	if len(p2.subs) != 0 {
		t.Error("a browser its push service calls gone is still subscribed")
	}
}
