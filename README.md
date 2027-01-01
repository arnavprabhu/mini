<img src="assets/header.svg" alt="mini" width="100%">

A small terminal coding agent written in [Blood](https://github.com/anomalyco/blood):
zero garbage collector, compile-time ownership and algebraic effects, one native
binary ([mini.arnavprabhu.com](https://mini.arnavprabhu.com)). It runs shell
commands and edits files in your working directory **without asking for
confirmation**; run it in a directory you trust.

## Install

macOS and Linux:

    curl -fsSL https://github.com/arnavprabhu/mini/releases/latest/download/install.sh | sh

Windows, in PowerShell:

    irm https://github.com/arnavprabhu/mini/releases/latest/download/install.ps1 | iex

The installers put `mini` in `~/.local/bin` (macOS and Linux) or
`%LOCALAPPDATA%\Programs\mini` (Windows), add that directory to `PATH` in your
shell's start-up file when it is missing, and print the installed version. Open
a new terminal afterwards.

| variable | default | meaning |
|---|---|---|
| `MINI_VERSION` | latest release | a tag to install, such as `v0.8.0` |
| `MINI_INSTALL_DIR` | `~/.local/bin` (macOS, Linux), `%LOCALAPPDATA%\Programs\mini` (Windows) | where `mini` goes |
| `MINI_DOWNLOAD_URL` | `https://github.com/arnavprabhu/mini/releases` | where the release files come from |
| `MINI_NO_MODIFY_PATH` | off | `1` never edits your shell start-up files |
| `MINI_FROM_SOURCE` | off | `1` clones the repo and builds locally with the Blood compiler |
| `MINI_REPO_URL` | `https://github.com/arnavprabhu/mini.git` | repository URL (or local path) used when `MINI_FROM_SOURCE=1` |

To update, run `mini update` (or `mini update v0.8.0` for a specific release), or
run the install command again. When opened interactively, `mini` checks for a
newer release (cached for 6 hours) and prints a one-line notice when one is
available; set `MINI_NO_UPDATE_CHECK=1` to turn that check off. To uninstall,
delete the `mini` binary (and `mini.exe` on Windows) and the line that ends with
`# mini` from your shell's start-up file.

Build and install from source with [Blood](https://github.com/anomalyco/blood) (`v0.0.30+`, Clang 16+; upstream Clang 18+ or Apple Clang 17+ on arm64; LLD on Linux):

    curl -fsSL https://github.com/arnavprabhu/mini/releases/latest/download/install.sh | MINI_FROM_SOURCE=1 sh

Or manually from a local checkout:

    git clone https://github.com/arnavprabhu/mini && cd mini
    blood pkg fetch
    blood build -o ~/.local/bin/mini

## Windows

Settings and provider keys go in `%USERPROFILE%\.config\mini\config` (see
Configuration). The legacy key file `%USERPROFILE%\.config\mini\key` still works
for `opencode`. Commands run through Git Bash when it is installed; otherwise
`mini` uses PowerShell, and the model is told to write PowerShell in the `bash`
tool. Use a terminal with ANSI support: Windows Terminal, or any console on
Windows 10 version 1511 or later. Note that Blood's Windows compiler target is
experimental in `0.x` and prebuilt releases currently target Linux and macOS; on
Windows, build locally with `$env:MINI_FROM_SOURCE = '1'`.

## Build & Test

Requires [Blood](https://github.com/anomalyco/blood) (`v0.0.30+`), Clang 16+
(upstream Clang 18+ or Apple Clang 17+ on arm64), and LLD (on Linux). Sources
live in `src/` (22 source modules and 18 test suites) declared by `package.blood`
with first-party Blood `http`, `regex`, and `tls` dependencies pinned in
`package.lock`.

    blood pkg fetch          # fetch locked http, regex, and tls dependencies
    blood check              # type, ownership, and effect check
    blood lint               # static lints
    blood test               # run all 344 unit and integration tests
    blood build -o mini      # build native binary
    strip mini               # optional (Blood strips release binaries by default)

## Usage

    mini                     interactive session
    mini -p "prompt"         one-shot: run the agent until it finishes, then exit
    mini update [version]    update mini to the latest (or given) release
    mini <tool> [args...]    run one tool directly and print its result

On the first run with no key set, `mini` asks for a provider and a key and saves
them in the config file. Setting `MINI_API_KEY` or the key file still works.

Flags: `-m <ref>` or `-model <ref>` model, `provider/model` or
`provider/model:level` · `-provider <name>` provider · `-thinking <level>`
thinking level · `-list-models [filter]` list the provider's models and exit ·
`-code` codemode on · `-c` continue the last session of this directory · `-r`
start with the session picker · `-v` show the model's reasoning · `-version`
print the version and exit · `-h` or `-help` print usage and exit. If stdin is not a terminal and `-p` is empty, stdin
is the prompt; `-r` with `-p` or piped input is an error (exit status 2).

## Configuration

A setting comes from the environment first, then from `~/.config/mini/config`
(`NAME=value` lines at the top; blank lines and `#` comments are ignored), then
the default. Provider sections follow the top settings:

    MINI_PROVIDER=opencode
    MINI_MODEL=deepseek-v4.1-flash
    MINI_EFFORT=high

    [openrouter]
    key=<your-key>
    model=<model-id>

    [local]
    url=http://127.0.0.1:8000/v1
    key=<optional-key>
    model=<model-id>

A `[provider]` section has `url`, `key` and `model`. Built-in providers are
below; any other section with a `url` is a custom OpenAI-compatible provider.
`/login` signs in via OAuth (storing tokens in `~/.config/mini/auth.json`) or
saves an API key into the config file; `/logout` removes the stored credentials.

| provider | name | base URL | auth |
|---|---|---|---|
| `opencode` | OpenCode Go | `https://opencode.ai/inference/go/openai/v1` | `MINI_API_KEY`, `[opencode] key`, `OPENCODE_API_KEY`, or `~/.config/mini/key` |
| `clinepass` | ClinePass | `https://api.cline.bot/api/v1` | `[clinepass] key`, `CLINE_API_KEY`, `CLINEPASS_API_KEY`, or Cline CLI login in `~/.cline/data/settings/providers.json` |
| `codex` | ChatGPT Sub | `https://chatgpt.com/backend-api/codex` | ChatGPT OAuth (`/login codex`) or `~/.codex/auth.json` |
| `supergrok` | SuperGrok | `https://cli-chat-proxy.grok.com/v1` | xAI OAuth device flow (`/login supergrok`) or `~/.grok/auth.json` |
| `openrouter` | OpenRouter | `https://openrouter.ai/api/v1` | `[openrouter] key` or `OPENROUTER_API_KEY` |
| custom `[name]` | Custom Provider | your Base URL (OpenAI format only) | its `key` (optional) |

For `opencode` the key comes from `MINI_API_KEY`, then `[opencode] key`, then
`OPENCODE_API_KEY`, then a top-level `MINI_API_KEY`, then `~/.config/mini/key`.
API-key providers (`clinepass`, `openrouter`) use their section `key` or their
own environment variable above. ClinePass can also reuse an existing Cline CLI
OAuth login from `~/.cline/data/settings/providers.json` (preferring the
newest `cline-pass` or `cline` auth entry); refreshed WorkOS tokens are sent
with their `workos:` prefix, while plain API keys are sent unchanged.
Subscription providers (`codex`, `supergrok`) use OAuth tokens stored in
`~/.config/mini/auth.json` (mode `0600`) with automatic token refresh, and can
also reuse existing `~/.codex/auth.json` or `~/.grok/auth.json` logins.
`MINI_API_KEY` is only ever used for `opencode` and for a server configured
with `MINI_BASE_URL`.

| variable | default | meaning |
|---|---|---|
| `MINI_PROVIDER` | `opencode` | provider name |
| `MINI_BASE_URL` | provider URL | OpenAI-compatible base URL |
| `MINI_MODEL` | provider model | model id |
| `MINI_API_KEY` | `opencode` key file | key for `opencode` or a `MINI_BASE_URL` server |
| `MINI_EFFORT` | `high` | thinking level; `off` (or `none`) sends no thinking setting |
| `MINI_CODE` | off | `1` turns codemode on |
| `MINI_THINK` | off | `1` shows the model's reasoning |
| `MINI_STEPS` | `200` | maximum model responses in one run |
| `MINI_CONTEXT` | `200000` | context size above which the history is compacted |

Use `/login` to save a provider key, `/model [ref]` to choose a model (`model`,
`provider/model`, each with optional `:level`) and `/thinking [level]` (alias
`/effort`) to set the thinking level. Without an argument they open a picker.
The flags `-m`/`-model`, `-provider`, `-thinking` and `-list-models` use the same
provider/model references. On a provider whose model ids contain a slash, write
the full reference, for example `/model openrouter/deepseek/deepseek-chat`.
Command-line flags apply to this run only; `/reload` re-reads the config file
and drops those flag overrides.

## Tools

| tool | params (`*` required) | behaviour |
|---|---|---|
| `bash` | `command*`, `[timeout]` | run `bash -c command` in its own process group |
| `read` | `path*`, `[offset]`, `[limit]` | numbered lines of a file, or a directory listing |
| `write` | `path*`, `content*` | write a file, creating parent directories |
| `edit` | `path*`, `old*`, `new*`, `[all]` | exact string replacement, tolerant of trailing spaces |
| `grep` | `pattern*`, `[path]`, `[glob]`, `[ignore_case]` | search file contents with regex (uses `bgrep` by blood-lang.org, then `rg`, then pure Blood `regex`) |
| `glob` | `pattern*`, `[path]` | find files matching a glob pattern (uses `bgrep`, then `rg`, then pure Blood) |
| `search` | `query*` | web search (DuckDuckGo) |
| `fetch` | `url*` | fetch a URL as readable text |
| `agent` | `prompt*`, `[read_only]` | run an isolated single-turn subagent and return its final answer |
| `code` | `script*`, `[timeout]` | run a bash script (codemode) |

Additional tools can be loaded from stdio MCP servers configured in
`~/.config/mini/mcp.json` or (for trusted folders) `.mini/mcp.json`:

    {
      "mcpServers": {
        "name": { "command": "npx", "args": ["-y", "server-pkg"], "env": {} }
      }
    }

In prompts, `@path` attaches files, directories or images (PNG, JPEG, GIF, WebP)
directly to your message, `@clipboard` attaches a clipboard screenshot, and Tab
completes `@path`. Prompt caching hints (`cache_control`) are sent automatically
for Anthropic Claude models and Gemini on OpenRouter.

## Codemode

With `-code` (or `MINI_CODE=1`) the model is offered only `code`, which runs a
bash script. Every mini tool is a command inside scripts (the shell PATH starts
with the directory of the `mini` binary), so a script can chain, loop and filter.

## Display

Answer text (and thinking when enabled) is rendered as streaming Markdown on a
terminal—headings, bold, italic, strikethrough, inline code, fenced code blocks,
links, blockquotes, horizontal rules, task lists, bullets, numbered lists and
aligned box-drawn tables—and written unchanged when piped; long lines are wrapped at word
boundaries, and the continuation lines of a bullet, numbered item or blockquote
line up under its text. Thinking is hidden unless you turn it on (`-v`,
`MINI_THINK=1`, `/reasoning on`, `/show-thinking on`, or `/settings`). While the
model works, a spinner status line shows what it is doing; text typed during a
run is shown at its end and becomes the start of the next prompt, and Backspace
corrects it. Tool calls get a header with their arguments and a short preview of
the result. In the header, a path inside the
working directory is shown relative to it (`lib/tags.py`), a path elsewhere
under your home starts with `~/`, and a leading `cd <working directory> && ` of
a `bash` or `code` script is left out. The preview of an `edit` is a line diff:
only the changed lines, removed ones in red with `-`, added ones in green with
`+`, and one line of dim context around them. The footer sums up steps, tokens,
cached tokens, context usage percentage (`ctx XX%`, warning near auto-compact) and time.

## Keys (interactive editor)

Enter submits · Alt+Enter inserts a newline · Backspace deletes the character
before the cursor · Ctrl-W deletes the word before it · Ctrl-U clears the line ·
Ctrl-K deletes to the end of the line · Ctrl-A / Ctrl-E jump to start / end ·
Ctrl-L clears the screen · Left/Right move the cursor · Up/Down move between
lines and then recall history · Alt-B / Alt-F and Ctrl-Left / Ctrl-Right move
by word · Home / End jump to start / end · Tab completes a `/command`, its
argument and file paths, listing the candidates when there are several · paste
is bracketed and keeps its newlines. Typing `/` opens the command menu. In a
picker, typing filters, Up/Down move, Enter selects and Esc cancels. Ctrl-C
clears the line and quits when empty; while a turn runs, Ctrl-C or Esc
interrupts it and text typed meanwhile starts the next prompt. Ctrl-D quits on
an empty line. Submitted lines are kept in `~/.local/share/mini/history` (the
last 1000) across sessions. `/hotkeys` prints this key list.

## Commands

| command | behaviour |
|---|---|
| `/model [ref]` | choose a model from a picker or set `model`, `provider/model` or `provider/model:level` |
| `/thinking [level]`, `/effort [level]` | choose or set the thinking level |
| `/login [provider]` | pick a provider to sign in (OAuth or API key), or add a custom OpenAI-compatible provider |
| `/logout [provider]` | remove a provider's stored key or OAuth token; external key/auth files are never deleted |
| `/settings` | change model, thinking level, provider login, codemode and show thinking |
| `/skills [name\|list\|trust\|clear]` | pick, activate or manage skills from `.mini/skills` and `.agents/skills` |
| `/new`, `/clear` | start a new session; the old session file stays on disk |
| `/resume` | load a saved session from this directory |
| `/name [name]` | show or set the current session name |
| `/session`, `/status` | show settings, session id, name, file path, usage and totals |
| `/fork` | fork before an earlier typed message and put its text in the next prompt |
| `/clone` | copy the session to a new id and print it |
| `/compact [instructions]` | summarize the history now, keeping what the instructions ask for |
| `/undo` | revert file edits made in the last turn |
| `/copy` | copy the last answer to the clipboard |
| `/export [path]` | write the session as Markdown, or JSON lines when the path ends in `.jsonl` |
| `/reload` | re-read the config file and rebuild the system prompt |
| `/hotkeys` | print the editor's keys |
| `/code` | toggle codemode |
| `/reasoning [on\|off]`, `/show-thinking [on\|off]` | enable, disable or toggle showing model thinking (saved to config) |
| `/help` | list commands and their notes |
| `/quit`, `/exit` | quit mini |

A line starting with `!` runs the rest as a shell command, shows its output and
adds it to the conversation, without calling the model.

## Sessions and instruction files

Sessions are stored as one JSON file per session in
`~/.local/share/mini/sessions/<directory hash>/`, one directory per working
directory. The old single-file session `~/.local/share/mini/<hash of cwd>.json`
is still listed as a legacy session. `-c` continues the newest session of this
directory; `-r` starts with the `/resume` picker (cancelling it starts empty).
`/resume` loads a saved session, `/name` names the current one, `/fork` starts
a new session before an earlier message, `/clone` copies the current session to
a new id, and `/export` writes it to a file. The history is saved after every
model turn, after `/compact` and after every `!` line; an empty history is not
written. `/new` starts a fresh session and leaves the old file on disk. When
the context grows past `MINI_CONTEXT`, or on `/compact`, the history is replaced
by a summary the work can continue from.

The system prompt includes `~/.config/mini/AGENTS.md` and, from the git root down
to the working directory, each directory's `AGENTS.md` (or `CLAUDE.md` when there
is no `AGENTS.md`), along with available Agent Skills (`SKILL.md` or `<name>.md`)
from `~/.agents/skills`, `~/.mini/skills`, `~/.config/mini/skills`, and—once you
trust the folder—project `.agents/skills` and `.mini/skills`. When opened
interactively in a never-seen-before directory, `mini` asks whether you trust the
folder (saved in `~/.config/mini/trusted.json`, mode `0600`) before loading
project instructions or project skills. Set `MINI_TRUST=1` to trust non-interactive
runs automatically.

## Releases

Pushing a tag that starts with `v` (for example `v0.8.0`) triggers
`.github/workflows/release.yml`: it runs `blood check`, `blood test`, and
`blood build` on Linux (x86-64, arm64) and macOS (Apple Silicon), then publishes
a GitHub release with `mini-darwin-arm64`, `mini-linux-arm64`,
`mini-linux-amd64`, `checksums.txt`, `install.sh`, and `install.ps1`.

## License

MIT. See [LICENSE](LICENSE).
