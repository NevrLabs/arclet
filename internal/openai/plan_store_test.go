package openai

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestPlanStoreRestrictiveUmask(t *testing.T) {
	home := t.TempDir()
	if err := os.Chmod(home, 0700); err != nil {
		t.Fatal(err)
	}
	use := func(*planStore) error { return nil }
	err := func() error {
		defer unix.Umask(unix.Umask(0777))
		return withPlanStore(home, use)
	}()
	if err != nil {
		t.Fatal("restrictive umask prevented creation of a usable private store")
	}
	if err := withPlanStore(home, use); err != nil {
		t.Fatal("store created under restrictive umask could not be reopened")
	}
	for _, leaf := range []string{planLockName, planRecordName} {
		info, err := os.Lstat(filepath.Join(home, leaf))
		if err != nil || info.Mode() != 0600 {
			t.Fatal("new store leaf did not have exact private mode")
		}
	}
}

func TestPlanStoreRefusesCorruptRecord(t *testing.T) {
	home := t.TempDir()
	if err := os.Chmod(home, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, planRecordName)
	raw := []byte(`{"version":1,`)
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err := withPlanStore(home, func(*planStore) error {
		t.Error("corrupt record reached the callback")
		return nil
	}); !errors.Is(err, errPlanStore) {
		t.Fatal("corrupt record did not yield a storage refusal")
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, raw) {
		t.Fatal("corrupt record was overwritten or removed")
	}
}

func TestPlanStore(t *testing.T) {
	home := t.TempDir()
	if err := os.Chmod(home, 0700); err != nil {
		t.Fatal(err)
	}
	until := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	first := planGrant{subject: "fixture-subject", access: "fixture-access", refresh: "fixture-refresh", expires: until}
	var host string
	err := withPlanStore(home, func(s *planStore) error {
		host = s.record.HostID
		if host == "" || s.record.ClientID != "" || s.record.Access != "" {
			t.Fatal("new home did not persist an unregistered host identity")
		}
		if err := withPlanStore(home, func(*planStore) error {
			t.Error("competing holder entered before lock release")
			return nil
		}); !errors.Is(err, errPlanStoreBusy) {
			t.Fatal("competing holder did not receive busy")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := withPlanStore(home, func(s *planStore) error {
		if s.record.HostID != host || s.record.ClientID != "" {
			t.Fatal("host identity did not persist before first registration")
		}
		return s.saveGrant("oaiapp_fixture", first)
	}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, "chatgpt-plan.json")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	old, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	oldInfo, err := old.Stat()
	if err != nil || oldInfo.Mode() != 0600 {
		t.Fatal("credential record is not private")
	}
	next := first
	next.access, next.refresh, next.expires = "fixture-new-access", "fixture-new-refresh", until.Add(time.Hour)
	err = withPlanStore(home, func(s *planStore) error {
		if s.record.HostID != host || s.record.ClientID != "oaiapp_fixture" || s.record.Subject != first.subject || s.record.Access != first.access || s.record.Refresh != first.refresh || !s.record.Expires.Equal(first.expires) {
			t.Fatal("restart did not reopen the exact registration")
		}
		if err := s.saveGrant("oaiapp_other", next); !errors.Is(err, errPlanStoreIdentity) {
			t.Fatal("different issued client was not refused")
		}
		wrong := next
		wrong.subject = "fixture-other-subject"
		if err := s.saveGrant("oaiapp_fixture", wrong); !errors.Is(err, errPlanStoreIdentity) {
			t.Fatal("different subject was not refused")
		}
		after, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(before, after) {
			t.Fatal("refused identity change modified the record")
		}
		return s.saveGrant("oaiapp_fixture", next)
	})
	if err != nil {
		t.Fatal(err)
	}
	newInfo, err := os.Stat(path)
	if err != nil || newInfo.Mode() != 0600 || os.SameFile(oldInfo, newInfo) {
		t.Fatal("credential update did not atomically replace the file")
	}
	if err := withPlanStore(home, func(s *planStore) error {
		if s.record.HostID != host || s.record.Subject != first.subject || s.record.Access != next.access || s.record.Refresh != next.refresh || !s.record.Expires.Equal(next.expires) {
			t.Fatal("replacement was incomplete")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPlanStoreRefusesUnsafeFiles(t *testing.T) {
	for _, leaf := range []string{"chatgpt-plan.lock", "chatgpt-plan.json"} {
		for _, kind := range []string{"symlink", "public", "directory", "hardlink"} {
			t.Run(leaf+"/"+kind, func(t *testing.T) {
				home := t.TempDir()
				if err := os.Chmod(home, 0700); err != nil {
					t.Fatal(err)
				}
				target := filepath.Join(t.TempDir(), "target")
				if err := os.WriteFile(target, nil, 0600); err != nil {
					t.Fatal(err)
				}
				path := filepath.Join(home, leaf)
				var err error
				switch kind {
				case "symlink":
					err = os.Symlink(target, path)
				case "public":
					err = os.WriteFile(path, nil, 0644)
				case "directory":
					err = os.Mkdir(path, 0700)
				case "hardlink":
					err = os.Link(target, path)
				}
				if err != nil {
					t.Fatal(err)
				}
				if err := withPlanStore(home, func(*planStore) error {
					t.Error("unsafe file admitted into credential storage")
					return nil
				}); !errors.Is(err, errPlanStore) {
					t.Fatal("unsafe file did not yield a storage refusal")
				}
				if got, err := os.ReadFile(target); err != nil || len(got) != 0 {
					t.Fatal("unsafe file target was modified")
				}
			})
		}
	}
}
