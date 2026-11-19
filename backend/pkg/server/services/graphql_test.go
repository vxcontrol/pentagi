package services

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func paddedGraphqlBody(t *testing.T, size int) []byte {
	t.Helper()

	const head, tail = `{"query":"{ __typename }","variables":{"pad":"`, `"}}`
	require.GreaterOrEqual(t, size, len(head)+len(tail))

	return []byte(head + strings.Repeat("x", size-len(head)-len(tail)) + tail)
}

func TestGraphql_ServeGraphql_BoundsTheRequestBody(t *testing.T) {
	const limit = 16 << 20
	svc := newBareGraphql(t)

	for _, tc := range []struct {
		name     string
		size     int
		wantCode int
	}{
		{"a body of exactly the limit is served", limit, http.StatusOK},
		{"one byte past the limit is refused", limit + 1, http.StatusRequestEntityTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/graphql", bytes.NewReader(paddedGraphqlBody(t, tc.size)))
			req.Header.Set("Content-Type", "application/json")

			w := serveGraphql(svc, req)

			require.Equal(t, tc.wantCode, w.Code, w.Body.String())
			var answer gqlAnswer
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &answer))
			if tc.wantCode == http.StatusOK {
				assert.Empty(t, answer.Errors)
				assert.JSONEq(t, `"Query"`, string(answer.Data["__typename"]))
				return
			}
			assert.Nil(t, answer.Data, "a refused request is not executed")
			require.Len(t, answer.Errors, 1)
			assert.Equal(t, "PAYLOAD_TOO_LARGE", answer.Errors[0].Extensions["code"])
		})
	}
}

func TestGraphql_ServeGraphql_RefusesAnUndecodableBodyWithoutQuotingIt(t *testing.T) {
	const marker = "operator-secret-7f3a"
	svc := newBareGraphql(t)

	for _, tc := range []struct {
		name     string
		body     string
		wantCode int
	}{
		{"a body that is not JSON", `{"query":"{ __typename }","variables":{"token":"` + marker + `"`, http.StatusBadRequest},
		{"JSON of the wrong shape", `{"query":["` + marker + `"]}`, http.StatusBadRequest},
		{"bytes after the request are ignored, as gqlgen ignores them", `{"query":"{ __typename }"} ` + marker, http.StatusOK},
		{"a number past float64 is kept as written", `{"query":"{ __typename }","variables":{"n":1e400}}`, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/graphql", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")

			w := serveGraphql(svc, req)

			require.Equal(t, tc.wantCode, w.Code, w.Body.String())
			var answer gqlAnswer
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &answer))
			if tc.wantCode == http.StatusOK {
				assert.Empty(t, answer.Errors)
				assert.JSONEq(t, `"Query"`, string(answer.Data["__typename"]))
				return
			}
			assert.NotContains(t, w.Body.String(), marker)
			require.Len(t, answer.Errors, 1)
			assert.Equal(t, "BAD_REQUEST", answer.Errors[0].Extensions["code"])
		})
	}
}

func openGraphqlSocket(t *testing.T, compress bool) *websocket.Conn {
	t.Helper()

	svc := newBareGraphql(t)
	engine := gin.New()
	engine.Use(func(c *gin.Context) {
		c.Set("uid", uint64(1))
		c.Next()
	})
	engine.GET("/graphql", svc.ServeGraphql)
	server := httptest.NewServer(engine)
	t.Cleanup(server.Close)

	dialer := websocket.Dialer{
		Subprotocols:      []string{"graphql-transport-ws"},
		HandshakeTimeout:  10 * time.Second,
		EnableCompression: compress,
	}
	conn, resp, err := dialer.Dial("ws"+strings.TrimPrefix(server.URL, "http")+"/graphql", nil)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	t.Cleanup(func() { _ = conn.Close() })

	require.NoError(t, conn.SetReadDeadline(time.Now().Add(5*time.Minute)))
	require.NoError(t, conn.WriteJSON(map[string]string{"type": "connection_init"}))
	var ack struct {
		Type string `json:"type"`
	}
	require.NoError(t, conn.ReadJSON(&ack))
	require.Equal(t, "connection_ack", ack.Type)

	return conn
}

