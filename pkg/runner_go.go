package line

// GoRunner is the pure-Go Letter Sealing runtime for LEGY sessions. It holds
// raw Curve25519 keys in process memory. Adapted from beeper/line PR #372
// (pkg/runner.go at d9e01e1).

import (
	"bytes"
	"crypto/aes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/zylen-det/line-tui/pkg/thrift"
)

type SecretResult struct {
	Secret       string `json:"secret"`
	Pin          string `json:"pin"`
	PublicKeyHex string `json:"publicKeyHex"`
}

var (
	ErrLoginKeyBusy     = errors.New("another login key is active")
	ErrQRLoginKeyClosed = errors.New("QR login key is closed")
)

type UnwrappedKey struct {
	KeyID    int    `json:"keyId"`
	Exported string `json:"exported"`
	Version  int    `json:"version"`
	RawKeyID int    `json:"rawKeyId"`
}

// Exported LEGY keys are base64 of "LKEY" || version || raw key ID ||
// private key || public key, with big-endian 32-bit integers.
const (
	exportedKeyMagic = "LKEY"
	exportedKeySize  = 4 + 4 + 4 + 32 + 32
)

// ErrLegacyKeyFormat means saved keys came from a LINE for Chrome session.
var ErrLegacyKeyFormat = errors.New("saved Letter Sealing keys are from a LINE for Chrome session; run line login")

type goKey struct {
	version  int
	rawKeyID int
	privKey  []byte
	pubKey   []byte
}

type GoRunner struct {
	mu           sync.Mutex
	loginPrivKey []byte
	qrLoginOwner *GoQRLoginKey
	keys         map[int]*goKey
	channels     map[int]*Channel
	nextID       int
}

var (
	globalGoRunner *GoRunner
	goRunnerOnce   sync.Once
)

// GetGoRunner returns the process-wide pure-Go runner.
func GetGoRunner() *GoRunner {
	goRunnerOnce.Do(func() { globalGoRunner = NewGoRunner() })
	return globalGoRunner
}

func NewGoRunner() *GoRunner {
	return &GoRunner{keys: make(map[int]*goKey), channels: make(map[int]*Channel), nextID: 1}
}

// IsGoExportedKey reports whether an exported key uses the LEGY format.
func IsGoExportedKey(b64 string) bool {
	raw, err := base64.StdEncoding.DecodeString(b64)
	return err == nil && len(raw) == exportedKeySize && string(raw[:4]) == exportedKeyMagic
}

func encodeExportedKey(k *goKey) string {
	var buf [exportedKeySize]byte
	copy(buf[0:4], exportedKeyMagic)
	binary.BigEndian.PutUint32(buf[4:8], uint32(k.version))
	binary.BigEndian.PutUint32(buf[8:12], uint32(k.rawKeyID))
	copy(buf[12:44], k.privKey)
	copy(buf[44:76], k.pubKey)
	return base64.StdEncoding.EncodeToString(buf[:])
}

func decodeExportedKey(b64 string) (*goKey, error) {
	if !IsGoExportedKey(b64) {
		return nil, ErrLegacyKeyFormat
	}
	raw, _ := base64.StdEncoding.DecodeString(b64)
	k := &goKey{
		version:  int(binary.BigEndian.Uint32(raw[4:8])),
		rawKeyID: int(binary.BigEndian.Uint32(raw[8:12])),
		privKey:  bytes.Clone(raw[12:44]),
		pubKey:   bytes.Clone(raw[44:76]),
	}
	derived, err := PublicKeyFromPrivate(k.privKey)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(derived, k.pubKey) || k.rawKeyID <= 0 {
		return nil, errors.New("invalid saved Letter Sealing key")
	}
	return k, nil
}

func (r *GoRunner) putKey(k *goKey) int {
	id := r.nextID
	r.nextID++
	r.keys[id] = k
	return id
}

func (r *GoRunner) key(id int) (*goKey, error) {
	k, ok := r.keys[id]
	if !ok {
		return nil, fmt.Errorf("unknown key: %d", id)
	}
	return k, nil
}

func (r *GoRunner) channel(id int) (*Channel, error) {
	ch, ok := r.channels[id]
	if !ok {
		return nil, fmt.Errorf("unknown channel: %d", id)
	}
	return ch, nil
}

// ResetEpoch is constant: pure-Go handles never become invalid.
func (r *GoRunner) ResetEpoch() uint64 { return 0 }

// --- login keys ---

// GoQRLoginKey reserves the runner's login key for one QR flow, like QRLoginKey.
type GoQRLoginKey struct{ runner *GoRunner }

