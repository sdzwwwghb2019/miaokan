package app

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
)

// --- source-address encryption (v1.1, Scott 2026-12-28) --------------------
//
// Only the playable source ADDRESSES are encrypted, in exactly three
// places: the published subscription file (vod.json in the repo), the
// built-in seed snapshot compiled into the binary, and config.json on
// disk. Names, settings, favorites' titles etc. stay readable.
//
// Honest positioning (Scott's call): the key is embedded in this open
// source, split into four XOR shares so it does not sit in the binary
// as one greppable blob. Anyone who reads the code can decrypt — this
// stops casual unpack-and-copy of the source list, nothing more. No
// code obfuscation, no server proxy.
//
// Wire format: "mw1:" + base64url(nonce || AES-256-GCM ciphertext).
// The prefix versions the scheme; a future key/format change bumps it
// to mw2: and old values stay readable by keeping the old branch.
//
// In memory and on the local API everything is PLAINTEXT — the local
// frontend and the CMS client need the real addresses, and the API
// only ever listens on loopback. Encryption happens at the three
// storage boundaries above and nowhere else.

const sourceEncPrefix = "mw1:"

// Key shares: key[i] = a[i] ^ b[i] ^ c[i] ^ d[i]. See the positioning
// note above — this is anti-casual-copy, not secrecy from a reader of
// the source.
var (
	sourceKeyShareA = []byte{0x8f, 0x2e, 0xde, 0xa4, 0xa4, 0x79, 0xbd, 0x01, 0x22, 0xed, 0x83, 0x88, 0x9f, 0xac, 0xbd, 0x80, 0xec, 0x45, 0x96, 0x9a, 0x12, 0xb8, 0xbb, 0xf9, 0xd1, 0xbf, 0xff, 0x9e, 0x50, 0xc2, 0x77, 0xbf}
	sourceKeyShareB = []byte{0xef, 0x15, 0x6a, 0xd8, 0xe4, 0x80, 0x72, 0x13, 0x62, 0x25, 0x68, 0x3d, 0x55, 0xd0, 0xfe, 0x35, 0xce, 0x80, 0xee, 0xa3, 0x1d, 0x6a, 0x0a, 0x90, 0xd7, 0x2b, 0x78, 0x6b, 0x2d, 0xac, 0x4c, 0x22}
	sourceKeyShareC = []byte{0x9a, 0x9e, 0x92, 0x22, 0xc3, 0x45, 0x74, 0x2e, 0xcd, 0x3f, 0xa1, 0xe0, 0x1f, 0xd8, 0x44, 0xf9, 0xd8, 0xef, 0xb0, 0xac, 0x5b, 0xf4, 0xd8, 0x47, 0x57, 0x01, 0xde, 0xdc, 0x2c, 0x39, 0xab, 0xbf}
	sourceKeyShareD = []byte{0x55, 0xe9, 0x6d, 0xf8, 0x0c, 0xc3, 0x76, 0xf1, 0xef, 0x7b, 0x2b, 0xfc, 0x65, 0xab, 0xab, 0x52, 0xc4, 0x69, 0x09, 0xab, 0xfe, 0x8b, 0x00, 0x75, 0x14, 0x06, 0x8e, 0xd4, 0x2f, 0x47, 0x16, 0x1d}
)

