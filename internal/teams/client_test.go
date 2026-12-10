package teams

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NevrLabs/arclet/internal/engine"
	"github.com/NevrLabs/arclet/internal/secrets"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	testTenant       = "11111111-2222-3333-4444-555555555555"
	testBot          = "28:bot"
	testConversation = "19:conversation@thread.v2"
	testPeer         = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	testSecret       = "teams-secret-value"
	testToken        = "teams-token-value"
	testAlertBody    = "hello alert"
)

func testDestination() Destination {
	return Destination{
		BotID:          testBot,
		TenantID:       testTenant,
		ConversationID: testConversation,
		ServiceURL:     "https://smba.trafficmanager.net/",
		PeerID:         testPeer,
		SecretName:     "teams-test-secret",
		Enabled:        true,
	}
}

func tokenPath() string {
	return "/" + testTenant + "/oauth2/v2.0/token"
}

func activityPath() string {
	return "/v3/conversations/" + testConversation + "/activities"
}

type requestFact struct {
	method                   string
	host                     string
	path                     string
	rawQuery                 string
	contentType              string
	bodyBytes                int
	authorizationPresent     bool
	authorizationBearer      bool
	authorizationIsTestToken bool
	secretInAuthorization    bool
	secretInHeader           bool
	secretInBody             bool
	secretInURL              bool
	tokenFormExact           bool
	sendJSONExact            bool
	createJSONExact          bool
}

type requestLog struct {
	mu    sync.Mutex
	facts []requestFact
}

func (l *requestLog) add(fact requestFact) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.facts = append(l.facts, fact)
}

func (l *requestLog) all() []requestFact {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]requestFact(nil), l.facts...)
}

func (l *requestLog) count() int {
	return len(l.all())
}

func (l *requestLog) countPath(path string) int {
	count := 0
	for _, fact := range l.all() {
		if fact.path == path {
			count++
		}
	}
	return count
}

func (l *requestLog) bodyBytes() int {
	total := 0
	for _, fact := range l.all() {
		total += fact.bodyBytes
	}
	return total
}

func newRequestFact(req *http.Request) requestFact {
	body, _ := io.ReadAll(req.Body)
	fact := requestFact{
		method:      req.Method,
		host:        req.Host,
		path:        req.URL.Path,
		rawQuery:    req.URL.RawQuery,
		contentType: req.Header.Get("Content-Type"),
		bodyBytes:   len(body),
	}
	authorization := req.Header.Get("Authorization")
	fact.authorizationPresent = authorization != ""
	fact.authorizationBearer = strings.HasPrefix(authorization, "Bearer ")
	fact.authorizationIsTestToken = authorization == "Bearer "+testToken
	fact.secretInAuthorization = strings.Contains(authorization, testSecret)
	for _, values := range req.Header {
		for _, value := range values {
			if strings.Contains(value, testSecret) {
				fact.secretInHeader = true
			}
		}
	}
	text := string(body)
	fact.secretInBody = strings.Contains(text, testSecret)
	fact.secretInURL = strings.Contains(req.URL.EscapedPath(), testSecret) || strings.Contains(req.URL.RawQuery, testSecret) || strings.Contains(req.Host, testSecret)
	if req.URL.Path == tokenPath() {
		form, err := url.ParseQuery(text)
		fact.tokenFormExact = err == nil && len(form) == 4 &&
			form.Get("grant_type") == "client_credentials" &&
			form.Get("client_id") == testBot &&
			form.Get("client_secret") == testSecret &&
			form.Get("scope") == tokenScope
	}
	if strings.HasSuffix(req.URL.Path, "/activities") {
		var fields map[string]string
		fact.sendJSONExact = json.Unmarshal(body, &fields) == nil && len(fields) == 3 &&
			fields["type"] == "message" && fields["text"] == testAlertBody && fields["textFormat"] == "plain"
	}
	if req.URL.Path == "/v3/conversations" {
		fact.createJSONExact = validCreateConversationBody(body, testBot, testPeer, testTenant)
	}
	return fact
}

func jsonObjectOnly(data []byte, keys ...string) (map[string]json.RawMessage, bool) {
	var object map[string]json.RawMessage
	if json.Unmarshal(data, &object) != nil || len(object) != len(keys) {
		return nil, false
	}
	for _, key := range keys {
		if _, ok := object[key]; !ok {
			return nil, false
		}
	}
	return object, true
}