func (r *GoRunner) BeginQRLoginKey() (*GoQRLoginKey, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.qrLoginOwner != nil || r.loginPrivKey != nil {
		return nil, ErrLoginKeyBusy
	}
	k := &GoQRLoginKey{runner: r}
	r.qrLoginOwner = k
	return k, nil
}

// Generate replaces the flow's ephemeral key and returns its base64 public key.
func (k *GoQRLoginKey) Generate() (string, error) {
	if k == nil || k.runner == nil {
		return "", ErrQRLoginKeyClosed
	}
	r := k.runner
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.qrLoginOwner != k {
		return "", ErrQRLoginKeyClosed
	}
	clear(r.loginPrivKey)
	priv, pub, err := GenerateKeyPair()
	if err != nil {
		r.loginPrivKey = nil
		return "", errors.New("could not generate QR login key")
	}
	r.loginPrivKey = priv
	return base64.StdEncoding.EncodeToString(pub), nil
}

// Close releases the key and ownership; it is idempotent.
func (k *GoQRLoginKey) Close() error {
	if k == nil || k.runner == nil {
		return nil
	}
	r := k.runner
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.qrLoginOwner == k {
		r.qrLoginOwner = nil
		clear(r.loginPrivKey)
		r.loginPrivKey = nil
	}
	return nil
}

// ClearLoginKey releases an email login key.
func (r *GoRunner) ClearLoginKey() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.qrLoginOwner != nil {
		return ErrLoginKeyBusy
	}
	clear(r.loginPrivKey)
	r.loginPrivKey = nil
	return nil
}

// GenerateE2EESecret creates the email-login key and its PIN-wrapped secret.
func (r *GoRunner) GenerateE2EESecret() (*SecretResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.qrLoginOwner != nil {
		return nil, ErrLoginKeyBusy
	}
	priv, pub, err := GenerateKeyPair()
	if err != nil {
		return nil, err
	}
	pin, err := generateLoginPIN()
	if err != nil {
		clear(priv)
		return nil, err
	}
	secret, err := buildLoginSecret(pin, pub)
	if err != nil {
		clear(priv)
		return nil, err
	}
	clear(r.loginPrivKey)
	r.loginPrivKey = priv
	return &SecretResult{Secret: secret, Pin: pin, PublicKeyHex: hex.EncodeToString(pub)}, nil
}

func (r *GoRunner) loginChannelLocked(serverPubB64 string) (*Channel, error) {
	if len(r.loginPrivKey) != 32 {
		return nil, errors.New("login key not initialized")
	}
	normalized, err := normalizeServerPublicKeyB64(serverPubB64)
	if err != nil {
		return nil, err
	}
	serverPub, _ := base64.StdEncoding.DecodeString(normalized)
	return NewChannel(r.loginPrivKey, serverPub)
}

// GenerateConfirmHash returns the base64 hash confirmE2EELogin sends.
func (r *GoRunner) GenerateConfirmHash(serverPubB64, encryptedKeyChainB64 string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	ch, err := r.loginChannelLocked(serverPubB64)
	if err != nil {
		return "", err
	}
	enc, err := base64.StdEncoding.DecodeString(encryptedKeyChainB64)
	if err != nil {
		return "", fmt.Errorf("invalid encrypted key chain: %w", err)
	}
	hash, err := ch.GenerateConfirmHash(enc)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(hash), nil
}

// LoginUnwrapKeyChain decrypts the login keychain with the active login key.
func (r *GoRunner) LoginUnwrapKeyChain(serverPubB64, encryptedKeyChainB64 string) ([]UnwrappedKey, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	ch, err := r.loginChannelLocked(serverPubB64)
	if err != nil {
		return nil, err
	}
	enc, err := base64.StdEncoding.DecodeString(encryptedKeyChainB64)
	if err != nil {
		return nil, fmt.Errorf("invalid encrypted key chain: %w", err)
	}
	plain, err := ch.DecryptKeyChain(enc)
	if err != nil {
		return nil, fmt.Errorf("decrypt key chain: %w", err)
	}
	// Keys below are cloned out of plain before it is cleared.
	defer clear(plain)
	root, err := thrift.ReadStruct(plain)
	if err != nil {
		return nil, fmt.Errorf("decode key chain: %w", err)
	}
	entries := root.List(1)
	if len(entries) == 0 {
		return nil, errors.New("login keychain is empty")
	}
	seen := make(map[int]bool, len(entries))
	keys := make([]UnwrappedKey, 0, len(entries))
	for i, item := range entries {
		st, ok := item.(thrift.Struct)
		if !ok {
			return nil, fmt.Errorf("keychain entry %d is malformed", i)
		}
		k := &goKey{version: int(st.I32(1)), rawKeyID: int(st.I32(2)), pubKey: bytes.Clone(st.Bytes(4)), privKey: bytes.Clone(st.Bytes(5))}
		if k.rawKeyID <= 0 || seen[k.rawKeyID] || len(k.privKey) != 32 || len(k.pubKey) != 32 {
			return nil, fmt.Errorf("keychain entry %d is malformed", i)
		}
		seen[k.rawKeyID] = true
		if derived, err := PublicKeyFromPrivate(k.privKey); err != nil || !bytes.Equal(derived, k.pubKey) {
			return nil, fmt.Errorf("keychain entry %d key pair mismatch", i)
		}
		keys = append(keys, UnwrappedKey{KeyID: r.putKey(k), Exported: encodeExportedKey(k), Version: k.version, RawKeyID: k.rawKeyID})
	}
	return keys, nil
}

