**English** | [Português (Brasil)](README.pt-BR.md)

# Balburdia Plugins

Official plugin repository and Marketplace catalog for Balburdia.

## Available Plugins

| Plugin | ID | Version | Description |
| :--- | :--- | :--- | :--- |
| **[Balburdia Music](plugins/youtube-music/README.md)** | `youtube-music` | `0.3.5` | Multi-source real-time music and playlist player supporting YouTube, YouTube Music, Spotify, Deezer, Apple Music, SoundCloud, Bandcamp, and direct audio streams / online radio. Includes one-click shuffle, move-to-top (`#1`), full queue management, and optional live audio track & subtitle switching. |
| **[Balburdia Watch](plugins/balburdia-watch/README.md)** | `balburdia-watch` | `0.1.16` | Independent unofficial watch-party plugin for streaming movies, series, and anime from your own Jellyfin server to the voice room screen. Supports in-app synopsis preview, random playback, dynamic per-title quality filtering (`480p` to `4K High`), live audio/subtitle switching, and optional GPU transcoding (`nvenc`, `vaapi`, `qsv`) with automatic CPU fallback. |

## Repository Structure

```text
balburdia-plugins/
├── PLUGIN_DEVELOPMENT.md          # Complete plugin runtime & interactive_card v1 guide (EN)
├── PLUGIN_DEVELOPMENT.pt-BR.md    # Complete plugin runtime & interactive_card v1 guide (PT-BR)
├── registry.json                  # Catalog read by the Balburdia Marketplace
├── plugins/
│   ├── youtube-music/
│   │   ├── README.md              # Supported sources, configuration, and cookies.txt guide
│   │   ├── manifest.json          # Metadata, version, and UI configuration form
│   │   ├── icon.jpg               # Official icon displayed in the Marketplace
│   │   ├── go.mod
│   │   ├── main.go                # Isolated plugin binary
│   │   ├── sources.go             # Multi-source resolvers and YouTube matching
│   │   └── voice_player.go        # WebRTC audio/video player and stream cache
│   └── balburdia-watch/
│       ├── README.md              # Quality profiles (480p-4K), configuration, and GPU/CPU transcoding guide
│       └── ...                    # Jellyfin watch-party plugin
└── .github/
    └── workflows/
        └── release-plugins.yml    # Automated build and publishing to Releases
```

## How Plugins Work

- Each plugin runs as an isolated process inside `/app/data/plugins/<id>/` on the Balburdia server.
- Administrators install, update, enable, disable, and configure everything directly from the **Plugins** tab in server settings (without editing `.env` files).
- If a plugin fails or restarts, Balburdia chat and voice continue working normally.

## Declarative Interactive Cards (`interactive_card` v1)

Third-party plugins can build interactive UI cards in chat without modifying `balburdia-server` by sending a JSON card with `"kind": "interactive_card"` and `"schema_version": 1`.

Supported blocks (unknown types are ignored for forward compatibility):

- `header`: optional thumbnail, title, subtitle, and meta tag.
- `text`: wrapped body copy (`muted` optional).
- `image`: responsive image (`https://`, `http://`, or `/api/` only).
- `badges`: pill labels (`blue`, `green`, `red`, `yellow`, `violet`, `neutral`).
- `divider`: visual separator line.
- `select`: animated Bal dropdown that sends `{ action, value }` to `/api/plugins/<id>/interact`.
- `actions`: row of up to 5 buttons (`primary`, `secondary`, `danger`, `success`) with optional two-tap `confirm`.
- `list`: structured item rows with optional thumbnail, subtitle, and action button.

Text fields accept either a plain string or a bilingual object (`{ "pt": "...", "en": "..." }`).

For full runtime contract details (environment variables, HTTP callbacks, security limits, and JSON examples), see **[PLUGIN_DEVELOPMENT.md](PLUGIN_DEVELOPMENT.md)**.
