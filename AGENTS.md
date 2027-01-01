# mini

`mini` is a terminal coding agent written in [Blood](https://github.com/anomalyco/blood) (`v0.0.30+`, Clang 16+; upstream Clang 18+ or Apple Clang 17+ on arm64; LLD).

## Commands

```sh
blood pkg fetch          # fetch locked dependencies (http, regex, tls)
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
- `src/agent.blood`, `src/tools.blood`, `src/search.blood`, `src/mcp.blood`, `src/sys.blood`: agent loop, subagents, auto-compaction, built-in tools (`bash`, `read`, `write`, `edit`, `grep`, `glob`, `search`, `fetch`, `agent`, `code`), stdio MCP client, and native `std.sys.Tty` helpers.
- `src/session.blood`, `src/skills.blood`, `src/undo.blood`, `src/attach.blood`, `src/update.blood`: session persistence/export, trusted dirs & skills, turn-based undo, `@path`/`@clipboard` attachments, and self-updater.
- `src/md.blood`, `src/ui.blood`, `src/editor.blood`, `src/pick.blood`, `src/commands.blood`, `src/commands2.blood`, `src/tty.blood`, `src/main.blood`: streaming Markdown renderer, diff/footer UI, multiline line editor, filterable picker, slash commands, interactive TTY loop, and CLI entry point.
- `src/*_tests.blood`: 18 Blood test suites (344 tests) covering all 22 source modules.
- `.github/workflows/ci.yml` / `.github/workflows/release.yml`: CI verification (tests + installer checks) and tag-triggered release builds on Linux (`amd64`, `arm64`) and macOS (`arm64`).
- `install.sh` / `install.ps1`: installers supporting SHA-256 verified release binaries and `MINI_FROM_SOURCE=1` Blood builds.
- `site/`: static landing page (`https://mini.arnavprabhu.com`) deployed via Vercel (`cd site && vercel --prod`).

## Releases

- Version constant lives in `src/types.blood` (`VERSION`).
- Pushing a `v*` tag (for example `v0.8.0`) triggers `.github/workflows/release.yml`, which runs `blood pkg fetch`, `blood check`, `blood test`, and `blood build` on Linux (`amd64`, `arm64`) and macOS (`arm64`), generates `checksums.txt`, and publishes the GitHub release with `mini-linux-amd64`, `mini-linux-arm64`, `mini-darwin-arm64`, `checksums.txt`, `install.sh`, and `install.ps1`.
