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
	"errors"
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
		ports: map[string]string{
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

func resetConnectionHandler(mark *atomic.Bool) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		hijacker, ok := w.(http.Hijacker)
		if !ok {
			return
		}
		connection, _, err := hijacker.Hijack()
		if err == nil {
			mark.Store(true)
			_ = connection.Close()
		}
	}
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
	t.Run("prefixed service_url keeps its path prefix", func(t *testing.T) {
		// Production destinations carry a regional prefix on the service
		// URL (design section 9 ungrounded item); the send must keep it.
		prefixed := testDestination()
		prefixed.ServiceURL = "https://smba.trafficmanager.net/emea/"
		client := fixture.newClient(staticLookup(prefixed, nil), staticResolver(testSecret, nil))
		result, err := client.CreateReply(t.Context(), testReply())
		if err != nil {
			t.Fatal("prefixed send returned an error")
		}
		if result.NoCreate {
			t.Fatal("prefixed destination was refused")
		}
		facts := fixture.activityLog.all()
		if len(facts) != 2 || facts[1].path != "/emea"+activityPath() {
			t.Fatalf("prefixed service_url lost its path prefix: %v", facts)
		}
	})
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

func testReply() engine.MessageReply {
	return engine.MessageReply{Bot: testBot, Channel: testConversation, OpKey: "op-key", Body: testAlertBody}
}

func errorLeaksSecretMaterial(err error) bool {
	if err == nil {
		return false
	}
	text := err.Error()
	lower := strings.ToLower(text)
	for _, forbidden := range []string{testSecret, testToken, "authorization", "bearer ", "response-body-sentinel", testConversation, "https://"} {
		if strings.Contains(lower, strings.ToLower(forbidden)) {
			return true
		}
	}
	return false
}