// --- keys and channels ---

func (r *GoRunner) KeyLoad(b64Key string) (int, error) {
	k, err := decodeExportedKey(b64Key)
	if err != nil {
		return 0, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.putKey(k), nil
}

func (r *GoRunner) KeyGetID(keyID int) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	k, err := r.key(keyID)
	if err != nil {
		return 0, err
	}
	return k.rawKeyID, nil
}

func (r *GoRunner) KeyGetPublic(keyID int) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	k, err := r.key(keyID)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(k.pubKey), nil
}

// KeyGenerate creates a fresh group key.
func (r *GoRunner) KeyGenerate() (int, error) {
	priv, pub, err := GenerateKeyPair()
	if err != nil {
		return 0, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.putKey(&goKey{version: 1, privKey: priv, pubKey: pub}), nil
}

func (r *GoRunner) ReleaseGroupKey(keyID int) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if k, ok := r.keys[keyID]; ok {
		clear(k.privKey)
		delete(r.keys, keyID)
	}
	return nil
}

func (r *GoRunner) ReleaseChannel(channelID int) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if ch, ok := r.channels[channelID]; ok {
		clear(ch.SharedSecret[:])
		delete(r.channels, channelID)
	}
	return nil
}

func (r *GoRunner) ChannelCreate(keyID int, peerPublicB64 string) (int, error) {
	normalized, err := NormalizePeerPublicKeyB64(peerPublicB64)
	if err != nil {
		return 0, fmt.Errorf("invalid peer public key: %w", err)
	}
	peerPub, _ := base64.StdEncoding.DecodeString(normalized)
	r.mu.Lock()
	defer r.mu.Unlock()
	k, err := r.key(keyID)
	if err != nil {
		return 0, err
	}
	ch, err := NewChannel(k.privKey, peerPub)
	if err != nil {
		return 0, err
	}
	id := r.nextID
	r.nextID++
	r.channels[id] = ch
	return id, nil
}

