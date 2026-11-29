package openai

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

const (
	planRecordName = "chatgpt-plan.json"
	planLockName   = "chatgpt-plan.lock"
	planStoreLimit = 2 * planReplySize
)

var (
	errPlanStore         = errors.New("openai: ChatGPT credential storage unavailable")
	errPlanStoreBusy     = errors.New("openai: ChatGPT credential storage is busy")
	errPlanStoreIdentity = errors.New("openai: ChatGPT credentials do not match the saved registration")
)

type planRecord struct {
	Version        int       `json:"version"`
	HostID         string    `json:"host_id"`
	ClientID       string    `json:"client_id,omitempty"`
	Subject        string    `json:"subject,omitempty"`
	Access         string    `json:"access_token,omitempty"`
	Refresh        string    `json:"refresh_token,omitempty"`
	Expires        time.Time `json:"expires"`
	RenewalPending bool      `json:"renewal_pending,omitempty"`
}

// A planStore is usable only inside withPlanStore, while its lock is held.
type planStore struct {
	dir    *os.File
	record planRecord
}

// withPlanStore serializes read, authorization, and replacement among
// cooperating processes. It never starts the gateway or opens the network.
func withPlanStore(home string, use func(*planStore) error) error {
	if !filepath.IsAbs(home) {
		return errPlanStore
	}
	dir, err := os.OpenFile(filepath.Clean(home), os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return errPlanStore
	}
	defer dir.Close()
	var stat unix.Stat_t
	if err := unix.Fstat(int(dir.Fd()), &stat); err != nil || stat.Mode != unix.S_IFDIR|0700 || stat.Uid != uint32(os.Geteuid()) {
		return errPlanStore
	}
	s := planStore{dir: dir}
	lock, err := s.openPrivate(planLockName, unix.O_RDWR|unix.O_CREAT|unix.O_EXCL)
	if errors.Is(err, unix.EEXIST) {
		lock, err = s.openPrivate(planLockName, unix.O_RDWR)
	}
	if err != nil {
		return errPlanStore
	}
	defer lock.Close()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		if errors.Is(err, unix.EWOULDBLOCK) {
			return errPlanStoreBusy
		}
		return errPlanStore
	}
	if err := s.load(); err != nil {
		return err
	}
	return use(&s)
}

func (s *planStore) openPrivate(name string, flags int) (*os.File, error) {
	fd, err := unix.Openat(int(s.dir.Fd()), name, flags|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_NOCTTY, 0600)
	if err != nil {
		return nil, err
	}
	// Only exclusive creation proves that we may change or remove this leaf.
	created := flags&(unix.O_CREAT|unix.O_EXCL) == unix.O_CREAT|unix.O_EXCL
	var stat unix.Stat_t
	if (created && unix.Fchmod(fd, 0600) != nil) || unix.Fstat(fd, &stat) != nil || stat.Mode != unix.S_IFREG|0600 || stat.Uid != uint32(os.Geteuid()) || stat.Nlink != 1 {
		if created {
			_ = unix.Unlinkat(int(s.dir.Fd()), name, 0)
		}
		_ = unix.Close(fd)
		return nil, errPlanStore
	}
	return os.NewFile(uintptr(fd), name), nil
}

func (s *planStore) load() error {
	f, err := s.openPrivate(planRecordName, unix.O_RDONLY)
	if errors.Is(err, unix.ENOENT) {
		return s.replace(planRecord{Version: 1, HostID: rand.Text()})
	}
	if err != nil {
		return errPlanStore
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, planStoreLimit+1))
	if err != nil || len(raw) > planStoreLimit || !utf8.Valid(raw) || json.Unmarshal(raw, &s.record) != nil || !s.record.valid() {
		return errPlanStore
	}
	// A prior replacement may have become visible before its directory sync.
	if s.dir.Sync() != nil {
		return errPlanStore
	}
	return nil
}

func (r planRecord) valid() bool {
	if r.Version != 1 || !validPlanToken(r.HostID) || len(r.HostID) > 128 {
		return false
	}
	empty := r.Access == "" && r.Refresh == "" && r.Expires.IsZero()
	if r.ClientID == "" {
		return !r.RenewalPending && r.Subject == "" && empty
	}
	if !validPlanClientID(r.ClientID) || strings.TrimSpace(r.Subject) == "" || strings.ContainsRune(r.Subject, 0) {
		return false
	}
	if r.RenewalPending {
		return empty
	}
	return validPlanToken(r.Access) && validPlanToken(r.Refresh) && !r.Expires.IsZero()
}

func (s *planStore) saveGrant(clientID string, grant planGrant) error {
	if s.record.ClientID != "" && (s.record.ClientID != clientID || s.record.Subject != grant.subject) {
		return errPlanStoreIdentity
	}
	if !validPlanClientID(clientID) || !grant.expires.After(time.Now()) {
		return errPlanStore
	}
	next := s.record
	next.ClientID, next.Subject = clientID, grant.subject
	next.Access, next.Refresh, next.Expires = grant.access, grant.refresh, grant.expires.UTC()
	next.RenewalPending = false
	return s.replace(next)
}

func (s *planStore) replace(next planRecord) error {
	if !next.valid() {
		return errPlanStore
	}
	raw, err := json.Marshal(next)
	if err != nil || len(raw) > planStoreLimit {
		return errPlanStore
	}
	defer clear(raw)
	dir := int(s.dir.Fd())
	tmp := ".chatgpt-plan-" + rand.Text()
	f, err := s.openPrivate(tmp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL)
	if err != nil {
		return errPlanStore
	}
	defer unix.Unlinkat(dir, tmp, 0)
	defer f.Close()
	if _, err := f.Write(raw); err != nil || f.Sync() != nil || f.Close() != nil {
		return errPlanStore
	}
	if unix.Renameat(dir, tmp, dir, planRecordName) != nil || s.dir.Sync() != nil {
		return errPlanStore
	}
	s.record = next
	return nil
}
