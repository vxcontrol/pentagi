package searchers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"text/template"

	"pentagi/pkg/config"
	"pentagi/pkg/database"
	obs "pentagi/pkg/observability"
	"pentagi/pkg/observability/langfuse"
	"pentagi/pkg/system"

	"github.com/sirupsen/logrus"
)

const (
	tinyfishSearchURL = "https://api.search.tinyfish.ai"
	tinyfishFetchURL  = "https://api.fetch.tinyfish.ai"

	// The Fetch API reads at most this many URLs per request.
	tinyfishMaxFetchURLs = 10

	// A page slower than this is reported in errors[] and the rest of the batch
	// still returns. Without it one hanging page can fail the whole batch.
	tinyfishPageTimeoutMs = 30000
)

type tinyfishSearchResult struct {
	Query   string                `json:"query"`
	Results []tinyfishSearchEntry `json:"results"`
}

type tinyfishSearchEntry struct {
	Position int    `json:"position"`
	Title    string `json:"title"`
	URL      string `json:"url"`
	Snippet  string `json:"snippet"`
	SiteName string `json:"site_name"`
	Date     string `json:"date"`
}

type tinyfishFetchRequest struct {
	URLs            []string `json:"urls"`
	Format          string   `json:"format"`
	PerURLTimeoutMs int      `json:"per_url_timeout_ms"`
}

type tinyfishFetchResult struct {
	Results []tinyfishFetchedPage `json:"results"`
	Errors  []tinyfishFetchError  `json:"errors"`
}

type tinyfishFetchError struct {
	URL   string `json:"url"`
	Error string `json:"error"`
}

type tinyfishFetchedPage struct {
	URL      string `json:"url"`
	FinalURL string `json:"final_url"`
	Title    string `json:"title"`
	Text     string `json:"text"`
}

type tinyfishDoc struct {
	Title    string
	URL      string
	Snippet  string
	Date     string
	Markdown string
}

type tinyfish struct {
	cfg        *config.Config
	summarizer SummarizeHandler
}

// NewTinyFish returns a searcher that finds results with the TinyFish Search API
// and reads each result page as markdown with the TinyFish Fetch API (one batched
// call), the same search-then-read shape as the Firecrawl engine.
func NewTinyFish(cfg *config.Config, summarizer SummarizeHandler) Searcher {
	return &tinyfish{
		cfg:        cfg,
		summarizer: summarizer,
	}
}

func (t *tinyfish) Engine() database.SearchengineType {
	return database.SearchengineTypeTinyfish
}

func (t *tinyfish) Handle(ctx context.Context, req Request) (string, error) {
	if !t.IsAvailable() {
		return "", ErrNotConfigured
	}

	ctx, observation := obs.Observer.NewObservation(ctx)
	logger := logrus.WithContext(ctx).WithFields(logrus.Fields{
		"engine":      "tinyfish",
		"query":       req.Query[:min(len(req.Query), 1000)],
		"max_results": req.MaxResults,
	})

	result, err := t.search(ctx, req.Query, req.MaxResults)
	if err != nil {
		observation.Event(
			langfuse.WithEventName("search engine error"),
			langfuse.WithEventInput(req.Query),
			langfuse.WithEventStatus(err.Error()),
			langfuse.WithEventLevel(langfuse.ObservationLevelWarning),
			langfuse.WithEventMetadata(langfuse.Metadata{
				"engine":      "tinyfish",
				"query":       req.Query,
				"max_results": req.MaxResults,
				"error":       err.Error(),
			}),
		)

		obs.LogErrorOrCancel(logger, err, "failed to search in tinyfish")
		return "", err
	}

	return result, nil
}

