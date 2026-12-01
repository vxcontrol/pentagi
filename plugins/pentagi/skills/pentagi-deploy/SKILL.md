---
name: pentagi-deploy
description: Install and start PentAGI with the interactive installer or Docker Compose (and optional Podman). Use when deploying PentAGI, bringing the stack up or down, fixing first-boot access on port 8443, or setting TENANT_ID for multiple instances.
---

# Deploy PentAGI

Source of truth: repository [README Quick Start](https://github.com/vxcontrol/pentagi#quick-start) and [examples/guides/installation_configuration.md](https://github.com/vxcontrol/pentagi/blob/main/examples/guides/installation_configuration.md).

## Requirements

- Docker and Docker Compose (or Podman — see the README Podman section)
- Minimum 2 vCPU, 4 GB RAM, 20 GB free disk
- Outbound internet to pull images and reach LLM providers
- At least one LLM provider credential before real use

## Option A — interactive installer (recommended)

Platform downloads (official only):

- Linux amd64: `https://pentagi.com/downloads/linux/amd64/installer-latest.zip`
- Linux arm64: `https://pentagi.com/downloads/linux/arm64/installer-latest.zip`
- Windows amd64: `https://pentagi.com/downloads/windows/amd64/installer-latest.zip`
- macOS amd64: `https://pentagi.com/downloads/darwin/amd64/installer-latest.zip`
- macOS arm64: `https://pentagi.com/downloads/darwin/arm64/installer-latest.zip`

Linux amd64 example:

```bash
mkdir -p pentagi && cd pentagi
wget -O installer.zip https://pentagi.com/downloads/linux/amd64/installer-latest.zip
unzip installer.zip
./installer
```

The installer needs Docker API access. Prefer `sudo ./installer` in production. Adding a user to the `docker` group is root-equivalent — only for trusted users. If macOS flags the binary, use only the official links above and follow `backend/docs/installer/installer-troubleshooting.md`.

The installer runs system checks, writes `.env`, helps configure LLM and search providers, hardens credentials, and starts Compose.

## Option B — manual Docker Compose

From an empty working directory (paths below match the README; `master` and `main` both serve the same files today):

```bash
mkdir pentagi && cd pentagi
curl -o .env https://raw.githubusercontent.com/vxcontrol/pentagi/main/.env.example
curl -o example.custom.provider.yml https://raw.githubusercontent.com/vxcontrol/pentagi/main/examples/configs/custom-openai.provider.yml
curl -o example.ollama.provider.yml https://raw.githubusercontent.com/vxcontrol/pentagi/main/examples/configs/ollama-llama318b.provider.yml
curl -o example.bedrock.provider.yml https://raw.githubusercontent.com/vxcontrol/pentagi/main/examples/configs/bedrock.provider.yml
```

Fill `.env` with at least one LLM provider key and change security defaults (`COOKIE_SIGNING_SALT`, database passwords). The example provider YAML files must be real files: Compose mounts them, and Docker creates a directory if a mount source is missing.

```bash
curl -O https://raw.githubusercontent.com/vxcontrol/pentagi/main/docker-compose.yml
docker compose up -d
```

Open `https://localhost:8443`. Default account: `admin@pentagi.com` / `admin`. Change the password on first login. There is no public self-service sign-up; admins manage users via `/api/v1/users/` (Swagger at `/api/v1/swagger/index.html`).

Optional stacks — create core networks first by starting `docker-compose.yml`, then:

```bash
docker compose -f docker-compose.yml -f docker-compose-observability.yml up -d
docker compose -f docker-compose.yml -f docker-compose-langfuse.yml up -d
docker compose -f docker-compose.yml -f docker-compose-graphiti.yml up -d
```

## External access

Defaults bind UI services to `127.0.0.1`. For other hosts, set real values (never `0.0.0.0` in URL fields):

```bash
PENTAGI_LISTEN_IP=0.0.0.0
PENTAGI_LISTEN_PORT=8443
PUBLIC_URL=https://192.168.1.100:8443
CORS_ORIGINS=https://localhost:8443,https://192.168.1.100:8443
```

Then recreate:

```bash
docker compose down
docker compose up -d --force-recreate
```

Flow sandbox ports are separate: a 2000-port window from `DOCKER_PORTS_BASE` (default `28000`–`29999`) publishes on `DOCKER_PUBLIC_IP` (`0.0.0.0` by default). Restrict that range with host firewall / `DOCKER-USER` rules.

## Multiple instances

Leave `TENANT_ID` empty for a single install. Set it only when several PentAGI instances share PostgreSQL, workers, Graphiti/Neo4j, or Langfuse. Value must match `^[a-z][a-z0-9_]{0,31}$` or startup aborts. Details: README “Running Several Instances” and `backend/docs/config.md`.

## Production isolation

Prefer a two-node worker setup for untrusted execution. Guide: `examples/guides/worker_node.md`. For Docker inside sandboxes, prefer TLS to a hardened dind daemon (`DOCKER_INSIDE=true`, empty `DOCKER_SOCKET`, `DOCKER_INSIDE_HOST` / certs) over mounting the host Docker socket.

## After deploy

Continue with skill `pentagi-configure`, then `pentagi-flows`.
