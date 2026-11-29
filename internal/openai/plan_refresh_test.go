package openai

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

const planRotatedReply = `{"access_token":"new-access","refresh_token":"new-refresh","token_type":"Bearer","scope":"offline_access resource.invoke chatgpt.tokens.use.direct","expires_in":3600}`

func TestPlanRefresh(t *testing.T) {
	for _, mode := range []string{"rotate", "crash", "refused", "same_refresh", "missing_scope", "redirect"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
			defer cancel()
			home := t.TempDir()
			if err := os.Chmod(home, 0700); err != nil {
				t.Fatal(err)
			}
			var hostID string
			if err := withPlanStore(home, func(s *planStore) error {
				r := s.record
				hostID = r.HostID
				r.ClientID, r.Subject = "oaiapp_fixture", "fixture-subject"
				r.Access, r.Refresh, r.Expires = "old-access", "old-refresh", time.Now().Add(-time.Minute).UTC()
				return s.replace(r)
			}); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(home, planRecordName)
			var posts, redirects atomic.Int32
			entered := make(chan struct{}, 1)
			release := make(chan struct{})
			peer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/redirect-sink" {
					redirects.Add(1)
					return
				}
				if posts.Add(1) != 1 {
					t.Error("refresh was sent again")
					http.Error(w, "unexpected", http.StatusBadRequest)
					return
				}
				if r.Method != http.MethodPost || r.URL.Path != "/api/accounts/oauth/token" || r.URL.RawQuery != "" ||
					r.Header.Get("Authorization") != "" || r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" ||
					r.ParseForm() != nil || !reflect.DeepEqual(r.PostForm, url.Values{
					"grant_type": {"refresh_token"}, "client_id": {"oaiapp_fixture"}, "refresh_token": {"old-refresh"}, "resource": {planResource},
				}) {
					t.Error("refresh did not send the documented request")
				}
				raw, err := os.ReadFile(path)
				if err != nil || !bytes.Contains(raw, []byte(`"renewal_pending":true`)) || bytes.Contains(raw, []byte("old-access")) || bytes.Contains(raw, []byte("old-refresh")) {
					t.Error("tokenless pending record was not visible before POST")
				}
				entered <- struct{}{}
				select {
				case <-release:
				case <-r.Context().Done():
					return
				case <-ctx.Done():
					return
				}
				switch mode {
				case "refused":
					http.Error(w, "diagnostic-fixture", http.StatusBadRequest)
				case "same_refresh":
					_, _ = io.WriteString(w, strings.Replace(planRotatedReply, "new-refresh", "old-refresh", 1))
				case "missing_scope":
					_, _ = io.WriteString(w, strings.Replace(planRotatedReply, "chatgpt.tokens.use.direct", "chatgpt.tokens.use.direct.extra", 1))
				case "redirect":
					http.Redirect(w, r, "/redirect-sink", http.StatusFound)
				default:
					_, _ = io.WriteString(w, planRotatedReply)
				}
			}))
			defer peer.Close()
			cert := filepath.Join(t.TempDir(), "peer.der")
			if err := os.WriteFile(cert, peer.Certificate().Raw, 0600); err != nil {
				t.Fatal(err)
			}
			child := func(want string) *exec.Cmd {
				return exec.CommandContext(ctx, os.Args[0], "-test.run=^TestPlanRefreshChild$", "--", home, strings.TrimPrefix(peer.URL, "https://"), cert, want)
			}
			want := "new"
			if mode != "rotate" && mode != "crash" {
				want = "pending"
			}
			first := child(want)
			if err := first.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if first.ProcessState == nil {
					_ = first.Process.Kill()
					_ = first.Wait()
				}
			}()
			select {
			case <-entered:
			case <-ctx.Done():
				t.Fatal("first process never reached the refresh peer")
			}
			if err := child("busy").Run(); err != nil {
				t.Fatal("competing process did not observe the busy lock")
			}
			if mode == "crash" {
				if err := first.Process.Kill(); err != nil {
					t.Fatal(err)
				}
				var exit *exec.ExitError
				if err := first.Wait(); !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
					t.Fatal("refresh writer did not exit from SIGKILL")
				}
				want = "pending"
			} else {
				close(release)
				if err := first.Wait(); err != nil {
					t.Fatal("refresh writer returned the wrong outcome")
				}
			}
			if err := child(want).Run(); err != nil || posts.Load() != 1 || redirects.Load() != 0 {
				t.Fatal("restart did not use the committed outcome without a second POST")
			}
			if err := withPlanStore(home, func(s *planStore) error {
				if want == "new" && (s.record.Access != "new-access" || s.record.Refresh != "new-refresh" || s.record.RenewalPending || !s.record.Expires.After(time.Now())) {
					t.Fatal("refresh did not persist the complete rotated grant")
				}
				if want == "pending" && (!s.record.RenewalPending || s.record.Access != "" || s.record.Refresh != "" || !s.record.Expires.IsZero()) {
					t.Fatal("failed renewal did not retain a tokenless pending record")
				}
				if s.record.HostID != hostID || s.record.Subject != "fixture-subject" || s.record.ClientID != "oaiapp_fixture" {
					t.Fatal("refresh altered the saved registration")
				}
				if want == "pending" {
					grant := planGrant{subject: "other-subject", access: "reauth-access", refresh: "reauth-refresh", expires: time.Now().Add(time.Hour)}
					if err := s.saveGrant(s.record.ClientID, grant); !errors.Is(err, errPlanStoreIdentity) {
						t.Fatal("pending refresh permitted a different account")
					}
					grant.subject = s.record.Subject
					if err := s.saveGrant(s.record.ClientID, grant); err != nil {
						return err
					}
					if s.record.RenewalPending || s.record.Access != grant.access || s.record.Refresh != grant.refresh {
						t.Fatal("same-account reauthorization did not clear the pending marker")
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestPlanRefreshChild(t *testing.T) {
	if len(os.Args) != 7 || os.Args[2] != "--" {
		return
	}
	home, host, cert, want := os.Args[3], os.Args[4], os.Args[5], os.Args[6]
	raw, err := os.ReadFile(cert)
	if err != nil {
		t.Fatal("missing TLS fixture certificate")
	}
	leaf, err := x509.ParseCertificate(raw)
	if err != nil {
		t.Fatal("invalid TLS fixture certificate")
	}
	roots := x509.NewCertPool()
	roots.AddCert(leaf)
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots}}
	defer transport.CloseIdleConnections()
	var access string
	err = withPlanStore(home, func(s *planStore) error {
		var err error
		access, err = s.planAccess(t.Context(), planFixtureTransport{host: host, next: transport})
		return err
	})
	switch want {
	case "new":
		if err == nil && access == "new-access" {
			return
		}
	case "busy":
		if errors.Is(err, errPlanStoreBusy) && access == "" {
			return
		}
	case "pending":
		if errors.Is(err, errPlanReauthorize) && access == "" {
			return
		}
	}
	t.Fatal("refresh subprocess did not return the expected result")
}