func (t *tinyfish) search(ctx context.Context, query string, maxResults int) (string, error) {
	client, err := system.GetHTTPClient(t.cfg)
	if err != nil {
		return "", Fatal(fmt.Errorf("failed to create http client: %w", err))
	}

	searchURL := tinyfishSearchURL + "/?" + url.Values{"query": {query}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, searchURL, nil)
	if err != nil {
		return "", Fatal(fmt.Errorf("failed to build request: %v", err))
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-API-Key", t.apiKey())

	resp, err := client.Do(req)
	if err != nil {
		return "", Retryable(fmt.Errorf("failed to do request: %v", err), 0)
	}
	defer resp.Body.Close()

	if err := tinyfishStatusError(resp.StatusCode, "tinyfish search"); err != nil {
		return "", err
	}

	var respBody tinyfishSearchResult
	if err := json.NewDecoder(resp.Body).Decode(&respBody); err != nil {
		return "", Fatal(fmt.Errorf("failed to decode response body: %v", err))
	}

	docs := make([]tinyfishDoc, 0, len(respBody.Results))
	for _, res := range respBody.Results {
		if len(docs) >= maxResults && maxResults > 0 {
			break
		}
		if strings.TrimSpace(res.URL) == "" {
			continue
		}
		docs = append(docs, tinyfishDoc{
			Title:   strings.TrimSpace(res.Title),
			URL:     strings.TrimSpace(res.URL),
			Snippet: strings.TrimSpace(res.Snippet),
			Date:    strings.TrimSpace(res.Date),
		})
	}

	// Page content is best effort: when Fetch fails the search results still
	// answer the query, so the error is logged and the links are returned.
	if err := t.fetchContent(ctx, client, docs); err != nil {
		logrus.WithContext(ctx).WithError(err).Warn("tinyfish fetch failed, returning search results only")
	}

	return t.buildTinyFishResult(ctx, query, docs), nil
}

func (t *tinyfish) fetchContent(ctx context.Context, client *http.Client, docs []tinyfishDoc) error {
	if len(docs) == 0 {
		return nil
	}

	urls := make([]string, 0, min(len(docs), tinyfishMaxFetchURLs))
	for _, doc := range docs[:min(len(docs), tinyfishMaxFetchURLs)] {
		urls = append(urls, doc.URL)
	}

	reqBody, err := json.Marshal(tinyfishFetchRequest{
		URLs:            urls,
		Format:          "markdown",
		PerURLTimeoutMs: tinyfishPageTimeoutMs,
	})
	if err != nil {
		return fmt.Errorf("failed to marshal fetch request: %v", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tinyfishFetchURL, bytes.NewReader(reqBody))
	if err != nil {
		return fmt.Errorf("failed to build fetch request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-API-Key", t.apiKey())

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to do fetch request: %v", err)
	}
	defer resp.Body.Close()

	if err := tinyfishStatusError(resp.StatusCode, "tinyfish fetch"); err != nil {
		return err
	}

	var respBody tinyfishFetchResult
	if err := json.NewDecoder(resp.Body).Decode(&respBody); err != nil {
		return fmt.Errorf("failed to decode fetch response: %v", err)
	}

	if len(respBody.Errors) > 0 {
		logrus.WithContext(ctx).WithField("errors", respBody.Errors).Debug("tinyfish could not read some pages")
	}

	byURL := make(map[string]string, len(respBody.Results))
	for _, page := range respBody.Results {
		byURL[page.URL] = page.Text
	}
	for i := range docs {
		docs[i].Markdown = byURL[docs[i].URL]
	}

	return nil
}

func tinyfishStatusError(status int, what string) error {
	if status == http.StatusOK {
		return nil
	}
	msg := what + " failed"
	if status == http.StatusUnauthorized {
		msg = what + " failed: API key is wrong"
	}
	return ClassifyHTTPStatus(status, msg)
}

func (t *tinyfish) buildTinyFishResult(ctx context.Context, query string, docs []tinyfishDoc) string {
	var writer strings.Builder
	writer.WriteString("# Links\n\n")

	isMarkdownExists := false
	for i, doc := range docs {
		fmt.Fprintf(&writer, "## %d. %s\n\n", i+1, doc.Title)
		fmt.Fprintf(&writer, "* URL %s\n", doc.URL)
		if doc.Date != "" {
			fmt.Fprintf(&writer, "* Date %s\n", doc.Date)
		}
		writer.WriteString("\n")
		if doc.Snippet != "" {
			fmt.Fprintf(&writer, "### Short content\n\n%s\n\n", doc.Snippet)
		}
		if doc.Markdown != "" {
			isMarkdownExists = true
		}
	}

	if isMarkdownExists && t.summarizer != nil {
		summarizePrompt, err := t.getSummarizePrompt(query, docs)
		if err != nil {
			writer.WriteString(t.getContentFromResults(docs))
		} else {
			summarizedContents, err := t.summarizer(ctx, summarizePrompt)
			if err != nil {
				writer.WriteString(t.getContentFromResults(docs))
			} else {
				fmt.Fprintf(&writer, "### Summarized Content\n\n%s\n\n", summarizedContents)
			}
		}
	} else {
		writer.WriteString(t.getContentFromResults(docs))
	}

	return writer.String()
}

func (t *tinyfish) getContentFromResults(docs []tinyfishDoc) string {
	var writer strings.Builder
	for i, doc := range docs {
		if doc.Markdown != "" {
			markdown := doc.Markdown[:min(len(doc.Markdown), maxRawContentLength)]
			fmt.Fprintf(&writer, "### Raw content for %d. %s\n\n%s\n\n", i+1, doc.Title, markdown)
		}
	}
	return writer.String()
}

// IDs are one-based to match the numbered links in the tool output.
type tinyfishPromptDoc struct {
	ID       int
	Title    string
	URL      string
	Markdown string
}

func (t *tinyfish) getSummarizePrompt(query string, docs []tinyfishDoc) (string, error) {
	templateText := `<instructions>
TASK: Summarize web search results for the following user query:

USER QUERY: "{{.Query}}"

DATA:
- <raw_content> tags contain web page content with attributes: id, title, url
- Content may include HTML, structured data, tables, or plain text

REQUIREMENTS:
1. Create concise summary (max {{.MaxLength}} chars) that DIRECTLY answers the user query
2. Preserve ALL critical facts, statistics, technical details, and numerical data
3. Maintain all actionable insights, procedures, or code examples exactly as presented
4. Keep ALL query-relevant information even if reducing overall length
5. Highlight authoritative information and note contradictions between sources
6. Cite sources using [Source #] format when presenting specific claims
7. Ensure the user query is fully addressed in the summary
8. NEVER remove information that answers the user's original question

FORMAT:
- Begin with a direct answer to the user query
- Organize thematically with clear structure using headings
- Keep bullet points and numbered lists for clarity and steps
- Include brief "Sources Overview" section identifying key references

The summary MUST provide complete answers to the user's query, preserving all relevant information.
</instructions>

{{range .Results}}
<raw_content id="{{.ID}}" title="{{.Title}}" url="{{.URL}}">
{{.Markdown}}
</raw_content>
{{end}}`

	promptDocs := make([]tinyfishPromptDoc, 0, len(docs))
	for i, doc := range docs {
		if doc.Markdown == "" {
			continue
		}
		promptDocs = append(promptDocs, tinyfishPromptDoc{
			ID:       i + 1,
			Title:    doc.Title,
			URL:      doc.URL,
			Markdown: doc.Markdown[:min(len(doc.Markdown), maxRawContentLength)],
		})
	}

	templateContext := map[string]any{
		"Query":     query,
		"MaxLength": maxRawContentLength,
		"Results":   promptDocs,
	}

	tmpl, err := template.New("summarize").Parse(templateText)
	if err != nil {
		return "", fmt.Errorf("error creating template: %v", err)
	}

	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, templateContext); err != nil {
		return "", fmt.Errorf("error executing template: %v", err)
	}

	return buf.String(), nil
}

func (t *tinyfish) IsAvailable() bool {
	return t.apiKey() != ""
}

func (t *tinyfish) apiKey() string {
	if t.cfg == nil {
		return ""
	}

	return t.cfg.TinyfishAPIKey
}
