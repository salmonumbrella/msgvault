---
last_edited: "2027-01-01"
title: Privacy
description: What msgvault stores, what leaves your machine, how long derived data stays, and what a purge removes.
---

msgvault keeps your archive on hardware you control. Reading, keyword search, and
analytics run there and need no network. This page lists every service msgvault
can contact, what that service receives, and how to stop it.

## What the archive holds

Your messages, people, events, and notes live in one database: SQLite by
default, or PostgreSQL if you choose it. Attachments are stored as files in
msgvault's data folder. Search indexes and analytics caches are copies that
msgvault can rebuild. [Data storage](../architecture/storage.md) describes each
part.

**msgvault does not encrypt the archive, its caches, or its
[backups](backup.md).** Sign-ins that msgvault saves are files in `tokens/` that
only your user account can read, unless you
[keep Google credentials elsewhere](../configuration.md#command-backed-google-credentials-and-tokens).
API keys and passwords can also be in `config.toml`, in files you name there, or
in environment variables, so protect those too.
Turn on disk encryption, such as FileVault, BitLocker, or LUKS, and encrypt the
drives that hold your backups.

## What leaves your machine

With no accounts and no settings changed, msgvault makes contact in these cases:

- Opening the terminal interface (`msgvault tui`) checks GitHub for a new version.
- If another Kenn app on your computer recorded an embedding server for
  msgvault, the daemon (msgvault's background service) uses it, and that server
  can be on another machine. An embedding server turns text into numbers so that
  you can search by meaning.
- If you opted in to usage reporting in another Kenn app, msgvault reports its
  usage too.
- On Linux, building the analytics cache can download a DuckDB extension.

Everything else waits until you add an account, turn on a feature, or run a
command. Every service also sees the time and the IP address of the computer
that contacts it, which can be your server if msgvault runs on one.

The first rows below read data in. The rows from "Changing mail, labels, and
drafts" to "Publishing contacts" change something at another service. Most of
the rest send data out to be processed, looked up, or copied.

After you change `config.toml`, run `msgvault daemon restart`. Commands and the
**Turn off** button need no restart. Unless the table says otherwise, turning
something off does not delete what the service already received.

| Service | When | What it sends | How to turn it off |
|---|---|---|---|
| **Mail, calendars, and contacts you sync:** Gmail, Google Calendar, Google Contacts, Microsoft 365 and Outlook.com, IMAP, Fastmail, CalDAV, and CardDAV servers including iCloud | When you connect, when you sync, and on any schedule you set | Your sign-in, plus the message IDs, folders, and dates to fetch | Clear the source's `schedule` in `config.toml`. Syncs you start yourself still run |
| **Chats, calls, and comments you sync:** Slack, Discord, Teams, Telegram, Matrix, Beeper, Inline, Chatwoot, Twilio, Bland, and Facebook and Instagram | Same as above | Your sign-in, plus the chats, calls, and dates to fetch. Attachments and recordings come from the service's file hosts. Signing in to Telegram or Matrix adds a session to your account there. `msgvault remove-account` ends that session, and keeps the account in msgvault if it can't. Beeper is read through Beeper Desktop | Same as above |
| **Meetings, notes, and other sources you sync:** Granola, Plaud, Circleback, Pocket, Omi, Notion, Twenty, GitHub, Parcel, RSS and Atom feeds, and SMS backups in Google Drive | Same as above. `person create --github` also looks up one GitHub login | Your sign-in, plus the items and dates to fetch. Feed hosts receive the msgvault version instead of a sign-in | Same as above, or [remove the feed](../cli-reference.md#source-feeds-remove) |
| **Instant mail and webhooks:** Google Pub/Sub, IMAP, and Meta webhooks | After you set up [email push](../configuration.md#email_push) or a [webhook receiver](meta-webhooks.md) | Gmail is asked to report new mail to your Google Cloud project, and msgvault collects those reports. For IMAP, msgvault keeps a connection open to your mail server. Meta webhooks arrive at an address you make public | For mail, empty `imap_source_ids` and remove the `[[email_push.gmail]]` entries. For Meta, remove `listen_addr` and the `[[meta_webhooks.apps]]` entries together |
| **Changing mail, labels, and drafts** at Gmail, Microsoft, IMAP, or Beeper | When you run a staged [deletion](deletion.md), archive a message, edit labels, or save a provider draft | The message IDs and the change. A draft sends its full text, recipients, and attachments | Keep `[deletion] remote_enabled = false`, the default, and leave `MSGVAULT_ENABLE_REMOTE_DELETE` unset. Remove the account's `[[gmail.drafts]]`, `[[imap.drafts]]`, or `[[beeper.drafts]]` entry. To block archiving and labels, use [read-only Gmail access](../guides/oauth-setup.md#read-only-access), or leave out `--mail-write` for Microsoft Graph. IMAP and Beeper have no switch for these |
| **Sending a Beeper message** | When you run [`message send`](../cli-reference.md#message-send). Agent tokens and MCP tools cannot send | Your text or file, to that chat | Set the account's [delivery policy](../cli-reference.md#person-delivery-policies) to `off` |
| **Replying to, hiding, or deleting Facebook and Instagram comments** | When you run [`comment reply`](../cli-reference.md#comment-reply) or [`comment moderate`](../cli-reference.md#comment-moderate) | The public reply, or the comment ID and the action | Leave `actions` out of the account's entry in `config.toml` |
| **Changing Google Calendar events** | When you, or an assistant you allow, change an event | Event details and guest addresses. Google emails the guests only if you ask it to | Remove `write_calendars` and `invite_calendars` from the [calendar source](../configuration.md#google-calendar-sources) |
| **Publishing contacts** to a CardDAV server, Google, iCloud, or Microsoft | When you publish a person, and at later syncs. With `--publish-policy all`, for everyone eligible | The full [contact card](people-carddav.md#sync-and-publish-selected-people), including Private Notes, addresses, phone numbers, and birthdays | Run `msgvault person unpublish <id>`, which also deletes the card there. To stop scheduled syncing, set the connection's `enabled = false` |
| **Search by meaning:** the embedding server you choose, such as OpenAI or Voyage, or one shared by another Kenn app | After you turn it on or another app shares a server: for the messages already archived, then each new one, and each search | Subject and message text, which [`[vector.embed.scope]`](../configuration.md#vectorembedscope) can limit by account and message type, and your search text. [Contextual chat indexing](vector-search.md#contextual-chat-and-meeting-embeddings) adds chat titles, names, and times. Built-in search and a server on your computer keep this local | **Turn off** in **Settings › Overview**, which also turns off reranking and ignores a shared server. In `config.toml`, set `enabled = false` under both `[vector]` and `[vector.rerank]` |
| **People search by meaning,** on the same server | After its own consent | Names, jobs, organizations, relationships, rough locations, and profile details not marked sensitive, plus your search text. No email addresses or phone numbers | `msgvault person provider revoke --semantic-embeddings --all` |
| **Photo and video search:** Voyage, Google Vertex AI, or a compatible server | After you pick one and run `multimodal build --yes` or select **Build visual index** in **Settings › Overview**. New files then follow on its schedule. For Voyage, `multimodal probe --yes` first sends test images and videos, including the ones you supply. The built-in photo search stays local | The images and videos, and your search text or image. Voyage also receives some text of the message they came with | `[vector.multimodal] enabled = false` |
| **Search reranking:** OpenRouter unless you choose another | After you turn it on, when a search asks for it | Your search text and the text of the top matches: 50 by default, 100 at most | **Search reranking** in **Settings**, or `[vector.rerank] enabled = false` |
| **Search quality tests:** TypeSafe | Only when you run `eval --rerank-jev` | The test searches and the matching message text | Leave out `--rerank-jev` |
| **Profile facts, [briefs](people-briefs.md), and [promises](open-loops.md#promises):** the AI provider you choose, such as OpenAI, Anthropic, Google, OpenRouter, or Venice | After you enable it and consent. Promises need a separate consent | Excerpts of messages and meetings with their dates, and the person's current profile values. Briefs send the person's own messages. Promises also send yours | `msgvault person provider revoke --all`. For promises only, `msgvault person provider revoke <name> --commitments`. To stop one person's briefs, `msgvault person brief unenroll <id>` |
| **AI model list:** models.dev | When `person provider add` needs to look up a model | The name of the setup tool. Nothing about you or your archive | Add the provider with `--custom` |
| **[Looking people up](people-enrichment.md):** Exa or Sixtyfour | After you enable it and consent | The details you allow for that person: name, email, phone, company, or public profile links. Also which facts you want | `msgvault person enrichment revoke --all`, or `msgvault person enrichment suppress --person <id> --reason opt_out` for one person (run it again after adding a provider) |
| **Scoring possible duplicate people:** TypeSafe | After you enable it and consent, when you start a batch | Names, emails, phone numbers, and other identifiers of both people, and why they might match | `[people.identity_scoring] enabled = false` |
| **Address suggestions:** Google Places | Only when you run [`msgvault address`](../cli-reference.md#address) | The address text you type and any location hint | Unset `MSGVAULT_GOOGLE_PLACES_API_KEY` |
| **Remote email images:** whatever host the sender used | When you click **Load images**, run `archive-remote-images --allow-tracking`, or turn on [automatic saving](remote-images.md) | The image address, which can tell the sender that you opened the message. The daemon asks, not your browser | Don't click **Load images**, and keep `[sync] archive_remote_images = false`, the default |
| **[Kata](kata-issues.md) and [other task apps](../configuration.md#integrationstasks)** | After you connect one | What you file: title, text, and quoted excerpts. Kata also gets names, person IDs, message IDs, and the account a quote came from, such as your address or number. Task apps get the message's subject, sender, date, and account | `enabled = false` under `[integrations.kata]` and `[integrations.tasks]` |
| **[Docbank](../configuration.md#mirror-stored-attachments-to-docbank)** | After you connect it. Files, audio, and meeting or video links each need their own consent | Attachments with their names, audio with transcripts, recording links, and your search text | `[integrations.docbank] enabled = false` |
| **Alerts to other programs** | After you enable [MCP events](../configuration.md#mcp_events), or set a [sync alert command](../configuration.md#sync-failure-alerts) | MCP events send only a subscription ID, an event ID, and a time. An alert command gets the account name and last error, and can send them on | `[mcp_events] enabled = false`, and remove `alert_command` |
| **Update check:** GitHub | When the terminal interface opens, and when you run `msgvault update` | The msgvault version. If it has to use GitHub's API, also your `GH_TOKEN` or `GITHUB_TOKEN`, if set | No setting. Don't open the terminal interface, or block it in your firewall |
| **Model downloads:** GitHub, Hugging Face, and for some graphics cards PyPI | When you turn on built-in search, run setup, or first search photos. An older local setup can download its replacement when the daemon starts | The names of the files. Nothing from your archive | Use another provider, or keep the feature off |
| **Analytics cache on Linux:** extensions.duckdb.org | When the cache is built and the extension is not installed yet | The DuckDB version and your system type. Nothing from your archive | No setting. You can block it in your firewall; msgvault builds the cache without it |
| **[Usage reporting](../configuration.md#usage-reporting):** PostHog | Only after you opt in for Kenn apps or set `TELEMETRY_ENABLED=1` | A random install ID, version, operating system, install age, and events such as "app opened" or "sync failed" with the source type. No message text, search text, or addresses | Set `MSGVAULT_TELEMETRY_ENABLED=0` for the daemon, then restart it |
| **Your own servers** | After you set `[data] database_url` or [`[remote]`](../configuration.md#remote), or run `export-token` | A remote PostgreSQL server holds the database; attachment files stay on the computer that runs the daemon. A remote msgvault receives your requests, including Hex and Muesli meetings and any audio archived with them. `export-token` sends it a sign-in token | Remove the setting |

Imports from files, Apple Messages, WhatsApp on your Mac, Hex, and Muesli read
from your computer, not from an online service. If you turned on automatic
saving of remote images, mail imports also fetch those. The
[Kenn app notice](../configuration.md#kenn-app-notice) is built in and contacts
kenn.io only if you click it.

## Agents and MCP

An AI assistant reads your archive through MCP, the connection that assistant
apps use. msgvault does not send your archive to the assistant's maker. The
assistant does: what it reads, it normally passes to its own model provider.
That provider's terms then apply, and msgvault cannot take the text back.

- `msgvault mcp` and the owner API key let an assistant read the whole archive.
- An [agent token](../cli-reference.md#agent-token) limits it to chosen accounts
  and actions. Issue one with `--expires` to end access by itself.
- Run `msgvault agent-token revoke <id>` to stop new requests at once.
  Restarting the daemon also ends every agent token.
- To disconnect an assistant without a token, remove msgvault from its settings
  and run `msgvault skills uninstall`.

[Use an AI assistant](ai-assistant.md#what-your-assistant-can-change) lists what
it can change.

## How long data stays

msgvault has no automatic clean-up of your archive. Most records stay until you
remove them.

| Data | How long it stays |
|---|---|
| Messages, attachments, people, and saved briefs | Until you purge or delete them, even if they are deleted at the source. Most earlier versions of edited messages stay too |
| Sign-ins in `tokens/` | Until you remove the last account that uses them. Keys for AI and lookup providers, contact server sign-ins, and the Drive SMS-backup sign-in stay until you delete them |
| Staged deletions | Until you run or cancel them. They never run by themselves |
| Finished and cancelled deletion records in `deletions/` | No limit, and no command removes them. They hold message IDs, the account, and the filter you used, not message text |
| Local chat drafts | Until you delete them |
| Run history for syncs, contacts, and AI features | No limit. Sync history goes when you remove the account |
| `serve.log`, the daemon's own log | No limit, even with `[log]` off. It records requests and errors, which can name accounts. When a search or command fails, it can also record what you typed. To clear it, stop the daemon and delete the file |
| Log files in `logs/` | Written only if you enable [`[log]`](../configuration.md#log). Each day keeps its current file and up to five older ones of about 50 MiB. Older days are never deleted |
| [Backup snapshots](backup.md) | Until you delete the backup repository yourself. No command removes a single snapshot |
| Safety copies next to the database, such as `msgvault.db.gc-backup-…` | Until you delete them. `gc`, `deletion purge`, `deduplicate`, and `delete-deduped` make one unless you pass `--no-backup` |
| Analytics cache and search indexes | Until rebuilt. You can [rebuild them](deletion.md#permanently-purge-source-deleted-mail-from-the-local-archive) at any time |
| Temporary query files | Removed when the query engine closes, or at the next daemon start after a crash |
| Web sign-ins | 24 hours, until you sign out, or until the daemon restarts |
| Agent tokens | Until they expire, you revoke them, or the daemon restarts |
| MCP event subscriptions | 24 hours by default, 30 days at most, unless the assistant renews them |

## What a purge removes

Deleting mail at your provider keeps the archived copy. To remove the archived
copy, [purge it](deletion.md#purge-selected-messages-from-the-local-archive)
with `deletion purge` or `gc`, or remove the whole account with
`remove-account`. The two purge commands work only on SQLite archives.

A purge removes the messages, their saved versions, attachments that nothing
else uses, and quotes from them in profile facts. These stay:

- The safety copy and every earlier backup. See
  [deleted and purged messages](backup.md#deleted-and-purged-messages).
- Entries in the analytics cache and search-by-meaning indexes, until you
  rebuild them.
- Text in unused space in the database file after `remove-account`, until the
  file is compacted with SQLite's `VACUUM`. The purge commands do that
  themselves.
- The contents of attachments stored in pack files, until msgvault rewrites the
  pack. To remove them now, stop the daemon and run
  `msgvault unpack-attachments`.
- People, and facts and briefs already written from those messages.
- Anything already sent out: copies in Docbank, Kata issues, published contacts,
  and whatever an AI provider kept.

## In your browser

The Web UI loads nothing from other sites. It keeps these items in your
browser's local storage. They stay until you clear the site's data, except where
noted:

| Key | What it holds |
|---|---|
| `msgvault.appearance.theme`, `msgvault.appearance.density` | Theme and spacing |
| `msgvault-search-mode` | Your default search mode |
| `msgvault.reading-pane.position`, `.size`, `.right-size`, `.cards-size` | Reading pane layout |
| `msgvault.people.list-pane.size`, `msgvault.sidebar.collapsed` | Width of the people list, and whether the sidebar is folded |
| `msgvault.palette.recent` | The last five commands you ran, including saved view IDs |
| `msgvault.tasks.setup-notice-hidden` | Whether you hid the task setup notice |
| `kit-ui:draft:msgvault:…` | **Unsent text** you typed for a task, a Kata issue, a person's agenda, or a reason for rejecting a brief. Removed when you send it or empty the box |
| `msgvault.app-opened.web…` | Which recent days the app was opened, even with usage reporting off. With it on, also which screens you viewed and actions such as the kind of search you ran |

The browser also keeps:

- **One cookie,** `msgvault_session`, if you signed in with the API key. Page
  scripts cannot read it. It lasts 24 hours or until you sign out.
- **Your searches, in its history,** because the page address contains them.
- **Saved email images, in its cache,** for up to a year.

msgvault uses no session storage, IndexedDB, or service worker. On a shared
computer, sign out and clear the site's data.
