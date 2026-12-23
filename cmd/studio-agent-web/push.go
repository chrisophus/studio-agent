package main

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Web Push (RFC 8030), with the message encrypted for the browser (RFC 8291)
// and the server named by a VAPID key (RFC 8292). A browser that subscribes
// gives an endpoint at its vendor's push service and two keys; a notice is
// posted there, and the vendor wakes the page's service worker with it.

var b64 = base64.RawURLEncoding

// subscription is what a browser's PushManager.subscribe gives.
type subscription struct {
	Endpoint string `json:"endpoint"`
	Keys     struct {
		P256dh string `json:"p256dh"`
		Auth   string `json:"auth"`
	} `json:"keys"`
}

// pusher holds the server's key and the browsers to notify, in a file.
type pusher struct {
	path    string
	contact string
	client  *http.Client

	mu   sync.Mutex
	key  *ecdsa.PrivateKey
	subs []subscription
}

type pushFile struct {
	Key  string         `json:"key"` // PKCS #8, base64
	Subs []subscription `json:"subscriptions"`
}

// loadPusher reads the file, or makes the key and the file.
func loadPusher(path, contact string) (*pusher, error) {
	p := &pusher{path: path, contact: contact, client: &http.Client{Timeout: 20 * time.Second}}
	raw, err := os.ReadFile(path)
	switch {
	case err == nil:
		var f pushFile
		if err := json.Unmarshal(raw, &f); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		der, err := base64.StdEncoding.DecodeString(f.Key)
		if err != nil {
			return nil, fmt.Errorf("%s: key: %w", path, err)
		}
		k, err := x509.ParsePKCS8PrivateKey(der)
		if err != nil {
			return nil, fmt.Errorf("%s: key: %w", path, err)
		}
		ek, ok := k.(*ecdsa.PrivateKey)
		if !ok || ek.Curve != elliptic.P256() {
			return nil, fmt.Errorf("%s: the key is not a P-256 key", path)
		}
		p.key, p.subs = ek, f.Subs
	case os.IsNotExist(err):
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return nil, err
		}
		p.key = k
		if err := p.save(); err != nil {
			return nil, err
		}
	default:
		return nil, err
	}
	return p, nil
}

// save writes the file. The lock is held, or p is not shared yet.
func (p *pusher) save() error {
	der, err := x509.MarshalPKCS8PrivateKey(p.key)
	if err != nil {
		return err
	}
	raw, err := json.MarshalIndent(pushFile{base64.StdEncoding.EncodeToString(der), p.subs}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p.path), 0o700); err != nil {
		return err
	}
	tmp := p.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p.path)
}

// publicKey is the key a browser subscribes with: the uncompressed point.
func (p *pusher) publicKey() string {
	pub, err := p.key.PublicKey.ECDH()
	if err != nil {
		return ""
	}
	return b64.EncodeToString(pub.Bytes())
}

func (s subscription) valid() error {
	u, err := url.Parse(s.Endpoint)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return errors.New("the endpoint is not an https URL")
	}
	if k, err := b64.DecodeString(s.Keys.P256dh); err != nil || len(k) != 65 {
		return errors.New("bad p256dh key")
	}
	if a, err := b64.DecodeString(s.Keys.Auth); err != nil || len(a) != 16 {
		return errors.New("bad auth secret")
	}
	return nil
}

// maxSubs bounds the browsers kept; the oldest goes first.
const maxSubs = 20

func (p *pusher) subscribe(s subscription) error {
	if err := s.valid(); err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.remove(s.Endpoint)
	p.subs = append(p.subs, s)
	if len(p.subs) > maxSubs {
		p.subs = p.subs[len(p.subs)-maxSubs:]
	}
	return p.save()
}

func (p *pusher) unsubscribe(endpoint string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.remove(endpoint) {
		return nil
	}
	return p.save()
}

// remove takes a browser off the list. The lock is held.
func (p *pusher) remove(endpoint string) bool {
	for i, s := range p.subs {
		if s.Endpoint == endpoint {
			p.subs = append(p.subs[:i:i], p.subs[i+1:]...)
			return true
		}
	}
	return false
}

// sent is how one browser's push service answered.
type sent struct {
	Host   string `json:"host"`
	Status int    `json:"status"`
	Detail string `json:"detail,omitempty"`
}

