package auth

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/argon2"

	"github.com/tokeny-ai/diagramforge/internal/platform"
)

const (
	// Argon2id RFC 9106 parameters frozen by D01 §6.2.
	Argon2MemoryKiB     uint32 = 64 * 1024 // 64 MiB
	Argon2Time          uint32 = 3
	Argon2Parallelism   uint8  = 1
	Argon2SaltLen              = 16
	Argon2KeyLen        uint32 = 32
	DefaultArgon2Slots         = 4
	DefaultArgon2Wait          = 3 * time.Second
	MinPasswordBytes           = 8
	MaxPasswordBytes           = 128

	hkdfSaltV1       = "dfg-v1"
	hkdfInfoBYOK     = "byok-aes-gcm"
	hkdfInfoJWT      = "jwt-signing"
	hkdfInfoL3       = "l3-confirm-hmac"
	hkdfInfoAudit    = "audit-chain-hmac"
	MasterKeyByteLen = 32

	statusServiceUnavailable = 503
	statusInternalServerErr  = 500
)

var (
	reSensitiveKey = regexp.MustCompile(`(?i)(secret|password|token|authorization|api_key|apikey|private_key|share_?url|ws_?ticket|cookie)`)
	reTokenPattern = regexp.MustCompile(`(Bearer\s+[A-Za-z0-9_.\-~+/=]+|dfg_key_[A-Za-z0-9_-]+|dfr_[A-Za-z0-9_-]+|dfc_v[0-9]+\.[A-Za-z0-9_.-]+|dfg_cfm_[A-Za-z0-9_.-]+|gst_[A-Za-z0-9_.-]+|wst_[A-Za-z0-9_-]+|sh_[A-Za-z0-9_-]+|sk-[A-Za-z0-9_-]{8,}|tk_[A-Za-z0-9_-]{6,})`)
	reEnvelope     = regexp.MustCompile(`^v([1-9][0-9]*):([A-Za-z0-9_-]+):([A-Za-z0-9_-]+)$`)
)

// DerivedKeys holds physically isolated 32-byte HKDF-SHA256 subkeys for one master key version.
type DerivedKeys struct {
	Version  int
	BYOKKey  []byte
	AuditKey []byte
	JWTKey   []byte
	L3Key    []byte
}

// KeyRing manages versioned HKDF-SHA256 derived subkeys and AES-256-GCM BYOK encryption envelopes.
// Active version is always used for encryption/signing; previous versions remain valid for decryption/verification.
type KeyRing struct {
	activeVersion int
	versions      map[int]DerivedKeys
}

// NewKeyRing derives isolated byokKey, auditKey, jwtKey, and l3Key for the active master key
// and any previous master keys (for seamless DFG_MASTER_KEY_PREV rotation).
func NewKeyRing(activeVersion int, activeMaster []byte, prevMasters map[int][]byte) (*KeyRing, error) {
	if activeVersion < 1 {
		activeVersion = 1
	}
	if len(activeMaster) != MasterKeyByteLen {
		return nil, platform.NewError(statusInternalServerErr, "DFG_CORE_CRYPTO_ERROR",
			fmt.Sprintf("master key must be %d bytes, got %d", MasterKeyByteLen, len(activeMaster)),
			false, map[string]any{"reason": "invalid_master_key_length"})
	}

	versions := make(map[int]DerivedKeys, 1+len(prevMasters))
	activeDerived, err := deriveSubkeys(activeVersion, activeMaster)
	if err != nil {
		return nil, err
	}
	versions[activeVersion] = activeDerived

	for ver, raw := range prevMasters {
		if ver < 1 || ver == activeVersion {
			continue
		}
		if len(raw) != MasterKeyByteLen {
			return nil, platform.NewError(statusInternalServerErr, "DFG_CORE_CRYPTO_ERROR",
				fmt.Sprintf("previous master key v%d must be %d bytes, got %d", ver, MasterKeyByteLen, len(raw)),
				false, map[string]any{"reason": "invalid_prev_master_key_length"})
		}
		dk, err := deriveSubkeys(ver, raw)
		if err != nil {
			return nil, err
		}
		versions[ver] = dk
	}

	return &KeyRing{
		activeVersion: activeVersion,
		versions:      versions,
	}, nil
}