func readPastGraphqlPings(conn *websocket.Conn) ([]byte, error) {
	for {
		_, frame, err := conn.ReadMessage()
		if err != nil {
			return nil, err
		}

		var message struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(frame, &message) != nil || message.Type != "ping" {
			return frame, nil
		}
		_ = conn.WriteJSON(map[string]string{"type": "pong"})
	}
}

func subscribeGraphqlSocket(t *testing.T, query string) gqlAnswer {
	t.Helper()

	conn := openGraphqlSocket(t, false)
	require.NoError(t, conn.WriteJSON(map[string]any{
		"id": "1", "type": "subscribe", "payload": map[string]any{"query": query},
	}))
	raw, err := readPastGraphqlPings(conn)
	require.NoError(t, err)

	var frame struct {
		ID      string          `json:"id"`
		Type    string          `json:"type"`
		Payload json.RawMessage `json:"payload"`
	}
	require.NoError(t, json.Unmarshal(raw, &frame), string(raw))
	require.Equal(t, "1", frame.ID)

	var answer gqlAnswer
	if frame.Type == "error" {
		require.NoError(t, json.Unmarshal(frame.Payload, &answer.Errors), string(raw))
		return answer
	}
	require.NoError(t, json.Unmarshal(frame.Payload, &answer), string(raw))
	return answer
}

func paddedGraphqlSubscribe(size int) []byte {
	const head = `{"id":"1","type":"subscribe","payload":{"query":"{ __typename }","variables":{"pad":"`
	const tail = `"}}}`

	return []byte(head + strings.Repeat("x", size-len(head)-len(tail)) + tail)
}

func TestGraphql_ServeGraphql_HoldsAWebSocketMessageToTheBodyLimit(t *testing.T) {
	const limit = 16 << 20

	t.Run("a message of exactly the limit is answered", func(t *testing.T) {
		conn := openGraphqlSocket(t, false)

		require.NoError(t, conn.WriteMessage(websocket.TextMessage, paddedGraphqlSubscribe(limit)))
		frame, err := readPastGraphqlPings(conn)
		require.NoError(t, err)
		var reply struct {
			ID   string `json:"id"`
			Type string `json:"type"`
		}
		require.NoError(t, json.Unmarshal(frame, &reply))
		assert.Equal(t, "1", reply.ID)
		assert.Equal(t, "next", reply.Type)
	})

	for _, tc := range []struct {
		name     string
		compress bool
	}{
		{"one byte past the limit closes the socket", false},
		{"a compressed message that inflates past the limit closes the socket", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := openGraphqlSocket(t, tc.compress)

			require.NoError(t, conn.WriteMessage(websocket.TextMessage, paddedGraphqlSubscribe(limit+1)))
			_, err := readPastGraphqlPings(conn)
			var closed *websocket.CloseError
			require.ErrorAs(t, err, &closed)
			assert.Equal(t, websocket.CloseMessageTooBig, closed.Code)
		})
	}
}

func TestGraphql_NewGraphqlService_ClosesASocketWithoutAUser(t *testing.T) {
	svc := newBareGraphql(t)
	recovered := make(chan any, 1)
	svc.srv.SetRecoverFunc(func(_ context.Context, err any) error {
		recovered <- err
		return errors.New("internal system error")
	})
	// ServeGraphql always puts a user in the context, so the socket is served without it.
	server := httptest.NewServer(svc.srv)
	t.Cleanup(server.Close)

	dialer := websocket.Dialer{Subprotocols: []string{"graphql-transport-ws"}, HandshakeTimeout: 10 * time.Second}
	conn, resp, err := dialer.Dial("ws"+strings.TrimPrefix(server.URL, "http")+"/graphql", nil)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	t.Cleanup(func() { _ = conn.Close() })
	require.NoError(t, conn.WriteJSON(map[string]string{"type": "connection_init"}))

	read := make(chan error, 1)
	go func() {
		_, err := readPastGraphqlPings(conn)
		read <- err
	}()

	select {
	case panicked := <-recovered:
		t.Fatalf("the refused socket panicked its handler: %v", panicked)
	case err := <-read:
		var closed *websocket.CloseError
		require.ErrorAs(t, err, &closed)
		assert.Equal(t, websocket.CloseNormalClosure, closed.Code)
	case <-time.After(30 * time.Second):
		t.Fatal("the refused socket was neither closed nor answered within 30s")
	}
}