func (r *GoRunner) ChannelUnwrapGroupSharedKey(channelID int, encryptedSharedKeyB64 string) (int, error) {
	enc, err := base64.StdEncoding.DecodeString(encryptedSharedKeyB64)
	if err != nil {
		return 0, fmt.Errorf("invalid encrypted shared key: %w", err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	ch, err := r.channel(channelID)
	if err != nil {
		return 0, err
	}
	priv, err := ch.UnwrapGroupSharedKey(enc)
	if err != nil {
		return 0, err
	}
	pub, err := PublicKeyFromPrivate(priv)
	if err != nil {
		return 0, err
	}
	return r.putKey(&goKey{version: 1, privKey: priv, pubKey: pub}), nil
}

func (r *GoRunner) ChannelWrapGroupSharedKey(channelID, keyID int) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	ch, err := r.channel(channelID)
	if err != nil {
		return "", err
	}
	k, err := r.key(keyID)
	if err != nil {
		return "", err
	}
	wrapped, err := ch.WrapGroupSharedKey(k.privKey)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(wrapped), nil
}

func (r *GoRunner) ChannelEncryptV1(channelID int, plaintext string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	ch, err := r.channel(channelID)
	if err != nil {
		return "", err
	}
	ct, err := ch.EncryptV1([]byte(plaintext))
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(ct), nil
}

func (r *GoRunner) ChannelEncryptV2(channelID int, to, from string, senderKeyID, receiverKeyID, contentType, seq int, plaintext string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	ch, err := r.channel(channelID)
	if err != nil {
		return "", err
	}
	ct, err := ch.EncryptV2(to, from, senderKeyID, receiverKeyID, contentType, int64(seq), []byte(plaintext))
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(ct), nil
}

func (r *GoRunner) ChannelDecryptV1(channelID, senderKeyID, receiverKeyID int, ciphertext string) (string, string, error) {
	ct, err := base64.StdEncoding.DecodeString(ciphertext)
	if err != nil {
		return "", "", fmt.Errorf("invalid ciphertext: %w", err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	ch, err := r.channel(channelID)
	if err != nil {
		return "", "", err
	}
	pt, err := ch.DecryptV1(ct)
	if err != nil {
		return "", "", err
	}
	return string(pt), base64.StdEncoding.EncodeToString(pt), nil
}

func (r *GoRunner) ChannelDecryptV2(channelID int, to, from string, senderKeyID, receiverKeyID, contentType int, ciphertext string) (string, string, error) {
	ct, err := base64.StdEncoding.DecodeString(ciphertext)
	if err != nil {
		return "", "", fmt.Errorf("invalid ciphertext: %w", err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	ch, err := r.channel(channelID)
	if err != nil {
		return "", "", err
	}
	pt, err := ch.DecryptV2(to, from, senderKeyID, receiverKeyID, contentType, ct)
	if err != nil {
		return "", "", err
	}
	return string(pt), base64.StdEncoding.EncodeToString(pt), nil
}

// LEGY sessions have no Chrome key storage.
var errNoGoStorage = errors.New("LINE for Chrome key storage is not used by LEGY sessions")

func (r *GoRunner) StorageInit(string, string, string) error { return errNoGoStorage }
func (r *GoRunner) StorageDecrypt(string) (string, error)    { return "", errNoGoStorage }
func (r *GoRunner) StorageEncrypt(string) (string, error)    { return "", errNoGoStorage }

func generateLoginPIN() (string, error) {
	const limit uint32 = 4_294_000_000 // floor(2^32 / 1e6) * 1e6 to avoid modulo bias
	var nbuf [4]byte
	for {
		if _, err := rand.Read(nbuf[:]); err != nil {
			return "", fmt.Errorf("failed to generate pin: %w", err)
		}
		n := binary.BigEndian.Uint32(nbuf[:])
		if n < limit {
			return fmt.Sprintf("%06d", n%1_000_000), nil
		}
	}
}

func normalizeServerPublicKeyB64(serverPubB64 string) (string, error) {
	serverRaw, err := base64.StdEncoding.DecodeString(serverPubB64)
	if err != nil {
		return "", fmt.Errorf("invalid server public key: %w", err)
	}
	if len(serverRaw) < 32 {
		return "", fmt.Errorf("invalid server public key length: %d", len(serverRaw))
	}
	if len(serverRaw) > 32 {
		serverRaw = serverRaw[len(serverRaw)-32:]
	}
	return base64.StdEncoding.EncodeToString(serverRaw), nil
}

// NormalizePeerPublicKeyB64 accepts a peer public key in any common encoding
// (standard base64, base64url, unpadded variants, or hex) and returns a
// standard-base64-encoded 32-byte Curve25519 public key.
func NormalizePeerPublicKeyB64(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", fmt.Errorf("empty peer public key")
	}

	// Try each base64 variant in order.
	encodings := []struct {
		name string
		enc  *base64.Encoding
	}{
		{"StdEncoding", base64.StdEncoding},
		{"URLEncoding", base64.URLEncoding},
		{"RawStdEncoding", base64.RawStdEncoding},
		{"RawURLEncoding", base64.RawURLEncoding},
	}

	var decoded []byte
	for _, e := range encodings {
		if b, err := e.enc.DecodeString(raw); err == nil && len(b) > 0 {
			decoded = b
			break
		}
	}

	// Fallback: try hex decoding.
	if decoded == nil {
		if b, err := hex.DecodeString(raw); err == nil && len(b) > 0 {
			decoded = b
		}
	}

	if decoded == nil {
		preview := raw
		if len(preview) > 8 {
			preview = preview[:8]
		}
		return "", fmt.Errorf("cannot decode peer public key (starts with %q): tried base64 std/url/raw, hex", preview)
	}

	if len(decoded) < 32 {
		return "", fmt.Errorf("peer public key too short: got %d bytes, need 32", len(decoded))
	}
	// If longer than 32 bytes (e.g. type-prefix byte), take the last 32.
	if len(decoded) > 32 {
		decoded = decoded[len(decoded)-32:]
	}

	return base64.StdEncoding.EncodeToString(decoded), nil
}

func buildLoginSecret(pin string, publicKey []byte) (string, error) {
	if len(publicKey) != 32 {
		return "", fmt.Errorf("invalid login public key length: got %d, want 32", len(publicKey))
	}
	aesKey := sha256.Sum256([]byte(pin))
	block, err := aes.NewCipher(aesKey[:])
	if err != nil {
		return "", fmt.Errorf("failed to create aes cipher: %w", err)
	}
	secret := make([]byte, 32)
	block.Encrypt(secret[:16], publicKey[:16])
	block.Encrypt(secret[16:], publicKey[16:])
	return base64.StdEncoding.EncodeToString(secret), nil
}
