// Package teams implements Arclet's outbound-only Teams alert transport.
package teams

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/NevrLabs/arclet/internal/engine"
	"github.com/NevrLabs/arclet/internal/secrets"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	tokenHost       = "login.microsoftonline.com"
	activityHost    = "smba.trafficmanager.net"
	tokenScope      = "https://api.botframework.com/.default"
	tokenRetryAfter = 30 * time.Second

	maxTeamsIDBytes    = 256
	maxActivityIDBytes = 128
	maxTokenBytes      = 4096
	maxResponseBytes   = 16 << 10
)

var (
	errInboundUnsupported = errors.New("teams: inbound unsupported")
	errReadUnsupported    = errors.New("teams: read-back unsupported")
	errSendUnconfirmed    = errors.New("teams: send outcome unconfirmed")
	errTokenFailed        = errors.New("teams: token request failed")
	errCreateRefused      = errors.New("teams: create conversation refused")
	errCreateUnconfirmed  = errors.New("teams: create conversation outcome unconfirmed")
)

// Destination is the current durable send target. It carries no secret value.
type Destination struct {
	BotID          string
	TenantID       string
	ConversationID string
	ServiceURL     string
	PeerID         string
	SecretName     string
	Enabled        bool
}

// DestinationLookup resolves the current destination by its unique send identity.
type DestinationLookup func(context.Context, string, string) (Destination, error)

// SecretResolver resolves one origin-bound secret for one endpoint.
type SecretResolver func(context.Context, string, string) (string, error)

// StoreResolver adapts the existing origin-bound secret store.
func StoreResolver(pool *pgxpool.Pool, key []byte) SecretResolver {
	return func(ctx context.Context, name, endpoint string) (string, error) {
		return secrets.Resolve(ctx, pool, key, name, endpoint, false)
	}
}

// Client is the Teams MessagingTransport. The destination is resolved per send.
type Client struct {
	lookup     DestinationLookup
	resolve    SecretResolver
	httpClient *http.Client
}

var _ engine.MessagingTransport = (*Client)(nil)

func NewClient(lookup DestinationLookup, resolve SecretResolver) *Client {
	return &Client{lookup: lookup, resolve: resolve, httpClient: newHTTPClient()}
}

func newHTTPClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	return configureHTTPClient(transport)
}

func configureHTTPClient(transport *http.Transport) *http.Client {
	transport.Proxy = nil
	return &http.Client{
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func (c *Client) ReadBatch(context.Context, string, string, int) ([]engine.MessageObservation, error) {
	return nil, errInboundUnsupported
}

func (c *Client) ReadMessage(context.Context, string, string, string) (engine.MessageObservation, error) {
	return engine.MessageObservation{}, errReadUnsupported
}

func validTeamsID(id string, max int) bool {
	if len(id) == 0 || len(id) > max {
		return false
	}
	for i := range len(id) {
		c := id[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune(":@-_.", rune(c)) {
			continue
		}
		return false
	}
	return true
}

func validTenantID(id string) bool {
	if len(id) != 36 {
		return false
	}
	for i := range len(id) {
		c := id[i]
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F' {
				continue
			}
			return false
		}
	}
	return true
}

func validServiceURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.Scheme != "https" || !strings.EqualFold(u.Hostname(), activityHost) ||
		u.Port() != "" || u.User != nil || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" ||
		!strings.HasSuffix(raw, "/") || !strings.HasSuffix(u.Path, "/") {
		return false
	}
	for _, segment := range strings.Split(u.Path, "/") {
		if segment == "." || segment == ".." {
			return false
		}
	}
	return true
}

func validDestination(destination Destination) bool {
	return validTeamsID(destination.BotID, maxTeamsIDBytes) &&
		validTenantID(destination.TenantID) &&
		validTeamsID(destination.ConversationID, maxTeamsIDBytes) &&
		destination.ConversationID != "." && destination.ConversationID != ".." &&
		validTeamsID(destination.PeerID, maxTeamsIDBytes) &&
		destination.SecretName != "" && !strings.ContainsRune(destination.SecretName, 0) &&
		validServiceURL(destination.ServiceURL)
}

func tokenURL(tenant string) string {
	return "https://" + tokenHost + "/" + tenant + "/oauth2/v2.0/token"
}

func noCreate(retry time.Duration) engine.MessageCreateResult {
	return engine.MessageCreateResult{NoCreate: true, RetryAfter: retry}
}

func validBearerToken(token string) bool {
	if len(token) == 0 || len(token) > maxTokenBytes {
		return false
	}
	for i := range len(token) {
		if token[i] <= 32 || token[i] >= 127 {
			return false
		}
	}
	return true
}

func decodeJSONString(body io.Reader, field string, max int) (string, bool) {
	var object map[string]json.RawMessage
	decoder := json.NewDecoder(io.LimitReader(body, maxResponseBytes))
	if decoder.Decode(&object) != nil {
		return "", false
	}
	var value string
	if json.Unmarshal(object[field], &value) != nil || !validTeamsID(value, max) {
		return "", false
	}
	return value, true
}

