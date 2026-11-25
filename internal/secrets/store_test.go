package secrets

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"
	"time"

	"golang.org/x/crypto/chacha20poly1305"
)

func TestReadToken(t *testing.T) {
	max := strings.Repeat("a", 4096)
	for _, tc := range []struct{ name, input, want string }{
		{"raw", "abc!~", "abc!~"},
		{"LF", "abc\n", "abc"},
		{"CRLF", "abc\r\n", "abc"},
		{"max", max, max},
		{"max with CRLF", max + "\r\n", max},
		{"oversize", max + "a", ""},
		{"oversize with CRLF", max + "a\r\n", ""},
		{"empty", "", ""},
		{"empty with CRLF", "\r\n", ""},
		{"second line", "abc\ndef", ""},
		{"extra newline", "abc\r\n\n", ""},
		{"bare CR", "abc\r", ""},
		{"space", "abc ", ""},
		{"tab", "abc\t", ""},
		{"NUL", "abc\x00", ""},
		{"DEL", "abc\x7f", ""},
		{"non ASCII", "abcé", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ReadToken(iotest.OneByteReader(strings.NewReader(tc.input)))
			if tc.want == "" {
				if err == nil || got != nil {
					t.Fatal("invalid token accepted or returned")
				}
			} else if err != nil || !bytes.Equal(got, []byte(tc.want)) {
				t.Fatal("valid token not returned intact")
			}
		})
	}
	got, err := ReadToken(io.MultiReader(strings.NewReader("fixture"), iotest.ErrReader(io.ErrUnexpectedEOF)))
	if err == nil || got != nil {
		t.Fatal("reader failure accepted a partial token")
	}
	in := strings.NewReader(max + max)
	if got, err := ReadToken(in); err == nil || got != nil || in.Size()-int64(in.Len()) > 4099 {
		t.Fatal("oversize input was accepted or read past the bound")
	}
}

const testOrigin = "https://a.example:443"

func TestSealWireFormat(t *testing.T) {
	origin := testOrigin
	key := make([]byte, 32)
	token := bytes.Repeat([]byte{'a'}, 4096)
	sealed, err := seal(key, "fixture", origin, token)
	if err != nil || len(sealed) != 24+len(token)+16 {
		t.Fatal("max token not sealed with nonce and tag")
	}
	aead, err := chacha20poly1305.NewX(key)
	if err != nil {
		t.Fatal("invalid fixture key")
	}
	plain, err := aead.Open(nil, sealed[:24], sealed[24:], []byte("arclet:provider:v2:fixture\x00"+testOrigin))
	if err != nil || !bytes.Equal(plain, token) {
		t.Fatal("sealed value not compatible with the nonce prefix and exact AAD")
	}
	got, err := unseal(key, "fixture", &origin, sealed)
	if err != nil || got != string(token) {
		t.Fatal("max token failed round trip")
	}
	other, err := seal(key, "fixture", origin, token)
	if err != nil || len(other) != len(sealed) || bytes.Equal(sealed[:24], other[:24]) {
		t.Fatal("seal did not generate a fresh nonce")
	}
	short, err := seal(key, "fixture", origin, []byte("!"))
	if err != nil || len(short) != 24+1+16 {
		t.Fatal("one-byte token failed to seal")
	}
	if got, err := unseal(key, "fixture", &origin, short); err != nil || got != "!" {
		t.Fatal("one-byte token failed round trip")
	}
}

func TestUnsealRejectsInvalidRecords(t *testing.T) {
	origin := testOrigin
	key := make([]byte, 32)
	wrongKey := bytes.Repeat([]byte{1}, 32)
	sealed, err := seal(key, "fixture", origin, []byte("abc"))
	if err != nil {
		t.Fatal("could not seal fixture token")
	}
	otherOrigin := "https://b.example:443"
	for _, binding := range []*string{&otherOrigin, nil} {
		if got, err := unseal(key, "fixture", binding, sealed); err == nil || got != "" {
			t.Fatal("bound envelope accepted a different origin or legacy AAD")
		}
	}
	badNonce, badTag := bytes.Clone(sealed), bytes.Clone(sealed)
	badNonce[0] ^= 1
	badTag[len(badTag)-1] ^= 1
	aead, err := chacha20poly1305.NewX(key)
	if err != nil {
		t.Fatal("invalid fixture key")
	}
	nonce := make([]byte, aead.NonceSize())
	makeRecord := func(plain []byte) []byte {
		nonce[0]++
		return aead.Seal(bytes.Clone(nonce), nonce, plain, []byte("arclet:provider:v2:fixture\x00"+testOrigin))
	}
	for _, tc := range []struct {
		test, name string
		key, data  []byte
	}{
		{"wrong name", "other", key, sealed},
		{"wrong key", "fixture", wrongKey, sealed},
		{"short key", "fixture", key[:31], sealed},
		{"tampered nonce", "fixture", key, badNonce},
		{"tampered tag", "fixture", key, badTag},
		{"missing bytes", "fixture", key, nil},
		{"truncated tag", "fixture", key, sealed[:len(sealed)-1]},
		{"authenticated empty", "fixture", key, makeRecord(nil)},
		{"authenticated oversize", "fixture", key, makeRecord(bytes.Repeat([]byte{'a'}, 4097))},
		{"authenticated space", "fixture", key, makeRecord([]byte("abc def"))},
	} {
		t.Run(tc.test, func(t *testing.T) {
			if got, err := unseal(tc.key, tc.name, &origin, tc.data); err == nil || got != "" {
				t.Fatal("invalid record accepted or plaintext returned")
			}
		})
	}
	for _, token := range [][]byte{nil, []byte("abc\n"), bytes.Repeat([]byte{'a'}, 4097)} {
		if got, err := seal(key, "fixture", origin, token); err == nil || got != nil {
			t.Fatal("invalid input was sealed")
		}
	}
	if got, err := seal(key[:31], "fixture", origin, []byte("abc")); err == nil || got != nil {
		t.Fatal("invalid key accepted")
	}
}

