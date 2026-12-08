package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	AuthTokenFile   = "auth-token"
	ViewerKeyFile   = "lan-viewer-key"
	PhoneSecretFile = "lan-phone-secret"

	// SignatureWindowMs is ±1 minute, matching server/index.js SIGNATURE_WINDOW_MS.
	SignatureWindowMs = 60_000
)

var (
	tokenPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
	hexPattern   = regexp.MustCompile(`^[0-9a-f]+$`)
)

// Tokens holds all runtime secrets for the office server.
type Tokens struct {
	OfficeToken string
	UIToken     string
	ViewerKey   string
	PhoneSecret string
}

// NewTokens generates a fresh in-memory Tokens set (useful for tests).
func NewTokens() (*Tokens, error) {
	office, err := RandomHex(32)
	if err != nil {
		return nil, err
	}
	ui, err := RandomHex(24)
	if err != nil {
		return nil, err
	}
	return &Tokens{
		OfficeToken: office,
		UIToken:     ui,
	}, nil
}

// LoadOrInit initializes Tokens from homeDir, reusing valid 0600 secrets or minting new ones.
func LoadOrInit(homeDir string) (*Tokens, error) {
	if err := EnsureDirPrivate(homeDir); err != nil {
		return nil, err
	}

	officeTok, _, err := LoadOrCreateSecret(filepath.Join(homeDir, AuthTokenFile))
	if err != nil {
		return nil, fmt.Errorf("auth-token: %w", err)
	}
	uiTok, err := RandomHex(24)
	if err != nil {
		return nil, fmt.Errorf("ui-token: %w", err)
	}

	return &Tokens{
		OfficeToken: officeTok,
		UIToken:     uiTok,
	}, nil
}

// EnsureViewerKey loads or creates the 0600 LAN viewer key in homeDir.
// Mirrors startLan in server/index.js: the viewer key crosses Wi-Fi in clear,
// so it must never equal OfficeToken.
func (t *Tokens) EnsureViewerKey(homeDir string) (string, error) {
	if t.ViewerKey != "" && t.ViewerKey != t.OfficeToken {
		return t.ViewerKey, nil
	}
	path := filepath.Join(homeDir, ViewerKeyFile)
	key := ReadSecretFile(path)
	if key == "" || key == t.OfficeToken {
		var err error
		for {
			key, err = RandomHex(32)
			if err != nil {
				return "", err
			}
			if key != t.OfficeToken {
				break
			}
		}
		if err := WriteSecretFile(path, key); err != nil {
			return "", err
		}
	}
	t.ViewerKey = key
	return key, nil
}

// EnsurePhoneSecret loads or creates the 0600 LAN phone secret in homeDir.
// Mirrors startLanFull in server/index.js: must never equal OfficeToken or the viewer key.
func (t *Tokens) EnsurePhoneSecret(homeDir string) (string, error) {
	viewerKey := t.ViewerKey
	if viewerKey == "" {
		viewerKey = ReadSecretFile(filepath.Join(homeDir, ViewerKeyFile))
	}
	if t.PhoneSecret != "" && t.PhoneSecret != t.OfficeToken && (viewerKey == "" || t.PhoneSecret != viewerKey) {
		return t.PhoneSecret, nil
	}
	path := filepath.Join(homeDir, PhoneSecretFile)
	secret := ReadSecretFile(path)
	if secret == "" || secret == t.OfficeToken || (viewerKey != "" && secret == viewerKey) {
		var err error
		for {
			secret, err = RandomHex(32)
			if err != nil {
				return "", err
			}
			if secret != t.OfficeToken && (viewerKey == "" || secret != viewerKey) {
				break
			}
		}
		if err := WriteSecretFile(path, secret); err != nil {
			return "", err
		}
	}
	t.PhoneSecret = secret
	return secret, nil
}

// EnsureDirPrivate creates dir with 0700 and tightens permissions if it already exists.
func EnsureDirPrivate(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		return os.Chmod(dir, 0o700)
	}
	return nil
}

// RandomHex returns n random bytes encoded as lowercase hex.
func RandomHex(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// ReadSecretFile reads a 64-hex secret from path only if it is a regular file (no symlink),
// owned by the current user, and has no group/other permission bits (0600).
func ReadSecretFile(path string) string {
	flags := os.O_RDONLY
	if runtime.GOOS != "windows" {
		flags |= syscall.O_NOFOLLOW
	}
	f, err := os.OpenFile(path, flags, 0)
	if err != nil {
		return ""
	}
	defer f.Close()

	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return ""
	}
	if runtime.GOOS != "windows" {
		if st.Mode().Perm()&0o077 != 0 {
			return ""
		}
		if sys, ok := st.Sys().(*syscall.Stat_t); ok {
			if int(sys.Uid) != os.Getuid() {
				return ""
			}
		}
	}

	raw, err := io.ReadAll(io.LimitReader(f, 256))
	if err != nil {
		return ""
	}
	val := strings.TrimSpace(string(raw))
	if !tokenPattern.MatchString(val) {
		return ""
	}
	return val
}

