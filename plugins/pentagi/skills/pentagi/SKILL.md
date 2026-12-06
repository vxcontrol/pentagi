---
name: pentagi
description: Work with PentAGI (vxcontrol/pentagi), the self-hosted multi-agent penetration testing platform. Use when installing or configuring PentAGI, creating flows, choosing LLM providers, calling its REST or GraphQL APIs, or when the user mentions PentAGI, vxcontrol/pentagi, or autonomous pentesting with Docker sandboxes.
---

# PentAGI

PentAGI is an open-source, self-hosted multi-agent system for autonomous penetration testing. A user describes a target and a goal in plain language; specialist agents plan the work, run tools such as nmap, Metasploit and sqlmap inside per-flow Docker sandboxes, store results in PostgreSQL with pgvector, and produce a report.

Developed by [VXControl](https://vxcontrol.com). Product site: [pentagi.com](https://pentagi.com). Source: [github.com/vxcontrol/pentagi](https://github.com/vxcontrol/pentagi).

## When to use which skill

| Goal | Skill |
| --- | --- |
| Install or bring the stack up | `pentagi-deploy` |
| LLM providers, search engines, security env vars, optional stacks | `pentagi-configure` |
| Create flows, steer with the Assistant, reports, API tokens | `pentagi-flows` |

Read the matching skill before inventing commands. Prefer the repository README and `backend/docs/` over guessing.

## Hard rules

- Only test systems the user owns or is explicitly authorized to assess. Acceptable use is in `EULA.md`.
- Do not invent environment variable names. Authoritative lists live in `.env.example`, `backend/docs/config.md`, and the README provider sections.
- At least one LLM provider must be configured or PentAGI will not run useful work.
- Default UI bind is localhost HTTPS on port `8443` (`https://localhost:8443`). Default local admin is `admin@pentagi.com` / `admin` — change it on first login.
- This open-source tree does not ship a first-party MCP server. Do not add a root `.mcp.json` for this plugin.

## Quick orientation

```text
backend/     Go REST + GraphQL API (cmd/pentagi, pkg/…)
frontend/    React + TypeScript web UI
docker-compose.yml
docker-compose-observability.yml
docker-compose-langfuse.yml
docker-compose-graphiti.yml
.env.example
examples/guides/installation_configuration.md
```

Community: [Discord](https://discord.gg/2xrMh7qX6m), [Telegram](https://t.me/+Ka9i6CNwe71hMWQy). Contact: `info@pentagi.com`, `info@vxcontrol.com`.
