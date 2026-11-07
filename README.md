<p align="center">
  <img src="assets/dispatch.png" width="120" alt="Dispatch Logo" />
</p>

<h1 align="center">Dispatch<br><br></h1>

<p align="center">
  <strong>A self-hosted control panel for your homelab infrastructure.</strong>
</p>

<p align="center">
  Define actions once, trigger them from anywhere — SSH commands, HTTP calls, or multi-step sequences — all from a clean web UI.
</p>

<p align="center">
  <sub>Fully vibecoded</sub>
</p>

---

## How it works

Define your actions in a JSON file. Dispatch hot-reloads it and exposes each action as a button in the web UI. Click a button, Dispatch runs the steps — SSH commands, HTTP requests, or both in sequence.

---

## Features

- **Button-based web UI** — one page, one click per action
- **SSH actions** — run commands on a remote host (defaults to your router)
- **HTTP actions** — call any URL with GET, POST, custom headers, and Basic Auth
- **Multi-step sequences** — chain SSH and HTTP calls into a single action
- **Pick actions** — load a list of choices and pick one before running (e.g. which Plex stream to stop)
- **Countdown timers** — optional per-action timer displayed in the UI
- **Warn conditions** — show a warning instead of an error when an expected message is returned
- **Hot-reload** — edit `actions.json` and changes apply within 5 seconds, no restart needed
- **Lightweight** — single binary, Docker-ready, minimal resource usage

---

## Setup

```yaml
services:
  dispatch:
    image: daviddanko/dispatch:latest
    container_name: dispatch
    restart: unless-stopped
    ports:
      - "5099:5099"
    environment:
      - ROUTER_IP=10.1.1.1      # IP of your SSH target (default: 10.1.1.1)
    volumes:
      - ./config:/config        # Mount your actions.json here
```

Place your `actions.json` at `./config/actions.json` and run `docker compose up -d`.

Open **http://your-server:5099** in a browser.

---

## Secrets & variables

Keep MAC addresses, passwords, tokens, etc. out of `actions.json` by placing a `.env` file next to it (`./config/.env`), then referencing values with `{{VAR_NAME}}` anywhere in `actions.json`. Dispatch expands these before parsing the file, and reloads on changes to either file.

```
# ./config/.env
PHONE_MAC=AA:BB:CC:DD:EE:FF
PROWLARR_HOST=user@server.example.com
STIRLING_AUTH=admin:hunter2
```

```json
[
  {
    "id": "kick",
    "name": "Kick Phone Off Wifi",
    "cmd": "iw dev phy1-ap0 station del {{PHONE_MAC}}"
  }
]
```

`{{VAR_NAME}}` is used instead of shell-style `$VAR`/`${VAR}` because `cmd` fields often contain real shell scripts (`$!`, `$(date +%s)`, etc.) — a `$`-based syntax would collide with that. A placeholder with no matching key in `.env` is left as-is.

---

## Actions config

Actions are defined in `/config/actions.json`. Dispatch watches the file and reloads automatically.

### Single-step action

```json
[
  {
    "id": "reboot-router",
    "name": "Reboot Router",
    "group": "Network",
    "cmd": "reboot"
  }
]
```

### HTTP action

```json
[
  {
    "id": "wake-nas",
    "name": "Wake NAS",
    "group": "Storage",
    "cmd": "http://your-host/wake",
    "method": "POST",
    "body": "{\"mac\": \"aa:bb:cc:dd:ee:ff\"}",
    "auth": "user:password"
  }
]
```

### Multi-step action

```json
[
  {
    "id": "restart-plex",
    "name": "Restart Plex",
    "group": "Media",
    "steps": [
      { "cmd": "http://plex-host:32400/api/stop", "method": "POST" },
      { "cmd": "systemctl start plexmediaserver" }
    ]
  }
]
```

### Toggle action

A single stateful button that shows red/purple based on a status check, with its own label per state, and runs a different command depending on which state it's in — handy for containers you start/stop rather than fire-and-forget commands.

```json
[
  {
    "id": "stirling-pdf",
    "name": "Stirling PDF",
    "name_off": "Start Stirling PDF",
    "name_on": "Stop & Remove Stirling PDF",
    "group": "Tools",
    "host": "user@192.168.1.50",
    "status_cmd": "docker inspect -f '{{.State.Running}}' stirling-pdf 2>/dev/null",
    "cmd_on": "docker compose -f /home/user/docker/tools/docker-compose.stirling.yml up -d",
    "cmd_off": "docker compose -f /home/user/docker/tools/docker-compose.stirling.yml down --rmi all"
  }
]
```