// NewKeyRingFromConfig decodes DFG_MASTER_KEY (and optional DFG_MASTER_KEY_PREV) from hex or base64.
// When prevMasterKeyRaw is provided and activeVersion == 1, activeVersion defaults to 2 and prev is version 1.
func NewKeyRingFromConfig(masterKeyRaw, prevMasterKeyRaw string, activeVersion int) (*KeyRing, error) {
	activeBytes, err := DecodeMasterKey(masterKeyRaw)
	if err != nil {
		return nil, err
	}
	var prevMap map[int][]byte
	if strings.TrimSpace(prevMasterKeyRaw) != "" {
		prevBytes, err := DecodeMasterKey(prevMasterKeyRaw)
		if err != nil {
			return nil, err
		}
		if activeVersion < 2 {
			activeVersion = 2
		}
		prevMap = map[int][]byte{
			activeVersion - 1: prevBytes,
		}
	} else if activeVersion < 1 {
		activeVersion = 1
	}
	return NewKeyRing(activeVersion, activeBytes, prevMap)
}

// DecodeMasterKey parses a 32-byte key from hex (64 chars), base64 (std/raw/url), or raw 32 bytes.
func DecodeMasterKey(raw string) ([]byte, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, platform.NewError(statusInternalServerErr, "DFG_CORE_CRYPTO_ERROR",
			"master key is empty", false, map[string]any{"reason": "missing_master_key"})
	}
	if len(s) == 64 {
		if b, err := hex.DecodeString(s); err == nil && len(b) == MasterKeyByteLen {
			return b, nil
		}
	}
	for _, enc := range []*base64.Encoding{
		base64.StdEncoding,
		base64.RawStdEncoding,
		base64.URLEncoding,
		base64.RawURLEncoding,
	} {
		if b, err := enc.DecodeString(s); err == nil && len(b) == MasterKeyByteLen {
			return b, nil
		}
	}
	if len(s) == MasterKeyByteLen {
		return []byte(s), nil
	}
	return nil, platform.NewError(statusInternalServerErr, "DFG_CORE_CRYPTO_ERROR",
		"master key must decode to 32 bytes (hex or base64)", false, map[string]any{"reason": "invalid_master_key_format"})
}

// LoadOrGenerateMasterKey loads DFG_MASTER_KEY; in SaaS mode a missing env key fails fast (D01 §8.2).
// In single-node CE mode it loads from keyFilePath or creates a random 32-byte key file with 0600 permissions.
func LoadOrGenerateMasterKey(keyFilePath string, saasMode bool, envMasterKey string) ([]byte, bool, error) {
	if strings.TrimSpace(envMasterKey) != "" {
		k, err := DecodeMasterKey(envMasterKey)
		return k, false, err
	}
	if saasMode {
		return nil, false, platform.NewError(statusInternalServerErr, "DFG_CORE_CRYPTO_ERROR",
			"DFG_MASTER_KEY is required in SaaS mode", false, map[string]any{"reason": "missing_master_key_saas"})
	}
	if data, err := os.ReadFile(keyFilePath); err == nil {
		k, derr := DecodeMasterKey(string(data))
		return k, false, derr
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, false, fmt.Errorf("read master key file: %w", err)
	}

	if err := os.MkdirAll(filepath.Dir(keyFilePath), 0o700); err != nil {
		return nil, false, fmt.Errorf("create master key dir: %w", err)
	}
	key := make([]byte, MasterKeyByteLen)
	if _, err := io.ReadFull(rand.Reader, key); err != nil {
		return nil, false, fmt.Errorf("generate master key: %w", err)
	}
	encoded := base64.StdEncoding.EncodeToString(key) + "\n"
	if err := os.WriteFile(keyFilePath, []byte(encoded), 0o600); err != nil {
		return nil, false, fmt.Errorf("persist master key: %w", err)
	}
	return key, true, nil
}

