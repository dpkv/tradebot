# Story: answering approval requests from Telegram

Companion to [approval-story.md](approval-story.md). Today a job that needs
an operator's sign-off (a greel job with `wheel-approval=manual`) sends a
Telegram notification, and the operator answers with
`tradebot approval approve|reject <id>` on the machine that runs the
server. Away from that machine, nothing can be answered, and the request
expires at session close.

This story adds typed Telegram commands that do what the `tradebot
approval` subcommands do, through the same `approval.Store`. Buttons on the
notification are not part of it (see "Not in this story").

---

## Scenario walkthrough

### 1. The commands

```
/approvals
/approve <id> [reason...]
/reject <id> [final] [reason...]
```

- `/approvals` lists pending requests, newest first, in the same layout as
  `tradebot approval list`. With nothing pending it says so.
- `/approve <id>` approves one pending request; any further words are the
  reason kept with the answer.
- `/reject <id>` rejects it. When the word right after the ID is `final`,
  it is a final reject (the same as `--final`); the rest is the reason. A
  reason that should start with the word "final" can't be given; that is
  accepted as a limit of typing on a phone.
- The ID is matched after trimming spaces, as `tradebot approval` does.
  IDs are lowercase base-32; the command lowercases the typed ID so a phone
  that capitalizes the first letter doesn't break it.

After an answer, the reply prints the request as decided, as the
subcommand does. Refusals are the ones the store already gives: an unknown
ID, or a request that is no longer pending (answered, withdrawn, or
expired) fails with the store's error, and nothing changes.

The server registers the three commands next to `/profit` and `/stats`
(`server/server.go`), calling the same code as the `/approval/list` and
`/approval/decide` handlers (`server/approval.go`), so a Telegram answer
and a command-line answer are the same record change. Each answer is
logged with `via=telegram` and the sender's username and numeric ID.

### 2. Who can answer

The bot takes commands today from the owner, the admin and the "others"
list in `secrets.json`, matched by Telegram username. An approval lets a
real option sale go ahead, so the three approval commands are **owner
only**: the admin and others get "only the owner can answer approval
requests" and nothing changes.

Usernames can be changed and later claimed by someone else, so approval
commands also require the owner's numeric Telegram user ID, which never
changes:

- `telegram.Secrets` gets an optional `OwnerUserID int64`
  (`"owner-user-id"` in `secrets.json`), set with
  `tradebot setup telegram --owner-user-id=N`.
- Owner-only commands run only when it is set **and** the sender's numeric
  ID matches it (as well as the username). A wrong ID is refused and logged
  as a warning.
- When it is not set, owner-only commands are refused for everyone. The
  refusal sent to the owner's username gives the sender's numeric ID and
  the setup command to pin it, so the operator doesn't have to look it up.
  Approving from Telegram is therefore off until the operator turns it on
  by pinning the ID (Deepak, 2026-12-21).
- Other commands (`/profit`, `/stats` and so on) are unaffected and keep
  the username check.

The telegram client gets this as a per-command flag: `AddOwnerCommand`
next to `AddCommand`, with the owner check made in the client before the
handler runs. The handler itself doesn't see the sender, apart from the
username and ID put in its context for logging.

### 3. The notification tells you both ways

`approval.Store`'s notification says today "Approve with `tradebot approval
approve <id>`". It changes to "Approve with `tradebot approval approve
<id>` or /approve <id>". The store doesn't know whether Telegram is set up;
the Telegram half is harmless when it isn't, and the notification only
reaches Telegram when it is.

### 4. One printer for both

The request layout printed by `tradebot approval list` lives in
`subcmds/approval` today. It moves into the `approval` package as
`approval.Print(w io.Writer, state *gobs.ApprovalState)` so the
subcommands and the Telegram commands print requests the same way. No
change to what is printed.

### 5. What doesn't change

- The approval store, its records, expiry and IDs.
- What an answer means to the asking job (approval-story.md scenario 7).
- `/profit`, `/stats`, `/restart`, `/upgrade` and who can run them.
- The `tradebot approval` subcommands' behavior.

---

## Not in this story

- **Approve and Reject buttons on the notification.** The bot sends plain
  text and handles typed commands only; buttons need inline keyboards,
  callback handling and editing the message after an answer. Worth adding
  later if typing IDs gets tedious.
- **One-tap `/approve_<id>` links.** Telegram makes such text tappable, but
  a single stray tap would then approve a real order, so it is left out.

---

## Code (planned units, one PR each)

1. `telegram`: `Secrets.OwnerUserID` with `Clone`, `AddOwnerCommand`, the
   owner check before the handler, sender username and ID in the handler's
   context; `subcmds/setup/telegram.go` gets `--owner-user-id`. Tests for
   the owner check.
2. `approval.Print` (moved from `subcmds/approval`, which then calls it),
   the notification wording, and the server's `/approvals`, `/approve` and
   `/reject` commands with argument parsing and tests.

---

## Decisions for this checkpoint

1. **Typed commands `/approvals`, `/approve <id> [reason]`,
   `/reject <id> [final] [reason]`** over the same store and handlers as
   the subcommands (scenario 1; Deepak picked typed commands over buttons,
   2026-12-21).
2. **The word `final` right after the ID makes a reject final**
   (scenario 1).
3. **IDs are trimmed and lowercased** before lookup (scenario 1).
4. **Approval commands are owner only**; admin and others are refused
   (scenario 2).
5. **Approval commands need the numeric pin `owner-user-id`**: they run
   only when it is set and matches the sender; when unset they are refused,
   with the sender's ID and the setup command in the refusal (scenario 2;
   Deepak, 2026-12-21).
6. **The notification mentions both `tradebot approval approve` and
   `/approve`** (scenario 3).
7. **The request printer moves to `approval.Print`** and is shared
   (scenario 4).
8. **No buttons and no one-tap links** in this story ("Not in this
   story").
