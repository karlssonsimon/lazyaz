# lazyaz

A keyboard-driven TUI for Azure — Blob Storage, Service Bus, Key Vault, and App Configuration.

`lazyaz` is to `az` what `lazygit` is to `git`: a fast terminal explorer that turns
common Azure browse-and-inspect tasks into a few keystrokes. No more clicking
through the Azure Portal to peek at a dead-letter queue or download a blob.

📖 **Full documentation: [karlssonsimon.github.io/lazyaz](https://karlssonsimon.github.io/lazyaz)**

![lazyaz demo](docs/public/demo.gif)

## Install

**macOS / Linux:**

```bash
curl -sSfL https://raw.githubusercontent.com/karlssonsimon/lazyaz/master/install.sh | sh
```

**Windows (PowerShell):**

```powershell
iwr -useb https://raw.githubusercontent.com/karlssonsimon/lazyaz/master/install.ps1 | iex
```

**Or with Go:**

```bash
go install github.com/karlssonsimon/lazyaz/cmd/lazyaz@latest
```

Requires Azure CLI logged in (`az login`). Go install additionally needs Go 1.25+.

## Update

```bash
lazyaz update
```

lazyaz also checks for a newer release once a day and shows a hint in the tab
bar when there is one. Run **Update lazyaz** from the command palette to
install it, then restart, or **Check for updates** to look right now. Nothing
is installed without you asking; set `"update_check": false` in `config.json`
to turn the daily check off.

## Quick start

```bash
az login
lazyaz
```

Pick a subscription and start browsing. Press `?` at any time to see keybindings
for the current view.

## What it does

**Blob Storage** — Browse containers, navigate virtual folders, preview files
with syntax highlighting, upload files, and download selections in bulk.

**Service Bus** — Peek active and dead-letter queues, requeue or move DLQ
messages, inspect topics and subscriptions.

**Key Vault** — Browse vaults and secrets, view version history, yank secret
values to clipboard.

**App Configuration** — Browse stores and key-values by label, view JSON and
feature flags, promote settings across stores, and jump from a Key Vault reference to the secret.

**PIM** — Activate your eligible Azure roles from a global overlay: search
across all your tenants, give a reason and a duration, and get on with it.
Roles that need MFA or a ticket point you to the portal.

All of them run side by side in tabs with per-tab subscription selection.

## Navigation

| Key | Action |
|---|---|
| `Tab` / `Shift+Tab` | Cycle pane focus |
| `Enter` / `l` | Open / drill in |
| `h` / `Left` | Go back |
| `/` | Filter focused pane |
| `Ctrl+D` / `Ctrl+U` | Half-page scroll |
| `S` | Switch subscription |
| `a` | Action menu |
| `K` | Toggle inspect panel |
| `?` | Help |
| `Ctrl+P` | Command palette |
| `P` | Activate a PIM role |
| `Ctrl+T` | New tab |
| `Alt+1`–`Alt+9` | Jump to tab |
| `F` | Activity and cancellation |

## Configuration

Config lives in `~/.config/lazyaz/`:

- `config.json` — theme, download directory, startup tabs, keymap
- `themes/` — Base16 color schemes (switch at runtime with `T`)
- `keymaps/` — JSON keybinding overrides

## Thanks

Thanks to [bosvik](https://github.com/bosvik) and [svenclaesson](https://github.com/svenclaesson) for contributions and feedback.

## License

MIT — see [`LICENSE`](LICENSE). Third-party licenses in [`THIRD_PARTY_NOTICES.md`](THIRD_PARTY_NOTICES.md).