func deriveSubkeys(version int, master []byte) (DerivedKeys, error) {
	salt := []byte(hkdfSaltV1)
	byok, err := hkdf.Key(sha256.New, master, salt, hkdfInfoBYOK, MasterKeyByteLen)
	if err != nil {
		return DerivedKeys{}, fmt.Errorf("derive byok key: %w", err)
	}
	jwtKey, err := hkdf.Key(sha256.New, master, salt, hkdfInfoJWT, MasterKeyByteLen)
	if err != nil {
		return DerivedKeys{}, fmt.Errorf("derive jwt key: %w", err)
	}
	l3Key, err := hkdf.Key(sha256.New, master, salt, hkdfInfoL3, MasterKeyByteLen)
	if err != nil {
		return DerivedKeys{}, fmt.Errorf("derive l3 key: %w", err)
	}
	auditKey, err := hkdf.Key(sha256.New, master, salt, hkdfInfoAudit, MasterKeyByteLen)
	if err != nil {
		return DerivedKeys{}, fmt.Errorf("derive audit key: %w", err)
	}
	return DerivedKeys{
		Version:  version,
		BYOKKey:  byok,
		JWTKey:   jwtKey,
		L3Key:    l3Key,
		AuditKey: auditKey,
	}, nil
}

func (kr *KeyRing) ActiveKeyVersion() int {
	return kr.activeVersion
}

func (kr *KeyRing) ActiveKeys() DerivedKeys {
	return kr.versions[kr.activeVersion]
}

func (kr *KeyRing) BYOKKey() []byte {
	return cloneBytes(kr.versions[kr.activeVersion].BYOKKey)
}

func (kr *KeyRing) AuditKey() []byte {
	return cloneBytes(kr.versions[kr.activeVersion].AuditKey)
}

func (kr *KeyRing) JWTKey() []byte {
	return cloneBytes(kr.versions[kr.activeVersion].JWTKey)
}

func (kr *KeyRing) L3Key() []byte {
	return cloneBytes(kr.versions[kr.activeVersion].L3Key)
}

// AllAuditKeys returns active audit key first, followed by previous versions (for rotation verification).
func (kr *KeyRing) AllAuditKeys() [][]byte {
	return kr.orderedKeys(func(d DerivedKeys) []byte { return d.AuditKey })
}

func (kr *KeyRing) allJWTKeys() [][]byte {
	return kr.orderedKeys(func(d DerivedKeys) []byte { return d.JWTKey })
}

func (kr *KeyRing) allL3Keys() [][]byte {
	return kr.orderedKeys(func(d DerivedKeys) []byte { return d.L3Key })
}

func (kr *KeyRing) orderedKeys(pick func(DerivedKeys) []byte) [][]byte {
	out := make([][]byte, 0, len(kr.versions))
	if active, ok := kr.versions[kr.activeVersion]; ok {
		out = append(out, cloneBytes(pick(active)))
	}
	for ver, dk := range kr.versions {
		if ver == kr.activeVersion {
			continue
		}
		out = append(out, cloneBytes(pick(dk)))
	}
	return out
}

// Encrypt implements generic versioned AES-256-GCM encryption: v<N>:<b64nonce>:<b64ct>.
func (kr *KeyRing) Encrypt(plaintext []byte, aad []byte) (string, error) {
	dk, ok := kr.versions[kr.activeVersion]
	if !ok {
		return "", platform.NewError(statusInternalServerErr, "DFG_CORE_CRYPTO_ERROR",
			"active encryption key unavailable", false, map[string]any{"reason": "missing_active_key"})
	}
	return encryptAESGCM(dk.Version, dk.BYOKKey, plaintext, aad)
}