func TestTeamsCreateConversation(t *testing.T) {
	activityHandler := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"id":"19:created-conversation@thread.v2"}`)
	}
	fixture := newNetworkFixture(t, successfulTokenHandler, activityHandler)
	client := fixture.newClient(nil, staticResolver(testSecret, nil))

	id, err := client.CreateConversation(t.Context(), testDestination(), testPeer)
	if err != nil {
		t.Fatal("create conversation returned an error")
	}
	if id != "19:created-conversation@thread.v2" {
		t.Fatal("create conversation returned the wrong id")
	}
	tokenFacts := fixture.tokenLog.all()
	if len(tokenFacts) != 1 || !tokenFacts[0].tokenFormExact || tokenFacts[0].authorizationPresent {
		t.Fatal("create conversation token request mismatch")
	}
	activityFacts := fixture.activityLog.all()
	if len(activityFacts) != 1 || activityFacts[0].path != "/v3/conversations" || !activityFacts[0].authorizationIsTestToken ||
		!activityFacts[0].createJSONExact || activityFacts[0].secretInBody || activityFacts[0].secretInHeader || activityFacts[0].secretInURL {
		t.Fatal("create conversation bearer, body or secrecy mismatch")
	}
}

func TestTeamsAllowlistRefusalBeforeIO(t *testing.T) {
	fixture := newNetworkFixture(t, successfulTokenHandler, successfulActivityHandler)
	for _, serviceURL := range []string{
		"https://evil.example/",
		"http://smba.trafficmanager.net/",
		"https://user@smba.trafficmanager.net/",
		"https://smba.trafficmanager.net:444/",
		"https://smba.trafficmanager.net/?query=1",
		"https://smba.trafficmanager.net/#fragment",
		"https://smba.trafficmanager.net",
		"https://smba.trafficmanager.net/../",
		"https://smba.trafficmanager.net/%2e%2e/",
	} {
		resolverCalls := 0
		resolver := func(context.Context, string, string) (string, error) {
			resolverCalls++
			return testSecret, nil
		}
		destination := testDestination()
		destination.ServiceURL = serviceURL
		client := fixture.newClient(staticLookup(destination, nil), resolver)
		result, err := client.CreateReply(t.Context(), testReply())
		if err != nil || !result.NoCreate || result.RetryAfter != 0 || resolverCalls != 0 ||
			result.Message != (engine.MessageObservation{}) {
			t.Fatal("off-allowlist destination was not refused before credentialed I/O")
		}
	}
	if fixture.tokenLog.count() != 0 || fixture.activityLog.count() != 0 {
		t.Fatal("off-allowlist destination reached a credentialed endpoint")
	}
}

func TestTeamsDestinationValidationAndResolution(t *testing.T) {
	fixture := newNetworkFixture(t, successfulTokenHandler, successfulActivityHandler)
	lookupMissing := errors.New("missing")
	for _, tc := range []struct {
		name      string
		mutate    func(*Destination)
		lookupErr error
	}{
		{"lookup error", nil, lookupMissing},
		{"disabled", func(d *Destination) { d.Enabled = false }, nil},
		{"bot mismatch", func(d *Destination) { d.BotID = "28:other" }, nil},
		{"tenant common", func(d *Destination) { d.TenantID = "common" }, nil},
		{"tenant organizations", func(d *Destination) { d.TenantID = "organizations" }, nil},
		{"tenant botframework", func(d *Destination) { d.TenantID = "botframework.com" }, nil},
		{"tenant malformed", func(d *Destination) { d.TenantID = "11111111-2222-3333-4444-55555555555z" }, nil},
		{"conversation dot", func(d *Destination) { d.ConversationID = "." }, nil},
		{"conversation dotdot", func(d *Destination) { d.ConversationID = ".." }, nil},
		{"conversation slash", func(d *Destination) { d.ConversationID = "19:bad/path" }, nil},
		{"conversation oversized", func(d *Destination) { d.ConversationID = strings.Repeat("a", maxTeamsIDBytes+1) }, nil},
		{"peer empty", func(d *Destination) { d.PeerID = "" }, nil},
		{"peer wildcard", func(d *Destination) { d.PeerID = "*" }, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			destination := testDestination()
			if tc.mutate != nil {
				tc.mutate(&destination)
			}
			resolverCalls := 0
			resolver := func(context.Context, string, string) (string, error) {
				resolverCalls++
				return testSecret, nil
			}
			client := fixture.newClient(staticLookup(destination, tc.lookupErr), resolver)
			result, err := client.CreateReply(t.Context(), testReply())
			if err != nil || !result.NoCreate || result.RetryAfter != 0 || resolverCalls != 0 ||
				result.Message != (engine.MessageObservation{}) {
				t.Fatal("invalid, unresolved or disabled destination was not refused before credentialed I/O")
			}
		})
	}
	if fixture.tokenLog.count() != 0 || fixture.activityLog.count() != 0 {
		t.Fatal("invalid destination reached a credentialed endpoint")
	}

	client := fixture.newClient(staticLookup(testDestination(), nil), staticResolver("", errors.New("unresolved")))
	result, err := client.CreateReply(t.Context(), testReply())
	if err != nil || !result.NoCreate || result.RetryAfter != 0 || result.Message != (engine.MessageObservation{}) {
		t.Fatal("unresolvable secret was not mapped to NoCreate without retry")
	}
	if fixture.tokenLog.count() != 0 || fixture.activityLog.count() != 0 {
		t.Fatal("unresolvable secret reached a credentialed endpoint")
	}
}

func TestTeamsResolvesDestinationPerSend(t *testing.T) {
	fixture := newNetworkFixture(t, successfulTokenHandler, successfulActivityHandler)
	destination := testDestination()
	available := false
	lookupCalls := 0
	lookup := func(context.Context, string, string) (Destination, error) {
		lookupCalls++
		if !available {
			return Destination{}, errors.New("missing")
		}
		return destination, nil
	}
	client := fixture.newClient(lookup, staticResolver(testSecret, nil))

	result, err := client.CreateReply(t.Context(), testReply())
	if err != nil || !result.NoCreate || result.RetryAfter != 0 {
		t.Fatal("initially unresolved destination was not refused")
	}
	available = true
	result, err = client.CreateReply(t.Context(), testReply())
	if err != nil || result.NoCreate {
		t.Fatal("destination added after transport construction did not send")
	}
	destination.Enabled = false
	result, err = client.CreateReply(t.Context(), testReply())
	if err != nil || !result.NoCreate || result.RetryAfter != 0 {
		t.Fatal("disabled destination was not refused on the next send")
	}
	if lookupCalls != 3 {
		t.Fatal("destination was not resolved once per send")
	}
	if fixture.tokenLog.count() != 1 || fixture.activityLog.count() != 1 {
		t.Fatal("destination resolution send count mismatch")
	}
}

func TestTeamsFreshTokenPerSend(t *testing.T) {
	fixture := newNetworkFixture(t, successfulTokenHandler, successfulActivityHandler)
	client := fixture.newClient(staticLookup(testDestination(), nil), staticResolver(testSecret, nil))
	for range 2 {
		result, err := client.CreateReply(t.Context(), testReply())
		if err != nil || result.NoCreate {
			t.Fatal("fresh-token send did not succeed")
		}
	}
	if fixture.tokenLog.countPath(tokenPath()) != 2 || fixture.activityLog.countPath(activityPath()) != 2 {
		t.Fatal("token was cached across sends or a send was repeated")
	}
	bearer := 0
	for _, fact := range fixture.activityLog.all() {
		if fact.authorizationIsTestToken {
			bearer++
		}
	}
	if bearer != 2 {
		t.Fatal("bearer missing from an activity send")
	}
}

func TestTeamsStatusMapping(t *testing.T) {
	for _, tc := range []struct {
		name         string
		status       int
		retryHeader  string
		body         string
		wantNoCreate bool
		wantRetry    time.Duration
		wantErr      bool
		wantSent     bool
	}{
		{"200 valid id", http.StatusOK, "", `{"id":"28:activity-200"}`, false, 0, false, true},
		{"201 valid id", http.StatusCreated, "", `{"id":"28:activity-201"}`, false, 0, false, true},
		{"200 empty id", http.StatusOK, "", `{"id":""}`, false, 0, true, false},
		{"200 invalid id", http.StatusOK, "", `{"id":"bad/id"}`, false, 0, true, false},
		{"200 missing id", http.StatusOK, "", `{}`, false, 0, true, false},
		{"204 no content", http.StatusNoContent, "", "", false, 0, true, false},
		{"307 redirect", http.StatusTemporaryRedirect, "", "", false, 0, true, false},
		{"400 refusal", http.StatusBadRequest, "", "", true, 0, false, false},
		{"401 refusal", http.StatusUnauthorized, "", "", true, 0, false, false},
		{"403 refusal", http.StatusForbidden, "", "", true, 0, false, false},
		{"404 refusal", http.StatusNotFound, "", "", true, 0, false, false},
		{"405 refusal", http.StatusMethodNotAllowed, "", "", true, 0, false, false},
		{"429 default", http.StatusTooManyRequests, "", "", true, 30 * time.Second, false, false},
		{"429 retry after", http.StatusTooManyRequests, "7", "", true, 7 * time.Second, false, false},
		{"429 retry zero", http.StatusTooManyRequests, "0", "", true, 30 * time.Second, false, false},
		{"429 retry too large", http.StatusTooManyRequests, "3601", "", true, 30 * time.Second, false, false},
		{"412 uncertainty", http.StatusPreconditionFailed, "", "", false, 0, true, false},
		{"500 uncertainty", http.StatusInternalServerError, "", "", false, 0, true, false},
		{"502 uncertainty", http.StatusBadGateway, "", "", false, 0, true, false},
		{"504 uncertainty", http.StatusGatewayTimeout, "", "", false, 0, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			activityHandler := func(w http.ResponseWriter, _ *http.Request) {
				if tc.status == http.StatusTemporaryRedirect {
					w.Header().Set("Location", activityPath())
				}
				if tc.retryHeader != "" {
					w.Header().Set("Retry-After", tc.retryHeader)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				body := tc.body
				if body == "" {
					body = `{"error":"response-body-sentinel"}`
				}
				_, _ = io.WriteString(w, body)
			}
			fixture := newNetworkFixture(t, successfulTokenHandler, activityHandler)
			client := fixture.newClient(staticLookup(testDestination(), nil), staticResolver(testSecret, nil))
			result, err := client.CreateReply(t.Context(), testReply())
			if tc.wantErr {
				if err == nil {
					t.Fatal("uncertain activity outcome did not return an error")
				}
				if errorLeaksSecretMaterial(err) {
					t.Fatal("activity error carries forbidden material")
				}
			} else if err != nil {
				t.Fatal("activity outcome returned an unexpected error")
			}
			if result.NoCreate != tc.wantNoCreate || result.RetryAfter != tc.wantRetry {
				t.Fatal("activity status mapping mismatch")
			}
			if (err == nil && !result.NoCreate) != tc.wantSent {
				t.Fatal("activity acceptance mapping mismatch")
			}
			if tc.wantSent && result.Message.ID == "" {
				t.Fatal("accepted activity lost its response id")
			}
			if fixture.tokenLog.count() != 1 || fixture.activityLog.count() != 1 {
				t.Fatal("activity status case did not make exactly one token and one activity request")
			}
		})
	}
}

func TestTeamsTokenFailure(t *testing.T) {
	for _, tc := range []struct {
		name    string
		handler http.HandlerFunc
		timeout bool
	}{
		{"status failure", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) }, false},
		{"malformed json", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `not-json`) }, false},
		{"missing access token", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{}`) }, false},
		{"timeout", func(w http.ResponseWriter, req *http.Request) { <-req.Context().Done() }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newNetworkFixture(t, tc.handler, successfulActivityHandler)
			client := fixture.newClient(staticLookup(testDestination(), nil), staticResolver(testSecret, nil))
			ctx := t.Context()
			cancel := func() {}
			if tc.timeout {
				ctx, cancel = context.WithTimeout(ctx, 50*time.Millisecond)
			}
			result, err := client.CreateReply(ctx, testReply())
			cancel()
			if err != nil || !result.NoCreate || result.RetryAfter != tokenRetryAfter {
				t.Fatal("token failure was not mapped to positive no-create")
			}
			if fixture.activityLog.count() != 0 {
				t.Fatal("token failure reached the activity host")
			}
		})
	}
	t.Run("reset", func(t *testing.T) {
		var reset atomic.Bool
		fixture := newNetworkFixture(t, resetConnectionHandler(&reset), successfulActivityHandler)
		client := fixture.newClient(staticLookup(testDestination(), nil), staticResolver(testSecret, nil))
		result, err := client.CreateReply(t.Context(), testReply())
		if err != nil || !result.NoCreate || result.RetryAfter != tokenRetryAfter {
			t.Fatal("token reset was not mapped to positive no-create")
		}
		if !reset.Load() {
			t.Fatal("token reset fixture did not hijack and close the connection")
		}
		if fixture.activityLog.count() != 0 {
			t.Fatal("token reset reached the activity host")
		}
	})
}