// WriteSecretFile writes value to path with 0600 permissions, replacing symlinks or untrusted files.
func WriteSecretFile(path, value string) error {
	if ReadSecretFile(path) == value {
		return nil
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, writeErr := f.WriteString(value)
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	if runtime.GOOS != "windows" {
		_ = os.Chmod(path, 0o600)
	}
	return nil
}

// LoadOrCreateSecret reuses a valid secret from path or mints and writes a new 32-byte hex secret.
func LoadOrCreateSecret(path string) (secret string, reused bool, err error) {
	if existing := ReadSecretFile(path); existing != "" {
		return existing, true, nil
	}
	secret, err = RandomHex(32)
	if err != nil {
		return "", false, err
	}
	if err := WriteSecretFile(path, secret); err != nil {
		return "", false, err
	}
	return secret, false, nil
}

// ConstantTimeEqual compares two non-empty strings in constant time.
func ConstantTimeEqual(a, b string) bool {
	if a == "" || b == "" || len(a) != len(b) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// TokenMatches checks whether supplied matches OfficeToken in constant time.
func (t *Tokens) TokenMatches(supplied string) bool {
	return ConstantTimeEqual(supplied, t.OfficeToken)
}

// UITokenMatches checks whether supplied matches UIToken in constant time.
func (t *Tokens) UITokenMatches(supplied string) bool {
	return ConstantTimeEqual(supplied, t.UIToken)
}

// ViewerKeyMatches checks whether supplied matches ViewerKey in constant time.
func (t *Tokens) ViewerKeyMatches(supplied string) bool {
	return ConstantTimeEqual(supplied, t.ViewerKey)
}

// PhoneSecretMatches checks whether supplied matches PhoneSecret in constant time.
func (t *Tokens) PhoneSecretMatches(supplied string) bool {
	return ConstantTimeEqual(supplied, t.PhoneSecret)
}

// OfficeProof computes HMAC-SHA256(OfficeToken, "office-health:"+challenge) as lowercase hex.
func (t *Tokens) OfficeProof(challenge string) string {
	return hmacHex(t.OfficeToken, []byte("office-health:"+challenge))
}

// PromptProof computes HMAC-SHA256(OfficeToken, "office-prompt\n"+nonce+"\n"+itemID+"\n"+text) as lowercase hex.
func (t *Tokens) PromptProof(nonce, itemID, text string) string {
	return PromptProofWithKey(t.OfficeToken, nonce, itemID, text)
}

// PromptProofWithKey computes HMAC-SHA256(key, "office-prompt\n"+nonce+"\n"+itemID+"\n"+text) as lowercase hex.
func PromptProofWithKey(key, nonce, itemID, text string) string {
	msg := "office-prompt\n" + nonce + "\n" + itemID + "\n" + text
	return hmacHex(key, []byte(msg))
}

// PromptClaimProofWithKey binds every field returned by the mod prompt claim,
// including the interrupt bit, so neither command can be substituted in transit.
func PromptClaimProofWithKey(key, nonce, sessionID, itemID, text string, interrupt bool) string {
	payload, _ := json.Marshal(struct {
		Purpose   string `json:"purpose"`
		Nonce     string `json:"nonce"`
		SessionID string `json:"sessionId"`
		ItemID    string `json:"itemId"`
		Text      string `json:"text"`
		Interrupt bool   `json:"interrupt"`
	}{"office-prompt-claim", nonce, sessionID, itemID, text, interrupt})
	return hmacHex(key, payload)
}

// VerifyPromptClaimProof verifies the signed prompt/interrupt pair from the server.
func VerifyPromptClaimProof(key, nonce, sessionID, itemID, text string, interrupt bool, proofHex string) bool {
	if key == "" || nonce == "" || sessionID == "" || !interrupt && (itemID == "" || strings.TrimSpace(text) == "") {
		return false
	}
	if interrupt && itemID == "" && text != "" {
		return false
	}
	given, err := hex.DecodeString(proofHex)
	if err != nil {
		return false
	}
	want, err := hex.DecodeString(PromptClaimProofWithKey(key, nonce, sessionID, itemID, text, interrupt))
	return err == nil && hmac.Equal(given, want)
}

// PermissionProof computes HMAC-SHA256(OfficeToken, nonce+permID+decision) as lowercase hex.
func (t *Tokens) PermissionProof(nonce, permID, decision string) string {
	return PermissionProofWithKey(t.OfficeToken, nonce, permID, decision)
}

// PermissionProofWithKey computes HMAC-SHA256(key, nonce+permID+decision) as lowercase hex.
func PermissionProofWithKey(key, nonce, permID, decision string) string {
	return hmacHex(key, []byte(nonce+permID+decision))
}

// RequestSignature computes HMAC-SHA256(OfficeToken, method+"\n"+pathWithQuery+"\n"+timestamp+"\n"+rawBody).
func (t *Tokens) RequestSignature(method, pathWithQuery, timestamp string, rawBody []byte) []byte {
	return RequestSignatureWithKey(t.OfficeToken, method, pathWithQuery, timestamp, rawBody)
}

// RequestSignatureWithKey computes HMAC-SHA256(key, method+"\n"+pathWithQuery+"\n"+timestamp+"\n"+rawBody).
func RequestSignatureWithKey(key, method, pathWithQuery, timestamp string, rawBody []byte) []byte {
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte(method + "\n" + pathWithQuery + "\n" + timestamp + "\n"))
	if len(rawBody) > 0 {
		mac.Write(rawBody)
	}
	return mac.Sum(nil)
}

// SignatureValid verifies X-Office-Timestamp and X-Office-Signature within ±SignatureWindowMs.
func (t *Tokens) SignatureValid(method, pathWithQuery, tsHeader, sigHeader string, rawBody []byte, nowMs int64) bool {
	return SignatureValidWithKey(t.OfficeToken, method, pathWithQuery, tsHeader, sigHeader, rawBody, nowMs)
}

// SignatureValidWithKey verifies X-Office-Timestamp and X-Office-Signature against key within ±SignatureWindowMs.
func SignatureValidWithKey(key, method, pathWithQuery, tsHeader, sigHeader string, rawBody []byte, nowMs int64) bool {
	if key == "" || tsHeader == "" || sigHeader == "" || !hexPattern.MatchString(sigHeader) {
		return false
	}
	ts, err := strconv.ParseInt(tsHeader, 10, 64)
	if err != nil {
		return false
	}
	diff := nowMs - ts
	if diff < 0 {
		diff = -diff
	}
	if diff > SignatureWindowMs {
		return false
	}
	given, err := hex.DecodeString(sigHeader)
	if err != nil {
		return false
	}
	expected := RequestSignatureWithKey(key, method, pathWithQuery, tsHeader, rawBody)
	return hmac.Equal(given, expected)
}

// BearerToken extracts the Bearer token from the Authorization header.
func BearerToken(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if !strings.HasPrefix(h, "Bearer ") {
		return ""
	}
	return strings.TrimSpace(h[len("Bearer "):])
}

// TokenAuthed returns true if the request carries a valid Bearer OfficeToken or HMAC request signature.
func (t *Tokens) TokenAuthed(r *http.Request, rawBody []byte, nowMs int64) bool {
	if t.TokenMatches(BearerToken(r)) {
		return true
	}
	ts := r.Header.Get("X-Office-Timestamp")
	sig := r.Header.Get("X-Office-Signature")
	rawPath := r.RequestURI
	if rawPath == "" {
		rawPath = r.URL.RequestURI()
	}
	return t.SignatureValid(r.Method, rawPath, ts, sig, rawBody, nowMs)
}

// UIAuthed returns true if the request carries a valid UIToken or OfficeToken Bearer.
func (t *Tokens) UIAuthed(r *http.Request) bool {
	tok := BearerToken(r)
	return t.UITokenMatches(tok) || t.TokenMatches(tok)
}

// RotateToken deletes auth-token in homeDir unless the server is running on port (unless force is true).
func RotateToken(homeDir string, port int, force bool) (running bool, err error) {
	return rotateTokenWithCheck(homeDir, port, force, func() bool {
		return serverAnswers(port, 1500*time.Millisecond)
	})
}

func rotateTokenWithCheck(homeDir string, port int, force bool, checkRunning func() bool) (running bool, err error) {
	running = checkRunning()
	if running && !force {
		return true, fmt.Errorf("the office is running on port %d; stop it first or pass --force", port)
	}
	tokenPath := filepath.Join(homeDir, AuthTokenFile)
	if err := os.Remove(tokenPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return running, err
	}
	return running, nil
}

func serverAnswers(port int, timeout time.Duration) bool {
	client := &http.Client{Timeout: timeout}
	resp, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/health", port))
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode >= 200 && resp.StatusCode < 300
}

func hmacHex(key string, msg []byte) string {
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write(msg)
	return hex.EncodeToString(mac.Sum(nil))
}