// Decrypt decrypts a versioned AES-256-GCM envelope using the matching key version.
func (kr *KeyRing) Decrypt(envelope string, aad []byte) ([]byte, error) {
	ver, nonce, ciphertext, err := parseEnvelope(envelope)
	if err != nil {
		return nil, err
	}
	dk, ok := kr.versions[ver]
	if !ok {
		return nil, platform.NewError(statusInternalServerErr, "DFG_CORE_CRYPTO_ERROR",
			fmt.Sprintf("encryption key version v%d not configured", ver),
			false, map[string]any{"reason": "cipher_decrypt_failed"})
	}
	return decryptAESGCM(dk.BYOKKey, nonce, ciphertext, aad)
}

// EncryptBYOK encrypts a BYOK secret with AAD strictly bound to dfg:byok:v<N>|<tenantID>|<keyID>|<kind> (D01 §6.3.2).
func (kr *KeyRing) EncryptBYOK(tenantID, keyID, kind string, plainSecret []byte) (string, error) {
	dk, ok := kr.versions[kr.activeVersion]
	if !ok {
		return "", platform.NewError(statusInternalServerErr, "DFG_CORE_CRYPTO_ERROR",
			"active encryption key unavailable", false, map[string]any{"reason": "missing_active_key"})
	}
	aad := buildBYOKAAD(dk.Version, tenantID, keyID, kind)
	return encryptAESGCM(dk.Version, dk.BYOKKey, plainSecret, aad)
}

// DecryptBYOK decrypts a versioned BYOK envelope and verifies its tenant/key/kind AAD binding.
// Supports seamless backward-compatible decryption across DFG_MASTER_KEY_PREV versions.
func (kr *KeyRing) DecryptBYOK(tenantID, keyID, kind, envelope string) ([]byte, error) {
	ver, nonce, ciphertext, err := parseEnvelope(envelope)
	if err != nil {
		return nil, err
	}
	dk, ok := kr.versions[ver]
	if !ok {
		return nil, platform.NewError(statusInternalServerErr, "DFG_CORE_CRYPTO_ERROR",
			fmt.Sprintf("encryption key version v%d not configured", ver),
			false, map[string]any{"reason": "cipher_decrypt_failed"})
	}
	aad := buildBYOKAAD(ver, tenantID, keyID, kind)
	return decryptAESGCM(dk.BYOKKey, nonce, ciphertext, aad)
}

func buildBYOKAAD(version int, tenantID, keyID, kind string) []byte {
	return []byte(fmt.Sprintf("dfg:byok:v%d|%s|%s|%s", version, tenantID, keyID, kind))
}

func encryptAESGCM(version int, key, plaintext, aad []byte) (string, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", platform.NewError(statusInternalServerErr, "DFG_CORE_CRYPTO_ERROR",
			"failed to initialize aes cipher", false, map[string]any{"reason": "cipher_init_failed"})
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", platform.NewError(statusInternalServerErr, "DFG_CORE_CRYPTO_ERROR",
			"failed to initialize gcm", false, map[string]any{"reason": "cipher_init_failed"})
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", platform.NewError(statusInternalServerErr, "DFG_CORE_CRYPTO_ERROR",
			"failed to generate nonce", false, map[string]any{"reason": "nonce_generation_failed"})
	}
	ct := gcm.Seal(nil, nonce, plaintext, aad)
	return fmt.Sprintf("v%d:%s:%s",
		version,
		base64.RawURLEncoding.EncodeToString(nonce),
		base64.RawURLEncoding.EncodeToString(ct),
	), nil
}

