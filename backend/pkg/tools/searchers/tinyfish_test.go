package searchers

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"pentagi/pkg/config"
	"pentagi/pkg/database"
)

// tinyfishUpstream answers the Search API (GET) and the Fetch API (POST) behind one proxy.
type tinyfishUpstream struct {
	mu           sync.Mutex
	searchStatus int
	searchBody   string
	fetchStatus  int
	fetchBody    string

	searchHits  int
	searchQuery string
	searchPath  string
	searchKey   string
	fetchHits   int
	fetchKey    string
	fetchURLs   []string
	fetchFormat string
	fetchLimit  int
}

func (u *tinyfishUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	payload, _ := io.ReadAll(r.Body)

	u.mu.Lock()
	defer u.mu.Unlock()
	switch r.Method {
	case http.MethodGet:
		u.searchHits++
		u.searchPath, u.searchQuery, u.searchKey = r.URL.Path, r.URL.Query().Get("query"), r.Header.Get("X-API-Key")
		w.WriteHeader(u.searchStatus)
		_, _ = io.WriteString(w, u.searchBody)
	case http.MethodPost:
		u.fetchHits++
		u.fetchKey = r.Header.Get("X-API-Key")
		var req struct {
			URLs   []string `json:"urls"`
			Format string   `json:"format"`
			Limit  int      `json:"per_url_timeout_ms"`
		}
		_ = json.Unmarshal(payload, &req)
		u.fetchURLs, u.fetchFormat, u.fetchLimit = req.URLs, req.Format, req.Limit
		w.WriteHeader(u.fetchStatus)
		_, _ = io.WriteString(w, u.fetchBody)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

const tinyfishSearchBody = `{"query":"q","results":[` +
	`{"position":1,"site_name":"go.dev","title":"The Go Programming Language","url":"https://go.dev/","snippet":"Build simple, secure, scalable systems with Go.","date":"2026-11-02"},` +
	`{"position":2,"title":"No URL","url":"  ","snippet":"dropped"},` +
	`{"position":3,"title":"A Tour of Go","url":"https://go.dev/tour/","snippet":"Interactive tutorial"},` +
	`{"position":4,"title":"Beyond the limit","url":"https://example.com/4","snippet":"cut"}],"total_results":4,"page":0}`

func newTinyFishForTest(t *testing.T, up *tinyfishUpstream, summarizer SummarizeHandler) Searcher {
	t.Helper()
	p := newTestProxy(t, "api.", up)
	return NewTinyFish(&config.Config{
		TinyfishAPIKey:    "tf-test-key",
		ProxyURL:          p.URL(),
		ExternalSSLCAPath: p.CACertPath(),
	}, summarizer)
}

func TestTinyFish_Handle_SearchesThenReadsThePagesInOneFetch(t *testing.T) {
	up := &tinyfishUpstream{
		searchStatus: http.StatusOK,
		searchBody:   tinyfishSearchBody,
		fetchStatus:  http.StatusOK,
		fetchBody:    `{"results":[{"url":"https://go.dev/tour/","title":"A Tour of Go","text":"Welcome to a tour of the Go programming language."}],"errors":[{"url":"https://go.dev/","error":"page_not_found","status":404}]}`,
	}
	tf := newTinyFishForTest(t, up, nil)
	if tf.Engine() != database.SearchengineTypeTinyfish {
		t.Errorf("Engine() = %q, want tinyfish", tf.Engine())
	}

	got, err := tf.Handle(t.Context(), Request{Query: "golang tour", MaxResults: 2})
	if err != nil {
		t.Fatalf("Handle() unexpected error: %v", err)
	}

	if up.searchHits != 1 || up.searchPath != "/" || up.searchQuery != "golang tour" || up.searchKey != "tf-test-key" {
		t.Errorf("search request = %d hits, path %q, query %q, key %q", up.searchHits, up.searchPath, up.searchQuery, up.searchKey)
	}
	if up.fetchHits != 1 || up.fetchKey != "tf-test-key" || up.fetchFormat != "markdown" || up.fetchLimit != 30000 {
		t.Errorf("fetch request = %d hits, key %q, format %q, page timeout %d ms", up.fetchHits, up.fetchKey, up.fetchFormat, up.fetchLimit)
	}
	if want := []string{"https://go.dev/", "https://go.dev/tour/"}; strings.Join(up.fetchURLs, " ") != strings.Join(want, " ") {
		t.Errorf("fetched URLs = %v, want %v", up.fetchURLs, want)
	}

	for _, want := range []string{
		"# Links",
		"## 1. The Go Programming Language",
		"* URL https://go.dev/\n* Date 2026-11-02",
		"## 2. A Tour of Go",
		"### Raw content for 2. A Tour of Go\n\nWelcome to a tour of the Go programming language.",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("Handle() result misses %q:\n%s", want, got)
		}
	}
	for _, unwanted := range []string{"No URL", "https://example.com/4", "Raw content for 1."} {
		if strings.Contains(got, unwanted) {
			t.Errorf("Handle() result contains %q:\n%s", unwanted, got)
		}
	}
}

func TestTinyFish_Handle_SummarizesThePageContent(t *testing.T) {
	up := &tinyfishUpstream{
		searchStatus: http.StatusOK,
		searchBody:   tinyfishSearchBody,
		fetchStatus:  http.StatusOK,
		fetchBody:    `{"results":[{"url":"https://go.dev/","title":"Go","text":"Go page body"}]}`,
	}
	var prompt string
	tf := newTinyFishForTest(t, up, func(_ context.Context, p string) (string, error) {
		prompt = p
		return "summary of the sources", nil
	})

	got, err := tf.Handle(t.Context(), Request{Query: "golang", MaxResults: 5})
	if err != nil {
		t.Fatalf("Handle() unexpected error: %v", err)
	}

	if !strings.Contains(prompt, `USER QUERY: "golang"`) ||
		!strings.Contains(prompt, `<raw_content id="1" title="The Go Programming Language" url="https://go.dev/">`) ||
		!strings.Contains(prompt, "Go page body") {
		t.Errorf("summarizer prompt misses the query or the page:\n%s", prompt)
	}
	if !strings.Contains(got, "### Summarized Content\n\nsummary of the sources") || strings.Contains(got, "Raw content for") {
		t.Errorf("Handle() did not use the summary:\n%s", got)
	}
}

func TestTinyFish_Handle_ReturnsTheLinksWhenFetchFails(t *testing.T) {
	up := &tinyfishUpstream{
		searchStatus: http.StatusOK,
		searchBody:   tinyfishSearchBody,
		fetchStatus:  http.StatusInternalServerError,
		fetchBody:    `{"error":"boom"}`,
	}
	tf := newTinyFishForTest(t, up, nil)

	got, err := tf.Handle(t.Context(), Request{Query: "golang", MaxResults: 3})
	if err != nil {
		t.Fatalf("Handle() unexpected error: %v", err)
	}
	if up.fetchHits != 1 || !strings.Contains(got, "https://go.dev/tour/") || strings.Contains(got, "Raw content") {
		t.Errorf("Handle() = %q after %d fetches; want the links and no page content", got, up.fetchHits)
	}
}

func TestTinyFish_Handle_ClassifiesSearchErrors(t *testing.T) {
	for _, tt := range []struct {
		name          string
		status        int
		body          string
		wantRetryable bool
		wantText      string
	}{
		{name: "a rejected key is fatal", status: http.StatusUnauthorized, body: `{"error":{"code":"INVALID_API_KEY"}}`, wantText: "API key is wrong"},
		{name: "a rate limit is retryable", status: http.StatusTooManyRequests, wantRetryable: true, wantText: "HTTP 429"},
		{name: "an upstream 502 is retryable", status: http.StatusBadGateway, wantRetryable: true, wantText: "HTTP 502"},
		{name: "a malformed body is fatal", status: http.StatusOK, body: `<html>`, wantText: "failed to decode"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			up := &tinyfishUpstream{searchStatus: tt.status, searchBody: tt.body, fetchStatus: http.StatusOK}
			tf := newTinyFishForTest(t, up, nil)

			got, err := tf.Handle(t.Context(), Request{Query: "golang", MaxResults: 5})

			if got != "" || err == nil || !strings.Contains(err.Error(), tt.wantText) {
				t.Fatalf("Handle() = %q, %v; want no result and an error containing %q", got, err, tt.wantText)
			}
			if IsRetryable(err) != tt.wantRetryable || IsFatal(err) == tt.wantRetryable {
				t.Errorf("Handle() error retryable = %v, fatal = %v; want retryable %v", IsRetryable(err), IsFatal(err), tt.wantRetryable)
			}
			if up.fetchHits != 0 {
				t.Errorf("fetch called %d times after a failed search", up.fetchHits)
			}
			if strings.Contains(err.Error(), "tf-test-key") {
				t.Errorf("error carries the API key: %v", err)
			}
		})
	}
}

func TestTinyFish_Handle_RefusesWithoutAnAPIKey(t *testing.T) {
	tf := NewTinyFish(&config.Config{}, nil)

	if tf.IsAvailable() {
		t.Error("IsAvailable() = true without TINYFISH_API_KEY")
	}
	if _, err := tf.Handle(t.Context(), Request{Query: "golang", MaxResults: 5}); !errors.Is(err, ErrNotConfigured) {
		t.Errorf("Handle() error = %v, want ErrNotConfigured", err)
	}
}
