**English** | [Portugues (Brasil)](PLUGIN_DEVELOPMENT.pt-BR.md)

# Balburdia Plugin Development Guide

This guide explains how Balburdia plugins work, what third-party developers can build without modifying `balburdia-server`, the intentional security boundaries, the runtime contract, and the full `interactive_card` (v1) specification.

---

## 1. What Plugins Can Build Independently (No `balburdia-server` Changes)

Any plugin runs as an isolated native executable (compiled from Go, Rust, C++, or any language that ships a standalone binary for `linux_amd64`, `linux_arm64`, or `windows_amd64`).

Without changing a single line of `balburdia-server`, a plugin can:

- Define a dynamic **Server Settings** configuration form via `manifest.json` `config_schema` (`text`, `secret`, `number`, `boolean`, `select`, `channel_select`, `textarea`).
- Receive chat events and respond with standard Markdown messages via the Balburdia API.
- Connect to voice rooms and stream WebRTC audio/video using its dedicated bot token.
- Render rich interactive UI cards inside chat using the declarative `interactive_card` (v1) JSON format (buttons, animated dropdowns, badges, images, headers, and structured lists).
- Persist its own private state and cache files inside its isolated `BALBURDIA_DATA_DIR`.

---

## 2. Intentional Boundaries & Security Limits

Plugins are **not** allowed to run arbitrary frontend code or bypass server isolation:

- **No arbitrary HTML, CSS, or JavaScript injection** in the browser. This prevents XSS and protects user session tokens while ensuring every card automatically follows Balburdia themes (Dark, Light, AMOLED, Custom) and animations.
- **No direct SQLite database access** and no access to other users' tokens or private server data. Plugins operate strictly through their scoped bot identity (`BALBURDIA_BOT_TOKEN`).
- **No custom full-screen views, sidebar tabs, or specialized client widgets** (for example, live ticking seekbars or drag-and-drop queue modals). Those require a dedicated renderer in `balburdia-server` (such as `music_player` or `watch_player`).
- **Official Marketplace distribution:** the server Marketplace reads `registry.json` and release archives from `https://github.com/balburdia-project/balburdia-plugins/releases/download/`. For local development or private testing, self-hosted servers can point to a local repository directory using the `BALBURDIA_PLUGINS_LOCAL_DIR` environment variable.

---

## 3. Runtime Contract

### Environment Variables Provided by Balburdia

| Variable | Description |
| :--- | :--- |
| `BALBURDIA_API_URL` | Base HTTP URL of the Balburdia server (e.g. `http://127.0.0.1:8080`). |
| `BALBURDIA_SERVER_ID` | ID of the server instance running this plugin. |
| `BALBURDIA_PLUGIN_ID` | Unique plugin ID from `manifest.json`. |
| `BALBURDIA_PLUGIN_TOKEN` | Shared secret used to authenticate callback requests from the server to the plugin. |
| `BALBURDIA_BOT_TOKEN` | Scoped Bearer token for the plugin's bot account (used for `/api/messages`, WebSocket, voice). |
| `BALBURDIA_BOT_USER_ID` | User ID of the plugin's bot account. |
| `BALBURDIA_DATA_DIR` | Private writable directory for plugin state/cache files. |
| `BALBURDIA_CONFIG_JSON` | Current decrypted plugin configuration as a JSON string. |
| `BALBURDIA_CALLBACK_PORT` | Localhost port the plugin HTTP server must listen on. |

### HTTP Callback Endpoints Implemented by the Plugin

The plugin listens on `127.0.0.1:$BALBURDIA_CALLBACK_PORT` and exposes:

| Method & Path | Purpose |
| :--- | :--- |
| `GET /health` | Readiness/liveness check called by the server. |
| `POST /config` | Receives updated configuration JSON when an admin clicks Save in Settings. |
| `POST /event` | Receives server events (such as chat messages in configured channels). |
| `POST /interact` | Receives user interactions from card buttons, dropdowns, and list rows (`action`, `value`, `user_id`, `channel_id`, `message_id`, `voice_channel_id`). |

### Creating and Updating Chat Cards

To post a card message:

```http
POST /api/messages?channel_id=<CHANNEL_ID>
Authorization: Bearer <BALBURDIA_BOT_TOKEN>
Content-Type: application/json

{
  "content": "",
  "bot_card": "<serialized JSON string>"
}
```

To update an existing card message:

```http
PUT /api/messages
Authorization: Bearer <BALBURDIA_BOT_TOKEN>
Content-Type: application/json

{
  "id": "<MESSAGE_ID>",
  "content": "",
  "bot_card": "<serialized JSON string>"
}
```