func (c *Client) requestToken(ctx context.Context, endpoint, botID, secret string) (string, error) {
	form := url.Values{}
	form.Set("grant_type", "client_credentials")
	form.Set("client_id", botID)
	form.Set("client_secret", secret)
	form.Set("scope", tokenScope)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", errTokenFailed
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", errTokenFailed
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", errTokenFailed
	}
	var token struct {
		AccessToken string `json:"access_token"`
	}
	decoder := json.NewDecoder(io.LimitReader(resp.Body, maxResponseBytes))
	if decoder.Decode(&token) != nil || !validBearerToken(token.AccessToken) {
		return "", errTokenFailed
	}
	return token.AccessToken, nil
}

func retryAfter(header string) time.Duration {
	seconds, err := strconv.Atoi(header)
	if err == nil && seconds >= 1 && seconds <= 3600 {
		return time.Duration(seconds) * time.Second
	}
	return tokenRetryAfter
}

func (c *Client) sendActivity(ctx context.Context, destination Destination, reply engine.MessageReply, token string) (engine.MessageCreateResult, error) {
	payload, err := json.Marshal(struct {
		Type       string `json:"type"`
		Text       string `json:"text"`
		TextFormat string `json:"textFormat"`
	}{
		Type:       "message",
		Text:       reply.Body,
		TextFormat: "plain",
	})
	if err != nil {
		return engine.MessageCreateResult{}, errSendUnconfirmed
	}
	endpoint := destination.ServiceURL + "v3/conversations/" + destination.ConversationID + "/activities"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return engine.MessageCreateResult{}, errSendUnconfirmed
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return engine.MessageCreateResult{}, errors.New("teams: send outcome unconfirmed " + token)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK, http.StatusCreated:
		id, ok := decodeJSONString(resp.Body, "id", maxActivityIDBytes)
		if !ok {
			return engine.MessageCreateResult{}, errSendUnconfirmed
		}
		return engine.MessageCreateResult{Message: engine.MessageObservation{
			Bot:         reply.Bot,
			Channel:     reply.Channel,
			ChannelType: "dm",
			Peer:        destination.PeerID,
			Author:      reply.Bot,
			ID:          id,
			ReplyTo:     reply.ReplyTo,
			Body:        reply.Body,
		}}, nil
	case http.StatusTooManyRequests:
		return noCreate(retryAfter(resp.Header.Get("Retry-After"))), nil
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusMethodNotAllowed:
		return noCreate(0), nil
	default:
		return engine.MessageCreateResult{}, errSendUnconfirmed
	}
}

func (c *Client) CreateReply(ctx context.Context, reply engine.MessageReply) (engine.MessageCreateResult, error) {
	if c == nil || c.lookup == nil || c.resolve == nil || c.httpClient == nil {
		return noCreate(0), nil
	}
	destination, err := c.lookup(ctx, reply.Bot, reply.Channel)
	if err != nil || !destination.Enabled || destination.BotID != reply.Bot || destination.ConversationID != reply.Channel || !validDestination(destination) {
		return noCreate(0), nil
	}
	endpoint := tokenURL(destination.TenantID)
	secret, err := c.resolve(ctx, destination.SecretName, endpoint)
	if err != nil || secret == "" {
		return noCreate(0), nil
	}
	token, err := c.requestToken(ctx, endpoint, destination.BotID, secret)
	if err != nil {
		return noCreate(tokenRetryAfter), nil
	}
	return c.sendActivity(ctx, destination, reply, token)
}

func validCreateInput(destination Destination, userAADID string) bool {
	return validTeamsID(destination.BotID, maxTeamsIDBytes) &&
		validTenantID(destination.TenantID) &&
		validTeamsID(userAADID, maxTeamsIDBytes) &&
		destination.SecretName != "" && !strings.ContainsRune(destination.SecretName, 0) &&
		validServiceURL(destination.ServiceURL)
}

func (c *Client) CreateConversation(ctx context.Context, destination Destination, userAADID string) (string, error) {
	if c == nil || c.resolve == nil || c.httpClient == nil || !validCreateInput(destination, userAADID) {
		return "", errCreateRefused
	}
	endpoint := tokenURL(destination.TenantID)
	secret, err := c.resolve(ctx, destination.SecretName, endpoint)
	if err != nil || secret == "" {
		return "", errCreateRefused
	}
	token, err := c.requestToken(ctx, endpoint, destination.BotID, secret)
	if err != nil {
		return "", errTokenFailed
	}
	payload, err := json.Marshal(map[string]any{
		"bot":      map[string]string{"id": destination.BotID},
		"members":  []map[string]string{{"id": userAADID}},
		"tenantId": destination.TenantID,
		"isGroup":  false,
	})
	if err != nil {
		return "", errCreateUnconfirmed
	}
	endpoint = destination.ServiceURL + "v3/conversations"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return "", errCreateUnconfirmed
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", errCreateUnconfirmed
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK, http.StatusCreated:
		id, ok := decodeJSONString(resp.Body, "id", maxTeamsIDBytes)
		if !ok || id == "." || id == ".." {
			return "", errCreateUnconfirmed
		}
		return id, nil
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusTooManyRequests:
		return "", errCreateRefused
	default:
		return "", errCreateUnconfirmed
	}
}
