---
name: run-ontology-go
description: Start the ontology-go local stack, build the MRO frontend, smoke-test the GraphQL API, or drive and screenshot the repair work-order board.
---

## Start and verify

From the repository root, run the launcher in a dedicated terminal or a background Bash task. It installs npm dependencies, type-checks the UI, builds the Go services, migrates an isolated PostgreSQL database, starts Temporal and Mock MRO, publishes a local copy of the example ontology, and indexes a sample work order.

```bash
MRO_PORT=15183 bash .claude/skills/run-ontology-go/run.sh start
```

Wait for `WO-1: A-check (B-1234)` and `MRO ready`, then open the printed URL. Recheck the live GraphQL endpoint from another terminal:

```bash
MRO_PORT=15183 bash .claude/skills/run-ontology-go/run.sh smoke
```

**Browser check:** Open the printed URL with Chrome DevTools. Open the `WO-1` card and select **指派技师并开始**. In an isolated demo stack, choose a technician and click **确认指派**; verify the card moves to **处理中**. Click **取消** instead when checking a shared stack without editing its data.

**Stop:** Press Ctrl+C in the launch terminal, or send SIGTERM to the launcher PID printed at startup. This stops its services and containers but preserves the demo volume. Logs are in `build/mro-run-<port>/`.

## Prerequisites and gotchas

- Verified on Linux with Go 1.27, Node 26/npm, Docker Compose v5.8.1 and Chrome DevTools. The launcher needs Bash, Git, curl, `timeout`, `ss`, `flock`, `awk`, and Compose 2.24.4+ for `!override`.
- The default frontend port is `5173`. `MRO_PORT` selects the frontend port and the next seven ports; use an unused range to run alongside an existing instance. All listeners are on loopback. The launcher leaves the regular `ontology-dev` Compose project and local `.env` files alone.
- Use the launcher rather than plain `npm run dev`: the Go APIs do not serve CORS headers, so Vite proxies GraphQL and REST on the frontend's origin.
- The published local ontology sends assignment and compensation only to Mock MRO on loopback. The checked-in example retains its production-style webhook. Semantic search is not enabled by this launcher.

## Tests

```bash
go test ./...
```
