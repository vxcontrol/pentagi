---
name: pentagi-configure
description: Configure PentAGI LLM providers, embeddings, search engines, security environment variables, and optional Graphiti, Langfuse, or observability stacks. Use when editing .env, choosing OPEN_AI_KEY or other provider keys, or enabling search and monitoring.
---

# Configure PentAGI

Authoritative references:

- `.env.example` in the repository root
- `backend/docs/config.md`
- README sections under Custom LLM Provider Configuration and Advanced Setup
- Walkthrough: `examples/guides/installation_configuration.md`

Configuration is environment variables (and a few mounted YAML files). The web UI manages provider *profiles*, prompts, and API tokens after the server is up; connection credentials and most integrations stay server-side.

## Always set before real use

- `PUBLIC_URL` — real URL browsers load (hostname or IP, never `0.0.0.0`)
- `CORS_ORIGINS` — comma-separated origins that will call the UI
- `COOKIE_SIGNING_SALT` — change from the example default
- `PENTAGI_POSTGRES_USER` / `PENTAGI_POSTGRES_PASSWORD`
- `TENANT_ID` — leave empty unless sharing external resources across instances

## LLM providers (at least one)

Exact variable names from `.env.example` / README:

| Provider | Primary variables |
| --- | --- |
| OpenAI | `OPEN_AI_KEY`, optional `OPEN_AI_SERVER_URL` |
| Anthropic | `ANTHROPIC_API_KEY`, optional `ANTHROPIC_SERVER_URL` (WIF when the key is empty) |
| Gemini | `GEMINI_API_KEY`, optional `GEMINI_SERVER_URL` |
| AWS Bedrock | `BEDROCK_REGION` plus one of `BEDROCK_DEFAULT_AUTH=true`, `BEDROCK_BEARER_TOKEN`, or static `BEDROCK_ACCESS_KEY_ID` / `BEDROCK_SECRET_ACCESS_KEY`; optional `BEDROCK_CONFIG_PATH` |
| Ollama | `OLLAMA_SERVER_URL`, optional `OLLAMA_SERVER_API_KEY` (cloud), `OLLAMA_SERVER_MODEL`, `OLLAMA_SERVER_CONFIG_PATH` |
| DeepSeek / GLM / Kimi / Qwen / MiniMax / Mistral / xAI | `DEEPSEEK_API_KEY`, `GLM_API_KEY`, `KIMI_API_KEY`, `QWEN_API_KEY`, `MINIMAX_API_KEY`, `MISTRAL_API_KEY`, `XAI_API_KEY` |
| Custom OpenAI-compatible | `LLM_SERVER_URL`, `LLM_SERVER_KEY`, `LLM_SERVER_MODEL`, `LLM_SERVER_CONFIG_PATH` (experimental; can change) |

After credentials are in place, verify agents with `ctester` from `backend/` or the running container:

```bash
go run ./cmd/ctester -verbose
docker exec -it pentagi /opt/pentagi/bin/ctester -verbose
```

Filter with `-type` for a provider. Full flags: README “Testing LLM Agents”.

Local production-grade example: `examples/guides/vllm-qwen35-27b-fp8.md`.

## Embeddings

Defaults to OpenAI. When `EMBEDDING_URL` and `EMBEDDING_KEY` are empty and `EMBEDDING_PROVIDER=openai`, embedding calls fall back to `OPEN_AI_SERVER_URL` and `OPEN_AI_KEY`.

Relevant variables: `EMBEDDING_PROVIDER`, `EMBEDDING_MODEL`, `EMBEDDING_URL`, `EMBEDDING_KEY`, `EMBEDDING_BATCH_SIZE`, `EMBEDDING_MAX_TEXT_BYTES`, `EMBEDDING_STRIP_NEW_LINES`.

```bash
go run ./cmd/etester test -verbose
docker exec -it pentagi /opt/pentagi/bin/etester test -verbose
```

Changing embedding model later needs flush/reindex via `etester` (destructive). See README “Embedding Configuration and Testing”.

## Search engines (optional)

Agents call the single `web_search` tool; engines are selected by mode inside the backend. Configure what you need in `.env`:

- `DUCKDUCKGO_ENABLED`, `DUCKDUCKGO_REGION`, `DUCKDUCKGO_SAFESEARCH`, `DUCKDUCKGO_TIME_RANGE`
- `SPLOITUS_ENABLED`
- `GOOGLE_API_KEY`, `GOOGLE_CX_KEY`
- `TAVILY_API_KEY`
- `FIRECRAWL_API_KEY`, `FIRECRAWL_API_URL`
- `TRAVERSAAL_API_KEY`
- `PERPLEXITY_API_KEY`, `PERPLEXITY_MODEL`, `PERPLEXITY_CONTEXT_SIZE`
- `SEARXNG_URL`, `SEARXNG_CATEGORIES`, `SEARXNG_LANGUAGE`, `SEARXNG_SAFESEARCH`, `SEARXNG_TIME_RANGE`, `SEARXNG_TIMEOUT`
- Internal browser-analytics fallback (off by default): `WEB_SEARCH_INTERNAL_ENABLED`, `WEB_SEARCH_INTERNAL_MAX_SITES`, `WEB_SEARCH_INTERNAL_MAX_SITE_BYTES`

## Scraper and assistant defaults

- `SCRAPER_PUBLIC_URL`, `SCRAPER_PRIVATE_URL`
- `ASSISTANT_USE_AGENTS` — default `false`; only sets the initial “Use Agents” toggle for new assistants

## Optional integrations

- Graphiti knowledge graph: `GRAPHITI_ENABLED`, `GRAPHITI_URL`, `GRAPHITI_TIMEOUT`, plus Neo4j `NEO4J_*` when using `docker-compose-graphiti.yml`
- Langfuse: `docker-compose-langfuse.yml` and the Langfuse env block in docs
- Observability: `docker-compose-observability.yml`

Bring core Compose up before the overlay files so shared networks exist.

## Proxy note

`PROXY_URL` proxies the backend’s own HTTP calls to LLM/embedding providers, search engines (including self-hosted Ollama/SearXNG), and update checks. It does **not** cover sandbox containers, scraper, Graphiti, OAuth, or Langfuse/OTel export.

## What the web UI already owns

After login: **Settings → Providers** (user provider profiles), **Settings → Prompts**, **Settings → PentAGI API** (Bearer tokens). Do not tell users to put API tokens in `.env`.

## Next

Skill `pentagi-flows` for creating flows and using the APIs.