func validCreateConversationBody(body []byte, botID, userID, tenantID string) bool {
	object, ok := jsonObjectOnly(body, "bot", "members", "tenantId", "isGroup")
	if !ok {
		return false
	}
	botObject, ok := jsonObjectOnly(object["bot"], "id")
	if !ok {
		return false
	}
	var bot struct {
		ID string `json:"id"`
	}
	var tenant string
	var group bool
	var members []json.RawMessage
	if json.Unmarshal(botObject["id"], &bot.ID) != nil || bot.ID != botID ||
		json.Unmarshal(object["tenantId"], &tenant) != nil || tenant != tenantID ||
		json.Unmarshal(object["isGroup"], &group) != nil || group ||
		json.Unmarshal(object["members"], &members) != nil || len(members) != 1 {
		return false
	}
	memberObject, ok := jsonObjectOnly(members[0], "id")
	if !ok {
		return false
	}
	var member struct {
		ID string `json:"id"`
	}
	return json.Unmarshal(memberObject["id"], &member.ID) == nil && member.ID == userID
}

func recordedHandler(log *requestLog, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		log.add(newRequestFact(req))
		next(w, req)
	}
}

type testPKI struct {
	pool *x509.CertPool
	cert tls.Certificate
}

func newTestPKI(t *testing.T) testPKI {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(t, err)
	now := time.Now()
	caTemplate := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "arclet teams test ca"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		IsCA:                  true,
		BasicConstraintsValid: true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	must(t, err)
	caCert, err := x509.ParseCertificate(caDER)
	must(t, err)
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(t, err)
	leafTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "arclet teams test server"},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{tokenHost, activityHost},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTemplate, caCert, &leafKey.PublicKey, caKey)
	must(t, err)
	pool := x509.NewCertPool()
	pool.AddCert(caCert)
	return testPKI{
		pool: pool,
		cert: tls.Certificate{Certificate: [][]byte{leafDER, caDER}, PrivateKey: leafKey},
	}
}

func startTestTLSServer(t *testing.T, pki testPKI, handler http.Handler) *httptest.Server {
	t.Helper()
	server := httptest.NewUnstartedServer(handler)
	server.TLS = &tls.Config{Certificates: []tls.Certificate{pki.cert}}
	server.StartTLS()
	t.Cleanup(server.Close)
	return server
}

func serverPort(t *testing.T, server *httptest.Server) string {
	t.Helper()
	addr, ok := server.Listener.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatal("test server listener is not TCP")
	}
	return strconv.Itoa(addr.Port)
}

type networkFixture struct {
	tokenLog       *requestLog
	activityLog    *requestLog
	tokenServer    *httptest.Server
	activityServer *httptest.Server
	pki            testPKI
	ports          map[string]string
	httpClient     *http.Client
}

func newNetworkFixture(t *testing.T, tokenHandler, activityHandler http.HandlerFunc) *networkFixture {
	t.Helper()
	pki := newTestPKI(t)
	tokenLog := new(requestLog)
	activityLog := new(requestLog)
	tokenServer := startTestTLSServer(t, pki, recordedHandler(tokenLog, tokenHandler))
	activityServer := startTestTLSServer(t, pki, recordedHandler(activityLog, activityHandler))
	fixture := &networkFixture{
		tokenLog:       tokenLog,
		activityLog:    activityLog,
		tokenServer:    tokenServer,
		activityServer: activityServer,
		pki:            pki,
		ports:          map[string]string{
			tokenHost:    serverPort(t, tokenServer),
			activityHost: serverPort(t, activityServer),
		},
	}
	fixture.httpClient = fixture.clientWithRoots(pki.pool)
	return fixture
}

func (f *networkFixture) clientWithRoots(roots *x509.CertPool) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{RootCAs: roots}
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		port, ok := f.ports[host]
		if !ok {
			return nil, fmt.Errorf("test fixture refuses non-loopback dial")
		}
		dialer := new(net.Dialer)
		return dialer.DialContext(ctx, network, net.JoinHostPort("127.0.0.1", port))
	}
	return configureHTTPClient(transport)
}

func (f *networkFixture) newClient(lookup DestinationLookup, resolve SecretResolver) *Client {
	return &Client{lookup: lookup, resolve: resolve, httpClient: f.httpClient}
}