func parseEnvelope(envelope string) (int, []byte, []byte, error) {
	m := reEnvelope.FindStringSubmatch(envelope)
	if m == nil {
		return 0, nil, nil, platform.NewError(statusInternalServerErr, "DFG_CORE_CRYPTO_ERROR",
			"malformed ciphertext envelope", false, map[string]any{"reason": "cipher_decrypt_failed"})
	}
	ver, err := strconv.Atoi(m[1])
	if err != nil || ver < 1 {
		return 0, nil, nil, platform.NewError(statusInternalServerErr, "DFG_CORE_CRYPTO_ERROR",
			"invalid envelope version", false, map[string]any{"reason": "cipher_decrypt_failed"})
	}
	nonce, err := base64.RawURLEncoding.DecodeString(m[2])
	if err != nil {
		return 0, nil, nil, platform.NewError(statusInternalServerErr, "DFG_CORE_CRYPTO_ERROR",
			"invalid envelope nonce encoding", false, map[string]any{"reason": "cipher_decrypt_failed"})
	}
	ct, err := base64.RawURLEncoding.DecodeString(m[3])
	if err != nil {
		return 0, nil, nil, platform.NewError(statusInternalServerErr, "DFG_CORE_CRYPTO_ERROR",
			"invalid envelope ciphertext encoding", false, map[string]any{"reason": "cipher_decrypt_failed"})
	}
	return ver, nonce, ct, nil
}

func decryptAESGCM(key, nonce, ciphertext, aad []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, platform.NewError(statusInternalServerErr, "DFG_CORE_CRYPTO_ERROR",
			"failed to initialize aes cipher", false, map[string]any{"reason": "cipher_decrypt_failed"})
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, platform.NewError(statusInternalServerErr, "DFG_CORE_CRYPTO_ERROR",
			"failed to initialize gcm", false, map[string]any{"reason": "cipher_decrypt_failed"})
	}
	if len(nonce) != gcm.NonceSize() {
		return nil, platform.NewError(statusInternalServerErr, "DFG_CORE_CRYPTO_ERROR",
			"invalid gcm nonce size", false, map[string]any{"reason": "cipher_decrypt_failed"})
	}
	pt, err := gcm.Open(nil, nonce, ciphertext, aad)
	if err != nil {
		return nil, platform.NewError(statusInternalServerErr, "DFG_CORE_CRYPTO_ERROR",
			"cipher authentication or decryption failed", false, map[string]any{"reason": "cipher_decrypt_failed"})
	}
	return pt, nil
}

// PasswordHasher implements Argon2id (64MiB, t=3, p=1) with bounded 4-slot concurrency semaphore
// and constant-time dummy verification to prevent account enumeration and OOM DoS (D01 §6.2).
type PasswordHasher struct {
	memoryKiB   uint32
	timeCost    uint32
	parallelism uint8
	sem         chan struct{}
	waitTimeout time.Duration

	dummyOnce sync.Once
	dummyPHC  string
}

// PasswordHasherConfig configures Argon2id parameters and concurrency limits.
type PasswordHasherConfig struct {
	MemoryKiB   uint32
	TimeCost    uint32
	Parallelism uint8
	MaxSlots    int
	WaitTimeout time.Duration
}

// NewPasswordHasher creates a production Argon2id password hasher defaulting to D01 §6.2 parameters.
func NewPasswordHasher(cfg PasswordHasherConfig) *PasswordHasher {
	if cfg.MemoryKiB == 0 {
		cfg.MemoryKiB = Argon2MemoryKiB
	}
	if cfg.TimeCost == 0 {
		cfg.TimeCost = Argon2Time
	}
	if cfg.Parallelism == 0 {
		cfg.Parallelism = Argon2Parallelism
	}
	if cfg.MaxSlots <= 0 {
		cfg.MaxSlots = DefaultArgon2Slots
	}
	if cfg.WaitTimeout <= 0 {
		cfg.WaitTimeout = DefaultArgon2Wait
	}
	return &PasswordHasher{
		memoryKiB:   cfg.MemoryKiB,
		timeCost:    cfg.TimeCost,
		parallelism: cfg.Parallelism,
		sem:         make(chan struct{}, cfg.MaxSlots),
		waitTimeout: cfg.WaitTimeout,
	}
}

func (h *PasswordHasher) ensureDummyPHC() string {
	h.dummyOnce.Do(func() {
		salt := []byte("dfg-dummy-salt16") // fixed 16 bytes
		dk := argon2.IDKey([]byte("dummy-never-matches-credential"), salt, h.timeCost, h.memoryKiB, h.parallelism, Argon2KeyLen)
		h.dummyPHC = formatArgon2PHC(h.memoryKiB, h.timeCost, h.parallelism, salt, dk)
	})
	return h.dummyPHC
}

