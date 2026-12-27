# Balburdia Music (`youtube-music`) v0.3.5

Real-time multi-source music and playlist player for Balburdia voice channels, driven by an interactive player card pinned to a configured text channel.

## Supported Sources

| Source | Supported Links | How Playback Works | API Key Required |
| :--- | :--- | :--- | :--- |
| **YouTube / YouTube Music** | Search text, video, `youtu.be`, playlist, Mix/Radio | Direct `yt-dlp` extraction (audio + optional screen video streaming) | No (`cookies.txt` optional for +18/VPS blocks) |
| **Spotify** | Track, album, playlist, short links (`spotify.link`, `spoti.fi`) | Metadata via public embed (`__NEXT_DATA__`) with `/oembed` fallback + lazy YouTube matching | No |
| **Deezer** | Track, album, playlist (paginated), short links (`deezer.page.link`, `dzr.page.link`) | Metadata via public Deezer API + lazy YouTube matching | No |
| **Apple Music** | Song (`?i=` / `/song/`), album, playlist (`/playlist/.../pl.*`) | iTunes Lookup API for songs/albums and HTML JSON-LD / serialized data for playlists + lazy YouTube matching | No |
| **SoundCloud** | Track, set/playlist (`/sets/`), short links (`on.soundcloud.com`) | Direct `yt-dlp` extraction | No |
| **Bandcamp** | Track, album (`/album/`) | Direct `yt-dlp` extraction | No |
| **Direct Audio / Online Radio** | `.mp3`, `.ogg`, `.opus`, `.aac`, `.m4a`, `.flac`, `.wav`, `.weba`, `.m3u8`, `.pls`, or HTTP `audio/*` streams | Direct FFmpeg playback with Icecast `icy-name` detection (bypasses `yt-dlp`) | No |

## Lazy Resolution & Matching (v0.3.0)

- Playlists and albums from **Spotify**, **Deezer**, and **Apple Music** enqueue immediately with original title, artist, duration, and cover art without calling `yt-dlp` for every item upfront.
- When a track is about to play, the plugin queries `ytsearch5` on YouTube and picks the closest match based on duration proximity, official/topic channel priority, artist/title matching, and penalties for unwanted edits (`live`, `cover`, `remix`, `karaoke`, `slowed`, `reverb`, `8d`, `nightcore`, `1 hour`) unless requested in the original title.
- The next queued lazy track is pre-fetched in the background while the current track plays so transitions stay fast.
- Existing **YouTube** URLs, playlists, Mixes, plain text searches, seek, pause, and video streaming continue using the exact direct YouTube path.

## Player Controls

- Pin card in a dedicated text channel with live progress bar, cover art, artist, requester, volume, and active voice room.
- Inline Search button (supports text queries and links from all supported sources).
- Controls: Previous, Play/Pause, Next, Stop, one-click Shuffle (non-toggleable), Repeat (`off` / `track` / `queue`), Volume (`-10%` / `+10%`), optional Video toggle, and paginated queue management (play now, move to top `#1`, move up/down, remove, clear).
- Full queue manager actions (`queue_list`, `queue_move_top`, `queue_move_to`) power the in-app **Manage Queue** popup with instant search filtering, drag-and-drop reordering, and quick track controls without leaving Balburdia.
- Optional **YouTube Audio Tracks** and **YouTube Subtitles** (disabled by default): switch audio/dub languages and burned-in subtitles (video mode via FFmpeg `libass`) live from the player card or directly in chat with `!audio <lang|default>` and `!sub <lang|off>` / `!legenda <lang|off>`.

## Configuration Fields

| Key | Type | Default | Description |
| :--- | :--- | :--- | :--- |
| `text_channel_id` | `channel_select` | required | Text channel where the player card is pinned. |
| `bot_name` | `text` | `Balburdia Music` | Display name in chat and voice rooms. |
| `bot_avatar_url` | `text` | `""` | Optional custom avatar URL. |
| `auto_delete_requests` | `boolean` | `true` | Delete user prompt messages after queuing. |
| `default_volume` | `number` | `70` | Initial audio gain (`10` to `150`). |
| `max_playlist_items` | `number` | `150` | Maximum tracks imported per playlist (`1` to `500`). |
| `idle_timeout_seconds` | `number` | `30` | Auto-disconnect timeout when idle or voice room is empty (`5` to `3600`). |
| `enable_video_streaming` | `boolean` | `false` | Enables hot-plug video streaming toggle for supported YouTube tracks (disabled for direct audio streams). |
| `video_quality` | `select` | `720p` | Screen video quality (`480p`, `720p`, `1080p`). |
| `enable_audio_tracks` | `boolean` | `false` | Enables live YouTube audio/dub track selection via card or `!audio <lang\|default>`. |
| `enable_subtitles` | `boolean` | `false` | Enables live YouTube subtitle burn-in in video mode via card or `!sub` / `!legenda <lang\|off>`. |
| `youtube_cookies` | `textarea` | `""` | Optional Netscape `cookies.txt` content for age-restricted YouTube tracks or VPS anti-bot checks. |

## YouTube `cookies.txt` Guide

1. Sign in to a secondary 18+ YouTube account inside an **incognito/private** browser window.
2. Navigate to `https://www.youtube.com/robots.txt` in that same tab.
3. Export cookies in Netscape format (`cookies.txt`) using *Get cookies.txt LOCALLY* (Chromium) or *cookies.txt* (Firefox).
4. Close the incognito window without clicking Sign Out.
5. Open **Server Settings -> Plugins -> Balburdia Music -> Configure**, upload or paste `cookies.txt` into **YouTube Cookies**, and click **Save**. The value is stored encrypted with AES-256-GCM and applied immediately.

## Development

```bash
go test -v ./...
go vet ./...
go build .
```
