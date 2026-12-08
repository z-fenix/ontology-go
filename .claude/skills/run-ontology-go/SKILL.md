---
name: run-ontology-go
description: Start the ontology-go local stack, build the MRO frontend, smoke-test the GraphQL API, or drive and screenshot the repair work-order board.
---

## Start and verify

From the repository root, run the launcher in a dedicated terminal or a background Bash task. It installs npm dependencies, type-checks the UI, builds the Go services, migrates an isolated PostgreSQL database, starts Temporal, publishes the example ontology, and indexes a sample work order.

```bash
MRO_PORT=15173 bash .claude/skills/run-ontology-go/run.sh start
```

Wait for `WO-1: A-check (B-1234)` and `MRO ready`, then open the printed URL. Recheck the live GraphQL endpoint from another terminal:

```bash
MRO_PORT=15173 bash .claude/skills/run-ontology-go/run.sh smoke
```

**Browser check:** Open the printed URL with Chrome DevTools. Wait for `WO-1`, click **指派技师**, fill the notes field, and verify the dialog title **指派工单 WO-1**. Save and inspect a screenshot at `build/mro-run-skill.png`, then click **取消** to leave the sample unchanged.

**Stop:** Press Ctrl+C in the launch terminal, or send SIGTERM to the launcher PID printed at startup. This stops its services and containers but preserves the demo volume. Logs are in `build/mro-run-<port>/`.

## Prerequisites and gotchas

- Verified on Linux with Go 1.27, Node 26/npm, Docker Compose v5.8.1 and Chrome DevTools. The launcher needs Bash, Git, curl, `timeout`, `ss`, `flock`, and Compose 2.24.4+ for `!override`.
- The default frontend port is `5173`. `MRO_PORT` selects the frontend port and the next six ports; use an unused range to run alongside an existing instance. All listeners are on loopback. The launcher leaves the regular `ontology-dev` Compose project and local `.env` files alone.
- Use the launcher rather than plain `npm run dev`: the Go APIs do not serve CORS headers, so Vite proxies GraphQL and REST on the frontend's origin.
- This is a dev-only stack. Semantic search returns `SEARCH_NOT_CONFIGURED` by design, and assigning a technician does not have an external write-back service configured. Use **取消** for the browser smoke check.

## Tests

```bash
go test ./...
```