func (h *PasswordHasher) acquire(ctx context.Context) error {
	timer := time.NewTimer(h.waitTimeout)
	defer timer.Stop()
	select {
	case h.sem <- struct{}{}:
		return nil
	case <-timer.C:
		return platform.NewError(statusServiceUnavailable, "DFG_CORE_BUSY",
			"authentication worker pool busy, please retry", true,
			map[string]any{"reason": "argon2_concurrency_limit"})
	case <-ctx.Done():
		return platform.NewError(statusServiceUnavailable, "DFG_CORE_BUSY",
			"authentication request cancelled while waiting for worker slot", true,
			map[string]any{"reason": "argon2_concurrency_limit"})
	}
}

func (h *PasswordHasher) release() {
	<-h.sem
}

// ActiveSlots returns current in-flight Argon2id operations (useful for metrics/tests).
func (h *PasswordHasher) ActiveSlots() int {
	return len(h.sem)
}

// Hash computes an RFC 9106 Argon2id PHC string ($argon2id$v=19$m=65536,t=3,p=1$...).
func (h *PasswordHasher) Hash(ctx context.Context, password string) (string, error) {
	if len(password) < MinPasswordBytes || len(password) > MaxPasswordBytes {
		return "", platform.ErrBadRequest("DFG_CORE_INVALID_PARAM",
			fmt.Sprintf("password length must be between %d and %d bytes", MinPasswordBytes, MaxPasswordBytes),
			map[string]any{"field": "password", "reason": "validation_failed"})
	}
	if err := h.acquire(ctx); err != nil {
		return "", err
	}
	defer h.release()

	salt := make([]byte, Argon2SaltLen)
	if _, err := io.ReadFull(rand.Reader, salt); err != nil {
		return "", fmt.Errorf("generate argon2 salt: %w", err)
	}
	dk := argon2.IDKey([]byte(password), salt, h.timeCost, h.memoryKiB, h.parallelism, Argon2KeyLen)
	return formatArgon2PHC(h.memoryKiB, h.timeCost, h.parallelism, salt, dk), nil
}

// Verify performs constant-time Argon2id verification.
// If storedPHC is empty (e.g. non-existent user or SSO-only user), it runs a full Argon2id
// calculation against a fixed dummy PHC hash so response latency does not leak user existence.
func (h *PasswordHasher) Verify(ctx context.Context, password, storedPHC string) (bool, error) {
	if len(password) == 0 || len(password) > MaxPasswordBytes {
		return false, nil
	}
	isDummy := false
	targetPHC := storedPHC
	if strings.TrimSpace(targetPHC) == "" {
		isDummy = true
		targetPHC = h.ensureDummyPHC()
	}

	mem, tCost, par, salt, expectedKey, err := parseArgon2PHC(targetPHC)
	if err != nil {
		isDummy = true
		mem, tCost, par, salt, expectedKey, _ = parseArgon2PHC(h.ensureDummyPHC())
	}

	if err := h.acquire(ctx); err != nil {
		return false, err
	}
	defer h.release()

	derived := argon2.IDKey([]byte(password), salt, tCost, mem, par, uint32(len(expectedKey)))
	match := subtle.ConstantTimeCompare(derived, expectedKey) == 1
	if isDummy {
		return false, nil
	}
	return match, nil
}

func formatArgon2PHC(mem, tCost uint32, par uint8, salt, dk []byte) string {
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version,
		mem, tCost, par,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(dk),
	)
}

