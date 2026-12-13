# Configuring Velvet

Press **F2** in a chat to switch connections, choose a model, or change tool approvals and the interface language. Edit `config.toml` to add a server.

## Find the file

For a portable setup, place a valid `config.toml` next to the Velvet executable. Velvet follows symlinks to the executable and uses that directory for F2 changes, relative key files and `oauth.json`. An invalid portable config stops startup. Keep this directory private if it contains credentials.

Without an adjacent `config.toml`, Velvet saves your first connection choice in `~/.config/velvet/config.toml`. If you set `XDG_CONFIG_HOME`, the path is `$XDG_CONFIG_HOME/velvet/config.toml`. On Windows, the default is `%USERPROFILE%\.config\velvet\config.toml`.

Settings are shared across chats. **Working directory** and **Keep full history** belong to the individual [conversation file](acf.md).

## Add a local server

Append this block to your existing file. Replace the URL and model ID with the values from your server.

```toml
[[connections]]
name = "Local"
type = "chat-completions"
base_url = "http://localhost:8080/v1"
model = "local-model"
```

Open **F2 → Connection** and choose **Local**. Velvet lists connections in file order. Give each one a unique name.

Use the API base URL, including any version prefix. Velvet appends `/chat/completions` for `chat-completions` or `/responses` for `responses`.

## Complete example

Put shared settings before the first `[[connections]]` block. A custom file must include at least one connection. To choose a connection at startup, omit `active`.

```toml
active = "ChatGPT"
language = "en"
approvals = "auto"
auto_approve = ["read_files", "search_codebase"]

[[connections]]
name = "ChatGPT"
type = "chatgpt"

[[connections]]
name = "OpenAI API"
type = "responses"
base_url = "https://api.openai.com/v1"
model = "gpt-4.1-mini"
key_env = "OPENAI_API_KEY"

[[connections]]
name = "Local"
type = "chat-completions"
base_url = "http://localhost:8080/v1"
model = "local-model"
max_input_tokens = { "local-model" = 32768 }
reasoning_effort = { "local-model" = "low" }
```

## Connection settings

- **ChatGPT** uses browser sign-in. Velvet stores the selected model and credentials in `oauth.json` beside the config.
- **API keys** for `responses` and `chat-completions` connections support three mutually exclusive options. Omit all three for a server without authentication.
  - `api_key = "your-api-key"` stores the key in plain text in `config.toml`. Remove it before sharing the file.
  - `key_env = "OPENAI_API_KEY"` reads the key from an environment variable.
  - `key_file = "local.key"` reads the key from a text file. Relative paths start in the config directory.
- **Model catalog** requests can include a `client_version` query parameter. Set `catalog_client_version` to the version string required by your server.
- **Context limit** uses `max_input_tokens` to override the automatic input budget for a model. Use a positive integer. Select **Auto** in F2 to remove the override.
- **Reasoning effort** accepts `none`, `low`, `medium`, `high`, or `xhigh` for each model. Support varies by provider. **Default** omits the parameter. **None** explicitly requests no reasoning.

## Shared settings

`language` selects English (`en`, the default), Russian (`ru`), or Thai (`th`) for the interface.

| Tool approvals | How to configure them |
| --- | --- |
| Always ask (default) | Omit `approvals`. |
| Auto approve | Set `approvals = "auto"`. Velvet asks if any action in the batch needs approval. |
| Full access | Set `approvals = "full"` to skip tool approval prompts. |

In auto mode, omitting `auto_approve` allows `read_files`, `search_codebase`, and `fetch_web_content`. Use `[]` to allow none. The other choices are `editor`, `apply_patch`, and `run_commands`. Allowing shell commands also permits file changes. Questions from the agent still wait for your answer.

Velvet rewrites the TOML file when saving settings. Comments and unrecognized keys are discarded.
