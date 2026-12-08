package auth

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func TestLoadOrInitAndSecretPermissions(t *testing.T) {
	home := filepath.Join(t.TempDir(), "office-home")

	tok1, err := LoadOrInit(home)
	if err != nil {
		t.Fatalf("LoadOrInit: %v", err)
	}
	if !tokenPattern.MatchString(tok1.OfficeToken) {
		t.Fatalf("unexpected office token format: %q", tok1.OfficeToken)
	}
	if len(tok1.UIToken) != 48 {
		t.Fatalf("unexpected UI token length: %d", len(tok1.UIToken))
	}

	dirInfo, err := os.Stat(home)
	if err != nil {
		t.Fatal(err)
	}
	if dirInfo.Mode().Perm() != 0o700 {
		t.Fatalf("home dir perm = %o, want 0700", dirInfo.Mode().Perm())
	}

	tokenPath := filepath.Join(home, AuthTokenFile)
	fileInfo, err := os.Stat(tokenPath)
	if err != nil {
		t.Fatal(err)
	}
	if fileInfo.Mode().Perm() != 0o600 {
		t.Fatalf("auth-token perm = %o, want 0600", fileInfo.Mode().Perm())
	}

	// Second load reuses the same office token, mints a fresh UI token.
	tok2, err := LoadOrInit(home)
	if err != nil {
		t.Fatalf("second LoadOrInit: %v", err)
	}
	if tok2.OfficeToken != tok1.OfficeToken {
		t.Fatalf("expected office token reuse")
	}
	if tok2.UIToken == tok1.UIToken {
		t.Fatalf("expected fresh UI token on restart")
	}

	// Overly permissive file (0644) must be rejected and replaced.
	if err := os.Chmod(tokenPath, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := ReadSecretFile(tokenPath); got != "" {
		t.Fatalf("expected 0644 token file to be rejected, got %q", got)
	}
	tok3, err := LoadOrInit(home)
	if err != nil {
		t.Fatal(err)
	}
	if tok3.OfficeToken == tok1.OfficeToken {
		t.Fatalf("expected 0644 token file to be replaced")
	}

	// Symlink must be rejected and replaced.
	target := filepath.Join(home, "real-secret")
	if err := os.WriteFile(target, []byte(tok3.OfficeToken), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(tokenPath)
	if err := os.Symlink(target, tokenPath); err != nil {
		t.Fatal(err)
	}
	if got := ReadSecretFile(tokenPath); got != "" {
		t.Fatalf("expected symlink token file to be rejected")
	}
	tok4, err := LoadOrInit(home)
	if err != nil {
		t.Fatal(err)
	}
	if tok4.OfficeToken == tok3.OfficeToken {
		t.Fatalf("expected symlink to be replaced with new token")
	}
}

func TestViewerKeyAndPhoneSecret(t *testing.T) {
	home := t.TempDir()
	tok, err := LoadOrInit(home)
	if err != nil {
		t.Fatal(err)
	}

	vk, err := tok.EnsureViewerKey(home)
	if err != nil || !tokenPattern.MatchString(vk) {
		t.Fatalf("EnsureViewerKey failed: %q, %v", vk, err)
	}
	ps, err := tok.EnsurePhoneSecret(home)
	if err != nil || !tokenPattern.MatchString(ps) {
		t.Fatalf("EnsurePhoneSecret failed: %q, %v", ps, err)
	}
	if !tok.ViewerKeyMatches(vk) || tok.ViewerKeyMatches(ps) {
		t.Fatalf("ViewerKeyMatches mismatch")
	}
	if !tok.PhoneSecretMatches(ps) || tok.PhoneSecretMatches(vk) {
		t.Fatalf("PhoneSecretMatches mismatch")
	}

	// Viewer key equal to OfficeToken must be rejected and regenerated.
	if err := WriteSecretFile(filepath.Join(home, ViewerKeyFile), tok.OfficeToken); err != nil {
		t.Fatal(err)
	}
	tok.ViewerKey = ""
	vk2, err := tok.EnsureViewerKey(home)
	if err != nil {
		t.Fatal(err)
	}
	if vk2 == "" || vk2 == tok.OfficeToken {
		t.Fatalf("EnsureViewerKey reused OfficeToken")
	}

	// Phone secret equal to OfficeToken must be rejected and regenerated.
	if err := WriteSecretFile(filepath.Join(home, PhoneSecretFile), tok.OfficeToken); err != nil {
		t.Fatal(err)
	}
	tok.PhoneSecret = ""
	ps2, err := tok.EnsurePhoneSecret(home)
	if err != nil {
		t.Fatal(err)
	}
	if ps2 == "" || ps2 == tok.OfficeToken || ps2 == vk2 {
		t.Fatalf("EnsurePhoneSecret reused OfficeToken or ViewerKey")
	}

	// Phone secret equal to ViewerKey must be rejected and regenerated.
	if err := WriteSecretFile(filepath.Join(home, PhoneSecretFile), vk2); err != nil {
		t.Fatal(err)
	}
	tok.PhoneSecret = ""
	ps3, err := tok.EnsurePhoneSecret(home)
	if err != nil {
		t.Fatal(err)
	}
	if ps3 == "" || ps3 == tok.OfficeToken || ps3 == vk2 {
		t.Fatalf("EnsurePhoneSecret reused ViewerKey or OfficeToken")
	}
}

func TestTokenAuthedRawRequestURI(t *testing.T) {
	tok := &Tokens{
		OfficeToken: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
	}
	nowMs := time.Now().UnixMilli()
	ts := strconv.FormatInt(nowMs, 10)
	rawPath := "/hook/codex?event=PreToolUse&note=hello%20world%2Ftest"
	body := []byte(`{"ok":true}`)

	sig := hex.EncodeToString(tok.RequestSignature(http.MethodPost, rawPath, ts, body))
	req := httptest.NewRequest(http.MethodPost, rawPath, bytes.NewReader(body))
	req.Header.Set("X-Office-Timestamp", ts)
	req.Header.Set("X-Office-Signature", sig)

	if !tok.TokenAuthed(req, body, nowMs) {
		t.Fatalf("expected TokenAuthed to accept raw RequestURI with percent-encoding")
	}
}

func TestRequestSignatureAndProofs(t *testing.T) {
	tok := &Tokens{
		OfficeToken: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		UIToken:     "fedcba9876543210fedcba9876543210fedcba9876543210",
	}

	nowMs := int64(1_700_000_000_000)
	ts := strconv.FormatInt(nowMs, 10)
	body := []byte(`{"type":"session_turn_end","claim":true}`)
	path := "/event?foo=bar"

	mac := hmac.New(sha256.New, []byte(tok.OfficeToken))
	mac.Write([]byte("POST\n" + path + "\n" + ts + "\n"))
	mac.Write(body)
	sig := hex.EncodeToString(mac.Sum(nil))

	if !tok.SignatureValid("POST", path, ts, sig, body, nowMs+5000) {
		t.Fatalf("expected valid signature within window")
	}
	if tok.SignatureValid("POST", path, ts, sig, body, nowMs+SignatureWindowMs+1) {
		t.Fatalf("expected expired signature to fail")
	}
	if tok.SignatureValid("POST", path, ts, sig, []byte(`{"tampered":true}`), nowMs) {
		t.Fatalf("expected tampered body to fail")
	}

	// Verify PromptProof matches Node/Python exact formula:
	// HMAC-SHA256(token, "office-prompt\n" + nonce + "\n" + id + "\n" + text)
	gotPrompt := tok.PromptProof("nonce123", "id456", "hello world")
	wantMac := hmac.New(sha256.New, []byte(tok.OfficeToken))
	wantMac.Write([]byte("office-prompt\nnonce123\nid456\nhello world"))
	wantPrompt := hex.EncodeToString(wantMac.Sum(nil))
	if gotPrompt != wantPrompt {
		t.Fatalf("PromptProof = %s, want %s", gotPrompt, wantPrompt)
	}

	// Verify OfficeProof and PermissionProof
	if len(tok.OfficeProof("chal")) != 64 || len(tok.PermissionProof("n", "p", "allow")) != 64 {
		t.Fatalf("unexpected proof length")
	}
}

func TestRotateToken(t *testing.T) {
	home := t.TempDir()
	if _, err := LoadOrInit(home); err != nil {
		t.Fatal(err)
	}

	// Without force, refuses while server is running.
	if running, err := rotateTokenWithCheck(home, 3334, false, func() bool { return true }); !running || err == nil {
		t.Fatalf("expected RotateToken to refuse while server running, got running=%v err=%v", running, err)
	}
	if _, err := os.Stat(filepath.Join(home, AuthTokenFile)); err != nil {
		t.Fatalf("auth-token should still exist: %v", err)
	}

	// With force, deletes token even while running.
	if running, err := rotateTokenWithCheck(home, 3334, true, func() bool { return true }); !running || err != nil {
		t.Fatalf("expected forced RotateToken to succeed, got running=%v err=%v", running, err)
	}
	if _, err := os.Stat(filepath.Join(home, AuthTokenFile)); !os.IsNotExist(err) {
		t.Fatalf("auth-token should have been deleted")
	}
}

func TestPromptClaimProofBindsInterruptFlagAndSession(t *testing.T) {
	const key = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	const nonce = "00112233445566778899aabbccddeeff"
	proof := PromptClaimProofWithKey(key, nonce, "claude-session", "", "", true)
	if !VerifyPromptClaimProof(key, nonce, "claude-session", "", "", true, proof) {
		t.Fatal("valid interrupt proof was rejected")
	}
	if VerifyPromptClaimProof(key, nonce, "claude-session", "", "", false, proof) {
		t.Fatal("proof accepted after interrupt flag was changed")
	}
	if VerifyPromptClaimProof(key, nonce, "other-session", "", "", true, proof) {
		t.Fatal("proof accepted after session id was changed")
	}
}