func TestTeamsActivityWriteUncertainties(t *testing.T) {
	for _, tc := range []struct {
		name    string
		handler func(context.CancelFunc) http.HandlerFunc
	}{
		{"timeout", func(context.CancelFunc) http.HandlerFunc {
			return func(w http.ResponseWriter, req *http.Request) { <-req.Context().Done() }
		}},
		{"cancel", func(cancel context.CancelFunc) http.HandlerFunc {
			return func(w http.ResponseWriter, _ *http.Request) {
				cancel()
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			cancel := context.CancelFunc(func() {})
			if tc.name == "timeout" {
				ctx, cancel = context.WithTimeout(ctx, 50*time.Millisecond)
			} else {
				ctx, cancel = context.WithCancel(ctx)
			}
			defer cancel()
			fixture := newNetworkFixture(t, successfulTokenHandler, tc.handler(cancel))
			client := fixture.newClient(staticLookup(testDestination(), nil), staticResolver(testSecret, nil))
			result, err := client.CreateReply(ctx, testReply())
			if err == nil {
				t.Fatal("post-write activity uncertainty did not return an error")
			}
			if result != (engine.MessageCreateResult{}) {
				t.Fatal("post-write activity uncertainty returned a create result")
			}
			if errorLeaksSecretMaterial(err) {
				t.Fatal("uncertainty error carries forbidden material")
			}
			if fixture.activityLog.count() != 1 {
				t.Fatal("post-write uncertainty did not start from exactly one activity request")
			}
		})
	}
}

func TestTeamsActivityResetUncertainty(t *testing.T) {
	var reset atomic.Bool
	fixture := newNetworkFixture(t, successfulTokenHandler, resetConnectionHandler(&reset))
	client := fixture.newClient(staticLookup(testDestination(), nil), staticResolver(testSecret, nil))
	result, err := client.CreateReply(t.Context(), testReply())
	if err == nil {
		t.Fatal("activity reset did not return an uncertainty error")
	}
	if result != (engine.MessageCreateResult{}) {
		t.Fatal("activity reset returned a create result")
	}
	if !reset.Load() {
		t.Fatal("activity reset fixture did not hijack and close the connection")
	}
	if errorLeaksSecretMaterial(err) {
		t.Fatal("activity reset error carries forbidden material")
	}
}

func TestTeamsProxyIgnored(t *testing.T) {
	var proxyHits atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		proxyHits.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer proxy.Close()
	t.Setenv("HTTP_PROXY", proxy.URL)
	t.Setenv("http_proxy", proxy.URL)
	t.Setenv("HTTPS_PROXY", proxy.URL)
	t.Setenv("https_proxy", proxy.URL)
	fixture := newNetworkFixture(t, successfulTokenHandler, successfulActivityHandler)
	client := fixture.newClient(staticLookup(testDestination(), nil), staticResolver(testSecret, nil))
	result, err := client.CreateReply(t.Context(), testReply())
	if err != nil || result.NoCreate {
		t.Fatal("proxied fixture send did not succeed")
	}
	if proxyHits.Load() != 0 {
		t.Fatal("environment proxy was consulted")
	}
}

func TestTeamsUntrustedCertificateSendsZeroPayloadBytes(t *testing.T) {
	fixture := newNetworkFixture(t, successfulTokenHandler, successfulActivityHandler)
	client := fixture.newClient(staticLookup(testDestination(), nil), staticResolver(testSecret, nil))
	client.httpClient = fixture.clientWithRoots(x509.NewCertPool())
	result, err := client.CreateReply(t.Context(), testReply())
	if err != nil || !result.NoCreate || result.RetryAfter != tokenRetryAfter {
		t.Fatal("untrusted certificate was not treated as a token failure")
	}
	if fixture.tokenLog.count() != 0 || fixture.activityLog.count() != 0 || fixture.tokenLog.bodyBytes() != 0 || fixture.activityLog.bodyBytes() != 0 {
		t.Fatal("untrusted certificate did not stop all payload bytes")
	}
}

func TestTeamsWrongOriginSecretRefusesBeforeIO(t *testing.T) {
	fixture := newNetworkFixture(t, successfulTokenHandler, successfulActivityHandler)
	pool, key := newSecretStore(t)
	destination := testDestination()
	installTestSecret(t, pool, key, destination.SecretName, "https://example.com")
	client := fixture.newClient(staticLookup(destination, nil), StoreResolver(pool, key))
	result, err := client.CreateReply(t.Context(), testReply())
	if err != nil || !result.NoCreate || result.RetryAfter != 0 {
		t.Fatal("secret bound to another origin was not refused")
	}
	if fixture.tokenLog.count() != 0 || fixture.activityLog.count() != 0 {
		t.Fatal("wrong-origin secret reached a credentialed endpoint")
	}
}

func TestTeamsCreateConversationErrorsAreRedacted(t *testing.T) {
	activityHandler := func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, `{"error":"response-body-sentinel"}`)
	}
	fixture := newNetworkFixture(t, successfulTokenHandler, activityHandler)
	client := fixture.newClient(nil, staticResolver(testSecret, nil))
	id, err := client.CreateConversation(t.Context(), testDestination(), testPeer)
	if err == nil || id != "" {
		t.Fatal("create conversation uncertainty did not return an error")
	}
	if errorLeaksSecretMaterial(err) {
		t.Fatal("create conversation error carries forbidden material")
	}
}