// send posts payload to every subscribed browser, or only to the one at
// endpoint. A browser whose push service says it is gone is taken off the
// list.
func (p *pusher) send(payload []byte, endpoint string) []sent {
	p.mu.Lock()
	subs := append([]subscription(nil), p.subs...)
	p.mu.Unlock()
	var out []sent
	for _, s := range subs {
		if endpoint != "" && s.Endpoint != endpoint {
			continue
		}
		u, _ := url.Parse(s.Endpoint)
		r := sent{Host: u.Host}
		status, detail, err := p.post(s, payload)
		switch {
		case err != nil:
			r.Detail = err.Error()
		default:
			r.Status, r.Detail = status, detail
			if status == http.StatusNotFound || status == http.StatusGone {
				_ = p.unsubscribe(s.Endpoint)
			}
		}
		out = append(out, r)
	}
	return out
}

func (p *pusher) post(s subscription, payload []byte) (int, string, error) {
	ua, _ := b64.DecodeString(s.Keys.P256dh)
	auth, _ := b64.DecodeString(s.Keys.Auth)
	eph, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return 0, "", err
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return 0, "", err
	}
	body, err := encryptPush(payload, ua, auth, eph, salt)
	if err != nil {
		return 0, "", err
	}
	u, err := url.Parse(s.Endpoint)
	if err != nil {
		return 0, "", err
	}
	token, err := vapidToken(p.key, u.Scheme+"://"+u.Host, p.contact, time.Now().Add(12*time.Hour))
	if err != nil {
		return 0, "", err
	}
	req, err := http.NewRequest(http.MethodPost, s.Endpoint, bytes.NewReader(body))
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Content-Encoding", "aes128gcm")
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("TTL", "3600")
	req.Header.Set("Urgency", "high")
	req.Header.Set("Authorization", "vapid t="+token+", k="+p.publicKey())
	resp, err := p.client.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	detail, _ := io.ReadAll(io.LimitReader(resp.Body, 500))
	return resp.StatusCode, string(bytes.TrimSpace(detail)), nil
}

func expand(prk []byte, info string, n int) ([]byte, error) {
	return hkdf.Expand(sha256.New, prk, info, n)
}

// encryptPush is RFC 8291's message for a browser whose public key is ua and
// whose secret is auth: one aes128gcm record (RFC 8188), keyed by a
// Diffie-Hellman exchange between ua and the one-time key eph.
func encryptPush(plain, ua, auth []byte, eph *ecdh.PrivateKey, salt []byte) ([]byte, error) {
	uaKey, err := ecdh.P256().NewPublicKey(ua)
	if err != nil {
		return nil, err
	}
	shared, err := eph.ECDH(uaKey)
	if err != nil {
		return nil, err
	}
	as := eph.PublicKey().Bytes()
	prkKey, err := hkdf.Extract(sha256.New, shared, auth)
	if err != nil {
		return nil, err
	}
	ikm, err := expand(prkKey, "WebPush: info\x00"+string(ua)+string(as), 32)
	if err != nil {
		return nil, err
	}
	prk, err := hkdf.Extract(sha256.New, ikm, salt)
	if err != nil {
		return nil, err
	}
	cek, err := expand(prk, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, err
	}
	nonce, err := expand(prk, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	const recordSize = 4096
	// The record is the text, then 0x02, which marks the last record.
	if len(plain)+1+gcm.Overhead() > recordSize {
		return nil, errors.New("the notice is too long for one push record")
	}
	out := append([]byte(nil), salt...)
	out = binary.BigEndian.AppendUint32(out, recordSize)
	out = append(out, byte(len(as)))
	out = append(out, as...)
	return gcm.Seal(out, nonce, append(append([]byte(nil), plain...), 2), nil), nil
}

// vapidToken is the signed statement of who sends: a JWT (ES256) naming the
// push service (aud), how to reach the sender (sub) and when it expires.
func vapidToken(key *ecdsa.PrivateKey, aud, sub string, exp time.Time) (string, error) {
	claims, err := json.Marshal(map[string]any{"aud": aud, "exp": exp.Unix(), "sub": sub})
	if err != nil {
		return "", err
	}
	signed := b64.EncodeToString([]byte(`{"typ":"JWT","alg":"ES256"}`)) + "." + b64.EncodeToString(claims)
	sum := sha256.Sum256([]byte(signed))
	r, s, err := ecdsa.Sign(rand.Reader, key, sum[:])
	if err != nil {
		return "", err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return signed + "." + b64.EncodeToString(sig), nil
}
