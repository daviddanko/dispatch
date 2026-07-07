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
| `host` | No | SSH target for this action/step (default: `ROUTER_IP`). Set per-action, or per-step to override for just that step |
| `method` | No | HTTP method — `GET`, `POST`, etc. (default: `GET`) |
| `body` | No | Request body for HTTP actions |
| `auth` | No | Basic auth credentials in `user:password` form |
| `steps` | Yes* | Array of steps (use instead of `cmd` for multi-step actions) |
| `timer` | No | Countdown duration in seconds shown in the UI |
| `warn_on` | No | String — if the error contains this, show a warning instead of an error |
| `warn_msg` | No | Custom message to display when `warn_on` matches |

---

## Environment variables

| Variable | Default | Description |
|---|---|---|
| `ROUTER_IP` | `10.1.1.1` | IP address used as the SSH target for non-URL commands |

---

## API

- `GET /api/actions` — list all configured actions
- `POST /api/run/{id}` — run an action by ID
- `GET /api/version` — current version
- `GET /health` — health check (`200 OK`)