var sourceGCM = sync.OnceValues(func() (cipher.AEAD, error) {
	key := make([]byte, 32)
	for i := range key {
		key[i] = sourceKeyShareA[i] ^ sourceKeyShareB[i] ^ sourceKeyShareC[i] ^ sourceKeyShareD[i]
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
})

// isEncryptedSourceAddr reports whether s carries the mw1: format.
func isEncryptedSourceAddr(s string) bool {
	return strings.HasPrefix(strings.TrimSpace(s), sourceEncPrefix)
}

// encryptSourceAddr encrypts one address (or a whole subscription
// payload) into mw1: form. Already-encrypted and empty values pass
// through unchanged, so re-saving a config never double-encrypts and
// a value that failed to decrypt on load survives the next save
// byte-for-byte instead of being mangled further.
func encryptSourceAddr(plain string) string {
	if plain == "" || isEncryptedSourceAddr(plain) {
		return plain
	}
	gcm, err := sourceGCM()
	if err != nil {
		return plain // cannot happen with a fixed 32-byte key; never lose data over it
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return plain
	}
	sealed := gcm.Seal(nonce, nonce, []byte(plain), nil)
	return sourceEncPrefix + base64.RawURLEncoding.EncodeToString(sealed)
}

// decryptSourceAddr reverses encryptSourceAddr. A value without the
// prefix is returned as-is (plaintext from an old config or a
// third-party subscription — the migration path). A prefixed value
// that does not authenticate is an error: the caller decides whether
// to keep the ciphertext (config load) or fail the whole refresh
// (subscription fetch), but it must never silently become a source.
func decryptSourceAddr(s string) (string, error) {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, sourceEncPrefix) {
		return s, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(s, sourceEncPrefix))
	if err != nil {
		return "", fmt.Errorf("源地址密文损坏: %w", err)
	}
	gcm, err := sourceGCM()
	if err != nil {
		return "", err
	}
	if len(raw) < gcm.NonceSize() {
		return "", errors.New("源地址密文损坏: 太短")
	}
	plain, err := gcm.Open(nil, raw[:gcm.NonceSize()], raw[gcm.NonceSize():], nil)
	if err != nil {
		return "", fmt.Errorf("源地址解密失败: %w", err)
	}
	return string(plain), nil
}

// mustDecryptSeed decrypts a compiled-in seed address. A failure here
// means the binary's own constants are broken, which no user action
// can fix; returning "" makes the seed visibly absent (and the seed
// tests fail loudly) instead of shipping a garbage URL.
func mustDecryptSeed(enc string) string {
	plain, err := decryptSourceAddr(enc)
	if err != nil {
		return ""
	}
	return plain
}

// maybeDecryptSubscriptionBody unwraps an encrypted subscription
// payload. The published vod.json is
//
//	{"name":"官方默认订阅（点播）","enc":"mw1:…"}
//
// where the plaintext is the classic subscription JSON
// ({"name":…,"sources":[{"name","url"},…]}). A body without an "enc"
// field is returned untouched, so plaintext third-party subscriptions
// keep working. An "enc" field that fails to decrypt is an ERROR —
// the refresh then fails and the caller keeps the existing sources
// (see handleRefreshSubscriptions), never an empty replacement.
//
// Old clients (pre-v1.1) parse this shape as an object with no
// "sources" array, find zero sources and error out the same way, so
// their existing sources also survive a refresh against the new
// vod.json. That is why the ciphertext lives in its own field rather
// than inside sources[].url, which old clients would happily install
// as broken mw1: addresses.
func maybeDecryptSubscriptionBody(body []byte) ([]byte, error) {
	trimmed := strings.TrimSpace(string(body))
	if !strings.HasPrefix(trimmed, "{") {
		return body, nil // bare-array shape: plaintext, as before
	}
	var probe struct {
		Enc *string `json:"enc"`
	}
	if err := json.Unmarshal(body, &probe); err != nil {
		return body, nil // not our shape; let the caller's parser report it
	}
	if probe.Enc == nil {
		return body, nil
	}
	plain, err := decryptSourceAddr(*probe.Enc)
	if err != nil {
		return nil, err
	}
	if !json.Valid([]byte(plain)) {
		return nil, errors.New("订阅解密后不是有效的 JSON")
	}
	return []byte(plain), nil
}

// encryptSubscriptionBody builds the published vod.json shape from a
// plaintext subscription JSON payload. Used by the env-gated
// generator test (sourcecrypt_test.go) when the default source list
// changes; the name stays readable so the file still says what it is.
func encryptSubscriptionBody(name string, plainJSON []byte) ([]byte, error) {
	if !json.Valid(plainJSON) {
		return nil, errors.New("订阅明文不是有效的 JSON")
	}
	return json.Marshal(map[string]string{
		"name": name,
		"enc":  encryptSourceAddr(string(plainJSON)),
	})
}
