<img src="assets/header.svg" alt="mini" width="100%">

A small terminal coding agent: a few Go files, standard library only, one static
binary. It runs shell commands and edits files in your working directory
**without asking for confirmation**; run it in a directory you trust.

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
| `MINI_VERSION` | latest release | a tag to install, such as `v0.3.0` |
| `MINI_INSTALL_DIR` | `~/.local/bin` (macOS, Linux), `%LOCALAPPDATA%\Programs\mini` (Windows) | where `mini` goes |
| `MINI_DOWNLOAD_URL` | `https://github.com/arnavprabhu/mini/releases` | where the release files come from |
| `MINI_NO_MODIFY_PATH` | off | `1` never edits your shell start-up files |

To update, run the same command again. To uninstall, delete the `mini` binary
(and `mini.exe` on Windows) and the line that ends with `# mini` from your
shell's start-up file.

With Go installed:

    go install github.com/arnavprabhu/mini@latest

## Windows

The API key goes in `%USERPROFILE%\.config\mini\key` (or set `MINI_API_KEY`),
next to the other files under `%USERPROFILE%\.config\mini\`. Commands run
through Git Bash when it is installed; otherwise `mini` uses PowerShell, and
the model is told to write PowerShell in the `bash` tool. Use a terminal with
ANSI support: Windows Terminal, or any console on Windows 10 version 1511 or
later.

## Build

    go build -o mini .
    go build -ldflags "-s -w" -o mini .   # smaller binary

## Usage

    mini                     interactive session
    mini -p "prompt"         one-shot: run the agent until it finishes, then exit
    mini <tool> [args...]    run one tool directly and print its result

Flags: `-m <model>` model id · `-code` codemode on · `-c` continue the last
session of this directory · `-v` show the model's reasoning · `-version` print
the version and exit. If stdin is not a terminal and `-p` is empty, stdin is
the prompt.

## Configuration

A setting comes from the environment first, then from `~/.config/mini/config`
(`NAME=value` lines; blank lines and `#` comments are ignored), then the default.

| variable | default | meaning |
|---|---|---|
| `MINI_BASE_URL` | `https://opencode.ai/inference/go/openai/v1` | OpenAI-compatible base URL |
| `MINI_MODEL` | `deepseek-v4.1-flash` | model id |
| `MINI_API_KEY` | contents of `~/.config/mini/key`, trimmed | bearer token |
| `MINI_EFFORT` | `high` | sent as `reasoning_effort`; `none` leaves it out |
| `MINI_CODE` | off | `1` turns codemode on |
| `MINI_THINK` | off | `1` shows the model's reasoning |
| `MINI_STEPS` | `200` | maximum model responses in one run |
| `MINI_CONTEXT` | `200000` | context size above which the history is compacted |

## Tools

| tool | params (`*` required) | behaviour |
|---|---|---|
| `bash` | `command*`, `[timeout]` | run `bash -c command` in its own process group |
| `read` | `path*`, `[offset]`, `[limit]` | numbered lines of a file, or a directory listing |
| `write` | `path*`, `content*` | write a file, creating parent directories |
| `edit` | `path*`, `old*`, `new*`, `[all]` | exact string replacement, tolerant of trailing spaces |
| `search` | `query*` | web search (DuckDuckGo) |
| `fetch` | `url*` | fetch a URL as readable text |
| `code` | `script*`, `[timeout]` | run a bash script (codemode) |

## Codemode

With `-code` (or `MINI_CODE=1`) the model is offered only `code`, which runs a
bash script. Every mini tool is a command inside scripts (the shell PATH starts
with the directory of the `mini` binary), so a script can chain, loop and filter.

## Display

Answer text is rendered as Markdown on a terminal and written unchanged when
piped; long lines are wrapped at word boundaries, and the continuation lines of
a bullet or numbered item line up under its text. Reasoning is hidden unless
you turn it on (`-v`, `MINI_THINK=1` or `/think`). While the model works, a
spinner status line shows what it is doing; text typed during a run is shown at
its end and becomes the start of the next prompt, and Backspace corrects it. Tool calls get a header with their
arguments and a short preview of the result. In the header, a path inside the
working directory is shown relative to it (`lib/tags.py`), a path elsewhere
under your home starts with `~/`, and a leading `cd <working directory> && ` of
a `bash` or `code` script is left out. The preview of an `edit` is a line diff:
only the changed lines, removed ones in red with `-`, added ones in green with
`+`, and one line of dim context around them. The footer sums up steps, tokens,
cached tokens and time.

## Keys (interactive editor)

Enter submits · Alt+Enter inserts a newline · Backspace, Ctrl-W, Ctrl-U delete the
char, word or line before the cursor · Ctrl-K deletes to the end of the line ·
Ctrl-A / Ctrl-E jump to start / end · Ctrl-L clears the screen · arrows, Home, End
move the cursor and recall history (Up/Down also move between the lines of a
multi-line buffer, reaching history only from the first and last line) ·
Alt-B / Alt-F and Ctrl-Left / Ctrl-Right move by word · Tab completes a `/command`
at the start of a line and file paths elsewhere, listing the candidates when
there are several · paste is bracketed and keeps its newlines. Ctrl-C clears the
line and quits when empty; while a turn runs, Ctrl-C or Esc interrupts it and
text typed meanwhile starts the next prompt. Ctrl-D quits. Submitted lines are
kept in `~/.local/share/mini/history` (the last 1000) across sessions.

## Slash commands

`/exit` `/quit` quit · `/clear` empty the history (new session) · `/compact`
summarize the history now · `/code` toggle codemode · `/effort [level]` show or
set the effort · `/model [id]` show or set the model · `/status` show the model,
effort, codemode, message count, context size and session totals · `/think`
toggle the reasoning display · `/help` list commands.

A line starting with `!` runs the rest as a shell command, shows its output and
adds it to the conversation, without calling the model.

## Sessions and instruction files

The history is kept current in `~/.local/share/mini/<hash of cwd>.json`: it is
saved after every model turn, and also right after `/compact`, after every `!`
line and after `/clear` (which saves an empty history), so `-c` continues
exactly where you stopped. When the context grows past `MINI_CONTEXT`, or on
`/compact`, the history is replaced by a summary the work can continue from.

The system prompt includes `~/.config/mini/AGENTS.md` and, from the git root down
to the working directory, each directory's `AGENTS.md` (or `CLAUDE.md` when there
is no `AGENTS.md`).

## Releases

Pushing a tag that starts with `v` (for example `v0.3.0`) runs the release
workflow: it tests on Linux, macOS and Windows, arm64 and x86-64, then publishes
a GitHub release with the nine files `mini-darwin-arm64`, `mini-darwin-amd64`,
`mini-linux-arm64`, `mini-linux-amd64`, `mini-windows-arm64.exe`,
`mini-windows-amd64.exe`, `checksums.txt`, `install.sh` and `install.ps1`.