`status_cmd` is polled on page load (and after each click) to color the button — output `true` means on (purple), anything else (including a failed/erroring command, e.g. container doesn't exist) means off (red). Clicking the button runs `cmd_on`/`steps_on` if currently off, or `cmd_off`/`steps_off` if currently on. `name` is used for log lines and toast messages ("Stirling PDF started"/"stopped"); `name_on`/`name_off` override the button label per state.

### Pick action

A button that first asks *which one*. `options_cmd` (HTTP(S) URL or SSH command) must return a JSON array of choices; Dispatch shows them in a picker, then runs the action with `{option}` replaced by the chosen `id` (in `cmd`/`steps` and `body`). With exactly one choice it runs straight away; with none it shows `pick_empty`.

```json
[
  {
    "id": "plex-stop",
    "name": "Stop Plex Stream",
    "group": "Media",
    "pick_title": "Which stream?",
    "pick_empty": "Nothing is playing",
    "options_cmd": "http://controllarr:5678/plex/sessions?user=someone",
    "cmd": "http://controllarr:5678/plex/stop?session={option}",
    "method": "POST"
  }
]
```

Expected `options_cmd` output:

```json
[
  { "id": "12", "label": "The Office · S01E02 · Diversity Day", "detail": "Living Room · 10:12 / 22:00" },
  { "id": "15", "label": "Heat (1995)", "detail": "iPhone · 1:01:40 / 2:50:00 · paused" }
]
```

Option ids may only contain letters, digits and `. _ : @ -`, so they are safe to put in a URL or shell command.

### With a countdown timer

```json
[
  {
    "id": "scheduled-reboot",
    "name": "Reboot in 5 min",
    "group": "Network",
    "cmd": "shutdown -r +5",
    "timer": 300
  }
]
```

---

## Action fields

| Field | Required | Description |
|---|---|---|
| `id` | Yes | Unique identifier used in the API |
| `name` | Yes | Label shown on the button |
| `group` | No | Groups buttons under a heading (default: `Actions`) |
| `cmd` | Yes* | SSH command or HTTP URL. Use `steps` for multi-step actions |
| `host` | No | SSH target for this action/step (default: `ROUTER_IP`, as `root`). Accepts `host` (uses `root@host`) or `user@host` for a non-root user. Set per-action, or per-step to override for just that step |
| `method` | No | HTTP method — `GET`, `POST`, etc. (default: `GET`) |
| `body` | No | Request body for HTTP actions |
| `auth` | No | Basic auth credentials in `user:password` form |
| `steps` | Yes* | Array of steps (use instead of `cmd` for multi-step actions) |
| `timer` | No | Countdown duration in seconds shown in the UI |
| `warn_on` | No | String — if the error contains this, show a warning instead of an error |
| `warn_msg` | No | Custom message to display when `warn_on` matches |
| `status_cmd` | No | Presence makes this a toggle action. SSH command or HTTP(S) URL whose output determines on/off state — by default the output must equal `true` exactly, or see `status_match` |
| `status_auth` | No | Basic auth for `status_cmd`, `user:password` form (only relevant when `status_cmd` is an HTTP(S) URL) |
| `status_match` | No | If set, the toggle is "on" when `status_cmd`'s output *contains* this string, instead of requiring an exact `true` match — use this to check a raw JSON/text API response without needing SSH |
| `cmd_on` / `steps_on` | No* | Command(s) run when the toggle is off and gets clicked. *Required for toggle actions |
| `cmd_off` / `steps_off` | No* | Command(s) run when the toggle is on and gets clicked. *Required for toggle actions |
| `auto_off` | No | Toggle-only. Seconds after a successful turn-on to automatically run the off steps. Handled in-process by Dispatch, so it survives the SSH session (but not a Dispatch restart within the window) |
| `options_cmd` | No | Presence makes this a pick action. SSH command or HTTP(S) URL that returns a JSON array of `{"id","label","detail"}`; the chosen `id` replaces `{option}` in the action's steps |
| `options_auth` | No | Basic auth for `options_cmd`, `user:password` form |
| `pick_title` / `pick_empty` | No | Pick-only. Picker heading (default: `name`) and the message shown when there is nothing to choose |
| `name_on` / `name_off` | No | Toggle-only. Overrides the button label per state (default: `name` for both) |
| `color_on` / `color_off` | No | Overrides the button background color (default: dark blue on / red off for toggles, red for regular buttons). Toggle actions use both per state; regular actions only look at `color_on` |

---

## Environment variables

| Variable | Default | Description |
|---|---|---|
| `ROUTER_IP` | `10.1.1.1` | IP address used as the SSH target for non-URL commands |

---

## API

- `GET /api/actions` — list all configured actions
- `POST /api/run/{id}` — run an action by ID (for toggle actions, runs whichever of `cmd_on`/`cmd_off` applies)
- `GET /api/status/{id}` — current on/off state of a toggle action
- `GET /api/options/{id}` — choices for a pick action
- `POST /api/run/{id}?option={choice}` — run a pick action with the chosen option
- `GET /api/version` — current version
- `GET /health` — health check (`200 OK`)
