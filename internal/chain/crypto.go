package chain

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// AddressPrefix identifies 0AI Assurance Network account and validator addresses.
const AddressPrefix = "0ai1"

// KeyPair holds an Ed25519 signing keypair and its derived 0AI address.
type KeyPair struct {
	Name       string             `json:"name,omitempty"`
	Address    string             `json:"address"`
	PublicKey  ed25519.PublicKey  `json:"-"`
	PrivateKey ed25519.PrivateKey `json:"-"`
}

// KeyFile is the JSON on-disk format for a persisted Ed25519 keypair.
type KeyFile struct {
	Name       string `json:"name,omitempty"`
	Address    string `json:"address"`
	PublicKey  string `json:"public_key"`
	PrivateKey string `json:"private_key"`
}

// GenerateKeyPair creates a fresh cryptographically random Ed25519 keypair.
func GenerateKeyPair(name string) (KeyPair, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return KeyPair{}, fmt.Errorf("generate ed25519 key: %w", err)
	}
	return KeyPair{
		Name:       strings.TrimSpace(name),
		Address:    AddressFromPubKey(pub),
		PublicKey:  pub,
		PrivateKey: priv,
	}, nil
}

// KeyPairFromPrivateKeyHex reconstructs a KeyPair from a hex-encoded 64-byte Ed25519 private key or 32-byte seed.
func KeyPairFromPrivateKeyHex(name, privHex string) (KeyPair, error) {
	raw, err := hex.DecodeString(strings.TrimSpace(privHex))
	if err != nil {
		return KeyPair{}, fmt.Errorf("decode private key hex: %w", err)
	}
	var priv ed25519.PrivateKey
	switch len(raw) {
	case ed25519.SeedSize:
		priv = ed25519.NewKeyFromSeed(raw)
	case ed25519.PrivateKeySize:
		priv = ed25519.PrivateKey(raw)
	default:
		return KeyPair{}, fmt.Errorf("invalid ed25519 private key length %d", len(raw))
	}
	pub, ok := priv.Public().(ed25519.PublicKey)
	if !ok {
		return KeyPair{}, errors.New("failed to derive ed25519 public key")
	}
	return KeyPair{
		Name:       strings.TrimSpace(name),
		Address:    AddressFromPubKey(pub),
		PublicKey:  pub,
		PrivateKey: priv,
	}, nil
}

// PubKeyHex returns the lowercase hex-encoded Ed25519 public key.
func (k KeyPair) PubKeyHex() string {
	return hex.EncodeToString(k.PublicKey)
}

// PrivKeyHex returns the lowercase hex-encoded Ed25519 private key.
func (k KeyPair) PrivKeyHex() string {
	return hex.EncodeToString(k.PrivateKey)
}

// ToKeyFile converts a KeyPair to its serializable KeyFile representation.
func (k KeyPair) ToKeyFile() KeyFile {
	return KeyFile{
		Name:       k.Name,
		Address:    k.Address,
		PublicKey:  k.PubKeyHex(),
		PrivateKey: k.PrivKeyHex(),
	}
}

// SaveKeyFile persists a KeyPair to disk with owner-only permissions (0600).
func SaveKeyFile(path string, kp KeyPair) error {
	clean := filepath.Clean(path)
	if err := os.MkdirAll(filepath.Dir(clean), 0o755); err != nil {
		return fmt.Errorf("create key directory: %w", err)
	}
	encoded, err := json.MarshalIndent(kp.ToKeyFile(), "", "  ")
	if err != nil {
		return fmt.Errorf("encode key file: %w", err)
	}
	encoded = append(encoded, '\n')
	if err := os.WriteFile(clean, encoded, 0o600); err != nil {
		return fmt.Errorf("write key file: %w", err)
	}
	return nil
}

// LoadKeyFile reads and validates a persisted Ed25519 KeyFile from disk.
func LoadKeyFile(path string) (KeyPair, error) {
	raw, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return KeyPair{}, fmt.Errorf("read key file: %w", err)
	}
	var kf KeyFile
	if err := json.Unmarshal(raw, &kf); err != nil {
		return KeyPair{}, fmt.Errorf("parse key file: %w", err)
	}
	kp, err := KeyPairFromPrivateKeyHex(kf.Name, kf.PrivateKey)
	if err != nil {
		return KeyPair{}, err
	}
	if kf.PublicKey != "" && !strings.EqualFold(kf.PublicKey, kp.PubKeyHex()) {
		return KeyPair{}, errors.New("key file public key does not match private key")
	}
	if kf.Address != "" && kf.Address != kp.Address {
		return KeyPair{}, errors.New("key file address does not match public key")
	}
	return kp, nil
}

