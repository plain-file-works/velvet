# Velvet

Velvet is a terminal coding agent built around one idea: **a session is a file**. Its mission is to let you manage conversations with an agent using the same tools you use to manage the rest of your work.

Open a conversation file and Velvet reads its history. Continue the conversation and Velvet writes to that same file. An Agent Conversation File (`.acf.zip`) is a ZIP archive you can inspect with ordinary tools. It holds the messages, tool calls, results, and attachments together.

The file itself identifies the session. Velvet needs no session ID or central registry to resume it. Copy the file to try a different approach, and each copy can continue independently from the same point.

Delete the file and you delete the entire session. Velvet keeps no other files for that session elsewhere on your system.

You can organize conversations however you like. Keep them alongside your code, group them by topic, or work with them using your own scripts.