func successfulTokenHandler(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"access_token":"`+testToken+`","token_type":"Bearer","expires_in":3600}`)
}

func successfulActivityHandler(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_, _ = io.WriteString(w, `{"id":"28:activity-1"}`)
}

func staticLookup(destination Destination, err error) DestinationLookup {
	return func(context.Context, string, string) (Destination, error) {
		return destination, err
	}
}

func staticResolver(secret string, err error) SecretResolver {
	return func(context.Context, string, string) (string, error) {
		return secret, err
	}
}

var teamsDBSeq atomic.Int64

func newSecretStore(t *testing.T) (*pgxpool.Pool, []byte) {
	t.Helper()
	adminDSN := os.Getenv("ARCLET_TEST_DSN")
	if adminDSN == "" {
		t.Skip("ARCLET_TEST_DSN not set")
	}
	ctx := t.Context()
	admin, err := pgx.Connect(ctx, adminDSN)
	must(t, err)
	name := fmt.Sprintf("teams_%d_%d", os.Getpid(), teamsDBSeq.Add(1))
	_, err = admin.Exec(ctx, "CREATE DATABASE "+name)
	must(t, err)
	must(t, admin.Close(ctx))
	cfg, err := pgxpool.ParseConfig(adminDSN)
	must(t, err)
	cfg.ConnConfig.Database = name
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	must(t, err)
	t.Cleanup(func() {
		pool.Close()
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		admin, err := pgx.Connect(cleanup, adminDSN)
		if err == nil {
			_, _ = admin.Exec(cleanup, "DROP DATABASE "+name+" WITH (FORCE)")
			_ = admin.Close(cleanup)
		}
	})
	_, err = pool.Exec(ctx, `CREATE SCHEMA arclet_core`)
	must(t, err)
	_, err = pool.Exec(ctx, `CREATE TABLE arclet_core.secrets (name text PRIMARY KEY, sealed bytea NOT NULL,
		provider_origin text CHECK (octet_length(provider_origin) BETWEEN 1 AND 267))`)
	must(t, err)
	return pool, make([]byte, 32)
}

func installTestSecret(t *testing.T, pool *pgxpool.Pool, key []byte, name, boundOrigin string) {
	t.Helper()
	origin, err := secrets.ParseProviderOrigin(boundOrigin, false)
	must(t, err)
	must(t, secrets.Set(t.Context(), pool, key, name, origin, []byte(testSecret)))
}

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestTeamsTokenFlowAndSend(t *testing.T) {
	fixture := newNetworkFixture(t, successfulTokenHandler, successfulActivityHandler)
	pool, key := newSecretStore(t)
	destination := testDestination()
	installTestSecret(t, pool, key, destination.SecretName, "https://login.microsoftonline.com")
	client := fixture.newClient(staticLookup(destination, nil), StoreResolver(pool, key))
	reply := engine.MessageReply{Bot: testBot, Channel: testConversation, OpKey: "op-key", Body: testAlertBody}

	result, err := client.CreateReply(t.Context(), reply)
	if got := fixture.tokenLog.countPath(tokenPath()); got != 1 {
		t.Fatalf("token POST path/form/scope observations = %d, want 1", got)
	}
	if err != nil {
		t.Fatal("send returned an error")
	}
	if result.NoCreate || result.RetryAfter != 0 {
		t.Fatal("accepted send was mapped as no-create")
	}
	tokenFacts := fixture.tokenLog.all()
	if len(tokenFacts) != 1 || !tokenFacts[0].tokenFormExact || tokenFacts[0].authorizationPresent ||
		!tokenFacts[0].secretInBody || tokenFacts[0].secretInHeader || tokenFacts[0].secretInURL ||
		tokenFacts[0].method != http.MethodPost || tokenFacts[0].contentType != "application/x-www-form-urlencoded" {
		t.Fatal("token POST path, form, scope or secrecy mismatch")
	}
	activityFacts := fixture.activityLog.all()
	if len(activityFacts) != 1 || activityFacts[0].path != activityPath() || !activityFacts[0].authorizationIsTestToken ||
		!activityFacts[0].sendJSONExact || activityFacts[0].secretInBody || activityFacts[0].secretInHeader || activityFacts[0].secretInURL ||
		activityFacts[0].method != http.MethodPost || activityFacts[0].contentType != "application/json" {
		t.Fatal("activity POST bearer, payload or secrecy mismatch")
	}
	want := engine.MessageObservation{
		Bot:         testBot,
		Channel:     testConversation,
		ChannelType: "dm",
		Peer:        testPeer,
		Author:      testBot,
		ID:          "28:activity-1",
		ReplyTo:     "",
		Body:        testAlertBody,
	}
	if result.Message != want {
		t.Fatal("send ACK observation mismatch")
	}
}

func TestTeamsReadSeamsRefuse(t *testing.T) {
	client := NewClient(nil, nil)
	if batch, err := client.ReadBatch(t.Context(), testBot, testConversation, 1); err != errInboundUnsupported || batch != nil {
		t.Fatal("ReadBatch did not return the fixed inbound refusal")
	}
	if message, err := client.ReadMessage(t.Context(), testBot, testConversation, "28:activity"); err != errReadUnsupported || message != (engine.MessageObservation{}) {
		t.Fatal("ReadMessage did not return the fixed read-back refusal")
	}
}
