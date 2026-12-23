# mini

`mini` is a terminal coding agent written in [Blood](https://github.com/anomalyco/blood) (`v0.0.19+`, Clang 16+, LLD).

## Commands

```sh
blood pkg fetch          # fetch locked dependencies (http, regex)
blood check              # type + ownership + effect check
blood lint               # static lints (use `blood lint --fix src/*.blood` for auto-fixes)
blood test               # run all 344 unit and integration tests
blood build -o mini      # build native binary
./mini -version          # smoke-check binary
```

## Layout

- `package.blood` / `package.lock`: Blood package manifest (`entry: "mini.main"`, `src: "src"`) and locked dependency graph.
- `src/types.blood`: shared domain structs (`AppState`, `Config`, `Provider`, `Call`, `Usage`, `ToolDef`, `Skill`, `SessionMeta`, `UndoState`, `McpToolMeta`), `MiniError`, JSON DOM helpers, atomic `0600` file writes, and path/text helpers.
- `src/config.blood`, `src/auth.blood`, `src/api.blood`: provider config, OAuth (ChatGPT Sub PKCE, SuperGrok device flow, ClinePass WorkOS reuse/refresh), and OpenAI Chat + Codex Responses SSE streaming.
- `src/agent.blood`, `src/tools.blood`, `src/search.blood`, `src/mcp.blood`, `src/sys.blood`: agent loop, subagents, auto-compaction, built-in tools (`bash`, `read`, `write`, `edit`, `grep`, `glob`, `search`, `fetch`, `code`), stdio MCP client, and native `std.sys.Tty` helpers.
- `src/session.blood`, `src/skills.blood`, `src/undo.blood`, `src/attach.blood`, `src/update.blood`: session persistence/export, trusted dirs & skills, turn-based undo, `@path`/`@clipboard` attachments, and self-updater.
- `src/md.blood`, `src/ui.blood`, `src/editor.blood`, `src/pick.blood`, `src/commands.blood`, `src/commands2.blood`, `src/tty.blood`, `src/main.blood`: streaming Markdown renderer, diff/footer UI, multiline line editor, filterable picker, slash commands, interactive TTY loop, and CLI entry point.
- `src/*_tests.blood`: Blood test suites covering every module.
- `install.sh` / `install.ps1`: installers supporting SHA-256 verified release binaries and `MINI_FROM_SOURCE=1` Blood builds.
- `site/`: static landing page deployed via Vercel (`cd site && vercel --prod`).
