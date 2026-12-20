package services

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"pentagi/pkg/config"
	"pentagi/pkg/controller"
	"pentagi/pkg/database"
	"pentagi/pkg/database/knowledge"
	"pentagi/pkg/graph"
	"pentagi/pkg/graph/subscriptions"
	"pentagi/pkg/providers"
	"pentagi/pkg/server/auth"
	"pentagi/pkg/server/logger"
	"pentagi/pkg/server/update"
	"pentagi/pkg/templates"
	"pentagi/pkg/timezone"

	"github.com/99designs/gqlgen/graphql"
	"github.com/99designs/gqlgen/graphql/handler"
	"github.com/99designs/gqlgen/graphql/handler/extension"
	"github.com/99designs/gqlgen/graphql/handler/lru"
	"github.com/99designs/gqlgen/graphql/handler/transport"
	"github.com/99designs/gqlgen/graphql/playground"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/sirupsen/logrus"
	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/gqlerror"
	"github.com/vektah/gqlparser/v2/validator/rules"
	"github.com/vxcontrol/cloud/anonymizer"
)

const maxGraphqlBodyBytes = 16 << 20

var (
	_ graphql.RawParams // @lint:ignore U1000
	_ graphql.Response  // @lint:ignore U1000
)

type GraphqlService struct {
	srv  *handler.Server
	play http.HandlerFunc
}

type originValidator struct {
	allowAll  bool
	allowed   []string
	wildcards [][]string
	wrappers  []string
}

func NewGraphqlService(
	db *database.Queries,
	cfg *config.Config,
	baseURL string,
	origins []string,
	tokenCache *auth.TokenCache,
	providers providers.ProviderController,
	controller controller.FlowController,
	subscriptions subscriptions.SubscriptionsController,
	knowledgeStore knowledge.KnowledgeStore,
	replacer anonymizer.Replacer,
	updates *update.Service,
	timezones *timezone.Catalog,
) *GraphqlService {
	srv := handler.New(graph.NewExecutableSchema(graph.Config{Resolvers: &graph.Resolver{
		DB:              db,
		Config:          cfg,
		Logger:          logrus.StandardLogger().WithField("component", "pentagi-gql-bl"),
		TokenCache:      tokenCache,
		DefaultPrompter: templates.NewDefaultPrompter(),
		ProvidersCtrl:   providers,
		Controller:      controller,
		Subscriptions:   subscriptions,
		Knowledge:       knowledgeStore,
		Replacer:        replacer,
		Updates:         updates,
		Timezones:       timezones,
	}}))
	srv.SetValidationRulesFn(func() *rules.Rules {
		validationRules := rules.NewDefaultRules()
		validationRules.RemoveRule(rules.MaxIntrospectionDepth.Name)
		return validationRules
	})

	component := "pentagi-gql"
	srv.AroundResponses(logger.WithGqlLogger(component))
	logger := logrus.WithField("component", component)
	srv.SetErrorPresenter(newGqlErrorPresenter(logger))

	srv.AddTransport(transport.Options{})
	srv.AddTransport(transport.GET{})
	srv.AddTransport(transport.POST{})
	srv.AddTransport(transport.MultipartForm{
		MaxMemory: 32 << 20, // 32MB
	})

	srv.SetQueryCache(lru.New[*ast.QueryDocument](1000))

	srv.Use(extension.Introspection{})
	srv.Use(queryLengthLimit{})
	srv.Use(extension.AutomaticPersistedQuery{
		Cache: lru.New[string](100),
	})
	srv.Use(queryShapeLimit{})
	srv.Use(schemaSelectionLimit{})
	srv.Use(introspectionDepthLimit{})
	srv.Use(complexityLimit{})
	srv.AroundOperations(operationDeadline(OperationTimeout))

	ov := newOriginValidator(origins)

	// Add transport to support GraphQL subscriptions
	// KeepAlivePingInterval only applies to the legacy subprotocol; a current
	// client negotiates graphql-transport-ws, where the server pings on
	// PingPongInterval and drops the socket if no pong arrives within twice it.
	// Without the second one neither side notices a peer that went away.
	srv.AddTransport(&transport.Websocket{
		KeepAlivePingInterval: 10 * time.Second,
		PingPongInterval:      20 * time.Second,
		InitFunc: func(ctx context.Context, initPayload transport.InitPayload) (context.Context, *transport.InitPayload, error) {
			uid, err := graph.GetUserID(ctx)
			if err != nil {
				// gqlgen reads the close reason out of the returned context, so it must not be nil.
				return ctx, nil, fmt.Errorf("unauthorized: invalid user: %v", err)
			}
			logger.WithField("uid", uid).Info("graphql websocket upgrade")

			return ctx, &initPayload, nil
		},
		PayloadReadLimit: new(int64(maxGraphqlBodyBytes)),
		Implementation: inflationBoundWebsocket{upgrader: websocket.Upgrader{
			CheckOrigin: func(r *http.Request) (allowed bool) {
				return ov.validateOrigin(r.Header.Get("Origin"), r.Host)
			},
			EnableCompression: true,
		}},
	})

	return &GraphqlService{
		srv:  srv,
		play: playground.Handler("GraphQL", baseURL+"/graphql"),
	}
}