func TestInitKeyDoesNotOverwrite(t *testing.T) {
	home := t.TempDir()
	start := make(chan struct{})
	results := make(chan error, 8)
	for range cap(results) {
		go func() {
			<-start
			results <- InitKey(home)
		}()
	}
	close(start)
	for range cap(results) {
		if err := <-results; err != nil {
			t.Fatalf("key initialization: %v", err)
		}
	}
	first, err := ReadKey(home)
	if err != nil || len(first) != 32 {
		t.Fatal("initialized key is unreadable")
	}
	if err := InitKey(home); err != nil {
		t.Fatalf("repeat initialization: %v", err)
	}
	again, err := ReadKey(home)
	if err != nil || !bytes.Equal(first, again) {
		t.Fatal("repeat initialization replaced the key")
	}
	entries, err := os.ReadDir(filepath.Join(home, "keys"))
	if err != nil || len(entries) != 1 || entries[0].Name() != "secret.key" {
		t.Fatal("initialization left temporary key material")
	}
}

func TestInitKeyRetriesDirectorySync(t *testing.T) {
	for _, failAt := range []string{"keys", "home"} {
		t.Run(failAt, func(t *testing.T) {
			home := t.TempDir()
			dir := filepath.Join(home, keyDirName)
			want := []string{dir, home}
			if failAt == "keys" {
				want = want[:1]
			}
			path := filepath.Join(dir, keyFileName)
			var first os.FileInfo
			var synced []string
			if err := initKey(home, func(syncPath string) error {
				synced = append(synced, syncPath)
				if len(synced) == 1 {
					var err error
					first, err = os.Stat(path)
					if err != nil {
						t.Fatal("directory sync started before the key was published")
					}
				}
				if syncPath == want[len(want)-1] {
					return io.ErrUnexpectedEOF
				}
				return nil
			}); err != errInitKey || !slices.Equal(synced, want) {
				t.Fatal("initialization did not stop with the fixed error at the directory sync failure")
			}
			preserved, err := os.Stat(path)
			if err != nil || !os.SameFile(first, preserved) {
				t.Fatal("sync failure did not preserve the published key")
			}
			synced = nil
			if err := initKey(home, func(path string) error {
				synced = append(synced, path)
				return nil
			}); err != nil || !slices.Equal(synced, []string{dir, home}) {
				t.Fatal("retry did not sync both directories in order")
			}
			again, err := os.Stat(path)
			if err != nil || !os.SameFile(first, again) {
				t.Fatal("retry did not preserve the published key")
			}
		})
	}
}

func TestReadKeyReportsDescriptorExhaustion(t *testing.T) {
	home := t.TempDir()
	if err := InitKey(home); err != nil {
		t.Fatal(err)
	}
	// Do not run in parallel: lower the limit only for the key read.
	var original syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &original); err != nil {
		t.Fatal(err)
	}
	limited := original
	limited.Cur = 3 // stdin, stdout, and stderr already occupy these slots
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &limited); err != nil {
		t.Fatal(err)
	}
	key, err := ReadKey(home)
	if restore := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &original); restore != nil {
		t.Fatal(restore)
	}
	if key != nil || err == nil || err.Error() != "cannot open secret key: too many open files" {
		t.Fatalf("descriptor exhaustion should refuse with a path-free diagnostic, got %v", err)
	}
}

func TestReadKeyRejectsUnsafePaths(t *testing.T) {
	for _, kind := range []string{"missing", "directory mode", "file mode", "short file", "long file", "directory symlink", "file symlink", "FIFO"} {
		t.Run(kind, func(t *testing.T) {
			home := t.TempDir()
			dir := filepath.Join(home, "keys")
			path := filepath.Join(dir, "secret.key")
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatalf("key fixture setup: %v", err)
				}
			}
			if kind != "missing" {
				must(os.Mkdir(dir, 0700))
			}
			switch kind {
			case "directory mode":
				must(os.WriteFile(path, make([]byte, 32), 0600))
				must(os.Chmod(dir, 0750))
			case "file mode":
				must(os.WriteFile(path, make([]byte, 32), 0600))
				must(os.Chmod(path, 0644))
			case "short file":
				must(os.WriteFile(path, make([]byte, 31), 0600))
			case "long file":
				must(os.WriteFile(path, make([]byte, 33), 0600))
			case "directory symlink":
				other := filepath.Join(home, "other")
				must(os.WriteFile(path, make([]byte, 32), 0600))
				must(os.Rename(dir, other))
				must(os.Symlink("other", dir))
			case "file symlink":
				must(os.WriteFile(filepath.Join(dir, "other"), make([]byte, 32), 0600))
				must(os.Symlink("other", path))
			case "FIFO":
				must(syscall.Mkfifo(path, 0600))
			}
			done := make(chan bool, 1)
			go func() {
				key, err := ReadKey(home)
				done <- err != nil && key == nil
			}()
			select {
			case rejected := <-done:
				if !rejected {
					t.Fatal("unsafe key was accepted or returned")
				}
			case <-time.After(2 * time.Second):
				t.Fatal("reading key blocked")
			}
			if kind != "missing" {
				if err := InitKey(home); err == nil {
					t.Fatal("initialization replaced or accepted an unsafe key path")
				}
			}
		})
	}
}
