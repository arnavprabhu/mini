# mini

The smallest terminal coding agent that is still good enough to use every day.
A few small Go files, standard library only, one static binary: `go build -o
mini .`, or `go build -ldflags "-s -w" -o mini .` for a smaller binary. mini
runs shell commands and edits files in your working directory without asking
for confirmation.

## Usage

    mini                     interactive session
    mini -p "prompt"         one-shot: run the agent until it finishes, then exit
    mini <tool> [args...]    run one tool directly and print its result

Flags: `-m <model>` · `-code` codemode on · `-c` continue the last session. If stdin is not a terminal and `-p` is empty, stdin is the prompt.

## Configuration (all optional)

A setting comes from the environment first, then from `~/.config/mini/config`
(`NAME=value` lines; blank lines and `#` comments are ignored), then the default.

| variable | default | meaning |
|---|---|---|
| `MINI_BASE_URL` | `https://opencode.ai/inference/go/openai/v1` | OpenAI-compatible base URL |
| `MINI_MODEL` | `deepseek-v4.1-flash` | model id |
| `MINI_API_KEY` | contents of `~/.config/mini/key`, trimmed | bearer token |
| `MINI_EFFORT` | `high` | sent as `reasoning_effort`; `none` leaves it out |
| `MINI_CODE` | off | `1` turns codemode on |

## Tools

| tool | params (`*` required) | behaviour |
|---|---|---|
| `bash` | `command*`, `[timeout]` | run `bash -c command` in its own process group |
| `read` | `path*`, `[offset]`, `[limit]` | numbered lines of a file |
| `write` | `path*`, `content*` | write a file, creating parent directories |
| `edit` | `path*`, `old*`, `new*`, `[all]` | exact string replacement |
| `search` | `query*` | web search (DuckDuckGo) |
| `fetch` | `url*` | fetch a URL as readable text |
| `code` | `script*`, `[timeout]` | run a bash script (codemode) |

## Codemode

With `-code` (or `MINI_CODE=1`) the model is offered only `code`, which runs a
bash script. Every mini tool is a command inside scripts (the shell PATH starts
with the directory of the `mini` binary), so a script can chain, loop and filter.

## Keys (interactive editor)

Enter submits · Alt+Enter inserts a newline · Backspace, Ctrl-W, Ctrl-U delete the
char, word or line before the cursor · Ctrl-A / Ctrl-E jump to start / end · arrows,
Home, End move the cursor and recall history · paste is bracketed. Ctrl-C clears the
line and quits when empty; while a turn runs, Ctrl-C or Esc interrupts it. Ctrl-D quits.

## Slash commands

`/exit` `/quit` quit · `/clear` empty the history (new session) · `/code`
toggle codemode · `/model [id]` show or set the model · `/help` list commands.

The history is saved after every run to `~/.local/share/mini/<hash of cwd>.json`; `-c` loads it again.