type inflationBoundWebsocket struct{ upgrader websocket.Upgrader }

func (w inflationBoundWebsocket) Accept(
	rw http.ResponseWriter, r *http.Request, options transport.WebsocketAcceptOptions,
) (transport.WebsocketConn, error) {
	upgrader := w.upgrader
	for _, subprotocol := range options.Subprotocols {
		if !slices.Contains(upgrader.Subprotocols, subprotocol) {
			upgrader.Subprotocols = append(upgrader.Subprotocols, subprotocol)
		}
	}

	conn, err := upgrader.Upgrade(rw, r, options.ResponseHeader)
	if err != nil {
		return nil, err
	}

	return &inflationBoundConn{conn: conn}, nil
}

type inflationBoundConn struct {
	conn  *websocket.Conn
	limit int64
}

func (c *inflationBoundConn) Close() error { return c.conn.Close() }

func (c *inflationBoundConn) NextReader() (int, io.Reader, error) {
	messageType, r, err := c.conn.NextReader()
	if err != nil {
		if websocket.IsCloseError(err, websocket.CloseNormalClosure, websocket.CloseNoStatusReceived) {
			return messageType, r, transport.ErrWebsocketClosed
		}
		return messageType, r, err
	}
	if c.limit > 0 {
		r = &inflatedMessage{r: r, left: c.limit, conn: c.conn}
	}

	return messageType, r, nil
}

func (c *inflationBoundConn) WriteJSON(v any) error { return c.conn.WriteJSON(v) }

func (c *inflationBoundConn) WriteClose(closeCode int, message string) error {
	return c.conn.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(closeCode, message))
}

func (c *inflationBoundConn) Subprotocol() string { return c.conn.Subprotocol() }

func (c *inflationBoundConn) SetReadLimit(limit int64) {
	c.limit = limit
	c.conn.SetReadLimit(limit)
}

func (c *inflationBoundConn) SetReadDeadline(t time.Time) error { return c.conn.SetReadDeadline(t) }

type inflatedMessage struct {
	r    io.Reader
	left int64
	conn *websocket.Conn
}

func (m *inflatedMessage) Read(p []byte) (int, error) {
	n, err := m.r.Read(p)
	m.left -= int64(n)
	if m.left < 0 {
		_ = m.conn.WriteControl(websocket.CloseMessage,
			websocket.FormatCloseMessage(websocket.CloseMessageTooBig, ""), time.Now().Add(time.Second))
		return 0, websocket.ErrReadLimit
	}

	return n, err
}

