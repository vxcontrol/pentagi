# PentAGI agent plugin

Skills for coding agents that deploy, configure, and run [PentAGI](https://pentagi.com) — a self-hosted multi-agent system for autonomous penetration testing. Host listings install the same skills under `skills/`.

Primary marketplace entry: [`.agents/plugins/marketplace.json`](../../.agents/plugins/marketplace.json). Claude Code and Codex manifests are included for those agents; they are not required for hosts that already read the agents marketplace.

```sh
# Add this repository as a marketplace, then install pentagi@pentagi
```

Claude Code example:

```sh
claude plugin marketplace add GamerDubz/pentagi
claude plugin install pentagi@pentagi
```

Codex example:

```sh
codex plugin marketplace add GamerDubz/pentagi
codex plugin add pentagi@pentagi
```

This plugin ships no MCP server. PentAGI's open-source tree does not publish a first-party MCP server; Enterprise MCP support is separate from this skill pack.
