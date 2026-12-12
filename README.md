# Velvet

Velvet is a terminal coding agent built around one idea: **a session is a file**. Its mission is to let you manage conversations with an agent using the same tools you use to manage the rest of your work.

Open a conversation file and Velvet reads its history. Continue the conversation and Velvet writes to that same file. An Agent Conversation File (`.acf.zip`) is a ZIP archive you can inspect with ordinary tools. It holds the messages, tool calls, results, and attachments together.

The file itself identifies the session. Velvet needs no session ID or central registry to resume it. Copy the file to try a different approach, and each copy can continue independently from the same point.

Delete the file and you delete the entire session. Velvet keeps no other files for that session elsewhere on your system.

You can organize conversations however you like. Keep them alongside your code, group them by topic, or work with them using your own scripts.

## Continue a conversation in another project

Keep a source-code audit conversation with the checklist and history you want to reuse. Put standing instructions in an `AGENTS.md` at the root of the conversation ZIP if needed. Copy the `.acf.zip` into each project's directory and open it to run the same audit there. Each copy starts from the same saved context and keeps its own findings.

You can also move one conversation from project to project and carry its accumulated findings forward. With **Project directory** unset, Velvet uses the folder containing the archive. Move the file and reopen it to work in the new directory.

## Principles

1. **Build on proven infrastructure.** Use file systems, archives, open formats, and tools people already know.
2. **Make the work transparent.** Users can see what the agent does, what the model receives, and what changes on disk.
3. **Keep users in control of their data.** Conversations can be read, edited, moved, and used with other tools.
4. **Help users become more self-sufficient.** Through everyday use, people can learn how the application works, extend it, and contribute to it.

See the [ACF format reference](docs/acf.md) for the ZIP layout and examples of the message records.

## Build and run

Run these commands from the checkout with Go 1.27.3 or later.

```sh
mkdir -p bin
CGO_ENABLED=0 go build -o bin/velvet .
./bin/velvet
```

Choose a connection on first launch. To open a specific conversation, run `./bin/velvet chat FILE.acf.zip`. Run `go test ./...` for offline tests.