// ParsePubKeyHex decodes and validates a 32-byte Ed25519 public key from hex.
func ParsePubKeyHex(pubHex string) (ed25519.PublicKey, error) {
	raw, err := hex.DecodeString(strings.TrimSpace(pubHex))
	if err != nil {
		return nil, fmt.Errorf("decode public key hex: %w", err)
	}
	if len(raw) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("invalid ed25519 public key length %d", len(raw))
	}
	return ed25519.PublicKey(raw), nil
}

// AddressFromPubKey derives a deterministic 0AI address ("0ai1" + first 20 bytes of SHA-256(pub) in hex).
func AddressFromPubKey(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	return AddressPrefix + hex.EncodeToString(sum[:20])
}

// ValidateAddress checks that addr has the 0ai1 prefix and 40 lowercase hex characters.
func ValidateAddress(addr string) error {
	if !strings.HasPrefix(addr, AddressPrefix) {
		return fmt.Errorf("address %q must start with %q", addr, AddressPrefix)
	}
	body := strings.TrimPrefix(addr, AddressPrefix)
	if len(body) != 40 {
		return fmt.Errorf("address %q must have 40 hex chars after prefix", addr)
	}
	if body != strings.ToLower(body) {
		return fmt.Errorf("address %q must be lowercase hex", addr)
	}
	if _, err := hex.DecodeString(body); err != nil {
		return fmt.Errorf("address %q has invalid hex: %w", addr, err)
	}
	return nil
}

// SHA256Hex returns the lowercase hex-encoded SHA-256 digest of data.
func SHA256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// CanonicalJSON marshals a Go value deterministically (Go's encoding/json sorts map keys).
func CanonicalJSON(v any) ([]byte, error) {
	return json.Marshal(v)
}

// SignBytes signs raw bytes with an Ed25519 private key and returns lowercase hex signature.
func SignBytes(priv ed25519.PrivateKey, msg []byte) (string, error) {
	if len(priv) != ed25519.PrivateKeySize {
		return "", errors.New("invalid ed25519 private key")
	}
	sig := ed25519.Sign(priv, msg)
	return hex.EncodeToString(sig), nil
}

// VerifyBytes verifies a hex-encoded Ed25519 signature over msg using a hex-encoded public key.
func VerifyBytes(pubHex string, msg []byte, sigHex string) error {
	pub, err := ParsePubKeyHex(pubHex)
	if err != nil {
		return err
	}
	sig, err := hex.DecodeString(strings.TrimSpace(sigHex))
	if err != nil {
		return fmt.Errorf("decode signature hex: %w", err)
	}
	if len(sig) != ed25519.SignatureSize {
		return fmt.Errorf("invalid ed25519 signature length %d", len(sig))
	}
	if !ed25519.Verify(pub, msg, sig) {
		return errors.New("invalid ed25519 signature")
	}
	return nil
}

// ComputeMerkleRoot computes a binary SHA-256 Merkle root over hex-encoded transaction hashes.
// For an empty slice, it returns SHA-256 of empty bytes.
func ComputeMerkleRoot(hashes []string) string {
	if len(hashes) == 0 {
		return SHA256Hex(nil)
	}
	level := make([][32]byte, len(hashes))
	for i, h := range hashes {
		raw, err := hex.DecodeString(h)
		if err != nil || len(raw) != 32 {
			level[i] = sha256.Sum256([]byte(h))
		} else {
			copy(level[i][:], raw)
		}
	}
	for len(level) > 1 {
		next := make([][32]byte, 0, (len(level)+1)/2)
		for i := 0; i < len(level); i += 2 {
			left := level[i]
			right := left
			if i+1 < len(level) {
				right = level[i+1]
			}
			var combined [64]byte
			copy(combined[:32], left[:])
			copy(combined[32:], right[:])
			next = append(next, sha256.Sum256(combined[:]))
		}
		level = next
	}
	return hex.EncodeToString(level[0][:])
}