The `bot_card` JSON string must be valid JSON and cannot exceed **64 KB** (`65536` bytes).

---

## 4. `interactive_card` (v1) Specification

### Top-Level Fields

| Field | Type | Required | Description |
| :--- | :--- | :--- | :--- |
| `plugin_id` | `string` | Yes | Must match the plugin's ID. |
| `kind` | `string` | Yes | Must be `"interactive_card"`. |
| `schema_version` | `number` | Recommended | Use `1`. |
| `accent_color` | `string` | No | Hex accent color (`#RRGGBB`) for the left border strip. Defaults to theme accent. |
| `blocks` | `array` | Yes | Ordered list of UI blocks (max **20** blocks per card). |
| `footer` | `LocaleText` | No | Optional footer line displayed at the bottom. |

### Bilingual Text (`LocaleText`)

Every text field (`title`, `subtitle`, `content`, `label`, `placeholder`, `footer`, etc.) accepts either:

- A plain string: `"Restart Server"`
- A bilingual object: `{ "pt": "Reiniciar Servidor", "en": "Restart Server" }`

### Supported Blocks

Unknown block `type` values are silently ignored so newer plugins do not break older Balburdia servers.

| Block `type` | Fields | Notes |
| :--- | :--- | :--- |
| `header` | `title`, `subtitle?`, `thumbnail?`, `meta?` | Card heading with optional rounded thumbnail and right-aligned monospace tag. |
| `text` | `content`, `muted?` | Wrapped text paragraph (`muted: true` uses secondary color). |
| `image` | `url`, `alt?` | Responsive image (`https://`, `http://`, or `/api/` URLs only). |
| `badges` | `items: [{ label, tone? }]` | Up to 12 pill badges. `tone`: `blue`, `green`, `red`, `yellow`, `violet`, `neutral`. |
| `divider` | *(none)* | Subtle horizontal hairline separator. |
| `select` | `action`, `value?`, `placeholder?`, `disabled?`, `options: [{ value, label, description?, disabled? }]` | Animated Balburdia dropdown (max **50** options). Dispatches `{ action, value }` to `/interact`. |
| `actions` | `buttons: [{ label, action, value?, style?, disabled?, confirm? }]` | Row of up to **5** buttons. `style`: `primary`, `secondary`, `danger`, `success`. Setting `confirm: true` requires a second click ("Confirm?") before calling `/interact`. |
| `list` | `items: [{ title, subtitle?, thumbnail?, action?, value?, action_label? }]` | Up to **30** structured rows with optional thumbnail and action button. |

### Safety Limits Summary

- Max `bot_card` payload size: **64 KB** (`65536` bytes)
- Max blocks per card: **20**
- Max buttons per `actions` block: **5**
- Max options per `select` block: **50**
- Max items per `list` block: **30**
- Allowed image/thumbnail protocols: `https://`, `http://`, or relative `/api/` paths (blocks `javascript:`, `data:`, etc.)

### Full Example Payload

```json
{
  "plugin_id": "mc-status",
  "kind": "interactive_card",
  "schema_version": 1,
  "accent_color": "#10b981",
  "blocks": [
    {
      "type": "header",
      "title": { "pt": "Servidor Minecraft", "en": "Minecraft Server" },
      "subtitle": { "pt": "Survival principal", "en": "Main survival world" },
      "meta": "6/20"
    },
    {
      "type": "badges",
      "items": [
        { "label": "Online", "tone": "green" },
        { "label": "1.21.4", "tone": "blue" },
        { "label": "TPS 20.0", "tone": "violet" }
      ]
    },
    {
      "type": "text",
      "content": {
        "pt": "Jogadores conectados: Thalison, Zork, Caua",
        "en": "Connected players: Thalison, Zork, Caua"
      },
      "muted": true
    },
    { "type": "divider" },
    {
      "type": "select",
      "action": "select_world",
      "value": "survival",
      "placeholder": { "pt": "Escolher mundo", "en": "Choose world" },
      "options": [
        { "value": "survival", "label": "Survival" },
        { "value": "creative", "label": { "pt": "Criativo", "en": "Creative" } }
      ]
    },
    {
      "type": "actions",
      "buttons": [
        { "label": { "pt": "Atualizar", "en": "Refresh" }, "action": "refresh", "style": "secondary" },
        { "label": { "pt": "Reiniciar", "en": "Restart" }, "action": "restart", "style": "danger", "confirm": true }
      ]
    }
  ],
  "footer": { "pt": "Atualizado agora", "en": "Updated just now" }
}
```