// ServeGraphql is a function to perform graphql requests
// @Summary Perform graphql requests
// @Tags GraphQL
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param json body graphql.RawParams true "graphql request"
// @Success 200 {object} graphql.Response "graphql response"
// @Failure 400 {object} graphql.Response "invalid graphql request data"
// @Failure 403 {object} graphql.Response "unauthorized"
// @Failure 413 {object} graphql.Response "request body too large"
// @Failure 500 {object} graphql.Response "internal error on graphql request"
// @Router /graphql [post]
func (s *GraphqlService) ServeGraphql(c *gin.Context) {
	if !boundGraphqlBody(c) {
		return
	}

	uid := c.GetUint64("uid")
	tid := c.GetString("tid")
	privs := c.GetStringSlice("prm")

	savedCtx := c.Request.Context()
	defer func() {
		c.Request = c.Request.WithContext(savedCtx)
	}()

	ctx := savedCtx
	ctx = graph.SetUserID(ctx, uid)
	ctx = graph.SetUserType(ctx, tid)
	ctx = graph.SetUserPermissions(ctx, privs)
	c.Request = c.Request.WithContext(ctx)

	s.srv.ServeHTTP(c.Writer, c.Request)
}

func boundGraphqlBody(c *gin.Context) bool {
	if c.Request.Body == nil || c.Request.Body == http.NoBody {
		return true
	}

	body, err := io.ReadAll(io.LimitReader(c.Request.Body, maxGraphqlBodyBytes+1))
	if err != nil {
		refuseGraphqlRequest(c, http.StatusBadRequest, "request body could not be read", gqlCodeBadRequest)
		return false
	}
	if len(body) > maxGraphqlBodyBytes {
		refuseGraphqlRequest(c, http.StatusRequestEntityTooLarge,
			fmt.Sprintf("request body exceeds %d bytes", maxGraphqlBodyBytes), gqlCodePayloadTooLarge)
		return false
	}

	if (transport.POST{}).Supports(c.Request) {
		decoder := json.NewDecoder(bytes.NewReader(body))
		decoder.UseNumber()
		var params graphql.RawParams
		if err := decoder.Decode(&params); err != nil {
			refuseGraphqlRequest(c, http.StatusBadRequest,
				fmt.Sprintf("request body is not a GraphQL request: %v", err), gqlCodeBadRequest)
			return false
		}
	}

	c.Request.Body = io.NopCloser(bytes.NewReader(body))
	return true
}

func refuseGraphqlRequest(c *gin.Context, status int, message, code string) {
	c.AbortWithStatusJSON(status, graphql.Response{Errors: gqlerror.List{{
		Message:    message,
		Extensions: map[string]any{"code": code},
	}}})
}

func (s *GraphqlService) ServeGraphqlPlayground(c *gin.Context) {
	s.play.ServeHTTP(c.Writer, c.Request)
}

func newOriginValidator(origins []string) *originValidator {
	var wRules [][]string

	for _, o := range origins {
		if !strings.Contains(o, "*") {
			continue
		}

		if c := strings.Count(o, "*"); c > 1 {
			continue
		}

		i := strings.Index(o, "*")
		if i == 0 {
			wRules = append(wRules, []string{"*", o[1:]})
			continue
		}
		if i == (len(o) - 1) {
			wRules = append(wRules, []string{o[:i], "*"})
			continue
		}

		wRules = append(wRules, []string{o[:i], o[i+1:]})
	}

	return &originValidator{
		allowAll:  slices.Contains(origins, "*"),
		allowed:   origins,
		wildcards: wRules,
		wrappers:  []string{"http://", "https://", "ws://", "wss://"},
	}
}

func (ov *originValidator) validateOrigin(origin, host string) bool {
	if ov.allowAll {
		// CORS for origin '*' is allowed
		return true
	}

	if len(origin) == 0 {
		// request is not a CORS request
		return true
	}

	for _, wrapper := range ov.wrappers {
		if origin == wrapper+host {
			// request is not a CORS request but have origin header
			return true
		}
	}

	if slices.Contains(ov.allowed, origin) {
		return true
	}

	for _, w := range ov.wildcards {
		if w[0] == "*" && strings.HasSuffix(origin, w[1]) {
			return true
		}
		if w[1] == "*" && strings.HasPrefix(origin, w[0]) {
			return true
		}
		if strings.HasPrefix(origin, w[0]) && strings.HasSuffix(origin, w[1]) {
			return true
		}
	}

	return false
}
