// Package teams implements Arclet's outbound-only Teams alert transport.
package teams

import (
	"context"
	"errors"
	"net/http"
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
)

var (
	errInboundUnsupported = errors.New("teams: inbound unsupported")
	errReadUnsupported    = errors.New("teams: read-back unsupported")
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

func (c *Client) CreateReply(context.Context, engine.MessageReply) (engine.MessageCreateResult, error) {
	return engine.MessageCreateResult{NoCreate: true}, nil
}

func (c *Client) CreateConversation(context.Context, Destination, string) (string, error) {
	return "", errCreateUnconfirmed
}
