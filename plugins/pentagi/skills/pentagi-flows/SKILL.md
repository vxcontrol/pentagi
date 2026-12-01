---
name: pentagi-flows
description: Create and steer PentAGI penetration-testing flows, use the Assistant view, manage flow files, generate reports, and call REST or GraphQL APIs with Bearer tokens. Use for authorized assessments only.
---

# Run PentAGI flows

Source of truth: README “How to Use PentAGI After Login” and “API Access”. Acceptable use: `EULA.md`. Only assess systems the user owns or is explicitly authorized to test.

## Create a flow (UI)

1. Open **Flows** → **New Flow**.
2. Choose mode:
   - **Automation** — autonomous end-to-end execution
   - **Assistant** — interactive steering; optional **Use Agents** toggle delegates to specialist sub-agents
3. Select the LLM provider for this flow.
4. Describe target, assessment type, scope / rules of engagement, and expected output in natural language.

Example prompt shape from the README:

```text
Assess https://target.example for common web application vulnerabilities. Focus on authentication, file handling, and injection issues. Stay within the provided target only and summarize confirmed findings with reproduction steps.
```

Templates: use the new-flow template picker, or start from `examples/prompts/base_web_pentest.md`. Templates only prefill text — plain language is enough.

## Monitor and report

On the flow page, follow messages, agent activity, tasks/subtasks, tool and terminal output. When results exist, use **Report** to open a web view, copy Markdown, or download Markdown or PDF. JSON flow-report export is not a documented UI format today.

## Assistant view

Each flow has an **Assistant** view to inspect state, stop the current task, submit follow-ups, or patch remaining subtasks before the next step. Treat it as an explicit control path for the current engagement, not a background queue.

## Flow files

The **Files** tab is scoped to `{dataDir}/flow-{id}-data/`:

| Source | Host / container role |
| --- | --- |
| Uploads | UI upload → also `/work/uploads/` in a running agent container |
| Resources | Copied from the user resource library → `/work/resources/` |
| Container | Point-in-time pulls from the container; read-only on the flow side; not pushed back |

Uploads/resources are listed to agents via the `{{.UserFiles}}` prompt block. Limits include 300 MB per file and up to 1000 files / 2 GB per upload request; names capped at 255 bytes. Deleting a flow removes DB/memory rows but does not yet remove `flow-{id}-data/` on disk.

## API access

Create tokens in **Settings → PentAGI API** (shown once). Send as Bearer:

```bash
curl https://your-pentagi-instance:8443/api/v1/flows \
  -H "Authorization: Bearer YOUR_API_TOKEN"
```

GraphQL create-flow shape from the README:

```graphql
mutation CreateFlow($provider: String!, $input: String!) {
  createFlow(modelProvider: $provider, input: $input) {
    id
    title
    status
  }
}
```

Explore OpenAPI at `https://localhost:8443/api/v1/swagger/index.html` on a running instance. Tokens inherit the creating user’s role permissions; use HTTPS only.

## Capability boundaries (do not oversell)

- Autonomous / assistant-guided pentesting platform — not a CALDERA-style BAS product with predefined adversary campaigns.
- Provider flexibility is built-in providers plus custom OpenAI-compatible endpoints (see README and the vLLM guide).
- Enterprise features mentioned in overview prose (profiles, plugins, MCP servers, attack-chain view) are not assumed present in this open-source skill pack.

## Related skills

Deploy with `pentagi-deploy`. Wire providers and env with `pentagi-configure`.
