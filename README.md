# mini

The smallest terminal coding agent that is still good enough to use every day.
One Go file, standard library only, one static binary. Build with `go build -o mini .`.

## Usage

    mini                     interactive session
    mini -p "prompt"         one-shot: run the agent until it finishes, then exit
    mini <tool> [args...]    run one tool directly and print its result

Flags: `-m <model>` model id · `-code` codemode on · `-c` continue the last
session of this directory. If stdin is not a terminal and `-p` is empty, all
of stdin is read as the one-shot prompt.

## Configuration (environment, all optional)

| variable | default | meaning |
|---|---|---|
| `MINI_BASE_URL` | `https://openrouter.ai/api/v1` | OpenAI-compatible base URL |
| `MINI_MODEL` | `deepseek/deepseek-v4.1-flash-1017` | model id |
| `MINI_API_KEY` | contents of `~/.config/mini/key`, trimmed | bearer token |
| `MINI_EFFORT` | unset | sent as `reasoning_effort` |
| `MINI_CODE` | unset | if `1`, codemode on |

## Tools

| tool | params (`*` required) | behaviour |
|---|---|---|
| `bash` | `cmd*`, `[timeout]` | run `bash -c cmd` in its own process group |
| `read` | `path*`, `[offset]`, `[limit]` | numbered lines of a file |
| `write` | `path*`, `content*` | write a file, creating parent directories |
| `edit` | `path*`, `old*`, `new*`, `[all]` | exact string replacement |
| `search` | `query*` | web search (DuckDuckGo) |
| `fetch` | `url*` | fetch a URL as readable text |
| `code` | `script*`, `[timeout]` | run a bash script (codemode) |

## Codemode

With `-code` (or `MINI_CODE=1`) the model is offered only `code`, which runs a
bash script. Every mini tool is available as a command inside scripts (the
shell PATH starts with the directory of the `mini` binary), so a script can
chain steps, loop, filter output, and print only what the model needs.

## Keys (interactive editor)

Enter submits · Alt+Enter inserts a newline · Backspace, Ctrl-W, Ctrl-U delete
the char, word or line before the cursor · Ctrl-C clears the line and quits
when it is empty · Ctrl-D quits on an empty line · arrows, Home, End move the
cursor and recall history · paste is bracketed, newlines inside are kept.

## Slash commands

`/exit` `/quit` quit · `/clear` empty the history (new session) · `/code`
toggle codemode · `/model [id]` show or set the model · `/help` list commands.

After every successful run the history is saved to
`~/.local/share/mini/<hash of the working directory>.json`; `-c` loads it
again, in interactive and one-shot mode alike.
