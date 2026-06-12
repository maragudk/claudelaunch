# Diary: Fix agent selection on the launcher page

The launcher form has an optional dropdown for picking a Claude Code agent (e.g. `fabrik:lead`) to start the session with, passed to `claude` via `--agent`. The dropdown had silently disappeared. The goal was to figure out why and bring it back.

## Step 1: Find out why the agent dropdown vanished, and fix it

**Author:** main

### Prompt Context

**Verbatim prompt:** It looks like claudelaunch no longer lets me select which agent to start with. Figure out why and fix it.

**Interpretation:** The agent selection dropdown on the index page no longer renders; diagnose the root cause and restore the feature.

**Inferred intent:** Keep launching sessions with fabrik agents preselected, without manually typing flags into tmux.

### What I did

Diagnosed first: the dropdown only renders when `listAgents()` in `/claudelaunch.go` returns a non-empty list, and that function shelled out to `claude agents` and parsed its text output (`  name · model` lines). Running `claude agents` by hand showed the CLI has repurposed that subcommand: it now manages background agent sessions, refuses to run without a TTY, and even `claude agents --json` returns running processes, not agent definitions. So `listAgents()` errored on every request, the server logged a warning, and the page rendered without the selector.

There is no longer any CLI command that lists agent definitions non-interactively, so I rewrote `listAgents()` to read from disk instead: parse `~/.claude/plugins/installed_plugins.json` for the fabrik plugin's active `installPath`, glob `agents/*.md` there, and pull `name` and optional `model` from each file's frontmatter with a small line-based parser (`parseAgentFile`). Added a `PluginsDir` field on `Server` (defaulting to `~/.claude/plugins`) so tests can point at fixtures under `/testdata/plugins/`. Also fixed the option label in `/html/html.go` to only show `name (model)` when a model is actually set, since the fabrik agent files declare no `model` and would have rendered as `fabrik:lead ()`.

Added tests covering the selector rendering, the model-label variant, filtering out non-fabrik plugins, the missing-plugins-dir case, and rejection of shell metacharacters in the agent form value. Verified end to end by building and running the server against the real plugins dir and curling the index page.

### Why

The feature's data source (CLI text output) disappeared out from under it. Reading the plugin install metadata and agent frontmatter directly is the only non-interactive source of agent definitions left, and it also removes a subprocess call from the request path.

### What worked

Running the failing command by hand immediately surfaced the root cause — the CLI's own error message pointed at the change ("requires an interactive terminal ... use 'claude agents --json'"). The `installed_plugins.json` index neatly resolves which plugin version is active, which matters because the cache held both fabrik 0.22.2 and 0.23.0.

### What didn't work

`claude agents --json` looked like the obvious replacement but returns running sessions (pids, cwds, session ids), not agent definitions. `claude agents --help` and `claude --help` confirmed no listing command for definitions exists anymore.

### What I learned

The Claude Code CLI repurposed `claude agents` from "list agent definitions" to "manage background agents". Agent definitions are now only discoverable on disk: `~/.claude/plugins/installed_plugins.json` maps `plugin@marketplace` keys to versioned install paths, and each plugin's `agents/*.md` files carry `name`/`description`/`model` frontmatter. The `--agent` flag on `claude` itself still works unchanged.

### What was tricky

The failure was completely silent from the user's perspective: `listAgents()` errors were logged at warn level and the page just rendered without the dropdown, because the selector is conditional on a non-empty agent list. Also, the old CLI output included a resolved model per agent, but the frontmatter usually doesn't declare one — the UI had to learn to omit the model suffix rather than show empty parens.

### What warrants review

`listAgents()` and `parseAgentFile()` in `/claudelaunch.go` depend on undocumented Claude Code internals (the JSON index format and frontmatter layout), so they could break again the way the CLI did; the failure mode stays graceful (warning + no dropdown). The frontmatter parser is deliberately naive (line-based, first `:` wins) — fine for these files, but worth a look if agent files ever grow multiline YAML values. Validate by running `make test` and by loading the index page and checking the dropdown lists `fabrik:builder` and `fabrik:lead`.

### Future work

The hardcoded `fabrik` plugin filter could become configurable if agents from other plugins ever become useful to launch with.

## Step 2: Restart the server and flush out a stale instance

**Author:** main

### Prompt Context

**Verbatim prompt:** Run make restart

**Interpretation:** Restart the running claudelaunch server via the Makefile target so it picks up the fix.

**Inferred intent:** See the restored dropdown on the live server.

### What I did

Ran `make restart`, which installed the binary and started a new `claudelaunch-server` tmux session. Verification showed port 6677 still serving the old page with no dropdown, and `tmux capture-pane -t claudelaunch-server` failed with `can't find pane: claudelaunch-server` — the new instance had already died. `lsof -nP -iTCP:6677 -sTCP:LISTEN` revealed a stale `claudelaunch` process (PID 1401) outside any tmux session holding the port, so the fresh instance failed to bind and exited. Killed the stale process, ran `make restart` again, and confirmed via curl that the dropdown renders with both fabrik agents.

### Why

The restart target only kills the tmux session by name, so a server orphaned from a previous session survives it and keeps the port.

### What worked

Checking the listener with `lsof` instead of trusting the restart output found the culprit in one step.

### What didn't work

The first `make restart` reported success while the new server silently died on `address already in use` inside a detached tmux session that immediately closed.

### What I learned

`make restart` gives no signal when the new instance fails to bind; the old process keeps answering, which looks exactly like "the fix didn't work".

### What was tricky

Distinguishing "fix is wrong" from "old binary still serving" — the page returned 200 either way.

### What warrants review

Nothing in the repo changed in this step. The Makefile `restart` target could kill whatever listens on the port rather than only the named tmux session, if this trap ever bites again.

### Future work

Possibly harden `make restart` to fail loudly when the new server exits within the first second.
