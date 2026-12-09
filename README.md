# discord-bridge

Links threads of the ReCasaOS Discord `#help` forum to GitHub issues, when a moderator decides so.

- A moderator puts the **GitHub** tag on a `#help` thread (the tag is set so that only moderators can apply it).
- The bridge opens an issue in `ReCasaOS/CasaOS` from the thread's first message, with a link back to the thread,
  and posts a notice in the thread: from now on, what is written there is public on GitHub.
- Later messages in the thread become comments on the issue, signed with the author's Discord name.
  Messages written before the notice stay on Discord.
- Comments on the issue are copied into the thread every minute. When the issue is closed, the thread is told and archived.

Images (up to 10 MB) are copied into the public repository `ReCasaOS/discord-files` and shown in the issue:
Discord's own file links expire after a day.

Threads without the tag are never read or copied.

## What it does not do

- Edits and deletions are not copied, in either direction.
- Messages written while the bridge is down are not caught up.
- A reopened issue does not unarchive its thread.
- Files other than images (up to 10 MB) are named with a link to the Discord message, not copied.

## Setup

**Discord**: an application with a bot user, *Public Bot* off and the *Message Content* intent on.
Invite it with the permissions View Channels, Send Messages in Threads, Read Message History and Manage Threads (to archive).
In the `#help` forum, add a tag named `GitHub` with *Only allow moderators to apply this tag*.

**GitHub**: a GitHub App with the repository permissions *Issues: Read and write* and *Contents: Read and write*, no webhook,
installed on `ReCasaOS/CasaOS` and `ReCasaOS/discord-files` only. Download its private key.

**Run** (next to the relay, see `compose.yaml`), with a `.env` file holding:

```
DISCORD_TOKEN=...
DISCORD_FORUM_ID=...      # the #help forum channel ID
GITHUB_APP_ID=...
```

and the App's key in `github-app-key.pem`, readable by uid 65532 (`chown 65532 github-app-key.pem`). Then `docker compose up -d`.

Other settings: `DISCORD_TAG` (default `GitHub`), `GITHUB_REPO` (default `ReCasaOS/CasaOS`),
`GITHUB_FILES_REPO` (default `ReCasaOS/discord-files`, `-` keeps images as links), `POLL_EVERY` (default `60s`), `STATE_FILE` (default `/data/state.json`),
`DISCORD_FOLLOWERS` (Discord user IDs, comma separated, added to every new #help thread so they get all its replies; Discord shows "added X to the thread" in it).
`GITHUB_TOKEN` can replace the App for a local try; comments are then posted as the token's owner.

The state file holds which thread goes with which issue. Losing it does not reopen issues,
but the linked threads stop being copied.
