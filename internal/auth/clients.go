package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	ClientsFile      = "clients.json"
	ClientConfigFile = "client.json"

	PairingTTL         = 5 * time.Minute
	MaxPairingAttempts = 5
	PairingCodeBytes   = 6 // 48 bits >= 40 bits
	ClientKeyBytes     = 32
)

var (
	ClientNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,31}$`)

	ErrBadClientName    = errors.New("invalid client name")
	ErrClientExists     = errors.New("client already exists")
	ErrBadPairingCode   = errors.New("invalid or expired pairing code")
	ErrPairingExhausted = errors.New("pairing code burned after too many failed attempts")
)

// ClientRecord stores one paired remote/local user client on the server.
type ClientRecord struct {
	Name      string `json:"name"`
	Key       string `json:"key"`
	CreatedAt int64  `json:"createdAt"`
}

// ClientPublicInfo is the safe public view of a paired client (never includes the secret key).
type ClientPublicInfo struct {
	Name      string `json:"name"`
	CreatedAt int64  `json:"createdAt"`
}

// ClientConfig is stored in <AGENT_OFFICE_HOME>/client.json (0600) on the client account.
type ClientConfig struct {
	Name string `json:"name"`
	URL  string `json:"url"`
	Key  string `json:"key"`
}

// PairingRecord tracks a one-time pairing code issued by `agent-office pair`.
type PairingRecord struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Code      string `json:"code,omitempty"`
	ExpiresAt int64  `json:"expiresAt"`
	Attempts  int    `json:"attempts"`
	Status    string `json:"status"` // "pending" | "joined" | "expired"
}

// ClientRepository persists paired clients. Pairing codes remain in memory.
type ClientRepository interface {
	GetClient(name string) (ClientRecord, bool, error)
	ListClients() ([]ClientRecord, error)
	PutClient(record ClientRecord) error
	DeleteClient(name string) error
}

// ClientStore manages paired clients in the configured repository and active
// one-time pairing codes.
type ClientStore struct {
	mu       sync.Mutex
	repo     ClientRepository
	now      func() time.Time
	pairings map[string]*pairingEntry
	waiters  map[string][]chan struct{}
}

type pairingEntry struct {
	rec PairingRecord
}

// NewClientStore requires persistent storage. It never loads or writes the
// legacy clients.json file.
func NewClientStore(repo ClientRepository) (*ClientStore, error) {
	if repo == nil {
		return nil, errors.New("client store unavailable")
	}
	return &ClientStore{
		repo:     repo,
		now:      time.Now,
		pairings: make(map[string]*pairingEntry),
		waiters:  make(map[string][]chan struct{}),
	}, nil
}

// SetNow overrides the clock for tests.
func (s *ClientStore) SetNow(fn func() time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if fn != nil {
		s.now = fn
	} else {
		s.now = time.Now
	}
}

// CreatePairing issues a new one-time pairing code (48 bits from crypto/rand, valid 5m) for client name.
func (s *ClientStore) CreatePairing(name string) (PairingRecord, error) {
	name = strings.TrimSpace(name)
	if !ClientNamePattern.MatchString(name) {
		return PairingRecord{}, ErrBadClientName
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.prunePairingsLocked()

	if _, exists, err := s.repo.GetClient(name); err != nil {
		return PairingRecord{}, err
	} else if exists {
		return PairingRecord{}, ErrClientExists
	}

	id, err := RandomHex(12)
	if err != nil {
		return PairingRecord{}, err
	}
	code, err := RandomHex(PairingCodeBytes)
	if err != nil {
		return PairingRecord{}, err
	}
	rec := PairingRecord{
		ID:        id,
		Name:      name,
		Code:      code,
		ExpiresAt: s.now().Add(PairingTTL).UnixMilli(),
		Status:    "pending",
	}
	s.pairings[id] = &pairingEntry{rec: rec}
	return rec, nil
}

// Join verifies code in constant time, burns it after 5 failed attempts, and mints a 32-byte client key.
func (s *ClientStore) Join(code string, forbiddenKeys ...string) (ClientRecord, error) {
	code = strings.ToLower(strings.TrimSpace(code))

	s.mu.Lock()
	defer s.mu.Unlock()
	s.prunePairingsLocked()

	if code == "" {
		return ClientRecord{}, ErrBadPairingCode
	}

	var matched *pairingEntry
	var pendingIDs []string
	for id, p := range s.pairings {
		if p.rec.Status != "pending" {
			continue
		}
		pendingIDs = append(pendingIDs, id)
		if ConstantTimeEqual(code, p.rec.Code) {
			matched = p
		}
	}

	if matched == nil {
		// Increment attempt counters on all pending pairings and burn any reaching MaxPairingAttempts.
		burned := false
		for _, id := range pendingIDs {
			p := s.pairings[id]
			p.rec.Attempts++
			if p.rec.Attempts >= MaxPairingAttempts {
				p.rec.Status = "expired"
				p.rec.Code = ""
				s.notifyWaitersLocked(id)
				burned = true
			}
		}
		if burned {
			return ClientRecord{}, ErrPairingExhausted
		}
		return ClientRecord{}, ErrBadPairingCode
	}

	if _, exists, err := s.repo.GetClient(matched.rec.Name); err != nil {
		return ClientRecord{}, err
	} else if exists {
		return ClientRecord{}, ErrClientExists
	}

	key, err := s.mintUniqueKeyLocked(forbiddenKeys...)
	if err != nil {
		return ClientRecord{}, err
	}

	rec := ClientRecord{
		Name:      matched.rec.Name,
		Key:       key,
		CreatedAt: s.now().UnixMilli(),
	}
	if err := s.repo.PutClient(rec); err != nil {
		return ClientRecord{}, err
	}

	matched.rec.Status = "joined"
	matched.rec.Code = ""
	s.notifyWaitersLocked(matched.rec.ID)
	return rec, nil
}

func (s *ClientStore) mintUniqueKeyLocked(forbiddenKeys ...string) (string, error) {
	clients, err := s.repo.ListClients()
	if err != nil {
		return "", err
	}
	for {
		key, err := RandomHex(ClientKeyBytes)
		if err != nil {
			return "", err
		}
		collision := false
		for _, fk := range forbiddenKeys {
			if fk != "" && ConstantTimeEqual(key, fk) {
				collision = true
				break
			}
		}
		if !collision {
			for _, c := range clients {
				if ConstantTimeEqual(key, c.Key) {
					collision = true
					break
				}
			}
		}
		if !collision {
			return key, nil
		}
	}
}

// GetPairing returns the current pairing status (without the secret code).
func (s *ClientStore) GetPairing(id string) (PairingRecord, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prunePairingsLocked()
	p, ok := s.pairings[id]
	if !ok {
		return PairingRecord{}, false
	}
	rec := p.rec
	rec.Code = ""
	return rec, true
}

// WaitPairing waits up to waitDur for pairing id to finish ("joined" or "expired").
func (s *ClientStore) WaitPairing(ctx context.Context, id string, waitDur time.Duration) (PairingRecord, bool) {
	s.mu.Lock()
	s.prunePairingsLocked()
	p, ok := s.pairings[id]
	if !ok {
		s.mu.Unlock()
		return PairingRecord{}, false
	}
	if p.rec.Status != "pending" || waitDur <= 0 {
		rec := p.rec
		rec.Code = ""
		s.mu.Unlock()
		return rec, true
	}
	ch := make(chan struct{})
	s.waiters[id] = append(s.waiters[id], ch)
	s.mu.Unlock()

	timer := time.NewTimer(waitDur)
	defer timer.Stop()
	select {
	case <-ch:
	case <-timer.C:
	case <-ctx.Done():
	}
	return s.GetPairing(id)
}

func (s *ClientStore) notifyWaitersLocked(id string) {
	for _, ch := range s.waiters[id] {
		close(ch)
	}
	delete(s.waiters, id)
}

func (s *ClientStore) prunePairingsLocked() {
	nowMs := s.now().UnixMilli()
	for id, p := range s.pairings {
		if p.rec.Status == "pending" && nowMs >= p.rec.ExpiresAt {
			p.rec.Status = "expired"
			p.rec.Code = ""
			s.notifyWaitersLocked(id)
		}
	}
}

// List returns public metadata for all paired clients.
func (s *ClientStore) List() ([]ClientPublicInfo, error) {
	clients, err := s.repo.ListClients()
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]ClientPublicInfo, 0, len(clients))
	for _, c := range clients {
		out = append(out, ClientPublicInfo{
			Name:      c.Name,
			CreatedAt: c.CreatedAt,
		})
	}
	return out, nil
}

// Revoke removes a paired client from persistent storage.
func (s *ClientStore) Revoke(name string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists, err := s.repo.GetClient(name); err != nil {
		return false, err
	} else if !exists {
		return false, nil
	}
	if err := s.repo.DeleteClient(name); err != nil {
		return false, err
	}
	return true, nil
}

// MatchKey checks whether key matches any paired client in constant time.
func (s *ClientStore) MatchKey(key string) (ClientRecord, bool) {
	if s == nil || !tokenPattern.MatchString(key) {
		return ClientRecord{}, false
	}
	clients, err := s.repo.ListClients()
	if err != nil {
		return ClientRecord{}, false
	}

	var found ClientRecord
	matched := false
	for _, c := range clients {
		if ConstantTimeEqual(key, c.Key) {
			found = c
			matched = true
		}
	}
	return found, matched
}

// AuthedClient checks Bearer token or HMAC request signature against paired clients.
func (s *ClientStore) AuthedClient(r *http.Request, rawBody []byte, nowMs int64) (ClientRecord, bool) {
	if s == nil {
		return ClientRecord{}, false
	}
	if bearer := BearerToken(r); bearer != "" {
		if c, ok := s.MatchKey(bearer); ok {
			return c, true
		}
	}
	ts := r.Header.Get("X-Office-Timestamp")
	sig := r.Header.Get("X-Office-Signature")
	if ts == "" || sig == "" {
		return ClientRecord{}, false
	}
	rawPath := r.RequestURI
	if rawPath == "" {
		rawPath = r.URL.RequestURI()
	}

	clients, err := s.repo.ListClients()
	if err != nil {
		return ClientRecord{}, false
	}

	var found ClientRecord
	matched := false
	for _, c := range clients {
		if SignatureValidWithKey(c.Key, r.Method, rawPath, ts, sig, rawBody, nowMs) {
			found = c
			matched = true
		}
	}
	return found, matched
}

// IsLoopbackURL reports whether rawURL is an http:// URL targeting localhost/127.0.0.1/::1.
func IsLoopbackURL(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Scheme != "http" || u.Host == "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "127.0.0.1" || host == "localhost" || host == "::1"
}

// LoadClientConfig reads <homeDir>/client.json with 0600 and O_NOFOLLOW checks.
// Returns (cfg, exists, err). If the file exists but is invalid/insecure/non-loopback, returns (nil, true, err).
func LoadClientConfig(homeDir string) (*ClientConfig, bool, error) {
	path := filepath.Join(homeDir, ClientConfigFile)
	raw, err := readPrivateFileNoFollow(path, 64*1024)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, true, err
	}
	var cfg ClientConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, true, fmt.Errorf("client.json: %w", err)
	}
	if !ClientNamePattern.MatchString(cfg.Name) {
		return nil, true, errors.New("client.json: invalid client name")
	}
	if !IsLoopbackURL(cfg.URL) {
		return nil, true, errors.New("client.json: URL must be loopback http")
	}
	if !tokenPattern.MatchString(cfg.Key) {
		return nil, true, errors.New("client.json: invalid key")
	}
	cfg.URL = strings.TrimRight(cfg.URL, "/")
	return &cfg, true, nil
}

// WriteClientConfig atomically writes <homeDir>/client.json with 0600 permissions.
func WriteClientConfig(homeDir string, cfg ClientConfig) error {
	if !ClientNamePattern.MatchString(cfg.Name) {
		return ErrBadClientName
	}
	if !IsLoopbackURL(cfg.URL) {
		return errors.New("URL must be loopback http")
	}
	if !tokenPattern.MatchString(cfg.Key) {
		return errors.New("invalid client key")
	}
	cfg.URL = strings.TrimRight(cfg.URL, "/")
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return writePrivateFileAtomic(filepath.Join(homeDir, ClientConfigFile), data)
}

func writePrivateFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := EnsureDirPrivate(dir); err != nil {
		return err
	}
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s is a symlink", path)
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return err
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(tmpName, 0o600); err != nil {
			cleanup()
			return err
		}
	}
	if err := os.Rename(tmpName, path); err != nil {
		cleanup()
		return err
	}
	return nil
}

func readPrivateFileNoFollow(path string, maxBytes int64) ([]byte, error) {
	flags := os.O_RDONLY
	if runtime.GOOS != "windows" {
		flags |= syscall.O_NOFOLLOW
	}
	f, err := os.OpenFile(path, flags, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	if runtime.GOOS != "windows" {
		if info.Mode().Perm()&0o077 != 0 {
			return nil, fmt.Errorf("insecure file permissions %o", info.Mode().Perm())
		}
		if sys, ok := info.Sys().(*syscall.Stat_t); ok && int(sys.Uid) != os.Getuid() {
			return nil, errors.New("untrusted file owner")
		}
	}
	return ioReadLimit(f, maxBytes)
}

func ioReadLimit(f *os.File, maxBytes int64) ([]byte, error) {
	buf := make([]byte, maxBytes+1)
	n := 0
	for n < len(buf) {
		m, err := f.Read(buf[n:])
		n += m
		if err != nil {
			break
		}
	}
	if int64(n) > maxBytes {
		return nil, errors.New("file too large")
	}
	return buf[:n], nil
}
