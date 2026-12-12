# Velvet

Velvet is a terminal coding agent built around one idea: **a session is a file**.

Keep a conversation next to your code. Copy it to try another approach, or move it to a different project and pick up where you left off.

![Velvet continuing a code review in a payments project and identifying a duplicate charge on retry](docs/velvet.png)

## Get started

[Download Velvet](https://github.com/plain-file-works/velvet/releases/latest) for Linux, macOS, or Windows. Extract the archive and put the executable on your `PATH`.

```sh
velvet chat review.acf.zip
```

Choose a connection on first launch. Velvet creates the file if it doesn't exist. Run the same command again to resume the conversation.

Press **F2** for settings. See the [configuration guide](docs/configuration.md) to add a local model or another API endpoint.

## Continue a conversation in another project

Suppose you and Velvet have worked out a checklist for reviewing how a service handles retries. Close the chat and copy the conversation file into another project.

```sh
cp review.acf.zip ../payments/
velvet chat ../payments/review.acf.zip
```

By default, Velvet works in the directory containing the file. The checklist is already in the conversation, so you can ask, “Use the same checklist to review this project.”

Both files start with the same conversation history. From then on, Velvet saves new messages only to the file you have open.

## Inside the file

An Agent Conversation File (`.acf.zip`) is a ZIP archive containing messages, tool calls, results, and attachments. Open it with an archive manager to inspect the conversation, or edit `conversation.jsonl` while the chat is closed.

The file itself identifies the session. Velvet needs no session ID or central registry to resume it. Delete the file and you remove all the session data Velvet keeps on your machine.

[ACF format reference](docs/acf.md)

## Principles

Our goal is to let you manage conversations with an agent using the same tools you use to manage the rest of your work.

- **Build on proven infrastructure.** Use file systems, archives, and open formats.
- **Make the work transparent.** Show what the agent does, what the model receives, and what changes on disk.
- **Keep users in control.** Let people read, edit, move, and process their conversations with tools they already know.
- **Help users become more self-sufficient.** Make it easy to learn how Velvet works, extend it, and contribute.

<details>
<summary>Build from source</summary>

From the repository root with Go 1.27.3 or later, run

```sh
mkdir -p bin
CGO_ENABLED=0 go build -o bin/velvet .
./bin/velvet
```

Run `go test ./...` for offline tests.

</details>