func parseArgon2PHC(phc string) (mem, tCost uint32, par uint8, salt, key []byte, err error) {
	parts := strings.Split(phc, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" {
		return 0, 0, 0, nil, nil, errors.New("invalid argon2id phc format")
	}
	var ver int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &ver); err != nil || ver != argon2.Version {
		return 0, 0, 0, nil, nil, errors.New("unsupported argon2id version")
	}
	var m64, t64, p64 uint64
	for _, kv := range strings.Split(parts[3], ",") {
		pair := strings.SplitN(kv, "=", 2)
		if len(pair) != 2 {
			return 0, 0, 0, nil, nil, errors.New("invalid argon2id params")
		}
		v, perr := strconv.ParseUint(pair[1], 10, 32)
		if perr != nil {
			return 0, 0, 0, nil, nil, perr
		}
		switch pair[0] {
		case "m":
			m64 = v
		case "t":
			t64 = v
		case "p":
			p64 = v
		}
	}
	if m64 == 0 || t64 == 0 || p64 == 0 || p64 > 255 {
		return 0, 0, 0, nil, nil, errors.New("incomplete argon2id params")
	}
	salt, err = base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil || len(salt) == 0 {
		return 0, 0, 0, nil, nil, errors.New("invalid argon2id salt")
	}
	key, err = base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil || len(key) == 0 {
		return 0, 0, 0, nil, nil, errors.New("invalid argon2id hash")
	}
	return uint32(m64), uint32(t64), uint8(p64), salt, key, nil
}

// SHA256Hex returns lowercase 64-char hex SHA-256 digest.
func SHA256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// HMACSHA256Hex computes lowercase 64-char hex HMAC-SHA256(key, data).
func HMACSHA256Hex(key, data []byte) string {
	mac := hmac.New(sha256.New, key)
	mac.Write(data)
	return hex.EncodeToString(mac.Sum(nil))
}

// CanonicalJSON normalizes JSON input to compact deterministic key-sorted bytes.
// Empty/whitespace input returns empty slice so SHA256Hex([]byte{}) == SHA256("").
func CanonicalJSON(raw []byte) ([]byte, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return []byte{}, nil
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var val any
	if err := dec.Decode(&val); err != nil {
		return nil, err
	}
	// Ensure no trailing non-whitespace tokens exist.
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, errors.New("unexpected trailing json content")
	}
	return json.Marshal(val)
}

// RedactSensitiveMap recursively clones and redacts sensitive keys and credential token patterns.
func RedactSensitiveMap(in map[string]any) map[string]any {
	if len(in) == 0 {
		return map[string]any{}
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		if reSensitiveKey.MatchString(k) {
			out[k] = "[REDACTED]"
			continue
		}
		out[k] = redactValue(v)
	}
	return out
}

func redactValue(v any) any {
	switch tv := v.(type) {
	case nil:
		return nil
	case string:
		return RedactString(tv)
	case map[string]any:
		return RedactSensitiveMap(tv)
	case []any:
		out := make([]any, len(tv))
		for i, item := range tv {
			out[i] = redactValue(item)
		}
		return out
	case []string:
		out := make([]string, len(tv))
		for i, item := range tv {
			out[i] = RedactString(item)
		}
		return out
	default:
		return v
	}
}

// RedactString scrubs known credential token prefixes from arbitrary strings.
func RedactString(s string) string {
	if s == "" {
		return s
	}
	return reTokenPattern.ReplaceAllString(s, "[REDACTED]")
}

// MaskBYOKPrefix produces a safe display mask (e.g. "sk-l****cdef") that never exposes the secret.
func MaskBYOKPrefix(secret string) string {
	s := strings.TrimSpace(secret)
	if len(s) >= 8 {
		return s[:4] + "****" + s[len(s)-4:]
	}
	if len(s) >= 4 {
		return s[:2] + "****"
	}
	return "******"
}

// FormatAPIKeyPrefix returns the 14-char display prefix for dfg_key_* tokens (D01 §4.2).
func FormatAPIKeyPrefix(plain string) string {
	if len(plain) >= 14 {
		return plain[:14]
	}
	return plain
}

func lenPrefixed(s string) string {
	return strconv.Itoa(len(s)) + ":" + s + "\n"
}

func cloneBytes(b []byte) []byte {
	if b == nil {
		return nil
	}
	out := make([]byte, len(b))
	copy(out, b)
	return out
}
